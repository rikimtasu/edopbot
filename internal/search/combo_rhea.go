package search

import (
	"context"
	"math"
	"math/rand"
	"sort"
	"strings"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

const (
	defaultRHEAGenerations = 6
	defaultRHEAPopulation  = 8
	defaultRHEAMaxDepth    = 10
	maxMacroChainSteps     = 2
)

type rheaIndividual struct {
	idleKeys   []string
	actionKeys []string
	steps      []beamStepRecord
	fitness    float64
	stateHash  uint64
}

type rheaStatEntry struct {
	visits int
	sumFit float64
}

// rheaStatTree tracks prefix -> action empirical fitness for UCB-guided RHEA crossover/mutation.
type rheaStatTree struct {
	prefixVisits map[string]int
	actionStats  map[string]rheaStatEntry
}

func newRHEAStatTree() *rheaStatTree {
	return &rheaStatTree{
		prefixVisits: make(map[string]int, 64),
		actionStats:  make(map[string]rheaStatEntry, 128),
	}
}

func (t *rheaStatTree) record(idleKeys []string, fitness float64) {
	norm := normalizeQ(fitness)
	var b strings.Builder
	for i, k := range idleKeys {
		prefix := b.String()
		t.prefixVisits[prefix]++
		ak := prefix + "|" + k
		e := t.actionStats[ak]
		e.visits++
		e.sumFit += norm
		t.actionStats[ak] = e
		if i > 0 {
			b.WriteByte('>')
		}
		b.WriteString(k)
	}
}

func (t *rheaStatTree) ucbPick(prefix string, candidates []string, rng *rand.Rand) string {
	if len(candidates) == 0 {
		return ""
	}
	if len(candidates) == 1 {
		return candidates[0]
	}
	totalN := t.prefixVisits[prefix]
	bestKey := candidates[0]
	bestU := math.Inf(-1)
	for _, c := range candidates {
		e := t.actionStats[prefix+"|"+c]
		var u float64
		if e.visits == 0 {
			u = 1.5 + rng.Float64()*0.25
		} else {
			mean := e.sumFit / float64(e.visits)
			u = mean + 1.1*math.Sqrt(math.Log(float64(totalN+2))/float64(e.visits))
		}
		if u > bestU {
			bestU = u
			bestKey = c
		}
	}
	return bestKey
}

// runMainPhaseRHEA implements a Rolling Horizon Evolutionary Algorithm (RHEA / OEP)
// with macro-action compression, shift-buffer seeding, and UCB-guided mutation/crossover
// to discover deep Turn-1/Turn-2 Main Phase combo lines past the fixed depth-4 beam horizon.
func (e *Engine) runMainPhaseRHEA(
	ctx context.Context,
	env *ocgcore.Env,
	st *state.BoardState,
	idlePrompt *protocol.SelectIdleCmdPrompt,
	rootEdges []legalEdge,
	rootPerspective uint8,
	swap uint8,
	liveCtx *LiveContext,
	oppPool []uint32,
	preInferredMain []uint32,
	hasPreInferred bool,
	decl []protocol.DeclarableCard,
	rng *rand.Rand,
	seedLines []beamLine,
) []beamLine {
	if env == nil || st == nil || idlePrompt == nil || len(rootEdges) == 0 || ctx.Err() != nil {
		return nil
	}
	if e.cfg.DisableRHEA || e.cfg.RHEAGenerations < 0 {
		return nil
	}
	gens := e.cfg.RHEAGenerations
	if gens == 0 {
		gens = defaultRHEAGenerations
	}
	popSize := e.cfg.RHEAPopulation
	if popSize == 0 {
		popSize = defaultRHEAPopulation
	}
	maxDepth := e.cfg.RHEAMaxDepth
	if maxDepth == 0 {
		maxDepth = defaultRHEAMaxDepth
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(int64(e.cfg.Seed ^ 0x9e3779b97f4a7c15)))
	}

	me := idlePrompt.Player() & 0x1
	sCfg := e.buildShadowStateConfigWithInferred(st, me, swap, idlePrompt.CanBP, liveCtx, oppPool, preInferredMain, hasPreInferred, rng)
	statTree := newRHEAStatTree()
	evalCache := make(map[string]rheaIndividual, popSize*(gens+1))

	baselineScore := math.Inf(-1)
	hasBaseline := false

	// rolloutGenome executes a guided gene sequence (preferredIdleKeys) up to maxDepth Main Phase
	// actions, applying macro-action compression whenever a single forced/dominant follow-up exists,
	// and extending with UCB/prior-guided moves if the genome ends early.
	rolloutGenome := func(preferredKeys []string, mutateAt int) (rheaIndividual, bool) {
		if ctx.Err() != nil {
			return rheaIndividual{}, false
		}
		if mutateAt < 0 && len(preferredKeys) > 0 {
			cacheKey := strings.Join(preferredKeys, ">")
			if cached, ok := evalCache[cacheKey]; ok {
				return cached, true
			}
		}

		duel, err := env.NewDuelFromState(sCfg)
		if err != nil {
			return rheaIndividual{}, false
		}
		defer duel.Close()

		simState := state.NewBoardState()
		res, err := duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
			return rheaIndividual{}, false
		}
		dialect := duel.ProtocolDialect()
		if err := simState.ApplyBatchWithDialect(res.Messages, dialect); err != nil {
			return rheaIndividual{}, false
		}
		curIdle, nextRes, stepped := stepShadowUntilIdle(ctx, duel, simState, res, decl)
		if !stepped || curIdle == nil {
			return rheaIndividual{}, false
		}
		res = nextRes
		if err := simState.SyncFromDuel(duel); err != nil {
			return rheaIndividual{}, false
		}
		copyActivatedThisTurn(st, simState)
		if !hasBaseline {
			baselineScore = ScoreBoard(simState, rootPerspective, e.lookup)
			hasBaseline = true
		}

		var (
			idleKeys   []string
			actionKeys []string
			steps      []beamStepRecord
			prefixB    strings.Builder
		)

		executeIdleStep := func(chosenResp []byte, chosenKey string) bool {
			sh := simState.StateHash()
			idleKeys = append(idleKeys, chosenKey)
			actionKeys = append(actionKeys, chosenKey)
			steps = append(steps, beamStepRecord{
				stateHash:  sh,
				promptType: curIdle.MsgType(),
				actionKey:  chosenKey,
			})
			if len(idleKeys) > 1 {
				prefixB.WriteByte('>')
			}
			prefixB.WriteString(chosenKey)

			if err := duel.Respond(chosenResp); err != nil {
				return false
			}
			simState.RecordPromptAction(curIdle, chosenResp)
			res, err = duel.Step()
			if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
				return false
			}
			if err := simState.ApplyBatchWithDialect(res.Messages, dialect); err != nil {
				return false
			}

			curIdle = nil
			for sub := 0; sub < maxComboPrompts; sub++ {
				if res.Status == ocgcore.StatusEnd {
					simState.Winner = int8(res.Winner)
					simState.WinReason = res.WinReason
					return true
				}
				if ctx.Err() != nil || res.Status != ocgcore.StatusAwaiting {
					return false
				}
				pr, hasPr := extractLastPromptWithDialect(res.Messages, dialect)
				if !hasPr {
					return false
				}
				if id, isIdle := pr.(*protocol.SelectIdleCmdPrompt); isIdle && (id.Player()&0x1) == rootPerspective {
					curIdle = id
					return true
				}
				var subResp []byte
				if (pr.Player() & 0x1) != rootPerspective {
					if ch, isCh := pr.(*protocol.SelectChainPrompt); isCh && !ch.Forced {
						subResp = protocol.EncodeI32Response(-1)
					}
				}
				if len(subResp) == 0 {
					sResps, lerr := LegalResponsesForSearch(pr, simState, e.lookup)
					if lerr != nil || len(sResps) == 0 {
						return false
					}
					subResp = bestDeterministicPromptResponse(pr, sResps, simState, e.lookup)
				}
				if (pr.Player() & 0x1) == rootPerspective {
					k := canonicalActionKey(pr, subResp)
					actionKeys = append(actionKeys, k)
					steps = append(steps, beamStepRecord{
						stateHash:  simState.StateHash(),
						promptType: pr.MsgType(),
						actionKey:  k,
					})
				}
				if err := duel.Respond(subResp); err != nil {
					return false
				}
				res, err = duel.Step()
				if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
					return false
				}
				if err := simState.ApplyBatchWithDialect(res.Messages, dialect); err != nil {
					return false
				}
			}
			return false
		}

		for geneIdx := 0; geneIdx < maxDepth && curIdle != nil && ctx.Err() == nil; geneIdx++ {
			var (
				chosenResp []byte
				chosenKey  string
			)

			// Gather non-phase-transition legal idle edges for this step.
			var candEdges []legalEdge
			if geneIdx == 0 {
				for _, re := range rootEdges {
					if isIdlePhaseTransition(re.rootResp) {
						continue
					}
					if sResp, matched := matchShadowIdleResponse(idlePrompt, re.rootResp, curIdle, swap); matched {
						ed := re
						ed.execResp = sResp
						candEdges = append(candEdges, ed)
					}
				}
			} else {
				resps, lerr := LegalResponsesForSearch(curIdle, simState, e.lookup)
				if lerr == nil && len(resps) > 0 {
					resps = filterShadowSummonLockResponses(curIdle, resps, simState, e.lookup)
					filtered := make([][]byte, 0, len(resps))
					for _, r := range resps {
						if !isIdlePhaseTransition(r) {
							filtered = append(filtered, r)
						}
					}
					if len(filtered) > 0 {
						candEdges = e.buildPromptEdgesFromResps(curIdle, filtered, simState, 5)
					}
				}
			}
			if len(candEdges) == 0 {
				break
			}

			// Follow preferred gene before mutation point if legal.
			if (mutateAt < 0 || geneIdx < mutateAt) && geneIdx < len(preferredKeys) {
				want := preferredKeys[geneIdx]
				for _, ce := range candEdges {
					if ce.key == want {
						chosenResp = ce.execResp
						chosenKey = ce.key
						break
					}
				}
			}

			// Otherwise pick via UCB statistical tree (or random exploration at mutation point).
			if len(chosenResp) == 0 {
				if mutateAt == geneIdx && len(candEdges) > 1 && rng.Float64() < 0.65 {
					pick := candEdges[rng.Intn(len(candEdges))]
					chosenResp = pick.execResp
					chosenKey = pick.key
				} else {
					candKeys := make([]string, len(candEdges))
					byKey := make(map[string]legalEdge, len(candEdges))
					for i, ce := range candEdges {
						candKeys[i] = ce.key
						byKey[ce.key] = ce
					}
					pickedKey := statTree.ucbPick(prefixB.String(), candKeys, rng)
					ed := byKey[pickedKey]
					chosenResp = ed.execResp
					chosenKey = ed.key
				}
			}

			if !executeIdleStep(chosenResp, chosenKey) {
				return rheaIndividual{}, false
			}

			// Macro-action compression: if the resulting Main Phase idle prompt has a single
			// forced non-transition continuation (or a strictly dominant prior margin >= 4.5),
			// chain up to maxMacroChainSteps automatically without consuming gene depth.
			for macro := 0; macro < maxMacroChainSteps && curIdle != nil && ctx.Err() == nil; macro++ {
				resps, lerr := LegalResponsesForSearch(curIdle, simState, e.lookup)
				if lerr != nil || len(resps) == 0 {
					break
				}
				filtered := make([][]byte, 0, len(resps))
				for _, r := range resps {
					if !isIdlePhaseTransition(r) {
						filtered = append(filtered, r)
					}
				}
				if len(filtered) == 0 {
					break
				}
				mEdges := e.buildPromptEdgesFromResps(curIdle, filtered, simState, 2)
				if len(mEdges) == 0 {
					break
				}
				isMacro := len(mEdges) == 1 || (len(mEdges) >= 2 && mEdges[0].rawPrior-mEdges[1].rawPrior >= 4.5)
				if !isMacro {
					break
				}
				if !executeIdleStep(mEdges[0].execResp, mEdges[0].key) {
					return rheaIndividual{}, false
				}
			}
		}

		if len(idleKeys) == 0 || len(simState.CurrentChain) > 0 {
			return rheaIndividual{}, false
		}
		if res.Status != ocgcore.StatusEnd {
			if err := simState.SyncFromDuel(duel); err != nil {
				return rheaIndividual{}, false
			}
		}
		ind := rheaIndividual{
			idleKeys:   idleKeys,
			actionKeys: actionKeys,
			steps:      steps,
			fitness:    ScoreBoard(simState, rootPerspective, e.lookup),
			stateHash:  simState.StateHash(),
		}
		statTree.record(idleKeys, ind.fitness)
		evalCache[strings.Join(idleKeys, ">")] = ind
		return ind, true
	}

	// Build initial population: shift-buffer plan + beam seeds + top root-edge rollouts.
	pop := make([]rheaIndividual, 0, popSize)
	if shifted := e.popRHEAShiftBuffer(st.Turn); len(shifted) > 0 {
		if ind, ok := rolloutGenome(shifted, -1); ok {
			pop = append(pop, ind)
		}
	}
	for _, sl := range seedLines {
		if len(pop) >= popSize || ctx.Err() != nil {
			break
		}
		if len(sl.rootKey) == 0 {
			continue
		}
		if ind, ok := rolloutGenome([]string{sl.rootKey}, -1); ok {
			pop = append(pop, ind)
		}
	}
	for _, re := range rootEdges {
		if len(pop) >= popSize || ctx.Err() != nil {
			break
		}
		if isIdlePhaseTransition(re.rootResp) {
			continue
		}
		if ind, ok := rolloutGenome([]string{re.key}, -1); ok {
			pop = append(pop, ind)
		}
	}
	if len(pop) == 0 {
		return nil
	}

	// Evolutionary loop: elitism + uniform prefix crossover + UCB-guided branching mutation.
	for gen := 0; gen < gens && ctx.Err() == nil; gen++ {
		sort.SliceStable(pop, func(i, j int) bool {
			return pop[i].fitness > pop[j].fitness
		})
		eliteCount := popSize / 2
		if eliteCount < 2 {
			eliteCount = 1
		}
		if eliteCount > len(pop) {
			eliteCount = len(pop)
		}
		nextPop := make([]rheaIndividual, 0, popSize)
		nextPop = append(nextPop, pop[:eliteCount]...)

		for len(nextPop) < popSize && ctx.Err() == nil {
			parentA := pop[rng.Intn(eliteCount)]
			var childSeed []string
			mutateAt := 0
			if len(pop) >= 2 && rng.Float64() < 0.50 {
				// Uniform crossover prefix between two elites.
				parentB := pop[rng.Intn(eliteCount)]
				maxL := len(parentA.idleKeys)
				if len(parentB.idleKeys) > maxL {
					maxL = len(parentB.idleKeys)
				}
				childSeed = make([]string, 0, maxL)
				for i := 0; i < maxL; i++ {
					if rng.Float64() < 0.5 && i < len(parentA.idleKeys) {
						childSeed = append(childSeed, parentA.idleKeys[i])
					} else if i < len(parentB.idleKeys) {
						childSeed = append(childSeed, parentB.idleKeys[i])
					}
				}
				if len(childSeed) > 0 {
					mutateAt = rng.Intn(len(childSeed))
				}
			} else {
				childSeed = append([]string(nil), parentA.idleKeys...)
				if len(childSeed) > 0 {
					mutateAt = rng.Intn(len(childSeed))
				}
			}
			if ind, ok := rolloutGenome(childSeed, mutateAt); ok {
				nextPop = append(nextPop, ind)
			} else {
				break
			}
		}
		pop = nextPop
	}

	sort.SliceStable(pop, func(i, j int) bool {
		return pop[i].fitness > pop[j].fitness
	})
	if len(pop) > 0 && len(pop[0].idleKeys) > 1 {
		e.saveRHEAShiftBuffer(st.Turn, pop[0].idleKeys[1:])
	}

	// Deduplicate best evolved line per distinct rootKey and return as []beamLine.
	bestByRoot := make(map[string]beamLine, len(pop))
	for _, ind := range pop {
		if len(ind.idleKeys) == 0 {
			continue
		}
		rk := ind.idleKeys[0]
		if prev, exists := bestByRoot[rk]; !exists || ind.fitness > prev.score {
			bestByRoot[rk] = beamLine{
				rootKey:    rk,
				actionKeys: ind.actionKeys,
				steps:      ind.steps,
				score:      ind.fitness,
			}
		}
	}
	out := make([]beamLine, 0, len(bestByRoot))
	for _, ln := range bestByRoot {
		if hasBaseline && ln.score <= baselineScore+1.5 {
			continue
		}
		// Calibrate Main-Phase-1 RHEA fitness to the Turn-End rollout scale (~1 opponent draw card).
		ln.score -= 3.0
		out = append(out, ln)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].score > out[j].score
	})
	return out
}

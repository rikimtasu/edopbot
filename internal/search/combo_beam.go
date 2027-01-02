package search

import (
	"context"
	"encoding/binary"
	"math"
	"math/rand"
	"sort"
	"strings"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// A single Link summon can generate over 30 prompts (Binder, White Rabbit
// revival, trap set and activation). The deadline still bounds every step.
const maxComboPrompts = 64

type beamStepRecord struct {
	stateHash  uint64
	promptType uint8
	actionKey  string
}

type beamNode struct {
	idleKeys   []string         // Canonical keys of Main Phase idle actions taken so far
	actionKeys []string         // All root-player canonical action keys (for NST seeding)
	steps      []beamStepRecord // (stateHash, promptType, actionKey) records (for TT seeding)
	score      float64
	stateHash  uint64
	terminal   bool
}

type beamLine struct {
	rootKey    string
	actionKeys []string
	steps      []beamStepRecord
	score      float64
}

// isIdlePhaseTransition returns true if an idle command response transitions to Battle Phase (6)
// or End Phase (7) rather than extending a Main Phase combo.
func isIdlePhaseTransition(resp []byte) bool {
	if len(resp) < 4 {
		return false
	}
	cmdType := binary.LittleEndian.Uint32(resp[:4]) & 0xffff
	return cmdType == 6 || cmdType == 7
}

// runMainPhaseBeamSearch explores multi-step Main Phase combo lines on a single deterministic
// shadow determinization using fixed-width beam search, returning the highest-scoring lines
// to seed ISMCTS root priors, NST n-grams, and the transposition table.
func (e *Engine) runMainPhaseBeamSearch(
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
) []beamLine {
	if env == nil || st == nil || idlePrompt == nil || len(rootEdges) == 0 || ctx.Err() != nil {
		return nil
	}
	beamWidth := e.cfg.BeamWidth
	if beamWidth <= 0 {
		return nil
	}
	if beamWidth > 4 {
		beamWidth = 4
	}
	const (
		branchFactor = 3
		maxBeamDepth = 4
	)

	me := idlePrompt.Player() & 0x1
	sCfg := e.buildShadowStateConfigWithInferred(st, me, swap, idlePrompt.CanBP, liveCtx, oppPool, preInferredMain, hasPreInferred, rng)

	type seqCacheEntry struct {
		score      float64
		stateHash  uint64
		nextKeys   []string
		actionKeys []string
		steps      []beamStepRecord
		terminal   bool
		ok         bool
	}
	seqCache := make(map[string]seqCacheEntry, 64)

	// Helper: evaluate a sequence of Main Phase idle action keys from the fixed shadow state.
	// Caches evaluated prefixes to eliminate redundant ocgcore replay-from-root overhead.
	evalSequence := func(idleKeys []string) (score float64, stateHash uint64, nextKeys []string, actionKeys []string, steps []beamStepRecord, terminal bool, ok bool) {
		if ctx.Err() != nil {
			return 0, 0, nil, nil, nil, false, false
		}
		cacheKey := strings.Join(idleKeys, ">")
		if ce, hit := seqCache[cacheKey]; hit {
			return ce.score, ce.stateHash, ce.nextKeys, ce.actionKeys, ce.steps, ce.terminal, ce.ok
		}
		duel, err := env.NewDuelFromState(sCfg)
		if err != nil {
			return 0, 0, nil, nil, nil, false, false
		}
		defer duel.Close()

		simState := state.NewBoardState()
		res, err := duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
			return 0, 0, nil, nil, nil, false, false
		}
		dialect := duel.ProtocolDialect()
		if err := simState.ApplyBatchWithDialect(res.Messages, dialect); err != nil {
			return 0, 0, nil, nil, nil, false, false
		}

		curIdle, nextRes, stepped := stepShadowUntilIdle(ctx, duel, simState, res, decl)
		if !stepped || curIdle == nil {
			return 0, 0, nil, nil, nil, false, false
		}
		res = nextRes
		if err := simState.SyncFromDuel(duel); err != nil {
			return 0, 0, nil, nil, nil, false, false
		}
		copyActivatedThisTurn(st, simState)

		// Replay each idle action in idleKeys, auto-resolving intermediate sub-prompts.
		for stepIdx, wantKey := range idleKeys {
			if ctx.Err() != nil {
				return 0, 0, nil, nil, nil, false, false
			}
			var chosenResp []byte
			if stepIdx == 0 {
				for _, re := range rootEdges {
					if re.key == wantKey {
						if sResp, matched := matchShadowIdleResponse(idlePrompt, re.rootResp, curIdle, swap); matched {
							chosenResp = sResp
							break
						}
					}
				}
			} else {
				resps, lerr := protocol.LegalResponses(curIdle, decl)
				if lerr != nil || len(resps) == 0 {
					return 0, 0, nil, nil, nil, false, false
				}
				for _, r := range resps {
					if canonicalActionKey(curIdle, r) == wantKey {
						chosenResp = r
						break
					}
				}
			}
			if len(chosenResp) == 0 {
				return 0, 0, nil, nil, nil, false, false
			}

			sh := simState.StateHash()
			actionKeys = append(actionKeys, wantKey)
			steps = append(steps, beamStepRecord{
				stateHash:  sh,
				promptType: curIdle.MsgType(),
				actionKey:  wantKey,
			})

			if err := duel.Respond(chosenResp); err != nil {
				return 0, 0, nil, nil, nil, false, false
			}
			simState.RecordPromptAction(curIdle, chosenResp)
			res, err = duel.Step()
			if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
				return 0, 0, nil, nil, nil, false, false
			}
			if err := simState.ApplyBatchWithDialect(res.Messages, dialect); err != nil {
				return 0, 0, nil, nil, nil, false, false
			}

			// Auto-resolve intermediate prompts (targeting, chain windows, positions, searches)
			// until we reach the next own Main Phase SelectIdleCmdPrompt or duel end.
			curIdle = nil
			for sub := 0; sub < maxComboPrompts; sub++ {
				if res.Status == ocgcore.StatusEnd {
					simState.Winner = int8(res.Winner)
					simState.WinReason = res.WinReason
					return ScoreBoard(simState, rootPerspective, e.lookup), simState.StateHash(), nil, actionKeys, steps, true, true
				}
				if ctx.Err() != nil || res.Status != ocgcore.StatusAwaiting {
					return 0, 0, nil, nil, nil, false, false
				}
				pr, hasPr := extractLastPromptWithDialect(res.Messages, dialect)
				if !hasPr {
					return 0, 0, nil, nil, nil, false, false
				}
				if id, isIdle := pr.(*protocol.SelectIdleCmdPrompt); isIdle && (id.Player()&0x1) == rootPerspective {
					curIdle = id
					break
				}
				// Pass optional opponent chain windows during pure combo discovery.
				var subResp []byte
				if (pr.Player() & 0x1) != rootPerspective {
					if ch, isCh := pr.(*protocol.SelectChainPrompt); isCh && !ch.Forced {
						subResp = protocol.EncodeI32Response(-1)
					}
				}
				if len(subResp) == 0 {
					sResps, lerr := LegalResponsesForSearch(pr, simState, e.lookup)
					if lerr != nil || len(sResps) == 0 {
						return 0, 0, nil, nil, nil, false, false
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
					return 0, 0, nil, nil, nil, false, false
				}
				res, err = duel.Step()
				if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
					return 0, 0, nil, nil, nil, false, false
				}
				if err := simState.ApplyBatchWithDialect(res.Messages, dialect); err != nil {
					return 0, 0, nil, nil, nil, false, false
				}
			}
			if curIdle == nil {
				// A material/target prompt can be outstanding even on an empty chain.
				return 0, 0, nil, nil, nil, false, false
			}
		}

		if err := simState.SyncFromDuel(duel); err != nil {
			return 0, 0, nil, nil, nil, false, false
		}
		// Keep the actions resolved since we initialized the shadow. Sync
		// refreshes zones and LP; the live activation counts are already in it.
		sc := ScoreBoard(simState, rootPerspective, e.lookup)
		sh := simState.StateHash()

		// Collect top non-phase-transition Main Phase continuations from curIdle.
		if curIdle != nil {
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
					edges := e.buildPromptEdgesFromResps(curIdle, filtered, simState, branchFactor)
					for _, ed := range edges {
						nextKeys = append(nextKeys, ed.key)
					}
				}
			}
		}
		term := len(nextKeys) == 0
		seqCache[cacheKey] = seqCacheEntry{
			score:      sc,
			stateHash:  sh,
			nextKeys:   nextKeys,
			actionKeys: actionKeys,
			steps:      steps,
			terminal:   term,
			ok:         true,
		}
		return sc, sh, nextKeys, actionKeys, steps, term, true
	}

	// Evaluate root baseline (doing nothing) and calibrate Main-Phase-1 beam scores
	// to the Turn-End MCTS rollout scale (~1 opponent draw card = -3.0).
	baselineScore := math.Inf(-1)
	const turnEndDelta = -3.0
	if baseSc, _, _, _, _, _, ok := evalSequence(nil); ok {
		baselineScore = baseSc
	}

	// Depth 1: expand top non-phase-transition root edges (up to beamWidth + 2).
	maxRootExpand := beamWidth + 2
	if maxRootExpand > len(rootEdges) {
		maxRootExpand = len(rootEdges)
	}
	var (
		beam      []beamNode
		bestLines []beamLine
		seenHash  = make(map[uint64]bool, 32)
	)
	nextCandidates := make(map[int][]string, maxRootExpand)

	expandedRoot := 0
	for _, re := range rootEdges {
		if expandedRoot >= maxRootExpand || ctx.Err() != nil {
			break
		}
		if isIdlePhaseTransition(re.rootResp) {
			continue
		}
		expandedRoot++
		sc, sh, nxt, aKeys, steps, term, ok := evalSequence([]string{re.key})
		if !ok {
			continue
		}
		node := beamNode{
			idleKeys:   []string{re.key},
			actionKeys: aKeys,
			steps:      steps,
			score:      sc,
			stateHash:  sh,
			terminal:   term,
		}
		idx := len(beam)
		beam = append(beam, node)
		nextCandidates[idx] = nxt
		bestLines = append(bestLines, beamLine{
			rootKey:    re.key,
			actionKeys: aKeys,
			steps:      steps,
			score:      sc,
		})
	}
	if len(beam) == 0 {
		return nil
	}

	// A Link climb may temporarily trade two or three bodies for one.
	// Resolve its strongest continuation before the first width cut. Keep
	// the original node so other continuations can still compete at depth 2;
	// evalSequence caches this prefix for the normal expansion below.
	for i := range beam {
		node := &beam[i]
		if node.terminal || len(nextCandidates[i]) == 0 || ctx.Err() != nil {
			continue
		}
		for j, c := range idlePrompt.SpSummonable {
			cd := e.lookup.Get(c.Code)
			if cd == nil || cd.Type&protocol.TypeLink == 0 || uint32(c.Location) != protocol.LocationExtra {
				continue
			}
			if canonicalActionKey(idlePrompt, protocol.EncodeCmdResponse(1, uint16(j))) != node.idleKeys[0] {
				continue
			}
			seq := []string{node.idleKeys[0], nextCandidates[i][0]}
			if sc, _, _, keys, steps, _, ok := evalSequence(seq); ok && sc > node.score {
				node.score = sc
				bestLines = append(bestLines, beamLine{rootKey: seq[0], actionKeys: keys, steps: steps, score: sc})
			}
			break
		}
	}

	// Keep top beamWidth nodes for deeper expansion.
	sortBeamWithNext := func(nodes []beamNode, nxtMap map[int][]string) ([]beamNode, [][]string) {
		order := make([]int, len(nodes))
		for i := range nodes {
			order[i] = i
		}
		sort.SliceStable(order, func(i, j int) bool {
			return nodes[order[i]].score > nodes[order[j]].score
		})
		outNodes := make([]beamNode, 0, beamWidth)
		outNext := make([][]string, 0, beamWidth)
		for _, idx := range order {
			if len(outNodes) >= beamWidth {
				break
			}
			outNodes = append(outNodes, nodes[idx])
			outNext = append(outNext, nxtMap[idx])
		}
		return outNodes, outNext
	}

	curBeam, curNext := sortBeamWithNext(beam, nextCandidates)

	bestSeenScore := curBeam[0].score
	for depth := 2; depth <= maxBeamDepth && len(curBeam) > 0 && ctx.Err() == nil; depth++ {
		var nextBeam []beamNode
		nextMap := make(map[int][]string, beamWidth*branchFactor)
		for i, parent := range curBeam {
			if parent.terminal || len(curNext[i]) == 0 {
				continue
			}
			// Prune severely dominated branches that trail the best line by > 14 points.
			if i > 0 && parent.score < bestSeenScore-14.0 {
				continue
			}
			for _, candKey := range curNext[i] {
				if ctx.Err() != nil {
					break
				}
				seq := make([]string, len(parent.idleKeys)+1)
				copy(seq, parent.idleKeys)
				seq[len(parent.idleKeys)] = candKey

				sc, sh, nxt, aKeys, steps, term, ok := evalSequence(seq)
				if !ok {
					continue
				}
				if sh != 0 && seenHash[sh] {
					continue
				}
				if sh != 0 {
					seenHash[sh] = true
				}
				if sc > bestSeenScore {
					bestSeenScore = sc
				}
				idx := len(nextBeam)
				nextBeam = append(nextBeam, beamNode{
					idleKeys:   seq,
					actionKeys: aKeys,
					steps:      steps,
					score:      sc,
					stateHash:  sh,
					terminal:   term,
				})
				nextMap[idx] = nxt
				bestLines = append(bestLines, beamLine{
					rootKey:    seq[0],
					actionKeys: aKeys,
					steps:      steps,
					score:      sc,
				})
			}
		}
		if len(nextBeam) == 0 {
			break
		}
		curBeam, curNext = sortBeamWithNext(nextBeam, nextMap)
	}

	// Keep the best line per distinct rootKey, sorted by score descending.
	bestByRoot := make(map[string]beamLine, len(bestLines))
	for _, ln := range bestLines {
		if prev, exists := bestByRoot[ln.rootKey]; !exists || ln.score > prev.score {
			bestByRoot[ln.rootKey] = ln
		}
	}
	out := make([]beamLine, 0, len(bestByRoot))
	for _, ln := range bestByRoot {
		if !math.IsInf(baselineScore, -1) && ln.score <= baselineScore+1.5 {
			continue
		}
		ln.score += turnEndDelta
		out = append(out, ln)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].score > out[j].score
	})
	return out
}

// bestDeterministicPromptResponse returns the single highest-prior legal response for a prompt.
func bestDeterministicPromptResponse(pr protocol.Prompt, resps [][]byte, st *state.BoardState, lookup *CardLookup) []byte {
	bestIdx := 0
	bestScore := math.Inf(-1)
	for i, r := range resps {
		sc := ScorePromptAction(pr, r, st, lookup)
		if sc > bestScore {
			bestScore = sc
			bestIdx = i
		}
	}
	return resps[bestIdx]
}

// seedISMCTSFromBeamLines injects the top Main Phase beam-search discoveries into the
// ISMCTS root children (lightweight prior visits), NST n-gram table, and search TT.
// For concurrent calls during RunParallel, call recordBeamLinesNST outside treeMu and
// seedISMCTSFromBeamLinesLocked while holding treeMu.
func (e *Engine) seedISMCTSFromBeamLines(
	root *mctsNode,
	rootEdges []legalEdge,
	rootPerspective uint8,
	turn int,
	tt *searchTT,
	lines []beamLine,
) {
	e.recordBeamLinesNST(turn, lines)
	e.seedISMCTSFromBeamLinesLocked(root, rootEdges, rootPerspective, tt, lines)
}

func (e *Engine) recordBeamLinesNST(turn int, lines []beamLine) {
	limit := len(lines)
	if limit > 2 {
		limit = 2
	}
	for i := 0; i < limit; i++ {
		if len(lines[i].actionKeys) > 0 {
			e.recordNSTSequenceForTurn(turn, lines[i].actionKeys, lines[i].score)
		}
	}
}

func (e *Engine) seedISMCTSFromBeamLinesLocked(
	root *mctsNode,
	rootEdges []legalEdge,
	rootPerspective uint8,
	tt *searchTT,
	lines []beamLine,
) {
	if root == nil || len(lines) == 0 {
		return
	}
	edgeByKey := make(map[string]legalEdge, len(rootEdges))
	for _, re := range rootEdges {
		edgeByKey[re.key] = re
	}

	limit := len(lines)
	if limit > 2 {
		limit = 2
	}
	for i := 0; i < limit; i++ {
		ln := lines[i]
		if tt != nil {
			for _, stp := range ln.steps {
				if stp.stateHash != 0 && stp.actionKey != "" {
					tt.record(stp.stateHash, rootPerspective, stp.promptType, stp.actionKey, ln.score)
				}
			}
		}
		re, ok := edgeByKey[ln.rootKey]
		if !ok {
			continue
		}
		// Seed 2 synthetic visits for the top beam line and 1 for the runner-up so PUCT
		// explores them immediately while allowing full ISMCTS to overturn them under disruption.
		seedVisits := 2
		if i > 0 {
			seedVisits = 1
		}
		ch := root.children[ln.rootKey]
		if ch == nil {
			ch = &mctsNode{
				parent:           root,
				key:              ln.rootKey,
				player:           rootPerspective,
				prior:            re.prob,
				rawPrior:         re.rawPrior,
				sampleResp:       re.rootResp,
				actionPlayer:     rootPerspective,
				hasActionPlayer:  true,
				actionPromptType: protocol.MsgSelectIdleCmd,
			}
			root.children[ln.rootKey] = ch
		}
		ch.visits += seedVisits
		ch.availVisits += seedVisits
		ch.sumVal += float64(seedVisits) * ln.score
		ch.normVisits += seedVisits
		ch.sumNormVal += float64(seedVisits) * normalizeQ(ln.score)
		root.visits += seedVisits
		root.sumVal += float64(seedVisits) * ln.score
		root.normVisits += seedVisits
		root.sumNormVal += float64(seedVisits) * normalizeQ(ln.score)
	}
}

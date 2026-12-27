package search

import (
	"context"
	"math"
	"math/rand"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

const (
	defaultGumbelTopK           = 6
	defaultGumbelCVisit         = 50.0
	defaultGumbelCScale         = 0.12
	defaultGumbelNoiseScale     = 0.0
	defaultSharedWorldParticles = 6
)

// gumbelCandidate tracks Paired-World Gumbel Sequential Halving statistics for one root action.
type gumbelCandidate struct {
	edgeIdx     int
	edge        legalEdge
	logPrior    float64
	gumbelNoise float64
	visits      int
	sumNormQ    float64 // sum of normalized Q in [-1, +1]
	sumRawVal   float64
	worstNormQ  float64
	worldSumQ   []float64
	worldVisits []int
}

func (c *gumbelCandidate) meanNormQ(fallback float64) float64 {
	if c.visits <= 0 {
		return fallback
	}
	return c.sumNormQ / float64(c.visits)
}

// meanQ01 maps normalized Q in [-1, +1] to [0, 1] for Gumbel sigma(q).
func (c *gumbelCandidate) meanQ01(fallbackNormQ float64) float64 {
	q := c.meanNormQ(fallbackNormQ)
	q01 := 0.5 * (q + 1.0)
	if q01 < 0 {
		return 0
	}
	if q01 > 1 {
		return 1
	}
	return q01
}

// gumbelSigma implements the monotonic value transformation from Danihelka et al. (ICLR 2022):
// sigma(q) = (c_visit + max_b N(b)) * c_scale * q.
func gumbelSigma(q01 float64, maxVisits int, cVisit, cScale float64) float64 {
	if cVisit <= 0 {
		cVisit = defaultGumbelCVisit
	}
	if cScale <= 0 {
		cScale = defaultGumbelCScale
	}
	return (cVisit + float64(maxVisits)) * cScale * q01
}

func sampleGumbel(rng *rand.Rand) float64 {
	if rng == nil {
		return 0
	}
	u := rng.Float64()
	if u < 1e-7 {
		u = 1e-7
	}
	if u > 1.0-1e-7 {
		u = 1.0 - 1e-7
	}
	return -math.Log(-math.Log(u))
}

// recomputeEdgeProbs refreshes softmax probabilities on edges after external prior adjustments
// (such as ComboBook opening bonuses) so Gumbel log-priors stay consistent with rawPrior.
func recomputeEdgeProbs(edges []legalEdge) {
	if len(edges) == 0 {
		return
	}
	sa := make([]scoredAction, len(edges))
	for i, e := range edges {
		sa[i] = scoredAction{resp: e.execResp, prior: e.rawPrior}
	}
	probs := softmaxPriors(sa)
	for i := range edges {
		edges[i].prob = probs[i]
	}
}

// selectGumbelTopK draws Gumbel noise and picks the top m = min(topK, len(edges)) candidates
// ranked by g(a) + log(pi(a)). Preserves at least one structural exit key when present so
// Sequential Halving always compares extending against stopping cleanly.
func selectGumbelTopK(edges []legalEdge, topK int, noiseScale float64, numWorlds int, rng *rand.Rand) []*gumbelCandidate {
	if len(edges) == 0 {
		return nil
	}
	if topK <= 0 {
		topK = defaultGumbelTopK
	}
	if numWorlds <= 0 {
		numWorlds = defaultSharedWorldParticles
	}
	cands := make([]*gumbelCandidate, len(edges))
	for i, edge := range edges {
		p := edge.prob
		if p < 1e-6 {
			p = 1e-6
		}
		g := 0.0
		if noiseScale > 0 && rng != nil {
			g = noiseScale * sampleGumbel(rng)
		}
		cands[i] = &gumbelCandidate{
			edgeIdx:     i,
			edge:        edge,
			logPrior:    math.Log(p),
			gumbelNoise: g,
			worstNormQ:  math.Inf(1),
			worldSumQ:   make([]float64, numWorlds),
			worldVisits: make([]int, numWorlds),
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		si := cands[i].gumbelNoise + cands[i].logPrior
		sj := cands[j].gumbelNoise + cands[j].logPrior
		if si != sj {
			return si > sj
		}
		return cands[i].edge.rawPrior > cands[j].edge.rawPrior
	})

	m := topK
	if m > len(cands) {
		m = len(cands)
	}
	selected := append([]*gumbelCandidate(nil), cands[:m]...)

	// Ensure at least one structural exit action (End Phase / Battle Phase / MP2 / Pass)
	// stays in the top-k pool if one was legal outside the top-k.
	if m < len(cands) {
		hasExit := false
		for _, c := range selected {
			if isStructuralExitKey(c.edge.key) {
				hasExit = true
				break
			}
		}
		if !hasExit {
			for _, c := range cands[m:] {
				if isStructuralExitKey(c.edge.key) {
					selected[m-1] = c
					break
				}
			}
		}
	}
	return selected
}

// completedBaselineNormQ computes the fallback Q for any unvisited candidate as the visit-weighted
// mean of visited candidates (or 0.0 if none have been visited yet).
func completedBaselineNormQ(cands []*gumbelCandidate) (float64, int) {
	totalVisits := 0
	totalNormQ := 0.0
	maxVisits := 0
	for _, c := range cands {
		if c.visits > 0 {
			totalVisits += c.visits
			totalNormQ += c.sumNormQ
			if c.visits > maxVisits {
				maxVisits = c.visits
			}
		}
	}
	if totalVisits == 0 {
		return 0.0, 0
	}
	return totalNormQ / float64(totalVisits), maxVisits
}

// gumbelCandidateScore returns g(a) + log(pi(a)) + sigma(Q_hat(a)).
func gumbelCandidateScore(c *gumbelCandidate, fallbackNormQ float64, maxVisits int, cVisit, cScale float64) float64 {
	return c.gumbelNoise + c.logPrior + gumbelSigma(c.meanQ01(fallbackNormQ), maxVisits, cVisit, cScale)
}

// halveGumbelCandidates sorts active candidates by Gumbel completed-Q score (breaking ties by
// lower worst-case loss across shared worlds, then rawPrior) and keeps the top ceil(len/2).
func halveGumbelCandidates(active []*gumbelCandidate, cVisit, cScale float64) []*gumbelCandidate {
	if len(active) <= 1 {
		return active
	}
	fallbackNormQ, maxVisits := completedBaselineNormQ(active)
	sort.SliceStable(active, func(i, j int) bool {
		// Visited candidates rank above completely failed (0-visit) candidates.
		vi, vj := active[i].visits > 0, active[j].visits > 0
		if vi != vj {
			return vi
		}
		si := gumbelCandidateScore(active[i], fallbackNormQ, maxVisits, cVisit, cScale)
		sj := gumbelCandidateScore(active[j], fallbackNormQ, maxVisits, cVisit, cScale)
		if math.Abs(si-sj) > 1e-9 {
			return si > sj
		}
		// Tie-break by lower worst-case loss (higher worstNormQ) across shared worlds.
		wi, wj := active[i].worstNormQ, active[j].worstNormQ
		if !math.IsInf(wi, 1) && !math.IsInf(wj, 1) && math.Abs(wi-wj) > 1e-9 {
			return wi > wj
		}
		return active[i].edge.rawPrior > active[j].edge.rawPrior
	})
	keep := (len(active) + 1) / 2
	if keep < 1 {
		keep = 1
	}
	return active[:keep]
}

// runGumbelSequentialHalvingAbstract executes Sequential Halving over a pure arm evaluator
// evalFn(edgeIdx, worldIdx, simIdx) -> normQ in [-1, +1]. Used by unit tests to verify
// exact budget conservation, shared-world pairing, and top-1 identification accuracy.
func runGumbelSequentialHalvingAbstract(
	edges []legalEdge,
	totalBudget int,
	topK int,
	numWorlds int,
	cVisit, cScale, noiseScale float64,
	rng *rand.Rand,
	evalFn func(edgeIdx, worldIdx, simIdx int) float64,
) (*gumbelCandidate, []*gumbelCandidate, int) {
	active := selectGumbelTopK(edges, topK, noiseScale, numWorlds, rng)
	if len(active) == 0 {
		return nil, nil, 0
	}
	allSelected := append([]*gumbelCandidate(nil), active...)
	if len(active) == 1 || totalBudget <= 0 {
		return active[0], allSelected, 0
	}
	if numWorlds <= 0 {
		numWorlds = defaultSharedWorldParticles
	}

	rounds := int(math.Ceil(math.Log2(float64(len(active)))))
	if rounds < 1 {
		rounds = 1
	}
	used := 0
	for r := 0; r < rounds && len(active) > 1 && used < totalBudget; r++ {
		remBudget := totalBudget - used
		remRounds := rounds - r
		roundBudget := remBudget / remRounds
		if r == rounds-1 {
			roundBudget = remBudget
		}
		perArm := roundBudget / len(active)
		if perArm < 1 && remBudget >= len(active) {
			perArm = 1
		}
		if perArm <= 0 {
			// Distribute remaining single rollouts round-robin on the same world.
			for i := 0; i < remBudget && i < len(active); i++ {
				c := active[i]
				wIdx := c.visits % numWorlds
				q := evalFn(c.edgeIdx, wIdx, c.visits)
				recordGumbelSample(c, wIdx, q, q)
				used++
			}
			break
		}
		for step := 0; step < perArm; step++ {
			for _, c := range active {
				wIdx := c.visits % numWorlds
				q := evalFn(c.edgeIdx, wIdx, c.visits)
				recordGumbelSample(c, wIdx, q, q)
				used++
			}
		}
		active = halveGumbelCandidates(active, cVisit, cScale)
	}
	// Final sort over surviving candidates.
	active = halveGumbelCandidates(active, cVisit, cScale)
	return active[0], allSelected, used
}

func recordGumbelSample(c *gumbelCandidate, worldIdx int, normQ, rawVal float64) {
	c.visits++
	c.sumNormQ += normQ
	c.sumRawVal += rawVal
	if normQ < c.worstNormQ {
		c.worstNormQ = normQ
	}
	if worldIdx >= 0 && worldIdx < len(c.worldSumQ) {
		c.worldSumQ[worldIdx] += normQ
		c.worldVisits[worldIdx]++
	}
}

func (e *Engine) useGumbelRootEnabled() bool {
	if e == nil || e.cfg.DisableGumbelRoot {
		return false
	}
	return e.cfg.UseGumbelRoot
}

func (e *Engine) gumbelHyperparams() (topK int, cVisit, cScale, noiseScale float64, numWorlds int) {
	topK = e.cfg.GumbelTopK
	if topK <= 0 {
		topK = defaultGumbelTopK
	}
	cVisit = e.cfg.GumbelCVisit
	if cVisit <= 0 {
		cVisit = defaultGumbelCVisit
	}
	cScale = e.cfg.GumbelCScale
	if cScale <= 0 {
		cScale = defaultGumbelCScale
	}
	noiseScale = e.cfg.GumbelNoiseScale
	if noiseScale <= 0 {
		noiseScale = 0
	}
	numWorlds = e.cfg.SharedWorldParticles
	if numWorlds <= 0 {
		numWorlds = defaultSharedWorldParticles
	}
	return topK, cVisit, cScale, noiseScale, numWorlds
}

// sampleSharedOpponentHandsForState draws K opponent hidden hands from Phase 2's weighted
// particle pool via systematic resampling, honoring publicly revealed and pinned cards.
func (e *Engine) sampleSharedOpponentHandsForState(
	st *state.BoardState,
	me uint8,
	oppPool []uint32,
	preInferredMain []uint32,
	numWorlds int,
	rng *rand.Rand,
) [][]uint32 {
	if st == nil || e.cfg.DisableBeliefTracking || e.belief == nil || numWorlds <= 0 {
		return nil
	}
	oppLive := 1 - (me & 0x1)
	hiddenSlots := 0
	visibleOppHand := make(map[uint32]int)
	for _, h := range st.Players[oppLive].Hand {
		if h.Code != 0 {
			visibleOppHand[h.Code]++
		} else {
			hiddenSlots++
		}
	}
	if hiddenSlots <= 0 {
		return nil
	}
	pinned := make([]uint32, 0, hiddenSlots)
	for _, code := range st.OppKnownHand[oppLive] {
		if code == 0 {
			continue
		}
		if visibleOppHand[code] > 0 {
			visibleOppHand[code]--
			continue
		}
		pinned = append(pinned, code)
		if len(pinned) >= hiddenSlots {
			break
		}
	}
	handInv := preInferredMain
	var visibleCodes []uint32
	if len(handInv) == 0 {
		handInv = oppPool
		for _, h := range st.Players[oppLive].Hand {
			if h.Code != 0 {
				visibleCodes = append(visibleCodes, h.Code)
			}
		}
		for _, c := range st.Players[oppLive].MZone {
			if c != nil && c.Code != 0 {
				visibleCodes = append(visibleCodes, c.Code)
			}
		}
		for _, c := range st.Players[oppLive].SZone {
			if c != nil && c.Code != 0 {
				visibleCodes = append(visibleCodes, c.Code)
			}
		}
		for _, c := range st.Players[oppLive].Grave {
			if c.Code != 0 {
				visibleCodes = append(visibleCodes, c.Code)
			}
		}
		for _, c := range st.Players[oppLive].Removed {
			if c.Code != 0 {
				visibleCodes = append(visibleCodes, c.Code)
			}
		}
	}
	var rp *ReplayPriors
	if e.lookup != nil {
		rp = e.lookup.ReplayPriors
	}
	return e.belief.SampleSharedOpponentHands(numWorlds, handInv, hiddenSlots, visibleCodes, pinned, rp, rng)
}

// buildSharedShadowWorlds pre-samples K opponent-hand determinization configs once at the root
// using systematic resampling from Phase 2's weighted particle pool so every surviving candidate
// in Gumbel Sequential Halving is evaluated on identical, low-variance opponent hands.
func (e *Engine) buildSharedShadowWorlds(
	st *state.BoardState,
	me uint8,
	swap uint8,
	canBP bool,
	liveCtx *LiveContext,
	oppPool []uint32,
	preInferredMain []uint32,
	hasPreInferred bool,
	numWorlds int,
	rng *rand.Rand,
) []ocgcore.StateConfig {
	if numWorlds <= 0 {
		numWorlds = defaultSharedWorldParticles
	}
	worlds := make([]ocgcore.StateConfig, numWorlds)
	sharedHands := e.sampleSharedOpponentHandsForState(st, me, oppPool, preInferredMain, numWorlds, rng)
	for i := 0; i < numWorlds; i++ {
		var handOverride []uint32
		if i < len(sharedHands) {
			handOverride = sharedHands[i]
		}
		worlds[i] = e.buildShadowStateConfigWithHandOverride(st, me, swap, canBP, liveCtx, oppPool, preInferredMain, hasPreInferred, handOverride, rng)
	}
	return worlds
}

// runGumbelRootSearch executes Paired-World Gumbel-Top-k Sequential Halving at the search root
// across the worker pool while still building standard MCTS subtrees underneath each root edge.
func (e *Engine) runGumbelRootSearch(
	searchCtx context.Context,
	waitCtx context.Context,
	thinkBudget time.Duration,
	start time.Time,
	root *mctsNode,
	rootEdges []legalEdge,
	rootPerspective uint8,
	useReplay bool,
	replayCfg *ocgcore.DuelConfig,
	actionLog [][]byte,
	st *state.BoardState,
	idlePrompt *protocol.SelectIdleCmdPrompt,
	battlePrompt *protocol.SelectBattleCmdPrompt,
	swap uint8,
	liveCtx *LiveContext,
	oppPool []uint32,
	preInferredMain []uint32,
	hasPreInferred bool,
	decl []protocol.DeclarableCard,
	workers int,
	tt *searchTT,
	moTable *moObserverTable,
	runConcurrentBeam bool,
	runConcurrentRHEA bool,
	turn int,
) (bestResp []byte, bestKey string, bestScore float64, totalSim int, candidates []CandidateEval) {
	topK, cVisit, cScale, noiseScale, numWorlds := e.gumbelHyperparams()
	// Adapt top-k to the effective think budget so shorter adaptive prompts (80-150ms)
	// never starve each surviving arm to 1 rollout before halving.
	if thinkBudget < 140*time.Millisecond && topK > 4 {
		topK = 4
	}
	if thinkBudget < 75*time.Millisecond && topK > 3 {
		topK = 3
	}

	stateHash := uint64(0)
	if st != nil {
		stateHash = st.StateHash()
	}
	rootRNG := rand.New(rand.NewSource(int64(e.cfg.Seed ^ stateHash ^ uint64(turn+1)*0x9e3779b97f4a7c15)))

	recomputeEdgeProbs(rootEdges)
	active := selectGumbelTopK(rootEdges, topK, noiseScale, numWorlds, rootRNG)
	if len(active) == 0 {
		return rootEdges[0].rootResp, rootEdges[0].key, rootEdges[0].rawPrior, 0, nil
	}
	allSelected := append([]*gumbelCandidate(nil), active...)
	candByKey := make(map[string]*gumbelCandidate, len(allSelected))
	for _, c := range allSelected {
		candByKey[c.edge.key] = c
	}

	var sharedWorlds []ocgcore.StateConfig
	if !useReplay {
		me := uint8(0)
		canBP := false
		if idlePrompt != nil {
			me = idlePrompt.Player() & 0x1
			canBP = idlePrompt.CanBP
		} else if battlePrompt != nil {
			me = battlePrompt.Player() & 0x1
			canBP = true
		}
		sharedWorlds = e.buildSharedShadowWorlds(st, me, swap, canBP, liveCtx, oppPool, preInferredMain, hasPreInferred, numWorlds, rootRNG)
	}

	var (
		treeMu        sync.Mutex
		candMu        sync.Mutex
		setupFailures int
	)

	// Sync Beam/RHEA discoveries seeded into root.children back into gumbelCandidate stats
	// so Sequential Halving benefits from Main Phase combo lines found by Worker 0.
	syncBeamIntoCands := func(lines []beamLine) {
		if len(lines) == 0 {
			return
		}
		candMu.Lock()
		defer candMu.Unlock()
		for _, ln := range lines {
			if ln.rootKey == "" {
				continue
			}
			if c, ok := candByKey[ln.rootKey]; ok {
				recordGumbelSample(c, -1, normalizeQ(ln.score), ln.score)
			}
		}
	}

	// Seed candidate stats from any warm-started subtree children (Phase 3 / prevRoot) with modest weight
	// so previous intra-turn search informs halving without drowning out fresh paired worlds.
	for _, c := range active {
		if ch := root.children[c.edge.key]; ch != nil && ch.visits > 0 {
			w := ch.visits
			if w > 3 {
				w = 3
			}
			nq := ch.meanNormQ()
			rv := ch.sumVal / float64(ch.visits)
			for i := 0; i < w; i++ {
				c.visits++
				c.sumNormQ += nq
				c.sumRawVal += rv
			}
		}
	}

	rounds := int(math.Ceil(math.Log2(float64(len(active)))))
	if rounds < 1 {
		rounds = 1
	}

	// Execute halving rounds sequentially; within each round, execute paired waves across all workers.
	beamDone := false
	for r := 0; r < rounds && len(active) > 1 && searchCtx.Err() == nil; r++ {
		remRounds := rounds - r
		elapsed := time.Since(start)
		remTime := thinkBudget - elapsed
		if remTime <= 4*time.Millisecond {
			break
		}
		roundBudget := remTime / time.Duration(remRounds)
		if r == rounds-1 {
			roundBudget = remTime
		} else if roundBudget < 20*time.Millisecond && remTime >= 20*time.Millisecond {
			roundBudget = 20 * time.Millisecond
		}
		roundCtx, cancelRound := context.WithTimeout(searchCtx, roundBudget)

		// Schedule waves: each wave evaluates every active candidate once on the SAME world wIdx.
		// Using an atomic job index guarantees all surviving candidates share identical world indices.
		var jobIdx int64 = -1
		activeSnapshot := append([]*gumbelCandidate(nil), active...)
		nActive := int64(len(activeSnapshot))
		maxJobs := int64(numWorlds) * nActive
		if r == rounds-1 {
			// Final round can cycle worlds multiple times if budget allows.
			maxJobs = int64(numWorlds*4) * nActive
		}
		doBeamThisRound := !beamDone && (runConcurrentBeam || runConcurrentRHEA) && workers >= 3
		beamDone = true

		_ = e.pool.RunParallel(waitCtx, workers, func(_ context.Context, env *ocgcore.Env, workerIdx int) error {
			if workerIdx == 0 && doBeamThisRound && roundCtx.Err() == nil {
				var beamLines []beamLine
				brng := rand.New(rand.NewSource(int64(e.cfg.Seed) ^ int64(turn+1)*1315423911))
				if runConcurrentBeam {
					beamBudget := thinkBudget / 6
					if beamBudget < 15*time.Millisecond {
						beamBudget = 15 * time.Millisecond
					}
					if beamBudget > 35*time.Millisecond {
						beamBudget = 35 * time.Millisecond
					}
					beamCtx, cancelBeam := context.WithTimeout(roundCtx, beamBudget)
					beamLines = e.runMainPhaseBeamSearch(beamCtx, env, st, idlePrompt, rootEdges, rootPerspective, swap, liveCtx, oppPool, preInferredMain, hasPreInferred, decl, brng)
					cancelBeam()
					if len(beamLines) > 0 {
						e.recordBeamLinesNST(turn, beamLines)
						syncBeamIntoCands(beamLines)
						treeMu.Lock()
						prevVisits := root.visits
						e.seedISMCTSFromBeamLinesLocked(root, rootEdges, rootPerspective, tt, beamLines)
						if added := root.visits - prevVisits; added > 0 {
							totalSim += added
						}
						treeMu.Unlock()
					}
				}
				if runConcurrentRHEA && roundCtx.Err() == nil {
					rheaBudget := thinkBudget / 6
					if rheaBudget < 15*time.Millisecond {
						rheaBudget = 15 * time.Millisecond
					}
					if rheaBudget > 35*time.Millisecond {
						rheaBudget = 35 * time.Millisecond
					}
					rheaCtx, cancelRHEA := context.WithTimeout(roundCtx, rheaBudget)
					rheaLines := e.runMainPhaseRHEA(rheaCtx, env, st, idlePrompt, rootEdges, rootPerspective, swap, liveCtx, oppPool, preInferredMain, hasPreInferred, decl, brng, beamLines)
					cancelRHEA()
					if len(rheaLines) > 0 {
						e.recordBeamLinesNST(turn, rheaLines)
						syncBeamIntoCands(rheaLines)
						treeMu.Lock()
						prevVisits := root.visits
						e.seedISMCTSFromBeamLinesLocked(root, rootEdges, rootPerspective, tt, rheaLines)
						if added := root.visits - prevVisits; added > 0 {
							totalSim += added
						}
						treeMu.Unlock()
					}
				}
			}

			for roundCtx.Err() == nil {
				treeMu.Lock()
				abort := totalSim == 0 && setupFailures >= 8
				treeMu.Unlock()
				if abort {
					break
				}
				j := atomic.AddInt64(&jobIdx, 1)
				if j >= maxJobs {
					break
				}
				wave := int(j / nActive)
				cIdx := int(j % nActive)
				cand := activeSnapshot[cIdx]
				wIdx := (r*2 + wave) % numWorlds

				// Deterministic rollout RNG keyed by (rootSeed, worldIdx, wave) so candidates
				// compared in the same wave experience correlated opponent rollout decisions too.
				simSeed := int64(e.cfg.Seed ^ uint64(wIdx+1)*0x517cc1b727220a95 ^ uint64(wave+1)*0x9e3779b97f4a7c15)
				rng := rand.New(rand.NewSource(simSeed))

				var preShadow *ocgcore.StateConfig
				if len(sharedWorlds) > 0 {
					preShadow = &sharedWorlds[wIdx]
				}
				opts := &treeEpisodeOptions{
					preBuiltShadow: preShadow,
					forcedRootKey:  cand.edge.key,
					onRootReturn: func(_ string, rawVal, normQ float64) {
						candMu.Lock()
						recordGumbelSample(cand, wIdx, normQ, rawVal)
						candMu.Unlock()
					},
				}

				didSetup := e.runTreeEpisodeWithOpts(
					roundCtx,
					env,
					&treeMu,
					tt,
					moTable,
					root,
					&totalSim,
					rootEdges,
					rootPerspective,
					useReplay,
					replayCfg,
					actionLog,
					st,
					idlePrompt,
					battlePrompt,
					swap,
					liveCtx,
					oppPool,
					preInferredMain,
					hasPreInferred,
					decl,
					rng,
					opts,
				)
				if !didSetup && roundCtx.Err() == nil {
					treeMu.Lock()
					setupFailures++
					treeMu.Unlock()
				}
			}
			return nil
		})
		cancelRound()

		candMu.Lock()
		active = halveGumbelCandidates(active, cVisit, cScale)
		candMu.Unlock()
	}

	// Final ranking among remaining active candidates (or allSelected if budget ran out immediately).
	candMu.Lock()
	if len(active) > 1 {
		active = halveGumbelCandidates(active, cVisit, cScale)
	}
	winner := active[0]
	fallbackNormQ, maxVisits := completedBaselineNormQ(allSelected)
	bestKey = winner.edge.key
	bestResp = winner.edge.rootResp
	bestScore = gumbelCandidateScore(winner, fallbackNormQ, maxVisits, cVisit, cScale)

	// If too few simulations completed on a shadow prompt, preserve the tactical prior order
	// (matching standard ISMCTS's minEligibleVisits safety guard against 1-sample variance).
	minShadowSims := 4
	if totalSim == 0 || (!useReplay && (totalSim < minShadowSims || winner.visits < 2)) {
		candMu.Unlock()
		return rootEdges[0].rootResp, rootEdges[0].key, rootEdges[0].rawPrior, totalSim, nil
	}

	// Build CandidateEval telemetry sorted by chosen first, then visits, then mean score.
	totalChildVisits := 0
	chosenMean := 0.0
	if winner.visits > 0 {
		chosenMean = winner.sumRawVal / float64(winner.visits)
	}
	for _, c := range allSelected {
		if c.visits <= 0 {
			continue
		}
		totalChildVisits += c.visits
		mean := c.sumRawVal / float64(c.visits)
		candidates = append(candidates, CandidateEval{
			Key:       c.edge.key,
			Visits:    c.visits,
			MeanScore: mean,
			Chosen:    c.edge.key == bestKey,
		})
	}
	candMu.Unlock()

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Chosen != candidates[j].Chosen {
			return candidates[i].Chosen
		}
		if candidates[i].Visits != candidates[j].Visits {
			return candidates[i].Visits > candidates[j].Visits
		}
		return candidates[i].MeanScore > candidates[j].MeanScore
	})
	if len(candidates) > 5 {
		candidates = candidates[:5]
	}
	for i := range candidates {
		if totalChildVisits > 0 {
			candidates[i].VisitShare = float64(candidates[i].Visits) / float64(totalChildVisits)
		}
		candidates[i].EVDelta = candidates[i].MeanScore - chosenMean
	}

	return bestResp, bestKey, bestScore, totalSim, candidates
}

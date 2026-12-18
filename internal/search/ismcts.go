package search

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// Config controls the time-budgeted parallel ISMCTS / heuristic search engine.
type Config struct {
	ThinkBudget     time.Duration
	MaxRolloutDepth int
	MaxTreeDepth    int
	MaxBranching    int
	ExplorationC    float64
	MaxCandidates   int
	MaxWorkers      int
	Seed            uint64
	RetainLastTree  bool
}

// CandidateEval summarizes a root move evaluated by ISMCTS, including its EV delta vs. the chosen move.
type CandidateEval struct {
	Key        string  `json:"key"`
	Visits     int     `json:"visits"`
	VisitShare float64 `json:"visit_share"`
	MeanScore  float64 `json:"mean_score"`
	EVDelta    float64 `json:"ev_delta"`
	Chosen     bool    `json:"chosen"`
}

// SearchResult reports the selected response and search telemetry.
type SearchResult struct {
	Response    []byte
	Score       float64
	Simulations int
	MaxDepth    int
	Elapsed     time.Duration
	Candidates  []CandidateEval
}

// LiveContext carries deck knowledge for live-game shadow-state ISMCTS determinization.
type LiveContext struct {
	SelfMainDeck    []uint32
	SelfExtraDeck   []uint32
	OppFallbackPool []uint32            // Optional generic Main Deck pool for unseen opponent cards; auto-built from CardLookup if empty.
	OppDeckProfiles map[string][]uint32 // Optional archetype -> Main Deck card profile for opponent archetype inference.
}

// Engine executes time-budgeted parallel ISMCTS over an ocgcore.WorkerPool.
type Engine struct {
	pool            *ocgcore.WorkerPool
	lookup          *CardLookup
	cfg             Config
	oppFallbackPool []uint32
	oppMonsterPool  []uint32
	oppSTPool       []uint32
	lastTreeMu      sync.Mutex
	lastRoot        *mctsNode
	memoryMu        sync.Mutex
	activePlan      []pvStep
	planTurn        int
	planOppActivity int
	prevRoot        *mctsNode
	prevTurn        int
	prevChosenKey   string
	histMu          sync.Mutex
	histTurn        int
	histStats       map[string]histEntry
}

type pvStep struct {
	actionKey         string
	expectedStateHash uint64
	node              *mctsNode
}

type histEntry struct {
	visits   int
	sumNormQ float64
}

type childSelectionContext struct {
	promptType  uint8
	stateHash   uint64
	historyMean func(string) float64
}

func NewEngine(pool *ocgcore.WorkerPool, lookup *CardLookup, cfg Config) *Engine {
	if cfg.ThinkBudget <= 0 {
		cfg.ThinkBudget = 300 * time.Millisecond
	}
	if cfg.MaxRolloutDepth <= 0 {
		cfg.MaxRolloutDepth = 16
	}
	if cfg.MaxTreeDepth <= 0 {
		cfg.MaxTreeDepth = 6
	}
	if cfg.MaxBranching <= 0 {
		cfg.MaxBranching = 10
	}
	if cfg.ExplorationC <= 0 {
		cfg.ExplorationC = 1.414
	}
	if cfg.MaxCandidates <= 0 {
		cfg.MaxCandidates = 12
	}
	if cfg.Seed == 0 {
		cfg.Seed = 0x517cc1b727220a95
	}
	allPool, monPool, stPool := buildOppFallbackPools(lookup)
	return &Engine{
		pool:            pool,
		lookup:          lookup,
		cfg:             cfg,
		oppFallbackPool: allPool,
		oppMonsterPool:  monPool,
		oppSTPool:       stPool,
		planTurn:        -1,
		prevTurn:        -1,
		histTurn:        -1,
		histStats:       make(map[string]histEntry),
	}
}

// ResetSearchMemory drops all turn-scoped plans, history, and tree references.
func (e *Engine) ResetSearchMemory() {
	if e == nil {
		return
	}
	e.memoryMu.Lock()
	e.activePlan = nil
	e.planTurn = -1
	e.planOppActivity = 0
	e.prevRoot = nil
	e.prevTurn = -1
	e.prevChosenKey = ""
	e.memoryMu.Unlock()

	e.histMu.Lock()
	e.histTurn = -1
	e.histStats = make(map[string]histEntry)
	e.histMu.Unlock()

	e.lastTreeMu.Lock()
	e.lastRoot = nil
	e.lastTreeMu.Unlock()
}

func (e *Engine) ensureTurnMemory(turn int) {
	e.memoryMu.Lock()
	if e.prevTurn != -1 && e.prevTurn != turn {
		e.prevRoot = nil
		e.prevTurn = -1
		e.prevChosenKey = ""
	}
	if e.planTurn != -1 && e.planTurn != turn {
		e.activePlan = nil
		e.planTurn = -1
		e.planOppActivity = 0
	}
	e.memoryMu.Unlock()

	e.histMu.Lock()
	if e.histTurn != turn {
		e.histTurn = turn
		e.histStats = make(map[string]histEntry)
	}
	e.histMu.Unlock()
}

func (e *Engine) historyMean(key string) float64 {
	e.histMu.Lock()
	defer e.histMu.Unlock()
	entry := e.histStats[key]
	if entry.visits == 0 {
		return 0
	}
	return entry.sumNormQ / float64(entry.visits)
}

func (e *Engine) recordProgressiveHistoryForTurn(turn int, keys []string, value float64) {
	norm := normalizeQ(value)
	e.histMu.Lock()
	defer e.histMu.Unlock()
	if e.histTurn != turn {
		return
	}
	if e.histStats == nil {
		e.histStats = make(map[string]histEntry)
	}
	for _, key := range keys {
		if key == "" {
			continue
		}
		entry := e.histStats[key]
		entry.visits++
		entry.sumNormQ += norm
		e.histStats[key] = entry
	}
}

func (e *Engine) previousContinuation(turn int) *mctsNode {
	e.memoryMu.Lock()
	defer e.memoryMu.Unlock()
	if e.prevTurn != turn || e.prevRoot == nil || e.prevChosenKey == "" {
		return nil
	}
	return e.prevRoot.children[e.prevChosenKey]
}

func (e *Engine) rememberChosen(parent *mctsNode, key string, turn int) {
	e.memoryMu.Lock()
	e.prevRoot = parent
	e.prevTurn = turn
	e.prevChosenKey = key
	e.memoryMu.Unlock()
}

func (e *Engine) rememberPlanAction(step pvStep, turn int) {
	if step.node == nil || step.node.parent == nil {
		e.rememberChosen(nil, "", turn)
		return
	}
	e.rememberChosen(step.node.parent, step.actionKey, turn)
}

func effectiveThinkBudget(base time.Duration, st *state.BoardState, prompt protocol.Prompt, rootEdges []legalEdge) time.Duration {
	return effectiveThinkBudgetWithLookup(base, st, prompt, rootEdges, nil)
}

func effectiveThinkBudgetWithLookup(base time.Duration, st *state.BoardState, prompt protocol.Prompt, rootEdges []legalEdge, lookup *CardLookup) time.Duration {
	if len(rootEdges) <= 1 {
		return 0
	}
	if st != nil && isClearLethalPrompt(prompt, st, lookup) && hasDominantPrior(rootEdges, 3.0) {
		return 0
	}

	if idle, ok := prompt.(*protocol.SelectIdleCmdPrompt); ok && st != nil && st.Phase == protocol.PhaseMain1 && len(st.CurrentChain) == 0 &&
		(st.Turn == 1 || st.Turn == 2) && st.TurnPlayer == (idle.PlayerID&0x1) {
		if st.SelfActionsThisTurn == 0 && len(rootEdges) >= 4 {
			deep := base * 5 / 2
			capBudget := base * 3
			if capBudget > 1800*time.Millisecond {
				capBudget = 1800 * time.Millisecond
			}
			if deep > capBudget {
				deep = capBudget
			}
			return deep
		}
		// Focus extra search budget on mid-combo Extra Deck branching points (Link/Synchro/Xyz climb).
		if st.SelfActionsThisTurn <= 3 && len(idle.SpSummonable) >= 2 && len(rootEdges) >= 5 {
			comboBudget := base * 3 / 2
			if comboBudget > 1200*time.Millisecond {
				comboBudget = 1200 * time.Millisecond
			}
			return comboBudget
		}
	}

	if len(rootEdges) <= 3 || (st != nil && st.Turn >= 3 && len(rootEdges) <= 4) {
		fast := base * 35 / 100
		if fast < 40*time.Millisecond {
			fast = 40 * time.Millisecond
		}
		return fast
	}
	return base
}

func isClearLethalPrompt(prompt protocol.Prompt, st *state.BoardState, lookup *CardLookup) bool {
	switch p := prompt.(type) {
	case *protocol.SelectIdleCmdPrompt:
		if !p.CanBP || (st != nil && st.Turn == 1) {
			return false
		}
		return hasClearBoardLethal(st, p.Player()&0x1, lookup)
	case *protocol.SelectBattleCmdPrompt:
		return hasClearBoardLethal(st, p.Player()&0x1, lookup)
	default:
		return false
	}
}

func hasDominantPrior(edges []legalEdge, margin float64) bool {
	best, second := math.Inf(-1), math.Inf(-1)
	for _, edge := range edges {
		if edge.rawPrior > best {
			second = best
			best = edge.rawPrior
		} else if edge.rawPrior > second {
			second = edge.rawPrior
		}
	}
	return best > math.Inf(-1) && (second == math.Inf(-1) || best-second >= margin)
}

func (e *Engine) setActivePlan(plan []pvStep, turn int, opponentActivity int) {
	e.memoryMu.Lock()
	if len(plan) == 0 {
		e.activePlan = nil
		e.planTurn = -1
		e.planOppActivity = 0
	} else {
		e.activePlan = append(e.activePlan[:0], plan...)
		e.planTurn = turn
		e.planOppActivity = opponentActivity
	}
	e.memoryMu.Unlock()
}

func (e *Engine) plannedAction(st *state.BoardState, prompt protocol.Prompt, edges []legalEdge) (legalEdge, pvStep, bool) {
	var zeroEdge legalEdge
	var zeroStep pvStep
	e.memoryMu.Lock()
	defer e.memoryMu.Unlock()
	if len(e.activePlan) == 0 {
		return zeroEdge, zeroStep, false
	}
	clearPlan := func() {
		e.activePlan = nil
		e.planTurn = -1
		e.planOppActivity = 0
	}
	if st == nil || st.Turn != e.planTurn || st.OpponentInterruptionCount != e.planOppActivity {
		clearPlan()
		return zeroEdge, zeroStep, false
	}
	for _, link := range st.CurrentChain {
		if link.Controller&0x1 != st.SelfPlayer&0x1 {
			clearPlan()
			return zeroEdge, zeroStep, false
		}
	}
	_, isIdle := prompt.(*protocol.SelectIdleCmdPrompt)
	if !isIdle {
		return zeroEdge, zeroStep, false
	}
	if len(st.CurrentChain) != 0 {
		clearPlan()
		return zeroEdge, zeroStep, false
	}
	step := e.activePlan[0]
	for _, edge := range edges {
		if edge.key != step.actionKey {
			continue
		}
		if st.StateHash() != step.expectedStateHash && edge.rawPrior < 0 {
			clearPlan()
			return zeroEdge, zeroStep, false
		}
		e.activePlan = e.activePlan[1:]
		if len(e.activePlan) == 0 {
			e.planTurn = -1
			e.planOppActivity = 0
		}
		return edge, step, true
	}
	clearPlan()
	return zeroEdge, zeroStep, false
}

func (e *Engine) warmStartRoot(root *mctsNode, edges []legalEdge, previous *mctsNode) {
	if root == nil || previous == nil {
		return
	}
	for _, edge := range edges {
		old := previous.children[edge.key]
		if old == nil {
			continue
		}
		seed := cloneWarmNode(old, root)
		seed.sampleResp = append(seed.sampleResp[:0], edge.rootResp...)
		root.children[edge.key] = seed
		root.visits += seed.visits
		root.sumVal += seed.sumVal
	}
}

func cloneWarmNode(source, parent *mctsNode) *mctsNode {
	visits := source.visits / 2
	if visits > 20 {
		visits = 20
	}
	seed := &mctsNode{
		parent:            parent,
		key:               source.key,
		player:            source.player,
		visits:            visits,
		availVisits:       max(1, source.availVisits/2),
		failures:          source.failures,
		prior:             source.prior,
		rawPrior:          source.rawPrior,
		expectedStateHash: source.expectedStateHash,
		promptType:        source.promptType,
		sampleResp:        append([]byte(nil), source.sampleResp...),
	}
	if source.visits > 0 {
		seed.sumVal = source.sumVal * float64(visits) / float64(source.visits)
	}
	if len(source.children) > 0 {
		seed.children = make(map[string]*mctsNode, len(source.children))
		for key, child := range source.children {
			seed.children[key] = cloneWarmNode(child, seed)
		}
	}
	return seed
}

type scoredAction struct {
	resp  []byte
	prior float64
}

type legalEdge struct {
	key      string
	execResp []byte
	rootResp []byte
	rawPrior float64
	prob     float64
}

type mctsNode struct {
	parent            *mctsNode
	key               string
	children          map[string]*mctsNode
	player            uint8
	visits            int
	inFlight          int
	availVisits       int
	failures          int
	sumVal            float64
	prior             float64
	rawPrior          float64
	sampleResp        []byte
	expectedStateHash uint64
	promptType        uint8
	actionPlayer      uint8
	hasActionPlayer   bool
	actionPromptType  uint8
}

// ChooseAction picks the highest-value legal response for prompt within ThinkBudget.
// When replayCfg != nil and pool != nil, runs multi-level two-player ISMCTS via deterministic Duel.Replay.
// When replayCfg == nil, pool != nil, and liveCtx != nil on an open-state Main or Battle Phase
// (SelectIdleCmdPrompt or SelectBattleCmdPrompt with empty CurrentChain), runs multi-level two-player
// shadow-state ISMCTS via env.NewDuelFromState.
// Otherwise (e.g. mid-chain SelectChainPrompt or mid-resolution SelectCardPrompt), selects via tactical priors.
func (e *Engine) ChooseAction(
	ctx context.Context,
	st *state.BoardState,
	prompt protocol.Prompt,
	replayCfg *ocgcore.DuelConfig,
	actionLog [][]byte,
	liveCtx *LiveContext,
) (SearchResult, error) {
	start := time.Now()
	turn := -1
	opponentActivity := 0
	if st != nil {
		turn = st.Turn
		opponentActivity = st.OpponentInterruptionCount
	}
	e.ensureTurnMemory(turn)

	var decl []protocol.DeclarableCard
	if e.lookup != nil {
		decl = e.lookup.Declarable
	}
	resps, err := protocol.LegalResponses(prompt, decl)
	if err != nil {
		return SearchResult{}, err
	}

	// Score and deduplicate root legal actions by canonical semantic key.
	rootEdges := e.buildPromptEdgesFromResps(prompt, resps, st, e.cfg.MaxCandidates)
	for i := range rootEdges {
		rootEdges[i].rootResp = rootEdges[i].execResp
	}
	if plannedEdge, plannedStep, ok := e.plannedAction(st, prompt, rootEdges); ok {
		e.rememberPlanAction(plannedStep, turn)
		return SearchResult{
			Response: plannedEdge.rootResp,
			Score:    plannedEdge.rawPrior,
			Elapsed:  time.Since(start),
		}, nil
	}
	if len(rootEdges) == 0 {
		return SearchResult{
			Response: resps[0],
			Elapsed:  time.Since(start),
		}, nil
	}
	previous := e.previousContinuation(turn)
	if len(resps) == 1 {
		e.rememberChosen(previous, rootEdges[0].key, turn)
		return SearchResult{
			Response: rootEdges[0].rootResp,
			Score:    rootEdges[0].rawPrior,
			Elapsed:  time.Since(start),
		}, nil
	}

	idlePrompt, isIdlePrompt := prompt.(*protocol.SelectIdleCmdPrompt)
	battlePrompt, isBattlePrompt := prompt.(*protocol.SelectBattleCmdPrompt)
	useReplay := replayCfg != nil
	useShadow := !useReplay && liveCtx != nil && (isIdlePrompt || isBattlePrompt) && st != nil && len(st.CurrentChain) == 0
	thinkBudget := effectiveThinkBudgetWithLookup(e.cfg.ThinkBudget, st, prompt, rootEdges, e.lookup)

	// If no local simulation path is available, budget is tiny, or parent context is already canceled,
	// return best heuristic action immediately.
	if e.pool == nil || (!useReplay && !useShadow) || thinkBudget < 5*time.Millisecond || ctx.Err() != nil {
		e.rememberChosen(previous, rootEdges[0].key, turn)
		return SearchResult{
			Response: rootEdges[0].rootResp,
			Score:    rootEdges[0].rawPrior,
			Elapsed:  time.Since(start),
		}, nil
	}

	searchCtx, cancel := context.WithTimeout(ctx, thinkBudget)
	defer cancel()
	grace := thinkBudget * 2
	if grace < 250*time.Millisecond {
		grace = 250 * time.Millisecond
	}
	if grace > time.Second {
		grace = time.Second
	}
	waitCtx, cancelWait := context.WithTimeout(ctx, thinkBudget+grace)
	defer cancelWait()

	var (
		treeMu        sync.Mutex
		totalSim      int
		setupFailures int
	)

	perspective := prompt.Player() & 0x1
	rootPerspective := perspective
	swap := uint8(0)
	if useShadow {
		swap = st.TurnPlayer & 0x1
		rootPerspective = perspective ^ swap
	}

	root := &mctsNode{
		key:      "root",
		children: make(map[string]*mctsNode, len(rootEdges)),
		player:   rootPerspective,
	}
	e.warmStartRoot(root, rootEdges, previous)

	workers := chooseWorkerCount(e.pool.Size(), thinkBudget)
	if e.cfg.MaxWorkers > 0 && workers > e.cfg.MaxWorkers {
		workers = e.cfg.MaxWorkers
	}

	oppPool := e.oppFallbackPool
	if useShadow && len(liveCtx.OppFallbackPool) > 0 {
		oppPool = liveCtx.OppFallbackPool
	}
	var (
		preInferredMain []uint32
		hasPreInferred  bool
	)
	if useShadow {
		_, preInferredMain = InferOpponentArchetype(st, 1-perspective, liveCtx, e.lookup)
		hasPreInferred = true
	}

	// Pass waitCtx (ThinkBudget + bounded grace) to RunParallel so active workers can finish
	// their in-flight episode cleanly after searchCtx expires, without ever blocking indefinitely
	// if a pool worker stalls or the pool is heavily contended.
	_ = e.pool.RunParallel(waitCtx, workers, func(_ context.Context, env *ocgcore.Env, workerIdx int) error {
		rng := rand.New(rand.NewSource(int64(e.cfg.Seed) + int64(workerIdx+1)*7919 + time.Now().UnixNano()))

		for searchCtx.Err() == nil {
			treeMu.Lock()
			abort := totalSim == 0 && setupFailures >= 8
			treeMu.Unlock()
			if abort {
				break
			}

			didSetup := e.runTreeEpisodeWithInferred(
				searchCtx,
				env,
				&treeMu,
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
			)
			if !didSetup && searchCtx.Err() == nil {
				treeMu.Lock()
				setupFailures++
				treeMu.Unlock()
			}
		}
		return nil
	})

	treeMu.Lock()
	e.lastTreeMu.Lock()
	if e.cfg.RetainLastTree {
		e.lastRoot = root
	} else {
		e.lastRoot = nil
	}
	e.lastTreeMu.Unlock()

	if totalSim == 0 {
		treeMu.Unlock()
		e.rememberChosen(root, rootEdges[0].key, turn)
		return SearchResult{
			Response: rootEdges[0].rootResp,
			Score:    rootEdges[0].rawPrior,
			Elapsed:  time.Since(start),
		}, nil
	}

	// Robust child selection: highest visits, tie-breaking by mean + 0.05*prior.
	bestVisits := -1
	bestTieScore := math.Inf(-1)
	bestResp := rootEdges[0].rootResp
	bestKey := rootEdges[0].key
	for _, re := range rootEdges {
		ch := root.children[re.key]
		if ch == nil || ch.visits == 0 {
			continue
		}
		mean := ch.sumVal / float64(ch.visits)
		tieScore := mean + 0.05*ch.rawPrior
		if ch.visits > bestVisits || (ch.visits == bestVisits && tieScore > bestTieScore) {
			bestVisits = ch.visits
			bestTieScore = tieScore
			bestResp = re.rootResp
			bestKey = re.key
		}
	}

	var (
		candidates       []CandidateEval
		totalChildVisits int
		chosenMean       float64
	)
	for _, re := range rootEdges {
		ch := root.children[re.key]
		if ch == nil || ch.visits == 0 {
			continue
		}
		totalChildVisits += ch.visits
		mean := ch.sumVal / float64(ch.visits)
		if re.key == bestKey {
			chosenMean = mean
		}
		candidates = append(candidates, CandidateEval{
			Key:       re.key,
			Visits:    ch.visits,
			MeanScore: mean,
			Chosen:    re.key == bestKey,
		})
	}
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

	maxDepth, _, _ := treeStats(root)
	sims := totalSim
	futurePlan := extractPrincipalVariation(root, rootPerspective, 6)
	treeMu.Unlock()
	if isIdlePrompt && st != nil && len(st.CurrentChain) == 0 && len(futurePlan) > 0 && futurePlan[0].actionKey == bestKey {
		e.setActivePlan(futurePlan[1:], turn, opponentActivity)
	} else {
		e.setActivePlan(nil, turn, opponentActivity)
	}
	e.rememberChosen(root, bestKey, turn)
	return SearchResult{
		Response:    bestResp,
		Score:       bestTieScore,
		Simulations: sims,
		MaxDepth:    maxDepth,
		Elapsed:     time.Since(start),
		Candidates:  candidates,
	}, nil
}

func chooseWorkerCount(poolSize int, budget time.Duration) int {
	workers := runtime.NumCPU()
	if workers < 2 {
		workers = 2
	}
	if poolSize > 0 {
		if poolSize == 1 {
			workers = 1
		} else if workers > poolSize {
			workers = poolSize
		}
	}
	if budget < 25*time.Millisecond && workers > 4 {
		workers = 4
	}
	return workers
}

func dismissShadowPrePrompt(pr protocol.Prompt, decl []protocol.DeclarableCard) ([]byte, bool) {
	switch p := pr.(type) {
	case *protocol.SelectChainPrompt:
		if !p.Forced {
			return protocol.EncodeI32Response(-1), true
		}
	case *protocol.SelectEffectYNPrompt:
		return protocol.EncodeI32Response(0), true
	case *protocol.SelectYesNoPrompt:
		return protocol.EncodeI32Response(0), true
	}
	resps, err := protocol.LegalResponses(pr, decl)
	if err != nil || len(resps) == 0 {
		return nil, false
	}
	return resps[0], true
}

func stepShadowUntilIdle(
	ctx context.Context,
	duel *ocgcore.Duel,
	simState *state.BoardState,
	res ocgcore.StepResult,
	decl []protocol.DeclarableCard,
) (*protocol.SelectIdleCmdPrompt, ocgcore.StepResult, bool) {
	for pre := 0; pre < 8; pre++ {
		if ctx.Err() != nil || res.Status != ocgcore.StatusAwaiting {
			return nil, res, false
		}
		pr, ok := extractLastPrompt(res.Messages)
		if !ok {
			return nil, res, false
		}
		if idle, isIdle := pr.(*protocol.SelectIdleCmdPrompt); isIdle {
			return idle, res, true
		}
		if _, isBattle := pr.(*protocol.SelectBattleCmdPrompt); isBattle {
			return nil, res, false
		}
		preResp, ok := dismissShadowPrePrompt(pr, decl)
		if !ok {
			return nil, res, false
		}
		if err := duel.Respond(preResp); err != nil {
			return nil, res, false
		}
		var err error
		res, err = duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
			return nil, res, false
		}
		_ = simState.ApplyBatch(res.Messages)
	}
	return nil, res, false
}

func stepShadowUntilBattle(
	ctx context.Context,
	duel *ocgcore.Duel,
	simState *state.BoardState,
	res ocgcore.StepResult,
	decl []protocol.DeclarableCard,
) (*protocol.SelectBattleCmdPrompt, ocgcore.StepResult, bool) {
	for pre := 0; pre < 8; pre++ {
		if ctx.Err() != nil || res.Status != ocgcore.StatusAwaiting {
			return nil, res, false
		}
		pr, ok := extractLastPrompt(res.Messages)
		if !ok {
			return nil, res, false
		}
		if battle, isBattle := pr.(*protocol.SelectBattleCmdPrompt); isBattle {
			return battle, res, true
		}
		if _, isIdle := pr.(*protocol.SelectIdleCmdPrompt); isIdle {
			return nil, res, false
		}
		preResp, ok := dismissShadowPrePrompt(pr, decl)
		if !ok {
			return nil, res, false
		}
		if err := duel.Respond(preResp); err != nil {
			return nil, res, false
		}
		var err error
		res, err = duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
			return nil, res, false
		}
		_ = simState.ApplyBatch(res.Messages)
	}
	return nil, res, false
}

type blockedAttackKey struct {
	code uint32
	seq  uint8
}

func buildBlockedBattleAttackers(st *state.BoardState, battlePrompt *protocol.SelectBattleCmdPrompt) map[blockedAttackKey]bool {
	if st == nil || battlePrompt == nil {
		return nil
	}
	me := battlePrompt.Player() & 0x1
	attackable := make(map[blockedAttackKey]bool, len(battlePrompt.Attackables))
	for _, a := range battlePrompt.Attackables {
		attackable[blockedAttackKey{code: a.Code, seq: a.Sequence}] = true
	}
	var blocked map[blockedAttackKey]bool
	for seq, m := range st.Players[me].MZone {
		if m == nil || m.Code == 0 {
			continue
		}
		key := blockedAttackKey{code: m.Code, seq: uint8(seq)}
		alreadyAttacked := st.AttackedThisTurn != nil && st.AttackedThisTurn[(uint32(me)<<8)|uint32(seq)]
		if alreadyAttacked || !attackable[key] {
			if blocked == nil {
				blocked = make(map[blockedAttackKey]bool)
			}
			blocked[key] = true
		}
	}
	return blocked
}

func filterBlockedBattleResponses(
	pr protocol.Prompt,
	resps [][]byte,
	simState *state.BoardState,
	blocked map[blockedAttackKey]bool,
) [][]byte {
	if len(blocked) == 0 || len(resps) <= 1 || simState == nil || simState.Turn > 1 {
		return resps
	}
	bp, ok := pr.(*protocol.SelectBattleCmdPrompt)
	if !ok || (bp.Player()&0x1) != 0 {
		return resps
	}
	filtered := make([][]byte, 0, len(resps))
	for _, r := range resps {
		if len(r) >= 4 {
			v := binary.LittleEndian.Uint32(r[:4])
			cmdType := v & 0xffff
			idx := int(v >> 16)
			if cmdType == 1 && idx < len(bp.Attackables) {
				att := bp.Attackables[idx]
				if blocked[blockedAttackKey{code: att.Code, seq: att.Sequence}] {
					continue
				}
			}
		}
		filtered = append(filtered, r)
	}
	if len(filtered) == 0 {
		return resps
	}
	return filtered
}

func (e *Engine) runTreeEpisode(
	ctx context.Context,
	env *ocgcore.Env,
	treeMu *sync.Mutex,
	root *mctsNode,
	totalSim *int,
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
	decl []protocol.DeclarableCard,
	rng *rand.Rand,
) bool {
	return e.runTreeEpisodeWithInferred(
		ctx, env, treeMu, root, totalSim, rootEdges, rootPerspective,
		useReplay, replayCfg, actionLog, st, idlePrompt, battlePrompt,
		swap, liveCtx, oppPool, nil, false, decl, rng,
	)
}

func (e *Engine) runTreeEpisodeWithInferred(
	ctx context.Context,
	env *ocgcore.Env,
	treeMu *sync.Mutex,
	root *mctsNode,
	totalSim *int,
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
	rng *rand.Rand,
) bool {
	var (
		duel             *ocgcore.Duel
		res              ocgcore.StepResult
		err              error
		simState         = state.NewBoardState()
		depth0Edges      []legalEdge
		blockedAttackers map[blockedAttackKey]bool
	)

	if useReplay {
		duel, err = env.NewDuel(*replayCfg)
		if err != nil {
			return false
		}
		defer duel.Close()

		res, err = duel.Replay(actionLog)
		if err != nil || res.Status != ocgcore.StatusAwaiting {
			return false
		}
		if st != nil {
			simState = st.Clone()
		} else {
			_ = simState.ApplyBatch(res.Messages)
		}
		_ = simState.SyncFromDuel(duel)
		depth0Edges = rootEdges
	} else {
		var (
			me    uint8
			canBP bool
		)
		if idlePrompt != nil {
			me = idlePrompt.Player() & 0x1
			canBP = idlePrompt.CanBP
		} else if battlePrompt != nil {
			me = battlePrompt.Player() & 0x1
			canBP = true
		} else {
			return false
		}

		sCfg := e.buildShadowStateConfigWithInferred(st, me, swap, canBP, liveCtx, oppPool, preInferredMain, hasPreInferred, rng)
		duel, err = env.NewDuelFromState(sCfg)
		if err != nil {
			return false
		}
		defer duel.Close()

		res, err = duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
			return false
		}
		_ = simState.ApplyBatch(res.Messages)

		// Step past any optional Draw/Standby prompts until reaching Main Phase 1 SelectIdleCmdPrompt.
		shadowIdle, nextRes, ok := stepShadowUntilIdle(ctx, duel, simState, res, decl)
		if !ok || shadowIdle == nil {
			return false
		}
		res = nextRes

		if idlePrompt != nil {
			_ = simState.SyncFromDuel(duel)

			// Map root live edges onto this shadow determinization's valid responses.
			depth0Edges = make([]legalEdge, 0, len(rootEdges))
			for _, re := range rootEdges {
				if sResp, ok := matchShadowIdleResponse(idlePrompt, re.rootResp, shadowIdle, swap); ok {
					edge := re
					edge.execResp = sResp
					depth0Edges = append(depth0Edges, edge)
				}
			}
			if len(depth0Edges) == 0 {
				return false
			}
		} else {
			// Advance the shadow duel into Battle Phase to match live SelectBattleCmdPrompt.
			if !shadowIdle.CanBP {
				return false
			}
			if err := duel.Respond(protocol.EncodeCmdResponse(6, 0)); err != nil {
				return false
			}
			res, err = duel.Step()
			if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
				return false
			}
			_ = simState.ApplyBatch(res.Messages)

			shadowBattle, battleRes, ok := stepShadowUntilBattle(ctx, duel, simState, res, decl)
			if !ok || shadowBattle == nil {
				return false
			}
			res = battleRes
			_ = simState.SyncFromDuel(duel)

			depth0Edges = make([]legalEdge, 0, len(rootEdges))
			for _, re := range rootEdges {
				if sResp, ok := matchShadowBattleResponse(battlePrompt, re.rootResp, shadowBattle, swap); ok {
					edge := re
					edge.execResp = sResp
					depth0Edges = append(depth0Edges, edge)
				}
			}
			if len(depth0Edges) == 0 {
				return false
			}
			blockedAttackers = buildBlockedBattleAttackers(st, battlePrompt)
		}
	}

	visited := make([]*mctsNode, 0, e.cfg.MaxTreeDepth)
	completed := false
	recordFailure := false
	episodeVal := 0.0
	rootTurn := -1
	if st != nil {
		rootTurn = st.Turn
	}

	defer func() {
		if len(visited) == 0 {
			return
		}
		var historyMoves []string
		treeMu.Lock()
		if completed {
			// Bottom-up Expected-SARSA(lambda) backup: blend sampled rollout return with each
			// internal node's empirical visit-weighted policy expectation to reduce action-sampling variance.
			const expectedBackupLambda = 0.70
			backupVal := episodeVal
			for i := len(visited) - 1; i >= 0; i-- {
				n := visited[i]
				n.inFlight--
				n.visits++
				n.sumVal += backupVal
				nPlayer := n.player
				if n.hasActionPlayer {
					nPlayer = n.actionPlayer
				}
				if nPlayer == rootPerspective {
					historyMoves = append(historyMoves, n.key)
				}
				if len(n.children) >= 2 {
					childVisits := 0
					childSum := 0.0
					for _, ch := range n.children {
						if ch != nil && ch.visits > 0 {
							childVisits += ch.visits
							childSum += ch.sumVal
						}
					}
					if childVisits >= 4 {
						expectedQ := childSum / float64(childVisits)
						backupVal = expectedBackupLambda*backupVal + (1.0-expectedBackupLambda)*expectedQ
					}
				}
			}
			root.visits++
			root.sumVal += backupVal
			*totalSim++
		} else {
			for _, n := range visited {
				n.inFlight--
			}
			if recordFailure {
				visited[len(visited)-1].failures++
			}
		}
		treeMu.Unlock()
		if completed {
			e.recordProgressiveHistoryForTurn(rootTurn, historyMoves, episodeVal)
		}
	}()

	curNode := root
	for depth := 0; depth < e.cfg.MaxTreeDepth; depth++ {
		var (
			curPlayer  uint8
			edges      []legalEdge
			promptType uint8
			stateHash  uint64
		)
		if depth == 0 {
			curPlayer = rootPerspective
			edges = depth0Edges
			if idlePrompt != nil {
				promptType = idlePrompt.MsgType()
			} else if battlePrompt != nil {
				promptType = battlePrompt.MsgType()
			}
			stateHash = simState.StateHash()
			if st != nil {
				stateHash = st.StateHash()
			}
		} else {
			if res.Status == ocgcore.StatusEnd {
				simState.Winner = int8(res.Winner)
				simState.WinReason = res.WinReason
				episodeVal = ScoreBoard(simState, rootPerspective, e.lookup)
				completed = true
				return true
			}
			if ctx.Err() != nil {
				// Discard timeout-aborted mid-tree state without scoring or marking a failure.
				return true
			}
			if res.Status != ocgcore.StatusAwaiting {
				recordFailure = true
				return true
			}
			pr, ok := extractLastPrompt(res.Messages)
			if !ok {
				recordFailure = true
				return true
			}
			curPlayer = pr.Player() & 0x1
			promptType = pr.MsgType()
			stateHash = simState.StateHash()
			resps, lerr := protocol.LegalResponses(pr, decl)
			if lerr != nil || len(resps) == 0 {
				recordFailure = true
				return true
			}
			resps = filterBlockedBattleResponses(pr, resps, simState, blockedAttackers)
			edges = e.buildPromptEdgesFromResps(pr, resps, simState, e.cfg.MaxBranching)
			if len(edges) == 0 {
				recordFailure = true
				return true
			}
		}

		child, chosen, expanded, ok := selectOrExpandChild(treeMu, curNode, curPlayer, edges, rootPerspective, e.cfg.ExplorationC,
			childSelectionContext{promptType: promptType, stateHash: stateHash, historyMean: e.historyMean})
		if !ok {
			recordFailure = true
			return true
		}
		visited = append(visited, child)
		curNode = child

		if err := duel.Respond(chosen.execResp); err != nil {
			recordFailure = true
			return true
		}
		res, err = duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
			recordFailure = true
			return true
		}
		_ = simState.ApplyBatch(res.Messages)
		if !useReplay && depth == 0 && res.Status == ocgcore.StatusAwaiting {
			_ = simState.SyncFromDuel(duel)
		}

		if expanded {
			break
		}
	}

	remRollout := e.cfg.MaxRolloutDepth - len(visited)
	if remRollout < 2 {
		remRollout = 2
	}
	val, ok, coreErr := e.runRolloutWithDepth(ctx, duel, simState, res, rootPerspective, remRollout, rng, blockedAttackers)
	if ok {
		episodeVal = val
		completed = true
	} else if coreErr {
		recordFailure = true
	}
	return true
}

func (e *Engine) buildPromptEdgesFromResps(
	pr protocol.Prompt,
	resps [][]byte,
	st *state.BoardState,
	limit int,
) []legalEdge {
	type rawCand struct {
		key   string
		resp  []byte
		prior float64
	}
	scored := make([]rawCand, 0, len(resps))
	for _, r := range resps {
		scored = append(scored, rawCand{
			key:   canonicalActionKey(pr, r),
			resp:  r,
			prior: ScorePromptAction(pr, r, st, e.lookup),
		})
	}
	sort.SliceStable(scored, func(i, j int) bool {
		return scored[i].prior > scored[j].prior
	})

	dedup := make([]rawCand, 0, len(scored))
	seen := make(map[string]bool, len(scored))
	for _, c := range scored {
		if seen[c.key] {
			continue
		}
		seen[c.key] = true
		dedup = append(dedup, c)
		if limit > 0 && len(dedup) >= limit {
			break
		}
	}

	sa := make([]scoredAction, len(dedup))
	for i, c := range dedup {
		sa[i] = scoredAction{resp: c.resp, prior: c.prior}
	}
	probs := softmaxPriors(sa)

	edges := make([]legalEdge, len(dedup))
	for i, c := range dedup {
		edges[i] = legalEdge{
			key:      c.key,
			execResp: c.resp,
			rawPrior: c.prior,
			prob:     probs[i],
		}
	}
	return edges
}

func normalizeQ(q float64) float64 {
	if q >= 5000.0 {
		return 1.0
	}
	if q <= -5000.0 {
		return -1.0
	}
	return 0.85 * math.Tanh(q/30.0)
}

func selectOrExpandChild(
	treeMu *sync.Mutex,
	curNode *mctsNode,
	curPlayer uint8,
	edges []legalEdge,
	rootPerspective uint8,
	c float64,
	contexts ...childSelectionContext,
) (*mctsNode, legalEdge, bool, bool) {
	var selectionContext childSelectionContext
	if len(contexts) > 0 {
		selectionContext = contexts[0]
	}
	treeMu.Lock()
	defer treeMu.Unlock()

	curNode.player = curPlayer
	curNode.promptType = selectionContext.promptType
	if curNode.children == nil {
		curNode.children = make(map[string]*mctsNode, len(edges))
	}

	// Increment ISMCTS availability counts for all existing children legal in this determinization.
	for _, e := range edges {
		if ch, exists := curNode.children[e.key]; exists {
			ch.availVisits++
			if ch.expectedStateHash == 0 {
				ch.expectedStateHash = selectionContext.stateHash
			}
			if ch.promptType == 0 {
				ch.promptType = selectionContext.promptType
			}
			if ch.actionPromptType == 0 {
				ch.actionPromptType = selectionContext.promptType
			}
		}
	}

	// Expand highest-prior unexpanded legal edge first.
	for _, e := range edges {
		if _, exists := curNode.children[e.key]; !exists {
			sample := e.rootResp
			if len(sample) == 0 {
				sample = e.execResp
			}
			ch := &mctsNode{
				parent:            curNode,
				key:               e.key,
				player:            curPlayer,
				inFlight:          1,
				availVisits:       1,
				prior:             e.prob,
				rawPrior:          e.rawPrior,
				sampleResp:        sample,
				expectedStateHash: selectionContext.stateHash,
				promptType:        selectionContext.promptType,
				actionPlayer:      curPlayer,
				hasActionPlayer:   true,
				actionPromptType:  selectionContext.promptType,
			}
			curNode.children[e.key] = ch
			return ch, e, true, true
		}
	}

	// All legal edges are expanded: pick best legal child by two-player ISMCTS PUCT with virtual loss.
	var (
		bestChild *mctsNode
		bestEdge  legalEdge
		bestU     = math.Inf(-1)
	)
	for _, e := range edges {
		ch := curNode.children[e.key]
		if ch == nil || (ch.visits == 0 && ch.failures >= 2) {
			continue
		}
		qNorm := 0.0
		if ch.visits > 0 {
			qNorm = normalizeQ(ch.sumVal / float64(ch.visits))
			if curPlayer != rootPerspective {
				qNorm = -qNorm
			}
		}
		effectiveQ := 0.0
		if denom := ch.visits + ch.inFlight; denom > 0 {
			effectiveQ = (qNorm*float64(ch.visits) - 1.0*float64(ch.inFlight)) / float64(denom)
		}
		explore := c * ch.prior * math.Sqrt(float64(ch.availVisits+1)) / float64(1+ch.visits+ch.inFlight)
		historyBias := 0.0
		if curPlayer == rootPerspective && selectionContext.historyMean != nil {
			historyBias = 0.25 * selectionContext.historyMean(ch.key) / float64(1+ch.visits)
		}
		u := effectiveQ + explore + historyBias
		if u > bestU {
			bestU = u
			bestChild = ch
			bestEdge = e
		}
	}
	if bestChild == nil {
		return nil, legalEdge{}, false, false
	}
	bestChild.inFlight++
	return bestChild, bestEdge, false, true
}

func (e *Engine) finishRolloutWithDepth(
	ctx context.Context,
	duel *ocgcore.Duel,
	simState *state.BoardState,
	res ocgcore.StepResult,
	perspective uint8,
	maxDepth int,
	rng *rand.Rand,
) (float64, bool) {
	val, ok, _ := e.runRolloutWithDepth(ctx, duel, simState, res, perspective, maxDepth, rng, nil)
	return val, ok
}

func (e *Engine) runRolloutWithDepth(
	ctx context.Context,
	duel *ocgcore.Duel,
	simState *state.BoardState,
	res ocgcore.StepResult,
	perspective uint8,
	maxDepth int,
	rng *rand.Rand,
	blockedAttackers map[blockedAttackKey]bool,
) (float64, bool, bool) {
	var decl []protocol.DeclarableCard
	if e.lookup != nil {
		decl = e.lookup.Declarable
	}

	for depth := 0; depth < maxDepth; depth++ {
		if res.Status == ocgcore.StatusEnd {
			simState.Winner = int8(res.Winner)
			simState.WinReason = res.WinReason
			return ScoreBoard(simState, perspective, e.lookup), true, false
		}
		if ctx.Err() != nil {
			return 0, false, false
		}
		if res.Status != ocgcore.StatusAwaiting {
			return 0, false, true
		}

		pr, ok := extractLastPrompt(res.Messages)
		if !ok {
			return 0, false, true
		}
		resps, err := protocol.LegalResponses(pr, decl)
		if err != nil || len(resps) == 0 {
			return 0, false, true
		}
		resps = filterBlockedBattleResponses(pr, resps, simState, blockedAttackers)

		choice := sampleTopKRolloutResponse(pr, resps, simState, e.lookup, rng)

		if err := duel.Respond(choice); err != nil {
			return 0, false, true
		}
		res, err = duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
			return 0, false, true
		}
		_ = simState.ApplyBatch(res.Messages)
	}

	const maxChainGracePlies = 8
	for grace := 0; grace < maxChainGracePlies && res.Status == ocgcore.StatusAwaiting && len(simState.CurrentChain) > 0; grace++ {
		if ctx.Err() != nil {
			return 0, false, false
		}
		pr, ok := extractLastPrompt(res.Messages)
		if !ok {
			return 0, false, true
		}
		resps, err := protocol.LegalResponses(pr, decl)
		if err != nil || len(resps) == 0 {
			return 0, false, true
		}
		resps = filterBlockedBattleResponses(pr, resps, simState, blockedAttackers)

		choice := sampleTopKRolloutResponse(pr, resps, simState, e.lookup, rng)

		if err := duel.Respond(choice); err != nil {
			return 0, false, true
		}
		res, err = duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
			return 0, false, true
		}
		_ = simState.ApplyBatch(res.Messages)
	}

	if res.Status == ocgcore.StatusEnd {
		simState.Winner = int8(res.Winner)
		simState.WinReason = res.WinReason
		return ScoreBoard(simState, perspective, e.lookup), true, false
	}
	if ctx.Err() != nil {
		return 0, false, false
	}
	if res.Status != ocgcore.StatusAwaiting {
		return 0, false, true
	}
	if len(simState.CurrentChain) > 0 {
		return 0, false, false
	}
	if duel != nil {
		_ = simState.SyncFromDuel(duel)
	}
	return ScoreBoard(simState, perspective, e.lookup), true, false
}

func sampleTopKRolloutResponse(prompt protocol.Prompt, responses [][]byte, st *state.BoardState, lookup *CardLookup, rng *rand.Rand) []byte {
	if len(responses) == 0 {
		return nil
	}
	if len(responses) == 1 {
		return responses[0]
	}
	type candidate struct {
		response []byte
		prior    float64
	}
	candidates := make([]candidate, 0, len(responses))
	best := math.Inf(-1)
	for _, response := range responses {
		prior := ScorePromptAction(prompt, response, st, lookup)
		if prior > best {
			best = prior
		}
		candidates = append(candidates, candidate{response: response, prior: prior})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].prior > candidates[j].prior
	})
	// Take guaranteed lethal / lethal-unlocking moves deterministically during rollouts.
	if best >= 16.0 {
		return candidates[0].response
	}
	eligible := candidates[:0]
	for _, option := range candidates {
		if option.prior < best-6.0 || (best > 0 && option.prior < 0) {
			continue
		}
		eligible = append(eligible, option)
		if len(eligible) == 3 {
			break
		}
	}
	if len(eligible) == 0 {
		return candidates[0].response
	}
	if rng == nil {
		return eligible[0].response
	}
	const temperature = 1.5
	weights := make([]float64, len(eligible))
	total := 0.0
	for i, option := range eligible {
		weights[i] = math.Exp((option.prior - eligible[0].prior) / temperature)
		total += weights[i]
	}
	draw := rng.Float64() * total
	for i, weight := range weights {
		draw -= weight
		if draw <= 0 {
			return eligible[i].response
		}
	}
	return eligible[len(eligible)-1].response
}

// CanonicalActionKey maps a prompt + response to a semantic key that stays stable across
// shadow determinizations even when prompt list indices shift.
func CanonicalActionKey(p protocol.Prompt, resp []byte) string {
	return canonicalActionKey(p, resp)
}

// canonicalActionKey maps a prompt + response to a semantic key that stays stable across
// shadow determinizations even when prompt list indices shift.
func canonicalActionKey(p protocol.Prompt, resp []byte) string {
	switch pr := p.(type) {
	case *protocol.SelectIdleCmdPrompt:
		if len(resp) < 4 {
			return "idle:invalid"
		}
		v := binary.LittleEndian.Uint32(resp[:4])
		cmdType := v & 0xffff
		idx := int(v >> 16)
		switch cmdType {
		case 0:
			if idx < len(pr.Summonable) {
				c := pr.Summonable[idx]
				return fmt.Sprintf("idle:0:%d:%d:%d:0", c.Code, c.Location, c.Sequence)
			}
		case 1:
			if idx < len(pr.SpSummonable) {
				c := pr.SpSummonable[idx]
				return fmt.Sprintf("idle:1:%d:%d:%d:0", c.Code, c.Location, c.Sequence)
			}
		case 2:
			if idx < len(pr.Reposable) {
				c := pr.Reposable[idx]
				return fmt.Sprintf("idle:2:%d:%d:%d:0", c.Code, c.Location, c.Sequence)
			}
		case 3:
			if idx < len(pr.MSetable) {
				c := pr.MSetable[idx]
				return fmt.Sprintf("idle:3:%d:%d:%d:0", c.Code, c.Location, c.Sequence)
			}
		case 4:
			if idx < len(pr.SSetable) {
				c := pr.SSetable[idx]
				return fmt.Sprintf("idle:4:%d:%d:%d:0", c.Code, c.Location, c.Sequence)
			}
		case 5:
			if idx < len(pr.Activatables) {
				c := pr.Activatables[idx]
				return fmt.Sprintf("idle:5:%d:%d:%d:%d", c.Code, c.Location, c.Sequence, c.Desc)
			}
		case 6, 7, 8:
			return fmt.Sprintf("idle:%d", cmdType)
		}

	case *protocol.SelectBattleCmdPrompt:
		if len(resp) < 4 {
			return "battle:invalid"
		}
		v := binary.LittleEndian.Uint32(resp[:4])
		cmdType := v & 0xffff
		idx := int(v >> 16)
		switch cmdType {
		case 0:
			if idx < len(pr.Activatables) {
				c := pr.Activatables[idx]
				return fmt.Sprintf("battle:0:%d:%d:%d:%d", c.Code, c.Location, c.Sequence, c.Desc)
			}
		case 1:
			if idx < len(pr.Attackables) {
				c := pr.Attackables[idx]
				return fmt.Sprintf("battle:1:%d:%d:%d", c.Code, c.Location, c.Sequence)
			}
		case 2, 3:
			return fmt.Sprintf("battle:%d", cmdType)
		}

	case *protocol.SelectChainPrompt:
		if len(resp) < 4 {
			return "chain:invalid"
		}
		choice := int32(binary.LittleEndian.Uint32(resp[:4]))
		if choice < 0 {
			return "chain:pass"
		}
		if int(choice) < len(pr.Chains) {
			c := pr.Chains[choice]
			return fmt.Sprintf("chain:%d:%d:%d:%d", c.Code, c.Loc.Location, c.Loc.Sequence, c.Desc)
		}

	case *protocol.SelectCardPrompt:
		if len(resp) == 4 && int32(binary.LittleEndian.Uint32(resp[:4])) == -1 {
			return "card:cancel"
		}
		if len(resp) >= 8 {
			cnt := int(binary.LittleEndian.Uint32(resp[4:8]))
			tokens := make([]string, 0, cnt)
			for i := 0; i < cnt && 8+4*(i+1) <= len(resp); i++ {
				idx := int(binary.LittleEndian.Uint32(resp[8+4*i : 12+4*i]))
				if idx < 0 || idx >= len(pr.Cards) {
					continue
				}
				item := pr.Cards[idx]
				seq := uint32(0)
				if (uint32(item.Loc.Location) & protocol.LocationOnField) != 0 {
					seq = item.Loc.Sequence
				}
				tokens = append(tokens, fmt.Sprintf("%d@%d:%d:%d", item.Code, item.Loc.Controller&0x1, item.Loc.Location, seq))
			}
			sort.Strings(tokens)
			return "card:" + strings.Join(tokens, ",")
		}

	case *protocol.SelectTributePrompt:
		if len(resp) == 4 && int32(binary.LittleEndian.Uint32(resp[:4])) == -1 {
			return "tribute:cancel"
		}
		if len(resp) >= 8 {
			cnt := int(binary.LittleEndian.Uint32(resp[4:8]))
			tokens := make([]string, 0, cnt)
			for i := 0; i < cnt && 8+4*(i+1) <= len(resp); i++ {
				idx := int(binary.LittleEndian.Uint32(resp[8+4*i : 12+4*i]))
				if idx < 0 || idx >= len(pr.Cards) {
					continue
				}
				item := pr.Cards[idx]
				tokens = append(tokens, fmt.Sprintf("%d@%d:%d:%d", item.Code, item.Controller&0x1, item.Location, item.Sequence))
			}
			sort.Strings(tokens)
			return "tribute:" + strings.Join(tokens, ",")
		}

	case *protocol.SelectSumPrompt:
		if len(resp) >= 8 {
			cnt := int(binary.LittleEndian.Uint32(resp[4:8]))
			tokens := make([]string, 0, cnt)
			for i := 0; i < cnt && 8+4*(i+1) <= len(resp); i++ {
				idx := int(binary.LittleEndian.Uint32(resp[8+4*i : 12+4*i]))
				if idx < 0 || idx >= len(pr.SelectCards) {
					continue
				}
				item := pr.SelectCards[idx]
				tokens = append(tokens, fmt.Sprintf("%d@%d:%d", item.Code, item.Loc.Controller&0x1, item.Loc.Location))
			}
			sort.Strings(tokens)
			return "sum:" + strings.Join(tokens, ",")
		}

	case *protocol.SelectUnselectCardPrompt:
		if len(resp) == 4 && int32(binary.LittleEndian.Uint32(resp[:4])) == -1 {
			if pr.Finishable {
				return "unselect:finish"
			}
			return "unselect:cancel"
		}
		if len(resp) >= 8 {
			idx := int(int32(binary.LittleEndian.Uint32(resp[4:8])))
			if idx >= 0 && idx < len(pr.SelectCards) {
				item := pr.SelectCards[idx]
				return fmt.Sprintf("unselect:sel:%d@%d:%d", item.Code, item.Loc.Controller&0x1, item.Loc.Location)
			}
			uIdx := idx - len(pr.SelectCards)
			if uIdx >= 0 && uIdx < len(pr.UnselectCards) {
				item := pr.UnselectCards[uIdx]
				return fmt.Sprintf("unselect:unsel:%d@%d:%d", item.Code, item.Loc.Controller&0x1, item.Loc.Location)
			}
		}

	case *protocol.SelectPositionPrompt:
		if len(resp) >= 4 {
			return fmt.Sprintf("pos:%d", binary.LittleEndian.Uint32(resp[:4]))
		}

	case *protocol.SelectEffectYNPrompt:
		if len(resp) >= 4 {
			return fmt.Sprintf("effyn:%d:%d", pr.Code, int32(binary.LittleEndian.Uint32(resp[:4])))
		}

	case *protocol.SelectYesNoPrompt:
		if len(resp) >= 4 {
			return fmt.Sprintf("yn:%d", int32(binary.LittleEndian.Uint32(resp[:4])))
		}

	case *protocol.SelectOptionPrompt:
		if len(resp) >= 4 {
			idx := int(int32(binary.LittleEndian.Uint32(resp[:4])))
			if idx >= 0 && idx < len(pr.Options) {
				return fmt.Sprintf("opt:%d", pr.Options[idx])
			}
			return fmt.Sprintf("optidx:%d", idx)
		}
	}

	return fmt.Sprintf("raw:%d:%x", p.MsgType(), resp)
}

func extractPrincipalVariation(root *mctsNode, rootPerspective uint8, maxSteps int) []pvStep {
	if root == nil || maxSteps <= 0 {
		return nil
	}
	steps := make([]pvStep, 0, maxSteps)
	for node := root; node != nil && node.player == rootPerspective && node.visits >= 3 && len(steps) < maxSteps; {
		var best *mctsNode
		for _, child := range node.children {
			if child == nil || child.visits == 0 {
				continue
			}
			childTie := child.sumVal/float64(child.visits) + 0.05*child.rawPrior
			bestTie := math.Inf(-1)
			if best != nil {
				bestTie = best.sumVal/float64(best.visits) + 0.05*best.rawPrior
			}
			if best == nil || child.visits > best.visits ||
				(child.visits == best.visits && (childTie > bestTie || (childTie == bestTie && child.key < best.key))) {
				best = child
			}
		}
		if best == nil {
			break
		}
		bestPromptType := best.actionPromptType
		if bestPromptType == 0 {
			bestPromptType = best.promptType
		}
		if bestPromptType == protocol.MsgSelectIdleCmd {
			steps = append(steps, pvStep{
				actionKey:         best.key,
				expectedStateHash: best.expectedStateHash,
				node:              best,
			})
		}
		node = best
	}
	return steps
}

func treeStats(root *mctsNode) (maxVisitedDepth int, totalNodes int, nonZeroInFlight int) {
	if root == nil {
		return 0, 0, 0
	}
	var walk func(n *mctsNode, depth int)
	walk = func(n *mctsNode, depth int) {
		totalNodes++
		if n.inFlight != 0 {
			nonZeroInFlight++
		}
		if n.visits > 0 && depth > maxVisitedDepth {
			maxVisitedDepth = depth
		}
		for _, ch := range n.children {
			walk(ch, depth+1)
		}
	}
	walk(root, 0)
	return maxVisitedDepth, totalNodes, nonZeroInFlight
}

func extractLastPrompt(messages []byte) (protocol.Prompt, bool) {
	frames, err := protocol.SplitCoreBatch(messages)
	if err != nil {
		return nil, false
	}
	for i := len(frames) - 1; i >= 0; i-- {
		if protocol.IsPromptMsgType(frames[i].Type) {
			pr, err := protocol.ParsePrompt(frames[i])
			if err != nil {
				return nil, false
			}
			return pr, true
		}
	}
	return nil, false
}

// matchShadowIdleResponse maps a legal SelectIdleCmd response from the live duel onto the
// corresponding legal response in the reconstructed shadow duel by (cmdType, Code, Location, Sequence, Desc).
func matchShadowIdleResponse(
	livePrompt *protocol.SelectIdleCmdPrompt,
	liveResp []byte,
	shadowPrompt *protocol.SelectIdleCmdPrompt,
	swap uint8,
) ([]byte, bool) {
	if livePrompt == nil || shadowPrompt == nil || len(liveResp) < 4 {
		return nil, false
	}
	v := binary.LittleEndian.Uint32(liveResp[:4])
	cmdType := uint16(v & 0xffff)
	idx := int(v >> 16)

	matchIdleList := func(target protocol.IdleCard, list []protocol.IdleCard) (int, bool) {
		wantCon := (target.Controller & 0x1) ^ (swap & 0x1)
		for i, c := range list {
			if c.Code == target.Code && c.Location == target.Location && (c.Controller&0x1) == wantCon && c.Sequence == target.Sequence {
				return i, true
			}
		}
		for i, c := range list {
			if c.Code == target.Code && c.Location == target.Location && (c.Controller&0x1) == wantCon {
				return i, true
			}
		}
		return -1, false
	}

	matchActList := func(target protocol.ActivatableCard, list []protocol.ActivatableCard) (int, bool) {
		wantCon := (target.Controller & 0x1) ^ (swap & 0x1)
		for i, c := range list {
			if c.Code == target.Code && c.Location == target.Location && (c.Controller&0x1) == wantCon && c.Sequence == target.Sequence && c.Desc == target.Desc {
				return i, true
			}
		}
		for i, c := range list {
			if c.Code == target.Code && c.Location == target.Location && (c.Controller&0x1) == wantCon && c.Desc == target.Desc {
				return i, true
			}
		}
		for i, c := range list {
			if c.Code == target.Code && c.Location == target.Location && (c.Controller&0x1) == wantCon && c.Sequence == target.Sequence {
				return i, true
			}
		}
		for i, c := range list {
			if c.Code == target.Code && c.Location == target.Location && (c.Controller&0x1) == wantCon {
				return i, true
			}
		}
		return -1, false
	}

	switch cmdType {
	case 0: // Normal Summon
		if idx < len(livePrompt.Summonable) {
			if sIdx, ok := matchIdleList(livePrompt.Summonable[idx], shadowPrompt.Summonable); ok {
				return protocol.EncodeCmdResponse(0, uint16(sIdx)), true
			}
		}
	case 1: // Special Summon
		if idx < len(livePrompt.SpSummonable) {
			if sIdx, ok := matchIdleList(livePrompt.SpSummonable[idx], shadowPrompt.SpSummonable); ok {
				return protocol.EncodeCmdResponse(1, uint16(sIdx)), true
			}
		}
	case 2: // Reposition
		if idx < len(livePrompt.Reposable) {
			if sIdx, ok := matchIdleList(livePrompt.Reposable[idx], shadowPrompt.Reposable); ok {
				return protocol.EncodeCmdResponse(2, uint16(sIdx)), true
			}
		}
	case 3: // Monster Set
		if idx < len(livePrompt.MSetable) {
			if sIdx, ok := matchIdleList(livePrompt.MSetable[idx], shadowPrompt.MSetable); ok {
				return protocol.EncodeCmdResponse(3, uint16(sIdx)), true
			}
		}
	case 4: // Spell/Trap Set
		if idx < len(livePrompt.SSetable) {
			if sIdx, ok := matchIdleList(livePrompt.SSetable[idx], shadowPrompt.SSetable); ok {
				return protocol.EncodeCmdResponse(4, uint16(sIdx)), true
			}
		}
	case 5: // Activate
		if idx < len(livePrompt.Activatables) {
			if sIdx, ok := matchActList(livePrompt.Activatables[idx], shadowPrompt.Activatables); ok {
				return protocol.EncodeCmdResponse(5, uint16(sIdx)), true
			}
		}
	case 6: // To Battle Phase
		if shadowPrompt.CanBP {
			return protocol.EncodeCmdResponse(6, 0), true
		}
	case 7: // To End Phase
		if shadowPrompt.CanEP {
			return protocol.EncodeCmdResponse(7, 0), true
		}
	case 8: // Shuffle Hand
		if shadowPrompt.CanShuffle {
			return protocol.EncodeCmdResponse(8, 0), true
		}
	}
	return nil, false
}

// matchShadowBattleResponse maps a legal SelectBattleCmd response from the live duel onto the
// corresponding legal response in the reconstructed shadow duel by (cmdType, Code, Location, Sequence, Desc).
func matchShadowBattleResponse(
	livePrompt *protocol.SelectBattleCmdPrompt,
	liveResp []byte,
	shadowPrompt *protocol.SelectBattleCmdPrompt,
	swap uint8,
) ([]byte, bool) {
	if livePrompt == nil || shadowPrompt == nil || len(liveResp) < 4 {
		return nil, false
	}
	v := binary.LittleEndian.Uint32(liveResp[:4])
	cmdType := uint16(v & 0xffff)
	idx := int(v >> 16)

	matchActList := func(target protocol.ActivatableCard, list []protocol.ActivatableCard) (int, bool) {
		wantCon := (target.Controller & 0x1) ^ (swap & 0x1)
		for i, c := range list {
			if c.Code == target.Code && c.Location == target.Location && (c.Controller&0x1) == wantCon && c.Sequence == target.Sequence && c.Desc == target.Desc {
				return i, true
			}
		}
		for i, c := range list {
			if c.Code == target.Code && c.Location == target.Location && (c.Controller&0x1) == wantCon && c.Desc == target.Desc {
				return i, true
			}
		}
		for i, c := range list {
			if c.Code == target.Code && c.Location == target.Location && (c.Controller&0x1) == wantCon && c.Sequence == target.Sequence {
				return i, true
			}
		}
		for i, c := range list {
			if c.Code == target.Code && c.Location == target.Location && (c.Controller&0x1) == wantCon {
				return i, true
			}
		}
		return -1, false
	}

	matchAttackList := func(target protocol.AttackableCard, list []protocol.AttackableCard) (int, bool) {
		wantCon := (target.Controller & 0x1) ^ (swap & 0x1)
		for i, c := range list {
			if c.Code == target.Code && c.Location == target.Location && (c.Controller&0x1) == wantCon && c.Sequence == target.Sequence {
				return i, true
			}
		}
		for i, c := range list {
			if c.Code == target.Code && c.Location == target.Location && (c.Controller&0x1) == wantCon {
				return i, true
			}
		}
		return -1, false
	}

	switch cmdType {
	case 0: // Activate battle effect
		if idx < len(livePrompt.Activatables) {
			if sIdx, ok := matchActList(livePrompt.Activatables[idx], shadowPrompt.Activatables); ok {
				return protocol.EncodeCmdResponse(0, uint16(sIdx)), true
			}
		}
	case 1: // Declare attack
		if idx < len(livePrompt.Attackables) {
			if sIdx, ok := matchAttackList(livePrompt.Attackables[idx], shadowPrompt.Attackables); ok {
				return protocol.EncodeCmdResponse(1, uint16(sIdx)), true
			}
		}
	case 2: // To Main Phase 2
		if shadowPrompt.CanM2 {
			return protocol.EncodeCmdResponse(2, 0), true
		}
	case 3: // To End Phase
		if shadowPrompt.CanEP {
			return protocol.EncodeCmdResponse(3, 0), true
		}
	}
	return nil, false
}

var inferenceGenericStaples = map[uint32]bool{
	23434538: true, // Maxx "C"
	14558127: true, // Ash Blossom & Joyous Spring
	42141493: true, // Mulcharmy Fuwalos
	10045474: true, // Infinite Impermanence
	97268402: true, // Effect Veiler
	65681983: true, // Crossout Designator
	24224830: true, // Called by the Grave
	94145021: true, // Droll & Lock Bird
	27204311: true, // Nibiru, the Primal Being
	40366667: true, // Dominus Impulse
	97045737: true, // Dominus Purge
	24299458: true, // Forbidden Droplet
	25311006: true, // Triple Tactics Talent
	59438930: true, // Ghost Ogre & Snow Rabbit
	73642296: true, // Ghost Belle & Haunted Mansion
	84192580: true, // Mulcharmy Purulia
	18144506: true, // Harpie's Feather Duster
	14532163: true, // Lightning Storm
	8267140:  true, // Cosmic Cyclone
	48130397: true, // Super Polymerization
	41420027: true, // Solemn Judgment
	40605147: true, // Solemn Strike
	54693926: true, // Dark Ruler No More
	15693423: true, // Evenly Matched
	35480699: true, // Book of Eclipse
	14087893: true, // Book of Moon
	29301450: true, // S:P Little Knight
	65741786: true, // I:P Masquerena
	93039339: true, // Super Starslayer TY-PHON
	2857636:  true, // Knightmare Phoenix
	38342335: true, // Knightmare Unicorn
	86066372: true, // Accesscode Talker
}

// InferOpponentArchetype inspects all revealed opponent cards in st (Hand, MZone, SZone, Grave,
// Removed, Extra) and matches non-staple cards + Setcodes against liveCtx.OppDeckProfiles.
// When a confident match is found (>= 2 matching archetype cards, >= 1 unique signature card,
// or >= 1 direct card + >= 2 overlapping archetype setcode cards), it returns the archetype name
// and the inferred remaining Main Deck pool (with already-revealed copies subtracted).
func InferOpponentArchetype(
	st *state.BoardState,
	opp uint8,
	liveCtx *LiveContext,
	lookup *CardLookup,
) (string, []uint32) {
	if st == nil || liveCtx == nil || len(liveCtx.OppDeckProfiles) == 0 {
		return "", nil
	}
	oppP := opp & 0x1
	ps := &st.Players[oppP]

	revealedCounts := make(map[uint32]int)
	addRevealed := func(code uint32) {
		if code != 0 {
			revealedCounts[code]++
		}
	}
	for _, c := range ps.Hand {
		addRevealed(c.Code)
	}
	for _, c := range ps.MZone {
		if c != nil {
			addRevealed(c.Code)
		}
	}
	for _, c := range ps.SZone {
		if c != nil {
			addRevealed(c.Code)
		}
	}
	for _, c := range ps.Grave {
		addRevealed(c.Code)
	}
	for _, c := range ps.Removed {
		addRevealed(c.Code)
	}
	for _, c := range ps.Extra {
		addRevealed(c.Code)
	}
	if len(revealedCounts) == 0 {
		return "", nil
	}

	nonStapleRevealed := make([]uint32, 0, len(revealedCounts))
	revealedSetcodes := make(map[uint16]int)
	for code := range revealedCounts {
		if inferenceGenericStaples[code] {
			continue
		}
		nonStapleRevealed = append(nonStapleRevealed, code)
		if lookup != nil {
			if cd := lookup.Get(code); cd != nil {
				for _, sc := range cd.Setcodes {
					if sc != 0 {
						revealedSetcodes[sc]++
						if base := sc & 0x0fff; base != 0 {
							revealedSetcodes[base]++
						}
					}
				}
			}
		}
	}
	if len(nonStapleRevealed) == 0 {
		return "", nil
	}

	// Count how many profiles contain each non-staple card to identify unique signature cards.
	cardProfileFreq := make(map[uint32]int)
	archNames := make([]string, 0, len(liveCtx.OppDeckProfiles))
	for name, cards := range liveCtx.OppDeckProfiles {
		archNames = append(archNames, name)
		seenInProf := make(map[uint32]bool, len(cards))
		for _, c := range cards {
			if c == 0 || inferenceGenericStaples[c] || seenInProf[c] {
				continue
			}
			seenInProf[c] = true
			cardProfileFreq[c]++
		}
	}
	sort.Strings(archNames)

	bestArch := ""
	bestScore := 0.0
	for _, name := range archNames {
		profCards := liveCtx.OppDeckProfiles[name]
		profSet := make(map[uint32]bool, len(profCards))
		profSetcodes := make(map[uint16]bool)
		for _, c := range profCards {
			if c == 0 {
				continue
			}
			profSet[c] = true
			if lookup != nil && !inferenceGenericStaples[c] {
				if cd := lookup.Get(c); cd != nil {
					for _, sc := range cd.Setcodes {
						if sc != 0 {
							profSetcodes[sc] = true
							if base := sc & 0x0fff; base != 0 {
								profSetcodes[base] = true
							}
						}
					}
				}
			}
		}

		directMatches := 0
		uniqueSigMatches := 0
		setcodeMatches := 0
		for _, rev := range nonStapleRevealed {
			if profSet[rev] {
				directMatches++
				if cardProfileFreq[rev] <= 2 {
					uniqueSigMatches++
				}
			} else if lookup != nil {
				if cd := lookup.Get(rev); cd != nil {
					matchedSC := false
					for _, sc := range cd.Setcodes {
						if sc != 0 && (profSetcodes[sc] || profSetcodes[sc&0x0fff]) {
							matchedSC = true
							break
						}
					}
					if matchedSC {
						setcodeMatches++
					}
				}
			}
		}

		confident := directMatches >= 2 || uniqueSigMatches >= 1 || (directMatches >= 1 && setcodeMatches >= 1) || setcodeMatches >= 2
		if !confident {
			continue
		}
		sc := float64(directMatches)*3.0 + float64(uniqueSigMatches)*2.5 + float64(setcodeMatches)*1.5
		if sc > bestScore {
			bestScore = sc
			bestArch = name
		}
	}
	if bestArch == "" {
		return "", nil
	}

	// Build remaining opponent Main Deck pool from the matched profile minus already-revealed copies.
	const extraMask = protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink
	remRevealed := make(map[uint32]int, len(revealedCounts))
	for k, v := range revealedCounts {
		remRevealed[k] = v
	}
	profCards := liveCtx.OppDeckProfiles[bestArch]
	remaining := make([]uint32, 0, len(profCards))
	for _, code := range profCards {
		if code == 0 {
			continue
		}
		if lookup != nil {
			if cd := lookup.Get(code); cd != nil && (cd.Type&extraMask) != 0 {
				continue
			}
		}
		if remRevealed[code] > 0 {
			remRevealed[code]--
			continue
		}
		remaining = append(remaining, code)
	}
	return bestArch, remaining
}

func (e *Engine) buildShadowStateConfig(
	st *state.BoardState,
	me uint8,
	swap uint8,
	canBP bool,
	liveCtx *LiveContext,
	oppPool []uint32,
	rng *rand.Rand,
) ocgcore.StateConfig {
	return e.buildShadowStateConfigWithInferred(st, me, swap, canBP, liveCtx, oppPool, nil, false, rng)
}

func (e *Engine) buildShadowStateConfigWithInferred(
	st *state.BoardState,
	me uint8,
	swap uint8,
	canBP bool,
	liveCtx *LiveContext,
	oppPool []uint32,
	preInferredMain []uint32,
	hasPreInferred bool,
	rng *rand.Rand,
) ocgcore.StateConfig {
	flags := protocol.DuelModeMR5
	if canBP {
		flags |= protocol.DuelAttackFirstTurn
	}

	var lp [2]uint32
	for sp := uint8(0); sp < 2; sp++ {
		liveP := sp ^ swap
		v := st.Players[liveP].LP
		if v <= 0 {
			v = 1
		}
		lp[sp] = uint32(v)
	}

	var seed [4]uint64
	for i := 0; i < 4; i++ {
		seed[i] = rng.Uint64()
		if seed[i] == 0 {
			seed[i] = uint64(i + 1)
		}
	}

	sampleFrom := func(pool []uint32, fallback uint32) uint32 {
		if len(pool) == 0 {
			return fallback
		}
		return pool[rng.Intn(len(pool))]
	}

	monPool := e.oppMonsterPool
	if len(monPool) == 0 {
		monPool = oppPool
	}
	stPool := e.oppSTPool
	if len(stPool) == 0 {
		stPool = oppPool
	}

	// Infer opponent archetype from revealed cards and prepare shuffled determinization pools.
	oppLive := 1 - (me & 0x1)
	inferredMain := preInferredMain
	if !hasPreInferred {
		_, inferredMain = InferOpponentArchetype(st, oppLive, liveCtx, e.lookup)
	}
	var inferredDeck, inferredMon, inferredST []uint32
	if len(inferredMain) > 0 {
		inferredDeck = make([]uint32, len(inferredMain))
		copy(inferredDeck, inferredMain)
		rng.Shuffle(len(inferredDeck), func(i, j int) { inferredDeck[i], inferredDeck[j] = inferredDeck[j], inferredDeck[i] })
		if e.lookup != nil {
			for _, code := range inferredDeck {
				if cd := e.lookup.Get(code); cd != nil {
					if (cd.Type & protocol.TypeMonster) != 0 {
						inferredMon = append(inferredMon, code)
					} else if (cd.Type & (protocol.TypeSpell | protocol.TypeTrap)) != 0 {
						inferredST = append(inferredST, code)
					}
				}
			}
		}
	}
	// Pin any known opponent hand codes into hidden slots without duplicating already-visible hand cards.
	visibleOppHand := make(map[uint32]int)
	hiddenOppSlots := 0
	for _, h := range st.Players[oppLive].Hand {
		if h.Code != 0 {
			visibleOppHand[h.Code]++
		} else {
			hiddenOppSlots++
		}
	}
	pinnedHand := make([]uint32, 0, hiddenOppSlots)
	if hiddenOppSlots > 0 {
		for _, code := range st.OppKnownHand[oppLive] {
			if code == 0 {
				continue
			}
			if visibleOppHand[code] > 0 {
				visibleOppHand[code]--
				continue
			}
			pinnedHand = append(pinnedHand, code)
			if len(pinnedHand) >= hiddenOppSlots {
				break
			}
		}
	}
	if len(pinnedHand) > 0 {
		for _, code := range pinnedHand {
			for i, c := range inferredDeck {
				if c == code {
					inferredDeck = append(inferredDeck[:i], inferredDeck[i+1:]...)
					break
				}
			}
		}
	}
	oppFallback := oppPool
	if len(pinnedHand) > 0 && len(oppPool) > 0 {
		cp := append([]uint32(nil), oppPool...)
		for _, code := range pinnedHand {
			for i, c := range cp {
				if c == code {
					cp = append(cp[:i], cp[i+1:]...)
					break
				}
			}
		}
		oppFallback = cp
	}

	drawFromInferred := func(pool *[]uint32, fallback []uint32, def uint32) uint32 {
		if pool != nil && len(*pool) > 0 {
			c := (*pool)[0]
			*pool = (*pool)[1:]
			return c
		}
		return sampleFrom(fallback, def)
	}

	cards := make([]ocgcore.PlacedCard, 0, 110)

	for liveP := uint8(0); liveP < 2; liveP++ {
		sp := liveP ^ swap
		ps := &st.Players[liveP]
		isOpp := liveP == oppLive

		// 1. Hand
		pinnedIdx := 0
		for _, h := range ps.Hand {
			code := h.Code
			if code == 0 {
				if isOpp && pinnedIdx < len(pinnedHand) {
					code = pinnedHand[pinnedIdx]
					pinnedIdx++
				} else if isOpp {
					code = drawFromInferred(&inferredDeck, oppFallback, 423705)
				} else {
					code = sampleFrom(oppPool, 423705)
				}
			}
			cards = append(cards, ocgcore.PlacedCard{
				Code:  code,
				Owner: sp,
				Con:   sp,
				Loc:   protocol.LocationHand,
				Seq:   0,
				Pos:   protocol.PosFaceDown,
			})
		}

		// 2. Monster Zone (0..6)
		for seq, m := range ps.MZone {
			if m == nil {
				continue
			}
			code := m.Code
			pos := m.Position
			if code == 0 {
				if isOpp && len(inferredMon) > 0 {
					code = drawFromInferred(&inferredMon, monPool, 423705)
				} else {
					code = sampleFrom(monPool, 423705)
				}
				if pos == 0 {
					pos = protocol.PosFaceDownDefense
				}
			} else if pos == 0 {
				pos = protocol.PosFaceUpAttack
			}
			cards = append(cards, ocgcore.PlacedCard{
				Code:  code,
				Owner: sp,
				Con:   sp,
				Loc:   protocol.LocationMZone,
				Seq:   uint32(seq),
				Pos:   pos,
			})
		}

		// 3. Spell/Trap Zone (0..7)
		for seq, s := range ps.SZone {
			if s == nil {
				continue
			}
			code := s.Code
			pos := s.Position
			if code == 0 {
				if isOpp && len(inferredST) > 0 {
					code = drawFromInferred(&inferredST, stPool, 82732705)
				} else {
					code = sampleFrom(stPool, 82732705)
				}
				if pos == 0 {
					pos = protocol.PosFaceDown
				}
			} else if pos == 0 {
				pos = protocol.PosFaceUp
			}
			cards = append(cards, ocgcore.PlacedCard{
				Code:  code,
				Owner: sp,
				Con:   sp,
				Loc:   protocol.LocationSZone,
				Seq:   uint32(seq),
				Pos:   pos,
			})
		}

		// 4. Graveyard
		for _, g := range ps.Grave {
			if g.Code == 0 {
				continue
			}
			cards = append(cards, ocgcore.PlacedCard{
				Code:  g.Code,
				Owner: sp,
				Con:   sp,
				Loc:   protocol.LocationGrave,
				Seq:   0,
				Pos:   protocol.PosFaceUp,
			})
		}

		// 5. Banished / Removed
		for _, r := range ps.Removed {
			code := r.Code
			pos := r.Position
			if code == 0 {
				code = sampleFrom(oppPool, 423705)
				if pos == 0 {
					pos = protocol.PosFaceDown
				}
			} else if pos == 0 {
				pos = protocol.PosFaceUp
			}
			cards = append(cards, ocgcore.PlacedCard{
				Code:  code,
				Owner: sp,
				Con:   sp,
				Loc:   protocol.LocationRemoved,
				Seq:   0,
				Pos:   pos,
			})
		}

		// 6. Main Deck (determinized unseen cards)
		if liveP == me && liveCtx != nil && len(liveCtx.SelfMainDeck) > 0 {
			rem := st.DeterminizeRemainingDeck(me, liveCtx.SelfMainDeck, rng)
			if ps.DeckCount == 0 && st.Turn > 0 {
				rem = nil
			} else if ps.DeckCount > 0 && len(rem) > ps.DeckCount {
				rem = rem[:ps.DeckCount]
			}
			for _, code := range rem {
				if code == 0 {
					continue
				}
				cards = append(cards, ocgcore.PlacedCard{
					Code:  code,
					Owner: sp,
					Con:   sp,
					Loc:   protocol.LocationDeck,
					Seq:   0,
					Pos:   protocol.PosFaceDownDefense,
				})
			}
		} else {
			deckN := ps.DeckCount
			if deckN < 0 || (deckN == 0 && st.Turn == 0) {
				deckN = 20
			}
			if deckN > 40 {
				deckN = 40
			}
			for i := 0; i < deckN; i++ {
				code := sampleFrom(oppFallback, 423705)
				if isOpp {
					code = drawFromInferred(&inferredDeck, oppFallback, 423705)
				}
				cards = append(cards, ocgcore.PlacedCard{
					Code:  code,
					Owner: sp,
					Con:   sp,
					Loc:   protocol.LocationDeck,
					Seq:   0,
					Pos:   protocol.PosFaceDownDefense,
				})
			}
		}

		// 7. Extra Deck
		knownExtra := 0
		for _, ex := range ps.Extra {
			if ex.Code != 0 {
				knownExtra++
			}
		}
		if knownExtra > 0 {
			for _, ex := range ps.Extra {
				if ex.Code == 0 {
					continue
				}
				pos := ex.Position
				if pos == 0 {
					pos = protocol.PosFaceDownDefense
				}
				cards = append(cards, ocgcore.PlacedCard{
					Code:  ex.Code,
					Owner: sp,
					Con:   sp,
					Loc:   protocol.LocationExtra,
					Seq:   0,
					Pos:   pos,
				})
			}
		} else if liveP == me && liveCtx != nil && len(liveCtx.SelfExtraDeck) > 0 {
			remExtra := determinizeRemainingExtra(ps, liveCtx.SelfExtraDeck)
			for _, code := range remExtra {
				if code == 0 {
					continue
				}
				cards = append(cards, ocgcore.PlacedCard{
					Code:  code,
					Owner: sp,
					Con:   sp,
					Loc:   protocol.LocationExtra,
					Seq:   0,
					Pos:   protocol.PosFaceDownDefense,
				})
			}
		}
	}

	return ocgcore.StateConfig{
		Seed:       seed,
		Flags:      flags,
		LP:         lp,
		TurnPlayer: 0,
		Cards:      cards,
	}
}

func determinizeRemainingExtra(ps *state.PlayerState, fullExtra []uint32) []uint32 {
	counts := make(map[uint32]int, len(fullExtra))
	for _, code := range fullExtra {
		counts[code]++
	}
	consume := func(code uint32) {
		if code != 0 && counts[code] > 0 {
			counts[code]--
		}
	}
	for _, m := range ps.MZone {
		if m != nil {
			consume(m.Code)
		}
	}
	for _, g := range ps.Grave {
		consume(g.Code)
	}
	for _, r := range ps.Removed {
		consume(r.Code)
	}
	rem := make([]uint32, 0, len(fullExtra))
	for _, code := range fullExtra {
		if counts[code] > 0 {
			rem = append(rem, code)
			counts[code]--
		}
	}
	return rem
}

func buildOppFallbackPools(lookup *CardLookup) (all []uint32, monsters []uint32, st []uint32) {
	stapleMonsters := []uint32{
		423705,   // Gearfried the Iron Knight
		1362589,  // Photon Crusher
		1557341,  // Rose, Warrior of Revenge
		63977008, // Junk Synchron
		14558127, // Ash Blossom & Joyous Spring
		97268402, // Effect Veiler
		59438930, // Ghost Ogre & Snow Rabbit
	}
	stapleST := []uint32{
		32807846, // Reinforcement of the Army
		83764718, // Monster Reborn
		12580477, // Raigeki
		18144506, // Harpie's Feather Duster
		53129443, // Dark Hole
		8267140,  // Cosmic Cyclone
		10045474, // Infinite Impermanence
		82732705, // Skill Drain
		44095762, // Mirror Force
		53582587, // Torrential Tribute
		94192409, // Compulsory Evacuation Device
	}

	if lookup == nil || len(lookup.Cards) == 0 {
		all = append(all, stapleMonsters...)
		all = append(all, stapleST...)
		return all, stapleMonsters, stapleST
	}

	// Prefer well-known generic OCG/TCG staples present in lookup so opponent determinizations
	// stay realistic and never pull unscripted/Rush/Anime cards into rollouts.
	var monIDs, stIDs []uint32
	for _, id := range stapleMonsters {
		if lookup.Get(id) != nil {
			monIDs = append(monIDs, id)
		}
	}
	for _, id := range stapleST {
		if lookup.Get(id) != nil {
			stIDs = append(stIDs, id)
		}
	}

	// Supplement from lookup.Cards if custom/synthetic lookup did not include the standard staples.
	if len(monIDs) == 0 || len(stIDs) == 0 {
		const extraOrSpecial = protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink |
			protocol.TypeToken | protocol.TypeRitual | protocol.TypePendulum | protocol.TypeSpSummon
		var extraMon, extraST []uint32
		for id, cd := range lookup.Cards {
			if cd == nil || cd.Alias != 0 || (cd.Type&extraOrSpecial) != 0 {
				continue
			}
			// Restrict to standard OCG/TCG cards when OT is populated.
			if cd.OT != 0 && (cd.OT&0x3) == 0 {
				continue
			}
			if len(monIDs) == 0 && (cd.Type&protocol.TypeMonster) != 0 && (cd.Type&protocol.TypeNormal) != 0 && cd.Level >= 1 && cd.Level <= 4 {
				extraMon = append(extraMon, id)
			} else if len(stIDs) == 0 && (cd.Type&(protocol.TypeSpell|protocol.TypeTrap)) != 0 && cd.RoleMask != 0 {
				extraST = append(extraST, id)
			}
		}
		sort.Slice(extraMon, func(i, j int) bool { return extraMon[i] < extraMon[j] })
		sort.Slice(extraST, func(i, j int) bool { return extraST[i] < extraST[j] })
		if len(extraMon) > 16 {
			extraMon = extraMon[:16]
		}
		if len(extraST) > 16 {
			extraST = extraST[:16]
		}
		monIDs = append(monIDs, extraMon...)
		stIDs = append(stIDs, extraST...)
	}

	if len(monIDs) == 0 {
		monIDs = stapleMonsters
	}
	if len(stIDs) == 0 {
		stIDs = stapleST
	}
	all = make([]uint32, 0, len(monIDs)+len(stIDs))
	all = append(all, monIDs...)
	all = append(all, stIDs...)
	return all, monIDs, stIDs
}

func softmaxPriors(cands []scoredAction) []float64 {
	priors := make([]float64, len(cands))
	if len(cands) == 0 {
		return priors
	}
	maxP := cands[0].prior
	for _, c := range cands[1:] {
		if c.prior > maxP {
			maxP = c.prior
		}
	}
	sum := 0.0
	for i, c := range cands {
		v := math.Exp((c.prior - maxP) / 3.0)
		priors[i] = v
		sum += v
	}
	if sum == 0 {
		u := 1.0 / float64(len(cands))
		for i := range priors {
			priors[i] = u
		}
		return priors
	}
	for i := range priors {
		priors[i] /= sum
	}
	return priors
}

// String summary helper for logging.
func (r SearchResult) String() string {
	return fmt.Sprintf("sims=%d depth=%d score=%.2f elapsed=%s", r.Simulations, r.MaxDepth, r.Score, r.Elapsed.Round(time.Millisecond))
}

// FormatCandidates formats the top alternative ISMCTS root moves with their EV delta and visit share.
func (r SearchResult) FormatCandidates(maxAlts int) string {
	if len(r.Candidates) <= 1 || maxAlts <= 0 {
		return ""
	}
	var parts []string
	for _, c := range r.Candidates {
		if c.Chosen {
			continue
		}
		tag := ""
		if math.Abs(c.EVDelta) <= 0.15 {
			tag = " [miai]"
		}
		parts = append(parts, fmt.Sprintf("%s (%+.2f, %.0f%%)%s", c.Key, c.EVDelta, c.VisitShare*100, tag))
		if len(parts) >= maxAlts {
			break
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "alts: " + strings.Join(parts, " | ")
}

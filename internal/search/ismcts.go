package search

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// Config controls the time-budgeted parallel ISMCTS / heuristic search engine.
type Config struct {
	ThinkBudget             time.Duration
	MaxRolloutDepth         int
	MaxTreeDepth            int
	MaxBranching            int
	ExplorationC            float64
	MaxCandidates           int
	MaxWorkers              int
	PWConstant              float64 // Progressive widening constant W in floor(W * (N+1)^B); 0 uses default (2.5), <0 disables.
	PWExponent              float64 // Progressive widening exponent B in floor(W * (N+1)^B); 0 uses default (0.5), <0 disables.
	BeamWidth               int     // Main Phase combo beam search width; 0 uses default (3), <0 disables.
	SmoothUCTGamma          float64 // Smooth-UCT average-strategy mixing floor gamma; 0 uses default (0.15), <0 disables.
	SmoothUCTD              float64 // Smooth-UCT decay rate d; 0 uses default (0.35).
	GRAVERefThreshold       int     // GRAVE ancestor visit threshold; 0 uses default (16).
	RHEAGenerations         int     // Main Phase RHEA generations; 0 uses default (6), <0 disables.
	RHEAPopulation          int     // Main Phase RHEA population size; 0 uses default (8).
	RHEAMaxDepth            int     // Main Phase RHEA turn-horizon depth; 0 uses default (10).
	DisableMOISMCTS         bool    // Disable Multi-Observer ISMCTS opponent information-set table.
	DisableLGRF             bool    // Disable Last-Good-Reply with Forgetting.
	DisableGRAVE            bool    // Disable Generalized RAVE (GRAVE) blending.
	DisableRHEA             bool    // Disable Rolling Horizon Evolutionary Algorithm Main Phase search.
	DisableBeliefTracking   bool    // Disable Bayesian pass-window belief tracking & weighted determinizations.
	UseGumbelRoot           bool    // Enable Paired-World Gumbel-Top-k Sequential Halving at root.
	DisableGumbelRoot       bool    // Explicitly disable Gumbel root even if search_config.json enables it.
	GumbelTopK              int     // Root Gumbel top-k candidate count (0 uses default 8).
	GumbelCVisit            float64 // Gumbel sigma(q) visit offset (0 uses default 50.0).
	GumbelCScale            float64 // Gumbel sigma(q) scale factor (0 uses default 1.0).
	GumbelNoiseScale        float64 // Gumbel noise multiplier tau (0 uses default 0.25; <0 disables noise deterministically).
	SharedWorldParticles    int     // Shared opponent-hand determinizations K for common-random-numbers pairing (0 uses default 8).
	DisableNegativeBeliefV2 bool    // Disable Phase 2 v2 negative-evidence likelihoods, draw recovery, and particle pool.
	DisableSubtreeCache     bool    // Disable Phase 3 intra-turn TurnTreeCache subtree reuse.
	DisableRolloutMacro     bool    // Disable Phase 3 rollout micro-prompt macro-collapse.
	GBDTBlend               float64 // Phase 4 GBDT leaf evaluator blend alpha in (0,1]; 0 uses default, <0 disables GBDT.
	Seed                    uint64
	RetainLastTree          bool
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
	SelfMainDeck      []uint32
	SelfExtraDeck     []uint32
	OppFallbackPool   []uint32            // Optional generic Main Deck pool for unseen opponent cards; auto-built from CardLookup if empty.
	OppDeckProfiles   map[string][]uint32 // Optional archetype -> Main Deck card profile for opponent archetype inference.
	OppMatchSeenCards []uint32            // Opponent cards revealed in earlier games of the current Bo3 match.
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
	resolution      *resolutionWindow
	planTurn        int
	planOppActivity int
	prevRoot        *mctsNode
	prevTurn        int
	prevChosenKey   string
	comboPrefixTurn int
	comboPrefixKeys []string
	rheaShiftTurn   int
	rheaShiftBuf    []string
	histMu          sync.Mutex
	histTurn        int
	histStats       map[string]histEntry
	ngramStats      map[string]histEntry
	moTable         *moObserverTable
	lgr             *lgrTable
	belief          *BeliefTracker
	treeCache       *TurnTreeCache
}

type pvStep struct {
	promptType        uint8
	actionKey         string
	expectedStateHash uint64
	node              *mctsNode
}

// isPlannableSubPrompt reports whether msgType is a self-owned resolution sub-prompt
// whose winning ISMCTS choice (e.g. search target, material pick, effect option, battle position)
// should be carried from the principal variation into the live duel instead of falling back to 0-ply priors.
func isPlannableSubPrompt(msgType uint8) bool {
	switch msgType {
	case protocol.MsgSelectCard,
		protocol.MsgSelectTribute,
		protocol.MsgSelectOption,
		protocol.MsgSelectPosition,
		protocol.MsgSelectEffectYN,
		protocol.MsgSelectYesNo,
		protocol.MsgSelectUnselectCard,
		protocol.MsgSelectSum:
		return true
	default:
		return false
	}
}

type histEntry struct {
	visits   int
	sumNormQ float64
}

type ttKey struct {
	stateHash  uint64
	player     uint8
	promptType uint8
	actionKey  string
}

type ttEntry struct {
	visits     int
	sumVal     float64
	sumNormVal float64
}

const (
	maxTTEntries    = 8192
	maxNgramEntries = 4096
)

type searchTT struct {
	entries map[ttKey]ttEntry
}

func newSearchTT() *searchTT {
	return &searchTT{entries: make(map[ttKey]ttEntry, 256)}
}

func (t *searchTT) lookup(stateHash uint64, player, promptType uint8, actionKey string) (int, float64) {
	if t == nil || stateHash == 0 || actionKey == "" {
		return 0, 0
	}
	e := t.entries[ttKey{stateHash: stateHash, player: player, promptType: promptType, actionKey: actionKey}]
	return e.visits, e.sumVal
}

func (t *searchTT) lookupNorm(stateHash uint64, player, promptType uint8, actionKey string) (int, float64) {
	if t == nil || stateHash == 0 || actionKey == "" {
		return 0, 0
	}
	e := t.entries[ttKey{stateHash: stateHash, player: player, promptType: promptType, actionKey: actionKey}]
	if e.visits <= 0 {
		return 0, 0
	}
	return e.visits, e.sumNormVal / float64(e.visits)
}

func (t *searchTT) record(stateHash uint64, player, promptType uint8, actionKey string, val float64) {
	if t == nil || stateHash == 0 || actionKey == "" {
		return
	}
	k := ttKey{stateHash: stateHash, player: player, promptType: promptType, actionKey: actionKey}
	e, exists := t.entries[k]
	if !exists && len(t.entries) >= maxTTEntries {
		return
	}
	e.visits++
	e.sumVal += val
	e.sumNormVal += normalizeQ(val)
	t.entries[k] = e
}

type childSelectionContext struct {
	promptType     uint8
	stateHash      uint64
	historyMean    func(string) float64
	prev2          string
	prev1          string
	prevAny        string
	nstMean        func(prev2, prev1, key string) float64
	lgrLookup      func(player uint8, prevAction string) (string, bool)
	moLookup       func(observer uint8, stateHash uint64, promptType uint8, actionKey string) (int, float64)
	pwConst        float64
	pwExp          float64
	smoothGamma    float64
	smoothD        float64
	graveRefThresh int
	enableGRAVE    bool
	rng            *rand.Rand
	ttLookup       func(stateHash uint64, player, promptType uint8, actionKey string) (int, float64)
}

func NewEngine(pool *ocgcore.WorkerPool, lookup *CardLookup, cfg Config) *Engine {
	if lookup != nil && lookup.SearchConfig != nil {
		lookup.SearchConfig.ApplyDefaultsTo(&cfg)
	}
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
	if cfg.PWConstant == 0 {
		cfg.PWConstant = 2.5
	}
	if cfg.PWExponent == 0 {
		cfg.PWExponent = 0.5
	}
	if cfg.BeamWidth == 0 {
		cfg.BeamWidth = 3
	}
	if cfg.SmoothUCTGamma == 0 {
		cfg.SmoothUCTGamma = defaultSmoothUCTGamma
	}
	if cfg.SmoothUCTD == 0 {
		cfg.SmoothUCTD = defaultSmoothUCTD
	}
	if cfg.GRAVERefThreshold == 0 {
		cfg.GRAVERefThreshold = defaultGRAVERefThresh
	}
	if cfg.Seed == 0 {
		cfg.Seed = 0x517cc1b727220a95
	}
	allPool, monPool, stPool := buildOppFallbackPools(lookup)
	bt := NewBeliefTracker()
	bt.SetNegativeBeliefV2(!cfg.DisableNegativeBeliefV2)
	return &Engine{
		pool:            pool,
		lookup:          lookup,
		cfg:             cfg,
		oppFallbackPool: allPool,
		oppMonsterPool:  monPool,
		oppSTPool:       stPool,
		planTurn:        -1,
		prevTurn:        -1,
		rheaShiftTurn:   -1,
		histTurn:        -1,
		histStats:       make(map[string]histEntry),
		ngramStats:      make(map[string]histEntry),
		moTable:         newMOObserverTable(),
		lgr:             newLGRTable(),
		belief:          bt,
		treeCache:       NewTurnTreeCache(),
	}
}

// ResetSearchMemory drops all turn-scoped plans, history, and tree references.
func (e *Engine) ResetSearchMemory() {
	if e == nil {
		return
	}
	e.memoryMu.Lock()
	e.activePlan = nil
	e.resolution = nil
	e.planTurn = -1
	e.planOppActivity = 0
	e.prevRoot = nil
	e.prevTurn = -1
	e.prevChosenKey = ""
	e.comboPrefixKeys = nil
	e.comboPrefixTurn = -1
	e.rheaShiftTurn = -1
	e.rheaShiftBuf = nil
	e.memoryMu.Unlock()

	e.histMu.Lock()
	e.histTurn = -1
	e.histStats = make(map[string]histEntry)
	e.ngramStats = make(map[string]histEntry)
	e.histMu.Unlock()

	e.moTable.Reset()
	e.lgr.Reset()
	e.belief.Reset()
	e.treeCache.Reset()

	e.lastTreeMu.Lock()
	e.lastRoot = nil
	e.lastTreeMu.Unlock()
}

// BeliefTracker returns the engine's action-conditioned Bayesian belief tracker.
func (e *Engine) BeliefTracker() *BeliefTracker {
	if e == nil || e.cfg.DisableBeliefTracking {
		return nil
	}
	return e.belief
}

func (e *Engine) saveRHEAShiftBuffer(turn int, keys []string) {
	if e == nil || len(keys) == 0 {
		return
	}
	e.memoryMu.Lock()
	e.rheaShiftTurn = turn
	e.rheaShiftBuf = append([]string(nil), keys...)
	e.memoryMu.Unlock()
}

func (e *Engine) popRHEAShiftBuffer(turn int) []string {
	if e == nil {
		return nil
	}
	e.memoryMu.Lock()
	defer e.memoryMu.Unlock()
	if e.rheaShiftTurn != turn || len(e.rheaShiftBuf) == 0 {
		return nil
	}
	out := append([]string(nil), e.rheaShiftBuf...)
	e.rheaShiftBuf = nil
	return out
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
	if e.rheaShiftTurn != -1 && e.rheaShiftTurn != turn {
		e.rheaShiftTurn = -1
		e.rheaShiftBuf = nil
	}
	e.memoryMu.Unlock()

	turnChanged := false
	e.histMu.Lock()
	if e.histTurn != turn {
		e.histTurn = turn
		e.histStats = make(map[string]histEntry)
		e.ngramStats = make(map[string]histEntry)
		turnChanged = true
	}
	e.histMu.Unlock()
	if turnChanged {
		e.moTable.Reset()
	}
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

// nstMean computes a weighted N-Gram Selection Technique (1-, 2-, and 3-gram) mean
// normalized Q-value in [-1, 1] for candidate action key following (prev2, prev1).
func (e *Engine) nstMean(prev2, prev1, key string) float64 {
	if key == "" {
		return 0
	}
	e.histMu.Lock()
	defer e.histMu.Unlock()

	weightedSum := 0.0
	totalWeight := 0.0
	if entry := e.histStats[key]; entry.visits > 0 {
		weightedSum += 1.0 * (entry.sumNormQ / float64(entry.visits))
		totalWeight += 1.0
	}
	if prev1 != "" && e.ngramStats != nil {
		if entry := e.ngramStats[prev1+">"+key]; entry.visits >= 2 {
			weightedSum += 1.5 * (entry.sumNormQ / float64(entry.visits))
			totalWeight += 1.5
		}
		if prev2 != "" {
			if entry := e.ngramStats[prev2+">"+prev1+">"+key]; entry.visits >= 2 {
				weightedSum += 2.0 * (entry.sumNormQ / float64(entry.visits))
				totalWeight += 2.0
			}
		}
	}
	if totalWeight == 0 {
		return 0
	}
	return weightedSum / totalWeight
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

// recordNSTSequenceForTurn updates 1-gram progressive history and 2/3-gram NST statistics
// for a chronological sequence of actions taken by the root player during an episode.
func (e *Engine) recordNSTSequenceForTurn(turn int, seq []string, value float64) {
	if len(seq) == 0 {
		return
	}
	norm := normalizeQ(value)
	e.histMu.Lock()
	defer e.histMu.Unlock()
	if e.histTurn != turn {
		return
	}
	if e.histStats == nil {
		e.histStats = make(map[string]histEntry)
	}
	if e.ngramStats == nil {
		e.ngramStats = make(map[string]histEntry)
	}
	updateNgram := func(k string) {
		entry, exists := e.ngramStats[k]
		if !exists && len(e.ngramStats) >= maxNgramEntries {
			return
		}
		entry.visits++
		entry.sumNormQ += norm
		e.ngramStats[k] = entry
	}
	for i, key := range seq {
		if key == "" {
			continue
		}
		entry := e.histStats[key]
		entry.visits++
		entry.sumNormQ += norm
		e.histStats[key] = entry
		if i >= 1 && seq[i-1] != "" {
			updateNgram(seq[i-1] + ">" + key)
			if i >= 2 && seq[i-2] != "" {
				updateNgram(seq[i-2] + ">" + seq[i-1] + ">" + key)
			}
		}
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
	if turn != e.comboPrefixTurn {
		e.comboPrefixTurn = turn
		e.comboPrefixKeys = nil
	}
	if strings.HasPrefix(key, "idle:") {
		e.comboPrefixKeys = append(e.comboPrefixKeys, key)
	}
	e.memoryMu.Unlock()
}

func (e *Engine) currentComboPrefix(turn int) []string {
	e.memoryMu.Lock()
	defer e.memoryMu.Unlock()
	if e.comboPrefixTurn != turn || len(e.comboPrefixKeys) == 0 {
		return nil
	}
	out := make([]string, len(e.comboPrefixKeys))
	copy(out, e.comboPrefixKeys)
	return out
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
	// Fast-path: if every legal Main Phase action is only a phase transition (ToBP/ToEP),
	// or Battle Phase has <= 2 choices with a clear SolveBattlePhase prior margin, decide instantly.
	if _, isIdle := prompt.(*protocol.SelectIdleCmdPrompt); isIdle && len(rootEdges) <= 2 {
		allTransitions := true
		for _, re := range rootEdges {
			if !isIdlePhaseTransition(re.rootResp) && !isIdlePhaseTransition(re.execResp) {
				allTransitions = false
				break
			}
		}
		if allTransitions {
			return 0
		}
	}
	if bp, isBattle := prompt.(*protocol.SelectBattleCmdPrompt); isBattle {
		if len(rootEdges) <= 2 && hasDominantPrior(rootEdges, 4.0) {
			return 0
		}
		// When Battle Phase has no Quick-Effect Activatables and either only 1 attacker or
		// monsters with modified live ATK/DEF (e.g. Chimeratech, Accesscode, Chengying) that
		// NewDuelFromState resets to base stats, trust exact SolveBattlePhase immediately.
		if len(bp.Activatables) == 0 && (len(bp.Attackables) == 1 || hasModifiedBattleStats(st, bp, lookup)) && hasDominantPrior(rootEdges, 4.0) {
			return 0
		}
	}

	if idle, ok := prompt.(*protocol.SelectIdleCmdPrompt); ok && st != nil && st.Phase == protocol.PhaseMain1 && len(st.CurrentChain) == 0 &&
		(st.Turn == 1 || st.Turn == 2) && st.TurnPlayer == (idle.PlayerID&0x1) {
		if st.SelfActionsThisTurn == 0 && len(rootEdges) >= 4 {
			deep := base * 5 / 2
			capBudget := 1800 * time.Millisecond
			if base > capBudget {
				// Never throttle high budgets (e.g. Master 2400ms) below base on opening turns.
				capBudget = base
			}
			if deep > capBudget {
				deep = capBudget
			}
			return deep
		}
		// Focus extra search budget on mid-combo Extra Deck branching points (Link/Synchro/Xyz climb).
		if st.SelfActionsThisTurn <= 3 && len(idle.SpSummonable) >= 2 && len(rootEdges) >= 5 {
			comboBudget := base * 3 / 2
			capBudget := 1200 * time.Millisecond
			if base > capBudget {
				capBudget = base
			}
			if comboBudget > capBudget {
				comboBudget = capBudget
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

func hasModifiedBattleStats(st *state.BoardState, bp *protocol.SelectBattleCmdPrompt, lookup *CardLookup) bool {
	if st == nil || bp == nil || lookup == nil {
		return false
	}
	for p := 0; p < 2; p++ {
		for _, m := range st.Players[p].MZone {
			if m == nil || m.Code == 0 || (m.Position&protocol.PosFaceDown) != 0 {
				continue
			}
			cd := lookup.Get(m.Code)
			if cd == nil {
				continue
			}
			if m.Attack > 0 && cd.ATK >= 0 && m.Attack != cd.ATK {
				return true
			}
		}
	}
	return false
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
	promptType := uint8(0)
	if prompt != nil {
		promptType = prompt.MsgType()
	}
	_, isIdle := prompt.(*protocol.SelectIdleCmdPrompt)

	// If we are back at an open-gamestate IdleCmd, skip any unconsumed sub-prompt PV steps
	// left over from an earlier resolution so subsequent planned IdleCmd steps still align.
	if isIdle && len(st.CurrentChain) == 0 {
		for len(e.activePlan) > 0 && isPlannableSubPrompt(e.activePlan[0].promptType) {
			e.activePlan = e.activePlan[1:]
		}
		if len(e.activePlan) == 0 {
			clearPlan()
			return zeroEdge, zeroStep, false
		}
	}

	step := e.activePlan[0]
	stepPrompt := step.promptType
	if stepPrompt == 0 {
		stepPrompt = protocol.MsgSelectIdleCmd
	}

	if isPlannableSubPrompt(stepPrompt) {
		// Preserve the plan across unrelated prompts (e.g. SelectPlace / SelectChain) only if
		// the opponent hasn't intervened; execute when the exact sub-prompt type & canonical action match.
		if promptType != stepPrompt {
			return zeroEdge, zeroStep, false
		}
		for _, edge := range edges {
			if edge.key != step.actionKey {
				continue
			}
			e.activePlan = e.activePlan[1:]
			if len(e.activePlan) == 0 {
				e.planTurn = -1
				e.planOppActivity = 0
			}
			return edge, step, true
		}
		// Sub-prompt options diverged from the determinized shadow state; drop this step safely.
		e.activePlan = e.activePlan[1:]
		if len(e.activePlan) == 0 {
			clearPlan()
		}
		return zeroEdge, zeroStep, false
	}

	if !isIdle {
		return zeroEdge, zeroStep, false
	}
	if len(st.CurrentChain) != 0 {
		clearPlan()
		return zeroEdge, zeroStep, false
	}
	if st.StateHash() != step.expectedStateHash {
		clearPlan()
		return zeroEdge, zeroStep, false
	}
	for _, edge := range edges {
		if edge.key != step.actionKey {
			continue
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
		root.normVisits += seed.normVisits
		root.sumNormVal += seed.sumNormVal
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
		if source.normVisits > 0 && visits > 0 {
			seed.normVisits = visits
			seed.sumNormVal = (source.sumNormVal / float64(source.normVisits)) * float64(visits)
		}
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
	sumNormVal        float64
	normVisits        int
	prior             float64
	rawPrior          float64
	sampleResp        []byte
	expectedStateHash uint64
	promptType        uint8
	actionPlayer      uint8
	hasActionPlayer   bool
	actionPromptType  uint8
	amaf              map[string]amafEntry
}

func (n *mctsNode) meanNormQ() float64 {
	if n == nil || n.visits <= 0 {
		return 0
	}
	if n.normVisits > 0 {
		return n.sumNormVal / float64(n.normVisits)
	}
	return normalizeQ(n.sumVal / float64(n.visits))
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
) (decision SearchResult, decisionErr error) {
	start := time.Now()
	turn := -1
	opponentActivity := 0
	if st != nil {
		turn = st.Turn
		opponentActivity = st.OpponentInterruptionCount
	}
	liveSearch := st != nil && prompt != nil && liveCtx != nil && replayCfg == nil && e.lookup != nil && e.pool != nil && e.cfg.ThinkBudget >= 80*time.Millisecond
	prompt = publicSelection(prompt, st)
	if liveSearch {
		defer func() { e.noteResolution(st, prompt, decision.Response) }()
	}
	e.ensureTurnMemory(turn)
	if !e.cfg.DisableBeliefTracking && e.belief != nil && st != nil && prompt != nil {
		openPlay := prompt.MsgType() == protocol.MsgSelectIdleCmd || prompt.MsgType() == protocol.MsgSelectBattleCmd
		e.belief.observeStateDelta(st, prompt.Player()&0x1, e.lookup, openPlay)
	}

	var decl []protocol.DeclarableCard
	if e.lookup != nil {
		decl = e.lookup.Declarable
	}
	resps, err := LegalResponsesForSearch(prompt, st, e.lookup)
	if err != nil {
		return SearchResult{}, err
	}
	if chain, ok := prompt.(*protocol.SelectChainPrompt); ok && liveCtx != nil && st != nil {
		resps = crossoutResponse(st, chain, liveCtx, e.lookup, resps)
	}

	// Score and deduplicate root legal actions by canonical semantic key.
	rootEdges := e.buildPromptEdgesFromResps(prompt, resps, st, e.cfg.MaxCandidates)
	for i := range rootEdges {
		rootEdges[i].rootResp = rootEdges[i].execResp
	}
	// Apply offline compiled ComboBook opening-line prior bonuses on Turn 1-2 Main Phase 1.
	if _, isIdle := prompt.(*protocol.SelectIdleCmdPrompt); isIdle && e.lookup != nil && e.lookup.ComboBook != nil && st != nil && st.Turn <= 2 && st.Phase == protocol.PhaseMain1 {
		prefix := e.currentComboPrefix(turn)
		me := prompt.Player() & 0x1
		boosted := false
		for i := range rootEdges {
			if bonus := e.lookup.ComboBook.LookupActionBonus(st, me, st.Turn, prefix, rootEdges[i].key); bonus > 0 {
				rootEdges[i].rawPrior += bonus
				boosted = true
			}
		}
		if boosted {
			sort.SliceStable(rootEdges, func(i, j int) bool { return rootEdges[i].rawPrior > rootEdges[j].rawPrior })
		}
	}
	if idle, ok := prompt.(*protocol.SelectIdleCmdPrompt); ok && liveCtx != nil && st != nil && e.lookup != nil {
		resp := cybersePlay(idle, st, resps, liveCtx, e.lookup)
		if resp == nil {
			resp = enginePlay(idle, st, resps, e.lookup)
		}
		if resp != nil {
			e.setActivePlan(nil, turn, opponentActivity)
			e.rememberChosen(nil, canonicalActionKey(idle, resp), turn)
			return SearchResult{Response: resp, Score: scorePromptAction(idle, resp, st, e.lookup, e.BeliefTracker()), Elapsed: time.Since(start)}, nil
		}
	}
	// Prefer a matching continuation of the deeper main-phase search. A
	// one-effect replay cannot see its payoff several summons later.
	if plannedEdge, plannedStep, ok := e.plannedAction(st, prompt, rootEdges); ok {
		e.rememberPlanAction(plannedStep, turn)
		return SearchResult{
			Response: plannedEdge.rootResp,
			Score:    plannedEdge.rawPrior,
			Elapsed:  time.Since(start),
		}, nil
	}
	if liveSearch && len(rootEdges) > 1 && isResolutionChoice(prompt) {
		if trial, ok := e.compareResolution(ctx, st, prompt, rootEdges, liveCtx); ok {
			if !trial.Candidates[0].Chosen {
				e.setActivePlan(nil, turn, opponentActivity)
			}
			trial.Elapsed = time.Since(start)
			return trial, nil
		}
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
	// Recreating field cards does not restore their equip relationships.
	// Keep live damage-step stats until the board can be reconstructed again.
	useShadow := !useReplay && liveCtx != nil && (isIdlePrompt || isBattlePrompt) && st != nil && len(st.CurrentChain) == 0 && !hasBattleEquip(st)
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
	if !e.cfg.DisableSubtreeCache && e.treeCache != nil {
		if !e.treeCache.LookupAndPromote(root, st, prompt, rootEdges, perspective) {
			e.warmStartRoot(root, rootEdges, previous)
		}
	} else {
		e.warmStartRoot(root, rootEdges, previous)
	}

	serializedYGOPro := e.pool != nil && e.pool.Core() == ocgcore.CoreYGOPro
	workers := chooseWorkerCount(e.pool.Size(), thinkBudget)
	if serializedYGOPro {
		// Fluorohydride ygopro-core serializes all DLL calls behind a global mutex;
		// running 1 worker avoids OS mutex thrashing and multi-worker virtual-loss distortion.
		workers = 1
	}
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

	tt := newSearchTT()
	var moTable *moObserverTable
	if !e.cfg.DisableMOISMCTS {
		if e.moTable == nil {
			e.moTable = newMOObserverTable()
		}
		moTable = e.moTable
	}
	runConcurrentBeam := useShadow && isIdlePrompt && e.cfg.BeamWidth > 0 && (workers >= 2 || (serializedYGOPro && thinkBudget >= 200*time.Millisecond)) && thinkBudget >= 130*time.Millisecond && len(rootEdges) >= 3
	runConcurrentRHEA := useShadow && isIdlePrompt && !e.cfg.DisableRHEA && e.cfg.RHEAGenerations >= 0 && (workers >= 3 || (serializedYGOPro && thinkBudget >= 400*time.Millisecond)) && thinkBudget >= 220*time.Millisecond && len(rootEdges) >= 3 && (st == nil || st.Turn <= 2 || st.Phase == protocol.PhaseMain1)

	if e.useGumbelRootEnabled() && len(rootEdges) >= 2 && !isClearLethalPrompt(prompt, st, e.lookup) {
		bestResp, bestKey, bestScore, gSims, gCands := e.runGumbelRootSearch(
			searchCtx,
			waitCtx,
			thinkBudget,
			start,
			root,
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
			workers,
			tt,
			moTable,
			runConcurrentBeam,
			runConcurrentRHEA,
			turn,
		)
		treeMu.Lock()
		e.lastTreeMu.Lock()
		if e.cfg.RetainLastTree {
			e.lastRoot = root
		} else {
			e.lastRoot = nil
		}
		e.lastTreeMu.Unlock()
		maxDepth, _, _ := treeStats(root)
		futurePlan := extractPrincipalVariation(root, rootPerspective, 10)
		treeMu.Unlock()

		if gSims == 0 {
			e.rememberChosen(root, rootEdges[0].key, turn)
			return SearchResult{
				Response: rootEdges[0].rootResp,
				Score:    rootEdges[0].rawPrior,
				Elapsed:  time.Since(start),
			}, nil
		}
		if isIdlePrompt && st != nil && len(st.CurrentChain) == 0 && len(futurePlan) > 0 && futurePlan[0].actionKey == bestKey {
			e.setActivePlan(futurePlan[1:], turn, opponentActivity)
		} else {
			e.setActivePlan(nil, turn, opponentActivity)
		}
		if !e.cfg.DisableSubtreeCache && e.treeCache != nil {
			e.treeCache.Store(root, bestKey, st, prompt, perspective)
		}
		e.rememberChosen(root, bestKey, turn)
		return SearchResult{
			Response:    bestResp,
			Score:       bestScore,
			Simulations: gSims,
			MaxDepth:    maxDepth,
			Elapsed:     time.Since(start),
			Candidates:  gCands,
		}, nil
	}

	// Phase 1+2 Stratified Opponent-Hand Particle Bank:
	// Pre-sample K opponent hidden hands via Phase 2's systematic resampling over the P=32
	// Bayesian particle pool, while keeping each episode's deck shuffle and ocgcore RNG fresh
	// so heavy draw/search combo decks never overfit to a handful of frozen deck orders.
	var sharedOppHands [][]uint32
	var sharedHandIdx int64 = -1
	if useShadow && !e.cfg.DisableBeliefTracking && e.belief != nil && e.cfg.SharedWorldParticles > 0 {
		me := uint8(0)
		if idlePrompt != nil {
			me = idlePrompt.Player() & 0x1
		} else if battlePrompt != nil {
			me = battlePrompt.Player() & 0x1
		}
		stateHash := uint64(0)
		if st != nil {
			stateHash = st.StateHash()
		}
		worldRNG := rand.New(rand.NewSource(int64(e.cfg.Seed ^ stateHash ^ uint64(turn+1)*0x9e3779b97f4a7c15)))
		sharedOppHands = e.sampleSharedOpponentHandsForState(st, me, oppPool, preInferredMain, e.cfg.SharedWorldParticles, worldRNG)
	}

	// Pass waitCtx (ThinkBudget + bounded grace) to RunParallel so active workers can finish
	// their in-flight episode cleanly after searchCtx expires, without ever blocking indefinitely
	// if a pool worker stalls or the pool is heavily contended.
	_ = e.pool.RunParallel(waitCtx, workers, func(_ context.Context, env *ocgcore.Env, workerIdx int) error {
		rng := rand.New(rand.NewSource(int64(e.cfg.Seed) + int64(workerIdx+1)*7919 + time.Now().UnixNano()))

		// Worker 0 runs a brief Main Phase combo beam probe (and Turn 1-2 RHEA turn-horizon search)
		// concurrently while Workers 1..N run full ISMCTS immediately, then seeds root/TT/NST.
		if workerIdx == 0 && (runConcurrentBeam || runConcurrentRHEA) && searchCtx.Err() == nil {
			var beamLines []beamLine
			brng := rand.New(rand.NewSource(int64(e.cfg.Seed) ^ int64(turn+1)*1315423911))
			if runConcurrentBeam {
				beamBudget := thinkBudget / 5
				if beamBudget < 20*time.Millisecond {
					beamBudget = 20 * time.Millisecond
				}
				if beamBudget > 45*time.Millisecond {
					beamBudget = 45 * time.Millisecond
				}
				beamCtx, cancelBeam := context.WithTimeout(searchCtx, beamBudget)
				beamLines = e.runMainPhaseBeamSearch(beamCtx, env, st, idlePrompt, rootEdges, rootPerspective, swap, liveCtx, oppPool, preInferredMain, hasPreInferred, decl, brng)
				cancelBeam()
				if len(beamLines) > 0 {
					e.recordBeamLinesNST(turn, beamLines)
					treeMu.Lock()
					prevVisits := root.visits
					e.seedISMCTSFromBeamLinesLocked(root, rootEdges, rootPerspective, tt, beamLines)
					if added := root.visits - prevVisits; added > 0 {
						totalSim += added
					}
					treeMu.Unlock()
				}
			}
			if runConcurrentRHEA && searchCtx.Err() == nil {
				rheaBudget := thinkBudget / 5
				if rheaBudget < 20*time.Millisecond {
					beamMin := 20 * time.Millisecond
					rheaBudget = beamMin
				}
				if rheaBudget > 40*time.Millisecond {
					rheaBudget = 40 * time.Millisecond
				}
				rheaCtx, cancelRHEA := context.WithTimeout(searchCtx, rheaBudget)
				rheaLines := e.runMainPhaseRHEA(rheaCtx, env, st, idlePrompt, rootEdges, rootPerspective, swap, liveCtx, oppPool, preInferredMain, hasPreInferred, decl, brng, beamLines)
				cancelRHEA()
				if len(rheaLines) > 0 {
					e.recordBeamLinesNST(turn, rheaLines)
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

		for searchCtx.Err() == nil {
			treeMu.Lock()
			allRootDead := len(rootEdges) > 0
			for _, re := range rootEdges {
				ch := root.children[re.key]
				if ch == nil || ch.visits > 0 || ch.failures < 2 {
					allRootDead = false
					break
				}
			}
			abort := (totalSim == 0 && setupFailures >= 8) || allRootDead
			treeMu.Unlock()
			if abort {
				break
			}

			var epOpts *treeEpisodeOptions
			if len(sharedOppHands) > 0 {
				wi := int(atomic.AddInt64(&sharedHandIdx, 1) % int64(len(sharedOppHands)))
				epOpts = &treeEpisodeOptions{forcedOppHiddenHand: sharedOppHands[wi]}
			}
			didSetup := e.runTreeEpisodeWithOpts(
				searchCtx,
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
				epOpts,
			)
			if !didSetup && searchCtx.Err() == nil {
				treeMu.Lock()
				setupFailures++
				treeMu.Unlock()
			} else if didSetup && searchCtx.Err() == nil && time.Since(start) >= thinkBudget/4 {
				treeMu.Lock()
				shouldStop := canEarlyStopSearchLocked(root, rootEdges, totalSim)
				treeMu.Unlock()
				if shouldStop {
					cancel()
					break
				}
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

	// Confidence-bounded root selection (LCB) over well-visited children so MCTS picks
	// genuinely higher-EV moves discovered during search without letting low-visit noise hijack the choice.
	maxVisits := 0
	for _, re := range rootEdges {
		if ch := root.children[re.key]; ch != nil && ch.visits > maxVisits {
			maxVisits = ch.visits
		}
	}
	minEligibleVisits := 6
	if useShadow && totalSim >= 8 && totalSim < 24 {
		// Under shorter adaptive budgets or parallel worker contention, scale the minimum
		// visit floor proportionally so 10-20 clean simulations still inform move choice.
		minEligibleVisits = max(3, totalSim/4)
	}
	if useShadow && maxVisits < minEligibleVisits {
		// With only one or two samples per move, the most visited child
		// often just drew the easiest opposing hand. Preserve the tactical
		// order until a move meets the same visit floor used for the LCB.
		maxDepth, _, _ := treeStats(root)
		sims := totalSim
		treeMu.Unlock()
		e.setActivePlan(nil, turn, opponentActivity)
		e.rememberChosen(root, rootEdges[0].key, turn)
		return SearchResult{
			Response:    rootEdges[0].rootResp,
			Score:       rootEdges[0].rawPrior,
			Simulations: sims,
			MaxDepth:    maxDepth,
			Elapsed:     time.Since(start),
		}, nil
	}
	if scaled := maxVisits / 3; scaled > minEligibleVisits {
		minEligibleVisits = scaled
	}
	useLCB := maxVisits >= 12

	bestVisits := -1
	bestTieScore := math.Inf(-1)
	bestLCB := math.Inf(-1)
	bestResp := rootEdges[0].rootResp
	bestKey := rootEdges[0].key
	for _, re := range rootEdges {
		ch := root.children[re.key]
		if ch == nil || ch.visits == 0 {
			continue
		}
		qNorm := ch.meanNormQ()
		tieScore := qNorm + 0.005*math.Tanh(ch.rawPrior/10.0)
		if useLCB && ch.visits >= minEligibleVisits {
			// Bounded [-1, +1] normalized LCB prevents a single +/-10000 terminal rollout
			// outlier from hijacking selection over consistently stronger lines.
			lcb := qNorm - 0.35/math.Sqrt(float64(ch.visits)) + 0.005*math.Tanh(ch.rawPrior/10.0)
			if lcb > bestLCB || (lcb == bestLCB && ch.visits > bestVisits) {
				bestLCB = lcb
				bestVisits = ch.visits
				bestTieScore = tieScore
				bestResp = re.rootResp
				bestKey = re.key
			}
		} else if !useLCB {
			if ch.visits > bestVisits || (ch.visits == bestVisits && tieScore > bestTieScore) {
				bestVisits = ch.visits
				bestTieScore = tieScore
				bestResp = re.rootResp
				bestKey = re.key
			}
		}
	}
	// Safety fallback if no child passed minEligibleVisits.
	if useLCB && bestVisits < 0 {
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
	}

	// Keep End Phase legal in rollouts and in the live tree. Only reconsider
	// an actual pass, and only for a defensive set the core offered us.
	if bestKey == "idle:7" && useShadow && idlePrompt != nil {
		for _, edge := range rootEdges {
			if child := root.children[edge.key]; child != nil && child.visits > 0 && edge.rawPrior > 2 && defensiveSet(idlePrompt, st, e.lookup, edge.rootResp) {
				bestKey, bestResp, bestTieScore = edge.key, edge.rootResp, child.meanNormQ()
				break
			}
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
	futurePlan := extractPrincipalVariation(root, rootPerspective, 10)
	treeMu.Unlock()
	if isIdlePrompt && st != nil && len(st.CurrentChain) == 0 && len(futurePlan) > 0 && futurePlan[0].actionKey == bestKey {
		e.setActivePlan(futurePlan[1:], turn, opponentActivity)
	} else {
		e.setActivePlan(nil, turn, opponentActivity)
	}
	if !e.cfg.DisableSubtreeCache && e.treeCache != nil {
		e.treeCache.Store(root, bestKey, st, prompt, perspective)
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

// canEarlyStopSearchLocked returns true once ISMCTS has enough simulations and a clearly
// dominant root move (both in visit share and mean evaluation), saving search time without
// sacrificing accuracy on close decisions. Caller must hold treeMu.
func canEarlyStopSearchLocked(root *mctsNode, rootEdges []legalEdge, totalSim int) bool {
	if root == nil || totalSim < 24 || len(rootEdges) < 2 {
		return false
	}
	sumVisits := 0
	topVisits, secondVisits := 0, 0
	topMean, secondMean := math.Inf(-1), math.Inf(-1)
	for _, re := range rootEdges {
		ch := root.children[re.key]
		if ch == nil || ch.visits == 0 {
			continue
		}
		sumVisits += ch.visits
		mean := ch.sumVal / float64(ch.visits)
		if ch.visits > topVisits || (ch.visits == topVisits && mean > topMean) {
			secondVisits = topVisits
			secondMean = topMean
			topVisits = ch.visits
			topMean = mean
		} else if ch.visits > secondVisits || (ch.visits == secondVisits && mean > secondMean) {
			secondVisits = ch.visits
			secondMean = mean
		}
	}
	if sumVisits < 24 {
		return false
	}
	if float64(topVisits)/float64(sumVisits) < 0.72 {
		return false
	}
	return secondVisits == 0 || topMean >= secondMean+6.0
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
	dialect := duel.ProtocolDialect()
	for pre := 0; pre < 24; pre++ {
		if ctx.Err() != nil || res.Status != ocgcore.StatusAwaiting {
			return nil, res, false
		}
		pr, ok := extractLastPromptWithDialect(res.Messages, dialect)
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
		if err := simState.ApplyBatchWithDialect(res.Messages, dialect); err != nil {
			return nil, res, false
		}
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
	dialect := duel.ProtocolDialect()
	for pre := 0; pre < 24; pre++ {
		if ctx.Err() != nil || res.Status != ocgcore.StatusAwaiting {
			return nil, res, false
		}
		pr, ok := extractLastPromptWithDialect(res.Messages, dialect)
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
		if err := simState.ApplyBatchWithDialect(res.Messages, dialect); err != nil {
			return nil, res, false
		}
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
		ctx, env, treeMu, nil, root, totalSim, rootEdges, rootPerspective,
		useReplay, replayCfg, actionLog, st, idlePrompt, battlePrompt,
		swap, liveCtx, oppPool, nil, false, decl, rng,
	)
}

func (e *Engine) runTreeEpisodeWithInferred(
	ctx context.Context,
	env *ocgcore.Env,
	treeMu *sync.Mutex,
	tt *searchTT,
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
	return e.runTreeEpisodeWithTables(
		ctx, env, treeMu, tt, nil, root, totalSim, rootEdges, rootPerspective,
		useReplay, replayCfg, actionLog, st, idlePrompt, battlePrompt,
		swap, liveCtx, oppPool, preInferredMain, hasPreInferred, decl, rng,
	)
}

type treeEpisodeOptions struct {
	preBuiltShadow      *ocgcore.StateConfig
	forcedOppHiddenHand []uint32
	forcedRootKey       string
	onRootReturn        func(rootKey string, rawVal, normQ float64)
}

func selectForcedRootChild(
	treeMu *sync.Mutex,
	root *mctsNode,
	curPlayer uint8,
	edges []legalEdge,
	forcedKey string,
	promptType uint8,
	stateHash uint64,
) (*mctsNode, legalEdge, bool, bool) {
	var target legalEdge
	found := false
	for _, ed := range edges {
		if ed.key == forcedKey {
			target = ed
			found = true
			break
		}
	}
	if !found {
		return nil, legalEdge{}, false, false
	}
	treeMu.Lock()
	defer treeMu.Unlock()
	root.player = curPlayer
	root.promptType = promptType
	if root.children == nil {
		root.children = make(map[string]*mctsNode, len(edges))
	}
	for _, ed := range edges {
		if ch, exists := root.children[ed.key]; exists {
			ch.availVisits++
		}
	}
	if ch, exists := root.children[target.key]; exists {
		ch.inFlight++
		if ch.expectedStateHash == 0 {
			ch.expectedStateHash = stateHash
		}
		return ch, target, false, true
	}
	sample := target.rootResp
	if len(sample) == 0 {
		sample = target.execResp
	}
	ch := &mctsNode{
		parent:            root,
		key:               target.key,
		player:            curPlayer,
		inFlight:          1,
		availVisits:       1,
		prior:             target.prob,
		rawPrior:          target.rawPrior,
		sampleResp:        sample,
		expectedStateHash: stateHash,
		promptType:        promptType,
		actionPlayer:      curPlayer,
		hasActionPlayer:   true,
		actionPromptType:  promptType,
	}
	root.children[target.key] = ch
	return ch, target, true, true
}

func (e *Engine) runTreeEpisodeWithTables(
	ctx context.Context,
	env *ocgcore.Env,
	treeMu *sync.Mutex,
	tt *searchTT,
	moTable *moObserverTable,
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
	return e.runTreeEpisodeWithOpts(
		ctx, env, treeMu, tt, moTable, root, totalSim, rootEdges, rootPerspective,
		useReplay, replayCfg, actionLog, st, idlePrompt, battlePrompt,
		swap, liveCtx, oppPool, preInferredMain, hasPreInferred, decl, rng, nil,
	)
}

func (e *Engine) evalLeaf(st *state.BoardState, perspective uint8) float64 {
	var bt *BeliefTracker
	if e != nil && !e.cfg.DisableBeliefTracking {
		bt = e.belief
	}
	blend := 0.0
	if e != nil {
		blend = e.cfg.GBDTBlend
	}
	return ScoreBoardWithWeightsAndBelief(st, perspective, e.lookup, e.lookup.Weights(), bt, blend)
}

func (e *Engine) runTreeEpisodeWithOpts(
	ctx context.Context,
	env *ocgcore.Env,
	treeMu *sync.Mutex,
	tt *searchTT,
	moTable *moObserverTable,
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
	opts *treeEpisodeOptions,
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
		} else if err := simState.ApplyBatchWithDialect(res.Messages, duel.ProtocolDialect()); err != nil {
			return false
		}
		if err := simState.SyncFromDuel(duel); err != nil {
			return false
		}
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

		var sCfg ocgcore.StateConfig
		if opts != nil && opts.preBuiltShadow != nil {
			sCfg = *opts.preBuiltShadow
		} else if opts != nil && len(opts.forcedOppHiddenHand) > 0 {
			sCfg = e.buildShadowStateConfigWithHandOverride(st, me, swap, canBP, liveCtx, oppPool, preInferredMain, hasPreInferred, opts.forcedOppHiddenHand, rng)
		} else {
			sCfg = e.buildShadowStateConfigWithInferred(st, me, swap, canBP, liveCtx, oppPool, preInferredMain, hasPreInferred, rng)
		}
		duel, err = env.NewDuelFromState(sCfg)
		if err != nil {
			return false
		}
		defer duel.Close()

		res, err = duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
			return false
		}
		if err := simState.ApplyBatchWithDialect(res.Messages, duel.ProtocolDialect()); err != nil {
			return false
		}

		// Step past any optional Draw/Standby prompts until reaching Main Phase 1 SelectIdleCmdPrompt.
		shadowIdle, nextRes, ok := stepShadowUntilIdle(ctx, duel, simState, res, decl)
		if !ok || shadowIdle == nil {
			return false
		}
		res = nextRes

		if idlePrompt != nil {
			if err := simState.SyncFromDuel(duel); err != nil {
				return false
			}
			copyActivatedThisTurn(st, simState)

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
			if err := simState.ApplyBatchWithDialect(res.Messages, duel.ProtocolDialect()); err != nil {
				return false
			}

			shadowBattle, battleRes, ok := stepShadowUntilBattle(ctx, duel, simState, res, decl)
			if !ok || shadowBattle == nil {
				return false
			}
			res = battleRes
			if err := simState.SyncFromDuel(duel); err != nil {
				return false
			}
			copyActivatedThisTurn(st, simState)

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
	var selfActionSeq []string
	var actionTrace []actionTraceStep

	defer func() {
		if len(visited) == 0 {
			return
		}
		treeMu.Lock()
		if completed {
			// Bottom-up Expected-SARSA(lambda) backup + GRAVE AMAF + MO-ISMCTS observer tables.
			const expectedBackupLambda = 0.70
			backupVal := episodeVal
			rootNorm := normalizeQ(episodeVal)
			for i := len(visited) - 1; i >= 0; i-- {
				n := visited[i]
				n.inFlight--
				n.visits++
				n.sumVal += backupVal
				stepNorm := normalizeQ(backupVal)
				n.sumNormVal += stepNorm
				n.normVisits++
				nPlayer := n.player
				if n.hasActionPlayer {
					nPlayer = n.actionPlayer
				}
				if tt != nil && n.expectedStateHash != 0 {
					tt.record(n.expectedStateHash, nPlayer, n.actionPromptType, n.key, backupVal)
				}
				if moTable != nil && n.expectedStateHash != 0 {
					obsNorm := stepNorm
					if nPlayer != rootPerspective {
						obsNorm = -obsNorm
					}
					moTable.Record(nPlayer, n.expectedStateHash, n.actionPromptType, n.key, obsNorm)
				}
				if !e.cfg.DisableGRAVE && n.parent != nil && nPlayer == rootPerspective && len(selfActionSeq) > 0 {
					recordAMAFOnNodeLocked(n.parent, selfActionSeq, rootNorm)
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
			root.sumNormVal += normalizeQ(backupVal)
			root.normVisits++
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
			e.recordNSTSequenceForTurn(rootTurn, selfActionSeq, episodeVal)
			if !e.cfg.DisableLGRF && e.lgr != nil {
				e.lgr.RecordSequence(actionTrace, rootPerspective, episodeVal)
			}
			if opts != nil && opts.onRootReturn != nil && len(visited) > 0 {
				opts.onRootReturn(visited[0].key, episodeVal, normalizeQ(episodeVal))
			}
		}
	}()

	curNode := root
	rootSimTurn := simState.Turn
	rootSimTurnPlayer := simState.TurnPlayer & 0x1
	var prev2, prev1, prevAny string
	macroCollapsedTree := 0
	const maxMacroCollapseTree = 12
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
				episodeVal = e.evalLeaf(simState, rootPerspective)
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
			pr, ok := extractLastPromptWithDialect(res.Messages, duel.ProtocolDialect())
			if !ok {
				recordFailure = true
				return true
			}
			// Phase 3 micro-prompt macro-collapse inside tree (depth >= 1): short-circuit forced
			// or unambiguous micro-prompts without consuming a tree-depth ply or allocating nodes.
			if !e.cfg.DisableRolloutMacro && macroCollapsedTree < maxMacroCollapseTree {
				if fastResp, collapsed := tryMacroCollapsePrompt(pr, simState, e.lookup); collapsed {
					macroCollapsedTree++
					if err := duel.Respond(fastResp); err != nil {
						recordFailure = true
						return true
					}
					res, err = duel.Step()
					if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
						recordFailure = true
						return true
					}
					if err := simState.ApplyBatchWithDialect(res.Messages, duel.ProtocolDialect()); err != nil {
						recordFailure = true
						return true
					}
					depth--
					continue
				}
			}
			curPlayer = pr.Player() & 0x1
			promptType = pr.MsgType()
			stateHash = simState.StateHash()
			resps, lerr := LegalResponsesForSearch(pr, simState, e.lookup)
			if lerr != nil || len(resps) == 0 {
				recordFailure = true
				return true
			}
			resps = filterBlockedBattleResponses(pr, resps, simState, blockedAttackers)
			if replayCfg == nil {
				resps = filterShadowSummonLockResponses(pr, resps, simState, e.lookup)
			}
			// Also macro-collapse any single-legal-response prompt inside the tree.
			if !e.cfg.DisableRolloutMacro && len(resps) == 1 && macroCollapsedTree < maxMacroCollapseTree {
				macroCollapsedTree++
				if err := duel.Respond(resps[0]); err != nil {
					recordFailure = true
					return true
				}
				res, err = duel.Step()
				if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
					recordFailure = true
					return true
				}
				if err := simState.ApplyBatchWithDialect(res.Messages, duel.ProtocolDialect()); err != nil {
					recordFailure = true
					return true
				}
				depth--
				continue
			}
			edges = e.buildPromptEdgesFromResps(pr, resps, simState, e.cfg.MaxBranching)
			if len(edges) == 0 {
				recordFailure = true
				return true
			}
		}

		var ttLookupFn func(uint64, uint8, uint8, string) (int, float64)
		if tt != nil {
			ttLookupFn = tt.lookup
		}
		var lgrLookupFn func(uint8, string) (string, bool)
		if !e.cfg.DisableLGRF && e.lgr != nil {
			lgrLookupFn = e.lgr.Lookup
		}
		var moLookupFn func(uint8, uint64, uint8, string) (int, float64)
		if moTable != nil {
			moLookupFn = moTable.Lookup
		}
		posture := computeLivePosture(st, rootPerspective)
		effC := e.cfg.ExplorationC * posture.ExplorationCMult
		effSmoothGamma := e.cfg.SmoothUCTGamma
		if effSmoothGamma > 0 {
			effSmoothGamma *= posture.SmoothGammaMult
			if effSmoothGamma > 0.45 {
				effSmoothGamma = 0.45
			}
		}
		var (
			child    *mctsNode
			chosen   legalEdge
			expanded bool
			ok       bool
		)
		if depth == 0 && opts != nil && opts.forcedRootKey != "" {
			child, chosen, expanded, ok = selectForcedRootChild(treeMu, curNode, curPlayer, edges, opts.forcedRootKey, promptType, stateHash)
		} else {
			child, chosen, expanded, ok = selectOrExpandChild(treeMu, curNode, curPlayer, edges, rootPerspective, effC,
				childSelectionContext{
					promptType:     promptType,
					stateHash:      stateHash,
					historyMean:    e.historyMean,
					prev2:          prev2,
					prev1:          prev1,
					prevAny:        prevAny,
					nstMean:        e.nstMean,
					lgrLookup:      lgrLookupFn,
					moLookup:       moLookupFn,
					pwConst:        e.cfg.PWConstant,
					pwExp:          e.cfg.PWExponent,
					smoothGamma:    effSmoothGamma,
					smoothD:        e.cfg.SmoothUCTD,
					graveRefThresh: e.cfg.GRAVERefThreshold,
					enableGRAVE:    !e.cfg.DisableGRAVE,
					rng:            rng,
					ttLookup:       ttLookupFn,
				})
		}
		if !ok {
			recordFailure = true
			return true
		}
		visited = append(visited, child)
		curNode = child
		actionTrace = append(actionTrace, actionTraceStep{player: curPlayer, key: chosen.key})
		prevAny = chosen.key
		if curPlayer == rootPerspective {
			selfActionSeq = append(selfActionSeq, chosen.key)
			prev2, prev1 = prev1, chosen.key
		}

		if err := duel.Respond(chosen.execResp); err != nil {
			recordFailure = true
			return true
		}
		res, err = duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
			recordFailure = true
			return true
		}
		if err := simState.ApplyBatchWithDialect(res.Messages, duel.ProtocolDialect()); err != nil {
			recordFailure = true
			return true
		}
		if !useReplay && depth == 0 && res.Status == ocgcore.StatusAwaiting {
			if err := simState.SyncFromDuel(duel); err != nil {
				recordFailure = true
				return true
			}
		}

		if expanded {
			break
		}
	}

	remRollout := e.cfg.MaxRolloutDepth - len(visited)
	if remRollout < 2 {
		remRollout = 2
	}
	val, ok, coreErr, rolloutMoves := e.runRolloutWithDepthAndNST(ctx, duel, simState, res, rootPerspective, remRollout, rng, blockedAttackers, prev2, prev1, replayCfg == nil, rootSimTurn, rootSimTurnPlayer)
	if len(rolloutMoves) > 0 {
		selfActionSeq = append(selfActionSeq, rolloutMoves...)
	}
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
			prior: scorePromptAction(pr, r, st, e.lookup, e.BeliefTracker()),
		})
	}
	sort.SliceStable(scored, func(i, j int) bool {
		return scored[i].prior > scored[j].prior
	})
	// Bring a live effect or better target into consideration before the
	// candidate cap. Keep the original score as a tie, so the combo book,
	// a saved plan or deeper search can still select another play.
	if len(scored) > 1 && st != nil && pr.Player() == st.SelfPlayer {
		best := scored[0]
		if alt := payoffResponse(st, pr, best.resp); !bytes.Equal(alt, best.resp) {
			for i := 1; i < len(scored); i++ {
				if bytes.Equal(alt, scored[i].resp) && scored[i].prior >= 0 {
					pick := scored[i]
					pick.prior = best.prior
					copy(scored[1:i+1], scored[:i])
					scored[0] = pick
					break
				}
			}
		}
	}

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
	// Always retain critical phase-transition / pass actions (e.g. idle:7 End Phase, idle:6 Battle Phase,
	// battle:2 MP2, battle:3 EP, chain:pass) so MCTS is never forced to over-extend when 12+ Extra Deck
	// summons fill the top-K prior slots.
	if limit > 0 && len(dedup) >= limit {
		for _, c := range scored {
			if seen[c.key] || !isStructuralExitKey(c.key) {
				continue
			}
			seen[c.key] = true
			replaced := false
			for j := len(dedup) - 1; j >= 0; j-- {
				if !isStructuralExitKey(dedup[j].key) {
					dedup[j] = c
					replaced = true
					break
				}
			}
			if !replaced {
				dedup = append(dedup, c)
			}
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
	return 0.85 * math.Tanh(q/18.0)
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
	expandedLegal := 0
	for _, e := range edges {
		if ch, exists := curNode.children[e.key]; exists {
			expandedLegal++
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

	// Progressive widening: cap newly expanded children to floor(W * (N+1)^B) ordered by prior
	// so limited search budgets deepen high-prior lines before widening low-prior branches.
	pwLimit := progressiveWideningLimit(curNode.visits+curNode.inFlight, curNode.parent == nil, selectionContext.pwConst, selectionContext.pwExp)
	allowExpand := expandedLegal == 0 || pwLimit <= 0 || expandedLegal < pwLimit
	if allowExpand {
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
	}

	// Smooth-UCT average-strategy mixing: mitigates strategy fusion in imperfect-information trees.
	if selectionContext.smoothGamma > 0 {
		if sch, sed, picked := smoothUCTSelectLocked(curNode, edges, selectionContext.smoothGamma, selectionContext.smoothD, selectionContext.rng); picked {
			sch.inFlight++
			return sch, sed, false, true
		}
	}

	var lgrReply string
	if selectionContext.lgrLookup != nil && selectionContext.prevAny != "" {
		lgrReply, _ = selectionContext.lgrLookup(curPlayer, selectionContext.prevAny)
	}

	// Pick best expanded legal child by two-player MO-ISMCTS PUCT with virtual loss, TT, GRAVE, LGRF, and NST bias.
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
		hasQ := false
		if ch.visits > 0 {
			qNorm = ch.meanNormQ()
			if curPlayer != rootPerspective {
				qNorm = -qNorm
			}
			hasQ = true
		}
		if selectionContext.ttLookup != nil && selectionContext.stateHash != 0 {
			if tv, tsum := selectionContext.ttLookup(selectionContext.stateHash, curPlayer, selectionContext.promptType, ch.key); tv > ch.visits && tv > 0 {
				ttQ := normalizeQ(tsum / float64(tv))
				if curPlayer != rootPerspective {
					ttQ = -ttQ
				}
				if !hasQ {
					qNorm = ttQ
					hasQ = true
				} else {
					extra := float64(tv - ch.visits)
					w := extra / (extra + float64(ch.visits) + 2.0)
					qNorm = (1.0-w)*qNorm + w*ttQ
				}
			}
		}
		// MO-ISMCTS observer-specific information-set value blending for opponent nodes.
		if selectionContext.moLookup != nil && curPlayer != rootPerspective && selectionContext.stateHash != 0 {
			if moV, moQ := selectionContext.moLookup(curPlayer, selectionContext.stateHash, selectionContext.promptType, ch.key); moV >= 2 {
				if !hasQ {
					qNorm = moQ
					hasQ = true
				} else {
					wMO := float64(moV) / (float64(moV) + float64(ch.visits) + 4.0)
					qNorm = (1.0-wMO)*qNorm + wMO*moQ
				}
			}
		}
		// GRAVE (Generalized RAVE) blending for low-visit nodes.
		if selectionContext.enableGRAVE && curPlayer == rootPerspective {
			if amafV, amafQ := graveLookupLocked(curNode, ch.key, selectionContext.graveRefThresh); amafV > 0 {
				beta := raveBeta(ch.visits, amafV, defaultGRAVEBiasB)
				if !hasQ {
					qNorm = amafQ
					hasQ = true
				} else {
					qNorm = (1.0-beta)*qNorm + beta*amafQ
				}
			}
		}
		effectiveQ := 0.0
		if denom := ch.visits + ch.inFlight; denom > 0 {
			if ch.visits > 0 {
				effectiveQ = (qNorm*float64(ch.visits) - 1.0*float64(ch.inFlight)) / float64(denom)
			} else if hasQ {
				effectiveQ = (qNorm - 1.0*float64(ch.inFlight)) / float64(denom+1)
			} else {
				effectiveQ = (-1.0 * float64(ch.inFlight)) / float64(denom)
			}
		} else if hasQ {
			effectiveQ = qNorm
		}
		explore := c * ch.prior * math.Sqrt(float64(ch.availVisits+1)) / float64(1+ch.visits+ch.inFlight)
		historyBias := 0.0
		if curPlayer == rootPerspective {
			if selectionContext.nstMean != nil {
				historyBias = 0.25 * selectionContext.nstMean(selectionContext.prev2, selectionContext.prev1, ch.key) / float64(1+ch.visits)
			} else if selectionContext.historyMean != nil {
				historyBias = 0.25 * selectionContext.historyMean(ch.key) / float64(1+ch.visits)
			}
		}
		lgrBias := 0.0
		if lgrReply != "" && ch.key == lgrReply {
			lgrBias = 0.14 / float64(1+ch.visits)
		}
		u := effectiveQ + explore + historyBias + lgrBias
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

func progressiveWideningLimit(nodeVisits int, isRoot bool, pwConst, pwExp float64) int {
	if pwConst <= 0 || pwExp <= 0 {
		return 0
	}
	if nodeVisits < 0 {
		nodeVisits = 0
	}
	limit := int(math.Floor(pwConst * math.Pow(float64(nodeVisits+1), pwExp)))
	minCap := 2
	if isRoot {
		minCap = 3
	}
	if limit < minCap {
		limit = minCap
	}
	return limit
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
	startTurn := 0
	startTP := uint8(0)
	if simState != nil {
		startTurn = simState.Turn
		startTP = simState.TurnPlayer & 0x1
	}
	val, ok, coreErr, _ := e.runRolloutWithDepthAndNST(ctx, duel, simState, res, perspective, maxDepth, rng, blockedAttackers, "", "", false, startTurn, startTP)
	return val, ok, coreErr
}

func isStructuralExitKey(key string) bool {
	switch key {
	case "idle:7", "idle:6", "battle:2", "battle:3", "chain:pass":
		return true
	default:
		return false
	}
}

func copyActivatedThisTurn(src, dst *state.BoardState) {
	if src == nil || dst == nil {
		return
	}
	if src.LiveTurn > 0 {
		dst.LiveTurn = src.LiveTurn
	} else if src.Turn > 0 {
		dst.LiveTurn = src.Turn
	}
	dst.NormalSummonedThisTurn = src.NormalSummonedThisTurn
	dst.SelfSummonsThisTurn = src.SelfSummonsThisTurn
	dst.LingeringDrawActive = src.LingeringDrawActive
	// Shadow duels start with the acting seat at zero. Carry the locks
	// with the player, even when searching from the second live seat.
	if src.TurnPlayer != dst.TurnPlayer {
		dst.NormalSummonedThisTurn[0], dst.NormalSummonedThisTurn[1] = dst.NormalSummonedThisTurn[1], dst.NormalSummonedThisTurn[0]
		dst.LingeringDrawActive[0], dst.LingeringDrawActive[1] = dst.LingeringDrawActive[1], dst.LingeringDrawActive[0]
	}
	if len(src.ActivatedThisTurn) > 0 {
		if dst.ActivatedThisTurn == nil {
			dst.ActivatedThisTurn = make(map[uint32]int, len(src.ActivatedThisTurn))
		}
		for code, cnt := range src.ActivatedThisTurn {
			if cnt > 0 {
				dst.ActivatedThisTurn[code] += cnt
			}
		}
	}
	if len(src.ActivatedEffectsThisTurn) > 0 {
		if dst.ActivatedEffectsThisTurn == nil {
			dst.ActivatedEffectsThisTurn = make(map[uint64]int, len(src.ActivatedEffectsThisTurn))
		}
		for k, cnt := range src.ActivatedEffectsThisTurn {
			if cnt > 0 {
				dst.ActivatedEffectsThisTurn[k] += cnt
			}
		}
	}
	if len(src.SpecialSummonedThisTurn) > 0 {
		if dst.SpecialSummonedThisTurn == nil {
			dst.SpecialSummonedThisTurn = make(map[uint32]int, len(src.SpecialSummonedThisTurn))
		}
		for code, cnt := range src.SpecialSummonedThisTurn {
			if cnt > 0 {
				dst.SpecialSummonedThisTurn[code] += cnt
			}
		}
	}
}

func (e *Engine) runRolloutWithDepthAndNST(
	ctx context.Context,
	duel *ocgcore.Duel,
	simState *state.BoardState,
	res ocgcore.StepResult,
	perspective uint8,
	maxDepth int,
	rng *rand.Rand,
	blockedAttackers map[blockedAttackKey]bool,
	prev2 string,
	prev1 string,
	isShadow bool,
	startTurn int,
	startTurnPlayer uint8,
) (float64, bool, bool, []string) {
	var selfMoves []string

	stepPrompt := func(pr protocol.Prompt) ([]byte, bool, bool) {
		if !e.cfg.DisableRolloutMacro {
			if fastResp, collapsed := tryMacroCollapsePrompt(pr, simState, e.lookup); collapsed {
				return fastResp, true, true
			}
		}
		resps, err := LegalResponsesForSearch(pr, simState, e.lookup)
		if err != nil || len(resps) == 0 {
			return nil, false, false
		}
		resps = filterBlockedBattleResponses(pr, resps, simState, blockedAttackers)
		if isShadow {
			resps = filterShadowSummonLockResponses(pr, resps, simState, e.lookup)
		}
		if !e.cfg.DisableRolloutMacro && len(resps) == 1 {
			return resps[0], true, true
		}

		var nstBonusFn func(actionKey string) float64
		isSelf := (pr.Player() & 0x1) == perspective
		if isSelf {
			p2, p1 := prev2, prev1
			nstBonusFn = func(actionKey string) float64 {
				return e.nstMean(p2, p1, actionKey)
			}
		}
		choice := sampleTopKRolloutResponseWithNST(pr, resps, simState, e.lookup, rng, nstBonusFn)
		if isSelf && len(choice) > 0 {
			key := canonicalActionKey(pr, choice)
			selfMoves = append(selfMoves, key)
			prev2, prev1 = prev1, key
		}
		return choice, true, false
	}

	// Zero-horizon-bias Turn-End rollout: run our current turn to completion (up to selfTurnCap plies,
	// including Battle Phase and End Phase triggers like Shizuku/Branded/White Stone), and stop cleanly
	// as soon as the root turn passes to the opponent (even if To End Phase already happened inside the tree).
	// This evaluates fast clean boards (e.g. Baronne + EP, Shizuku + EP) on the exact same footing as
	// longer combo lines, while opponent hand traps & quick disruptions still fire inside our turn.
	startTurnPlayer &= 0x1
	selfTurnCap := maxDepth
	if selfTurnCap < 18 {
		selfTurnCap = 18
	}

	macroCollapsedRollout := 0
	const maxMacroCollapseRollout = 24
	for depth := 0; depth < selfTurnCap; depth++ {
		if res.Status == ocgcore.StatusEnd {
			simState.Winner = int8(res.Winner)
			simState.WinReason = res.WinReason
			return ScoreBoard(simState, perspective, e.lookup), true, false, selfMoves
		}
		if ctx.Err() != nil {
			return 0, false, false, selfMoves
		}
		if res.Status != ocgcore.StatusAwaiting {
			return 0, false, true, selfMoves
		}

		// Stop as soon as our turn finishes (End Phase resolved and turn passed to opponent).
		if len(simState.CurrentChain) == 0 && (simState.Turn > startTurn || (simState.TurnPlayer&0x1) != startTurnPlayer) {
			break
		}

		dialect := duel.ProtocolDialect()
		pr, ok := extractLastPromptWithDialect(res.Messages, dialect)
		if !ok {
			return 0, false, true, selfMoves
		}
		choice, ok, collapsed := stepPrompt(pr)
		if !ok {
			return 0, false, true, selfMoves
		}

		if err := duel.Respond(choice); err != nil {
			return 0, false, true, selfMoves
		}
		var err error
		res, err = duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
			return 0, false, true, selfMoves
		}
		if err := simState.ApplyBatchWithDialect(res.Messages, dialect); err != nil {
			return 0, false, true, selfMoves
		}
		if collapsed && macroCollapsedRollout < maxMacroCollapseRollout {
			macroCollapsedRollout++
			depth--
		}
	}

	const maxChainGracePlies = 8
	for grace := 0; grace < maxChainGracePlies && res.Status == ocgcore.StatusAwaiting && len(simState.CurrentChain) > 0; grace++ {
		if ctx.Err() != nil {
			return 0, false, false, selfMoves
		}
		dialect := duel.ProtocolDialect()
		pr, ok := extractLastPromptWithDialect(res.Messages, dialect)
		if !ok {
			return 0, false, true, selfMoves
		}
		choice, ok, _ := stepPrompt(pr)
		if !ok {
			return 0, false, true, selfMoves
		}

		if err := duel.Respond(choice); err != nil {
			return 0, false, true, selfMoves
		}
		var err error
		res, err = duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
			return 0, false, true, selfMoves
		}
		if err := simState.ApplyBatchWithDialect(res.Messages, dialect); err != nil {
			return 0, false, true, selfMoves
		}
	}

	if res.Status == ocgcore.StatusEnd {
		simState.Winner = int8(res.Winner)
		simState.WinReason = res.WinReason
		return ScoreBoard(simState, perspective, e.lookup), true, false, selfMoves
	}
	if ctx.Err() != nil {
		return 0, false, false, selfMoves
	}
	if res.Status != ocgcore.StatusAwaiting {
		return 0, false, true, selfMoves
	}
	if len(simState.CurrentChain) > 0 {
		return 0, false, false, selfMoves
	}
	if duel != nil {
		if err := simState.SyncFromDuel(duel); err != nil {
			return 0, false, true, selfMoves
		}
	}
	return e.evalLeaf(simState, perspective), true, false, selfMoves
}

func sampleTopKRolloutResponse(prompt protocol.Prompt, responses [][]byte, st *state.BoardState, lookup *CardLookup, rng *rand.Rand) []byte {
	return sampleTopKRolloutResponseWithNST(prompt, responses, st, lookup, rng, nil)
}

func sampleTopKRolloutResponseWithNST(prompt protocol.Prompt, responses [][]byte, st *state.BoardState, lookup *CardLookup, rng *rand.Rand, nstBonus func(actionKey string) float64) []byte {
	if len(responses) == 0 {
		return nil
	}
	if len(responses) == 1 {
		return responses[0]
	}
	type candidate struct {
		response []byte
		rawPrior float64
		prior    float64
	}
	candidates := make([]candidate, 0, len(responses))
	bestRaw := math.Inf(-1)
	best := math.Inf(-1)
	for _, response := range responses {
		rawPrior := ScorePromptAction(prompt, response, st, lookup)
		prior := rawPrior
		if nstBonus != nil && rawPrior < 16.0 {
			prior += 2.5 * nstBonus(canonicalActionKey(prompt, response))
		}
		if rawPrior > bestRaw {
			bestRaw = rawPrior
		}
		if prior > best {
			best = prior
		}
		candidates = append(candidates, candidate{response: response, rawPrior: rawPrior, prior: prior})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].rawPrior >= 16.0 || candidates[j].rawPrior >= 16.0 {
			if candidates[i].rawPrior != candidates[j].rawPrior {
				return candidates[i].rawPrior > candidates[j].rawPrior
			}
		}
		return candidates[i].prior > candidates[j].prior
	})
	// Take guaranteed lethal / lethal-unlocking moves deterministically during rollouts.
	if bestRaw >= 16.0 {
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

func canonicalLocSeq(loc uint8, seq uint32) uint32 {
	if (uint32(loc) & protocol.LocationOnField) != 0 {
		return seq
	}
	return 0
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
				return fmt.Sprintf("idle:0:%d:%d:%d:0", c.Code, c.Location, canonicalLocSeq(c.Location, c.Sequence))
			}
		case 1:
			if idx < len(pr.SpSummonable) {
				c := pr.SpSummonable[idx]
				return fmt.Sprintf("idle:1:%d:%d:%d:0", c.Code, c.Location, canonicalLocSeq(c.Location, c.Sequence))
			}
		case 2:
			if idx < len(pr.Reposable) {
				c := pr.Reposable[idx]
				return fmt.Sprintf("idle:2:%d:%d:%d:0", c.Code, c.Location, canonicalLocSeq(c.Location, c.Sequence))
			}
		case 3:
			if idx < len(pr.MSetable) {
				c := pr.MSetable[idx]
				return fmt.Sprintf("idle:3:%d:%d:%d:0", c.Code, c.Location, canonicalLocSeq(c.Location, c.Sequence))
			}
		case 4:
			if idx < len(pr.SSetable) {
				c := pr.SSetable[idx]
				return fmt.Sprintf("idle:4:%d:%d:%d:0", c.Code, c.Location, canonicalLocSeq(c.Location, c.Sequence))
			}
		case 5:
			if idx < len(pr.Activatables) {
				c := pr.Activatables[idx]
				return fmt.Sprintf("idle:5:%d:%d:%d:%d", c.Code, c.Location, canonicalLocSeq(c.Location, c.Sequence), c.Desc)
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
				return fmt.Sprintf("battle:0:%d:%d:%d:%d", c.Code, c.Location, canonicalLocSeq(c.Location, c.Sequence), c.Desc)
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
			return fmt.Sprintf("chain:%d:%d:%d:%d", c.Code, c.Loc.Location, canonicalLocSeq(c.Loc.Location, c.Loc.Sequence), c.Desc)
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
				tokens = append(tokens, materialKey(item.Code, item.Loc))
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
				tokens = append(tokens, materialKey(item.Code, item.Loc))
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
				return "unselect:sel:" + materialKey(item.Code, item.Loc)
			}
			uIdx := idx - len(pr.SelectCards)
			if uIdx >= 0 && uIdx < len(pr.UnselectCards) {
				item := pr.UnselectCards[uIdx]
				return "unselect:unsel:" + materialKey(item.Code, item.Loc)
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

	case *protocol.SortCardPrompt:
		return fmt.Sprintf("sort:%d:%x", pr.Type, resp)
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
		if bestPromptType == protocol.MsgSelectIdleCmd || (isPlannableSubPrompt(bestPromptType) && best.visits >= 2) {
			steps = append(steps, pvStep{
				promptType:        bestPromptType,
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
	return extractLastPromptWithDialect(messages, protocol.DialectEDOPro)
}

func extractLastPromptWithDialect(messages []byte, dialect protocol.ProtocolDialect) (protocol.Prompt, bool) {
	frames, err := protocol.SplitCoreBatch(messages)
	if err != nil {
		return nil, false
	}
	for i := len(frames) - 1; i >= 0; i-- {
		if protocol.IsPromptMsgType(frames[i].Type) {
			pr, err := protocol.DecodePromptWithDialect(frames[i], dialect)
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
// Removed, Extra) plus any Bo3 match carryover cards in liveCtx.OppMatchSeenCards, and matches
// non-staple cards + Setcodes against liveCtx.OppDeckProfiles.
// When a confident catalog match is found, it returns the archetype name and the inferred remaining
// Main Deck pool (with only current-game revealed copies subtracted).
// When no preloaded catalog profile matches (e.g. rogue/homebrew/hybrid decks), it dynamically
// synthesizes an opponent Main Deck pool from observed cards and matching-setcode Main Deck cards.
func InferOpponentArchetype(
	st *state.BoardState,
	opp uint8,
	liveCtx *LiveContext,
	lookup *CardLookup,
) (string, []uint32) {
	if st == nil || liveCtx == nil {
		return "", nil
	}
	oppP := opp & 0x1
	ps := &st.Players[oppP]

	currentRevealed := make(map[uint32]int)
	visitPublicCards(ps, func(code uint32) { currentRevealed[code]++ })

	// Use Bo3 match carryover cards while the current game has < 2 non-staple reveals.
	// Once >= 2 non-staple cards are revealed in the current game, prioritize current-game
	// evidence so a rematch where the opponent switches decks immediately overrides stale carryover.
	currentNonStaples := 0
	for code := range currentRevealed {
		if !inferenceGenericStaples[code] {
			currentNonStaples++
		}
	}
	evidenceCounts := make(map[uint32]int, len(currentRevealed)+len(liveCtx.OppMatchSeenCards))
	for code, cnt := range currentRevealed {
		evidenceCounts[code] = cnt
	}
	if currentNonStaples < 2 && len(liveCtx.OppMatchSeenCards) > 0 {
		matchCounts := make(map[uint32]int, len(liveCtx.OppMatchSeenCards))
		for _, code := range liveCtx.OppMatchSeenCards {
			if code != 0 {
				matchCounts[code]++
			}
		}
		for code, cnt := range matchCounts {
			if cnt > evidenceCounts[code] {
				evidenceCounts[code] = cnt
			}
		}
	}
	if len(evidenceCounts) == 0 {
		return "", nil
	}

	nonStapleRevealed := make([]uint32, 0, len(evidenceCounts))
	revealedSetcodes := make(map[uint16]int)
	for code := range evidenceCounts {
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

	bestArch := ""
	if len(liveCtx.OppDeckProfiles) > 0 && len(nonStapleRevealed) > 0 {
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
	}

	const extraMask = protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink | protocol.TypeToken
	if bestArch != "" {
		// Build remaining opponent Main Deck pool from the matched profile minus current-game revealed copies.
		remRevealed := make(map[uint32]int, len(currentRevealed))
		for k, v := range currentRevealed {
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

	// Do not infer an archetype or rogue deck from generic staples alone (e.g. Ash Blossom).
	if len(nonStapleRevealed) == 0 {
		return "", nil
	}

	// Dynamic rogue/unlisted deck fallback: synthesize a Main Deck pool from observed cards + setcode siblings.
	return synthesizeRogueOpponentPool(evidenceCounts, currentRevealed, revealedSetcodes, lookup)
}

// synthesizeRogueOpponentPool builds a dynamic remaining Main Deck pool when the opponent is
// playing an unlisted/homebrew/hybrid deck not present in OppDeckProfiles.
func synthesizeRogueOpponentPool(
	evidenceCounts map[uint32]int,
	currentRevealed map[uint32]int,
	revealedSetcodes map[uint16]int,
	lookup *CardLookup,
) (string, []uint32) {
	const extraMask = protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink | protocol.TypeToken
	var remaining []uint32
	added := make(map[uint32]int, 48)

	// 1. Add remaining plausible copies (up to 2-3x) of every observed Main Deck card.
	observedCodes := make([]uint32, 0, len(evidenceCounts))
	for code := range evidenceCounts {
		observedCodes = append(observedCodes, code)
	}
	sort.Slice(observedCodes, func(i, j int) bool { return observedCodes[i] < observedCodes[j] })
	for _, code := range observedCodes {
		if code == 0 {
			continue
		}
		if lookup != nil {
			if cd := lookup.Get(code); cd != nil && (cd.Type&extraMask) != 0 {
				continue
			}
		}
		targetCopies := 2
		if evidenceCounts[code] >= 2 || inferenceGenericStaples[code] {
			targetCopies = 3
		}
		rem := targetCopies - currentRevealed[code]
		if rem < 0 {
			rem = 0
		}
		for i := 0; i < rem; i++ {
			remaining = append(remaining, code)
			added[code]++
		}
	}

	// 2. Expand with Main Deck siblings sharing the opponent's top observed setcode(s).
	var bestSC uint16
	bestSCFreq := 0
	if lookup != nil && len(revealedSetcodes) > 0 {
		type scEntry struct {
			sc   uint16
			freq int
		}
		scs := make([]scEntry, 0, len(revealedSetcodes))
		for sc, freq := range revealedSetcodes {
			scs = append(scs, scEntry{sc: sc, freq: freq})
		}
		sort.Slice(scs, func(i, j int) bool {
			if scs[i].freq != scs[j].freq {
				return scs[i].freq > scs[j].freq
			}
			return scs[i].sc < scs[j].sc
		})
		bestSC = scs[0].sc
		bestSCFreq = scs[0].freq
		limit := 3
		if len(scs) < limit {
			limit = len(scs)
		}
		for _, entry := range scs[:limit] {
			siblings := lookup.CardsBySetcode(entry.sc)
			// Prefer higher-utility siblings when the archetype has many cards.
			addedForSC := 0
			for _, sib := range siblings {
				if addedForSC >= 12 || len(remaining) >= 40 {
					break
				}
				if added[sib] > 0 || currentRevealed[sib] >= 3 {
					continue
				}
				remaining = append(remaining, sib)
				added[sib]++
				addedForSC++
			}
		}
	}

	if len(remaining) < 2 {
		return "", nil
	}
	if bestSC != 0 && bestSCFreq >= 1 {
		return fmt.Sprintf("Rogue(0x%x)", bestSC), remaining
	}
	return "Rogue/Custom", remaining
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
	return e.buildShadowStateConfigWithHandOverride(st, me, swap, canBP, liveCtx, oppPool, preInferredMain, hasPreInferred, nil, rng)
}

func (e *Engine) buildShadowStateConfigWithHandOverride(
	st *state.BoardState,
	me uint8,
	swap uint8,
	canBP bool,
	liveCtx *LiveContext,
	oppPool []uint32,
	preInferredMain []uint32,
	hasPreInferred bool,
	forcedOppHiddenHand []uint32,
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
	hiddenOppSlots, pinnedHand := opponentHandSlots(st, oppLive)
	var visibleOppCodes []uint32
	if len(inferredDeck) == 0 {
		visibleOppCodes = visibleInventory(&st.Players[oppLive])
	}

	var rp *ReplayPriors
	if e.lookup != nil {
		rp = e.lookup.ReplayPriors
	}
	handInventory := inferredDeck
	if len(handInventory) == 0 {
		handInventory = oppPool
	}
	handBelief := e.belief
	if e.cfg.DisableBeliefTracking {
		handBelief = nil
	}
	var sampledOppHand, remainingHandInventory []uint32
	if len(forcedOppHiddenHand) > 0 && hiddenOppSlots > 0 {
		sampledOppHand = append([]uint32(nil), forcedOppHiddenHand...)
		if len(sampledOppHand) > hiddenOppSlots {
			sampledOppHand = sampledOppHand[:hiddenOppSlots]
		}
		remainingHandInventory = append([]uint32(nil), handInventory...)
		removeCard := func(code uint32) {
			for i, cand := range remainingHandInventory {
				if cand == code {
					remainingHandInventory = append(remainingHandInventory[:i], remainingHandInventory[i+1:]...)
					return
				}
			}
		}
		for _, c := range visibleOppCodes {
			removeCard(c)
		}
		for _, c := range sampledOppHand {
			removeCard(c)
		}
	} else {
		sampledOppHand, remainingHandInventory = sampleHiddenOpponentHand(
			handInventory, hiddenOppSlots, visibleOppCodes, pinnedHand, handBelief, rp, rng,
		)
	}
	if len(inferredDeck) > 0 {
		inferredDeck = remainingHandInventory
	}
	oppFallback := remainingHandInventory
	if len(oppFallback) == 0 {
		oppFallback = oppPool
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
		sampledHandIdx := 0
		for _, h := range ps.Hand {
			code := h.Code
			if code == 0 || isOpp && !h.Public {
				if isOpp && sampledHandIdx < len(sampledOppHand) {
					code = sampledOppHand[sampledHandIdx]
					sampledHandIdx++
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
			if code == 0 || isOpp && !publicCard(m) {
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
			if code == 0 || isOpp && !publicCard(s) {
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
			if code == 0 || isOpp && !publicCard(&r) {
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
			if ex.Code != 0 && (!isOpp || publicCard(&ex)) {
				knownExtra++
			}
		}
		if knownExtra > 0 {
			for _, ex := range ps.Extra {
				if ex.Code == 0 || isOpp && !publicCard(&ex) {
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
		24224830, // Called by the Grave
		24299458, // Forbidden Droplet
		82732705, // Skill Drain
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
		v := math.Exp((c.prior - maxP) / 4.0)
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
	u := 1.0 / float64(len(cands))
	for i := range priors {
		priors[i] = 0.85*(priors[i]/sum) + 0.15*u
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

package search

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"sort"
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
	ExplorationC    float64
	MaxCandidates   int
	Seed            uint64
}

// SearchResult reports the selected response and search telemetry.
type SearchResult struct {
	Response    []byte
	Score       float64
	Simulations int
	Elapsed     time.Duration
}

// LiveContext carries deck knowledge for live-game shadow-state ISMCTS determinization.
type LiveContext struct {
	SelfMainDeck    []uint32
	SelfExtraDeck   []uint32
	OppFallbackPool []uint32 // Optional generic Main Deck pool for unseen opponent cards; auto-built from CardLookup if empty.
}

// Engine executes time-budgeted parallel ISMCTS over an ocgcore.WorkerPool.
type Engine struct {
	pool            *ocgcore.WorkerPool
	lookup          *CardLookup
	cfg             Config
	oppFallbackPool []uint32
	oppMonsterPool  []uint32
	oppSTPool       []uint32
}

func NewEngine(pool *ocgcore.WorkerPool, lookup *CardLookup, cfg Config) *Engine {
	if cfg.ThinkBudget <= 0 {
		cfg.ThinkBudget = 300 * time.Millisecond
	}
	if cfg.MaxRolloutDepth <= 0 {
		cfg.MaxRolloutDepth = 16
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
	}
}

type scoredAction struct {
	resp  []byte
	prior float64
}

type armStat struct {
	attempts int
	visits   int
	failures int
	sumVal   float64
}

// ChooseAction picks the highest-value legal response for prompt within ThinkBudget.
// When replayCfg != nil and pool != nil, runs root-parallelized PUCT ISMCTS via deterministic Duel.Replay.
// When replayCfg == nil, pool != nil, and liveCtx != nil on an open-state Main Phase (SelectIdleCmdPrompt with
// empty CurrentChain), runs root-parallelized shadow-state ISMCTS via env.NewDuelFromState.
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
	var decl []protocol.DeclarableCard
	if e.lookup != nil {
		decl = e.lookup.Declarable
	}
	resps, err := protocol.LegalResponses(prompt, decl)
	if err != nil {
		return SearchResult{}, err
	}
	if len(resps) == 1 {
		return SearchResult{
			Response: resps[0],
			Elapsed:  time.Since(start),
		}, nil
	}

	// Score all legal actions with tactical heuristic priors.
	cands := make([]scoredAction, len(resps))
	for i, r := range resps {
		cands[i] = scoredAction{
			resp:  r,
			prior: ScorePromptAction(prompt, r, st, e.lookup),
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		return cands[i].prior > cands[j].prior
	})

	idlePrompt, isIdlePrompt := prompt.(*protocol.SelectIdleCmdPrompt)
	useReplay := replayCfg != nil
	useShadow := !useReplay && liveCtx != nil && isIdlePrompt && st != nil && len(st.CurrentChain) == 0

	// If no local simulation path is available or budget is tiny, return best heuristic action immediately.
	if e.pool == nil || (!useReplay && !useShadow) || e.cfg.ThinkBudget < 5*time.Millisecond {
		return SearchResult{
			Response: cands[0].resp,
			Score:    cands[0].prior,
			Elapsed:  time.Since(start),
		}, nil
	}

	// Keep top MaxCandidates actions for root ISMCTS expansion.
	if len(cands) > e.cfg.MaxCandidates {
		cands = cands[:e.cfg.MaxCandidates]
	}

	// Convert priors into normalized softmax probabilities for PUCT exploration.
	priors := softmaxPriors(cands)

	searchCtx, cancel := context.WithTimeout(ctx, e.cfg.ThinkBudget)
	defer cancel()

	var (
		mu       sync.Mutex
		stats    = make([]armStat, len(cands))
		totalSim int
	)

	perspective := prompt.Player() & 0x1
	baseLogLen := len(actionLog)
	workers := 4
	if e.cfg.ThinkBudget >= 150*time.Millisecond {
		workers = 8
	}

	oppPool := e.oppFallbackPool
	if useShadow && len(liveCtx.OppFallbackPool) > 0 {
		oppPool = liveCtx.OppFallbackPool
	}

	_ = e.pool.RunParallel(searchCtx, workers, func(wCtx context.Context, env *ocgcore.Env, workerIdx int) error {
		rng := rand.New(rand.NewSource(int64(e.cfg.Seed) + int64(workerIdx+1)*7919 + time.Now().UnixNano()))
		var localLog [][]byte
		if useReplay {
			localLog = make([][]byte, baseLogLen+1)
			copy(localLog, actionLog)
		}

		for simIdx := 0; wCtx.Err() == nil; simIdx++ {
			// Select candidate arm via PUCT
			mu.Lock()
			armIdx := selectArmPUCT(stats, priors, totalSim, e.cfg.ExplorationC)
			if armIdx >= 0 {
				stats[armIdx].attempts++
			}
			mu.Unlock()
			if armIdx < 0 {
				break
			}

			var (
				val float64
				ok  bool
			)
			if useReplay {
				cfgCopy := *replayCfg
				localLog[baseLogLen] = cands[armIdx].resp
				val, ok = e.runRollout(wCtx, env, cfgCopy, localLog, perspective, rng)
			} else {
				val, ok = e.runShadowRollout(wCtx, env, st, idlePrompt, cands[armIdx].resp, liveCtx, oppPool, rng)
			}
			if !ok {
				mu.Lock()
				stats[armIdx].failures++
				mu.Unlock()
				continue
			}

			mu.Lock()
			stats[armIdx].visits++
			stats[armIdx].sumVal += val
			totalSim++
			mu.Unlock()
		}
		return nil
	})

	// Pick best arm by combined normalized MCTS mean + small prior tie-breaker.
	bestIdx := 0
	bestScore := math.Inf(-1)
	if totalSim == 0 {
		return SearchResult{
			Response: cands[0].resp,
			Score:    cands[0].prior,
			Elapsed:  time.Since(start),
		}, nil
	}
	for i := range cands {
		if stats[i].visits == 0 {
			continue
		}
		mean := stats[i].sumVal / float64(stats[i].visits)
		combined := mean + 0.05*cands[i].prior
		if combined > bestScore {
			bestScore = combined
			bestIdx = i
		}
	}

	return SearchResult{
		Response:    cands[bestIdx].resp,
		Score:       bestScore,
		Simulations: totalSim,
		Elapsed:     time.Since(start),
	}, nil
}

func (e *Engine) runRollout(
	ctx context.Context,
	env *ocgcore.Env,
	cfg ocgcore.DuelConfig,
	prefixLog [][]byte,
	perspective uint8,
	rng *rand.Rand,
) (float64, bool) {
	duel, err := env.NewDuel(cfg)
	if err != nil {
		return 0, false
	}
	defer duel.Close()

	res, err := duel.Replay(prefixLog)
	if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
		return 0, false
	}

	simState := state.NewBoardState()
	_ = simState.ApplyBatch(res.Messages)

	return e.finishRollout(ctx, duel, simState, res, perspective, rng)
}

func (e *Engine) runShadowRollout(
	ctx context.Context,
	env *ocgcore.Env,
	st *state.BoardState,
	livePrompt *protocol.SelectIdleCmdPrompt,
	liveResp []byte,
	liveCtx *LiveContext,
	oppPool []uint32,
	rng *rand.Rand,
) (float64, bool) {
	me := livePrompt.Player() & 0x1
	swap := st.TurnPlayer & 0x1
	shadowPerspective := me ^ swap

	sCfg := e.buildShadowStateConfig(st, me, swap, livePrompt.CanBP, liveCtx, oppPool, rng)
	duel, err := env.NewDuelFromState(sCfg)
	if err != nil {
		return 0, false
	}
	defer duel.Close()

	simState := state.NewBoardState()
	res, err := duel.Step()
	if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
		return 0, false
	}
	_ = simState.ApplyBatch(res.Messages)

	var decl []protocol.DeclarableCard
	if e.lookup != nil {
		decl = e.lookup.Declarable
	}

	// Step past any optional Draw/Standby triggers until we reach Main Phase 1 SelectIdleCmdPrompt.
	var shadowIdle *protocol.SelectIdleCmdPrompt
	for pre := 0; pre < 8; pre++ {
		if ctx.Err() != nil {
			return 0, false
		}
		if res.Status != ocgcore.StatusAwaiting {
			return 0, false
		}
		pr, ok := extractLastPrompt(res.Messages)
		if !ok {
			return 0, false
		}
		if idle, isIdle := pr.(*protocol.SelectIdleCmdPrompt); isIdle {
			shadowIdle = idle
			break
		}
		var preResp []byte
		switch p := pr.(type) {
		case *protocol.SelectChainPrompt:
			if !p.Forced {
				preResp = protocol.EncodeI32Response(-1)
			}
		case *protocol.SelectEffectYNPrompt:
			preResp = protocol.EncodeI32Response(0)
		case *protocol.SelectYesNoPrompt:
			preResp = protocol.EncodeI32Response(0)
		}
		if preResp == nil {
			resps, err := protocol.LegalResponses(pr, decl)
			if err != nil || len(resps) == 0 {
				return 0, false
			}
			preResp = resps[0]
		}
		if err := duel.Respond(preResp); err != nil {
			return 0, false
		}
		res, err = duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
			return 0, false
		}
		_ = simState.ApplyBatch(res.Messages)
	}
	if shadowIdle == nil {
		return 0, false
	}

	shadowResp, matched := matchShadowIdleResponse(livePrompt, liveResp, shadowIdle, swap)
	if !matched {
		return 0, false
	}

	if err := duel.Respond(shadowResp); err != nil {
		return 0, false
	}
	res, err = duel.Step()
	if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
		return 0, false
	}
	_ = simState.ApplyBatch(res.Messages)
	// Hydrate reconstructed zones into simState so tactical rollout heuristics see the full shadow field.
	if res.Status == ocgcore.StatusAwaiting {
		_ = simState.SyncFromDuel(duel)
	}

	return e.finishRollout(ctx, duel, simState, res, shadowPerspective, rng)
}

func (e *Engine) finishRollout(
	ctx context.Context,
	duel *ocgcore.Duel,
	simState *state.BoardState,
	res ocgcore.StepResult,
	perspective uint8,
	rng *rand.Rand,
) (float64, bool) {
	var decl []protocol.DeclarableCard
	if e.lookup != nil {
		decl = e.lookup.Declarable
	}

	for depth := 0; depth < e.cfg.MaxRolloutDepth; depth++ {
		if ctx.Err() != nil {
			break
		}
		if res.Status == ocgcore.StatusEnd {
			simState.Winner = int8(res.Winner)
			simState.WinReason = res.WinReason
			return ScoreBoard(simState, perspective, e.lookup), true
		}
		if res.Status != ocgcore.StatusAwaiting {
			return 0, false
		}

		pr, ok := extractLastPrompt(res.Messages)
		if !ok {
			return 0, false
		}
		resps, err := protocol.LegalResponses(pr, decl)
		if err != nil || len(resps) == 0 {
			return 0, false
		}

		// Epsilon-greedy tactical rollout policy (85% greedy heuristic, 15% random exploration)
		var choice []byte
		if len(resps) == 1 || rng.Float64() < 0.15 {
			choice = resps[rng.Intn(len(resps))]
		} else {
			best := math.Inf(-1)
			for _, r := range resps {
				sc := ScorePromptAction(pr, r, simState, e.lookup)
				if sc > best {
					best = sc
					choice = r
				}
			}
		}

		if err := duel.Respond(choice); err != nil {
			return 0, false
		}
		res, err = duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
			return 0, false
		}
		_ = simState.ApplyBatch(res.Messages)
	}

	if res.Status == ocgcore.StatusEnd {
		simState.Winner = int8(res.Winner)
		simState.WinReason = res.WinReason
	} else {
		_ = simState.SyncFromDuel(duel)
	}
	return ScoreBoard(simState, perspective, e.lookup), true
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

func (e *Engine) buildShadowStateConfig(
	st *state.BoardState,
	me uint8,
	swap uint8,
	canBP bool,
	liveCtx *LiveContext,
	oppPool []uint32,
	rng *rand.Rand,
) ocgcore.StateConfig {
	flags := protocol.DuelModeMR5
	if st.Turn > 1 || canBP {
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

	cards := make([]ocgcore.PlacedCard, 0, 110)

	for liveP := uint8(0); liveP < 2; liveP++ {
		sp := liveP ^ swap
		ps := &st.Players[liveP]

		// 1. Hand
		for _, h := range ps.Hand {
			code := h.Code
			if code == 0 {
				code = sampleFrom(oppPool, 423705)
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
				code = sampleFrom(monPool, 423705)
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
				code = sampleFrom(stPool, 82732705)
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
			if ps.DeckCount > 0 && len(rem) > ps.DeckCount {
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
			if deckN <= 0 {
				deckN = 20
			}
			if deckN > 40 {
				deckN = 40
			}
			for i := 0; i < deckN; i++ {
				cards = append(cards, ocgcore.PlacedCard{
					Code:  sampleFrom(oppPool, 423705),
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

func selectArmPUCT(stats []armStat, priors []float64, total int, c float64) int {
	// Visit every candidate at least once first (using attempts so unmatchable shadow arms don't starve search).
	for i := range stats {
		if stats[i].attempts == 0 {
			return i
		}
	}
	sqrtN := math.Sqrt(float64(total + 1))
	bestIdx := -1
	bestU := math.Inf(-1)
	for i := range stats {
		if stats[i].visits == 0 && stats[i].failures >= 2 {
			continue
		}
		q := 0.0
		if stats[i].visits > 0 {
			q = stats[i].sumVal / float64(stats[i].visits)
		}
		// Scale Q smoothly into [-1, 1] via tanh so exploration term stays balanced across board scores
		qNorm := math.Tanh(q / 25.0)
		u := qNorm + c*priors[i]*sqrtN/float64(1+stats[i].visits)
		if u > bestU {
			bestU = u
			bestIdx = i
		}
	}
	return bestIdx
}

// String summary helper for logging.
func (r SearchResult) String() string {
	return fmt.Sprintf("sims=%d score=%.2f elapsed=%s", r.Simulations, r.Score, r.Elapsed.Round(time.Millisecond))
}

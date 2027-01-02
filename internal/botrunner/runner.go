package botrunner

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"edopbot/internal/carddb"
	"edopbot/internal/deckbuilder"
	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/replay"
	"edopbot/internal/search"
	"edopbot/internal/state"
)

const defaultLogCapacity = 250

// IdleCycleDetector tracks per-turn (BoardState.StateHash(), canonicalIdleKey) pairs
// to break true non-HOPT infinite loops without prematurely terminating long distinct combos.
type IdleCycleDetector struct {
	lastTurn       int
	seenIdleStates map[uint64]int
}

func NewIdleCycleDetector() *IdleCycleDetector {
	return &IdleCycleDetector{
		lastTurn:       -1,
		seenIdleStates: make(map[uint64]int),
	}
}

func (d *IdleCycleDetector) Reset() {
	d.lastTurn = -1
	clear(d.seenIdleStates)
}

func idleStateActionHash(stateHash uint64, actionKey string) uint64 {
	const fnvPrime64 uint64 = 1099511628211
	h := stateHash ^ 0x9e3779b97f4a7c15
	h *= fnvPrime64
	for i := 0; i < len(actionKey); i++ {
		h ^= uint64(actionKey[i])
		h *= fnvPrime64
	}
	return h
}

func promptActionCardCode(prompt protocol.Prompt, response []byte) uint32 {
	if len(response) < 4 {
		return 0
	}
	value := binary.LittleEndian.Uint32(response[:4])
	switch p := prompt.(type) {
	case *protocol.SelectIdleCmdPrompt:
		cmdType := value & 0xffff
		idx := int(value >> 16)
		switch cmdType {
		case 0:
			if idx < len(p.Summonable) {
				return p.Summonable[idx].Code
			}
		case 1:
			if idx < len(p.SpSummonable) {
				return p.SpSummonable[idx].Code
			}
		case 5:
			if idx < len(p.Activatables) {
				return p.Activatables[idx].Code
			}
		}
	case *protocol.SelectBattleCmdPrompt:
		if value&0xffff == 0 {
			idx := int(value >> 16)
			if idx < len(p.Activatables) {
				return p.Activatables[idx].Code
			}
		}
	case *protocol.SelectChainPrompt:
		choice := int32(value)
		if choice >= 0 && int(choice) < len(p.Chains) {
			return p.Chains[choice].Code
		}
	case *protocol.SelectEffectYNPrompt:
		if int32(value) == 1 {
			return p.Code
		}
	}
	return 0
}

// RecordDecision keeps prompt-derived state identical in matches and benchmarks.
func RecordDecision(board *state.BoardState, prompt protocol.Prompt, resp []byte, lookup *search.CardLookup) {
	board.RecordPromptAction(prompt, resp)
	if code := promptActionCardCode(prompt, resp); code != 0 && lookup != nil {
		if card := lookup.Get(code); card != nil && (card.RoleMask.Has(carddb.RoleBoardBreaker) || card.Scores[carddb.IdxBoardBreaker] >= 0.5) {
			board.SelfBoardBreakersUsed++
		}
	}
}

// Check records (board.StateHash(), canonicalIdleKey) for the current turn.
// When the exact same (stateHash, action) repeats >= 3 times in the same turn,
// it forces Battle Phase (if CanBP) or End Phase (if CanEP).
func (d *IdleCycleDetector) Check(board *state.BoardState, idle *protocol.SelectIdleCmdPrompt, resp []byte) ([]byte, bool) {
	if board.Turn != d.lastTurn {
		d.lastTurn = board.Turn
		clear(d.seenIdleStates)
	}
	actionKey := search.CanonicalActionKey(idle, resp)
	if actionKey == "idle:6" || actionKey == "idle:7" {
		return resp, false
	}
	// Response counters increase even when a cancelled action restores the
	// same board. Keep them in the search hash but ignore them for cycles.
	position := *board
	position.SelfActionsThisTurn = 0
	position.SelfBoardBreakersUsed = 0
	position.PendingEffect = 0 // Returning to idle cancelled any uncommitted activation.
	key := idleStateActionHash(position.StateHash(), actionKey)
	d.seenIdleStates[key]++
	if d.seenIdleStates[key] >= 3 {
		if idle.CanBP {
			return protocol.EncodeCmdResponse(6, 0), true
		}
		if idle.CanEP {
			return protocol.EncodeCmdResponse(7, 0), true
		}
	}
	return resp, false
}

// RunConfig configures one live EDOPro bot session.
type RunConfig struct {
	Client        protocol.ClientConfig
	Engine        *search.Engine // Optional prebuilt search engine; created from Pool+Lookup+ThinkBudget if nil.
	Pool          *ocgcore.WorkerPool
	Lookup        *search.CardLookup
	Catalog       *deckbuilder.DeckTypeCatalog
	OpponentPrior []uint32 // optional open main deck list for hand-trap estimates
	Format        string
	ReplayDir     string // Optional directory to save live duels as EDOPro-playable .yrpX replays.
	TraceDir      string // Optional directory to save per-decision JSONL traces alongside replays.
	ThinkBudget   time.Duration
	Verbose       bool
	Loop          bool
	OnLog         func(line string)
}

// StatusSnapshot is a thread-safe snapshot of the live bot session for CLI/GUI telemetry.
type StatusSnapshot struct {
	Running              bool     `json:"running"`
	Connected            bool     `json:"connected"`
	Protocol             string   `json:"protocol"`
	Turn                 int      `json:"turn"`
	SelfLP               int32    `json:"self_lp"`
	OppLP                int32    `json:"opp_lp"`
	Phase                string   `json:"phase"`
	LastAction           string   `json:"last_action"`
	Sims                 int      `json:"sims"`
	InferredOppDeck      string   `json:"inferred_opp_deck"`
	InferredOppArchetype string   `json:"inferred_opp_archetype"`
	SideEvents           []string `json:"side_events,omitempty"`
	LastError            string   `json:"last_error,omitempty"`
	Logs                 []string `json:"logs"`
}

// Runner manages a live EDOPro bot session with lifecycle control and a bounded log ring buffer.
type Runner struct {
	mu      sync.RWMutex
	running bool
	cancel  context.CancelFunc
	done    chan struct{}

	connected            bool
	protocol             string
	turn                 int
	selfLP               int32
	oppLP                int32
	phase                string
	lastAction           string
	sims                 int
	inferredOppArchetype string
	sideEvents           []string
	lastError            string

	logBuf  []string
	logCap  int
	logHead int
	logLen  int
}

// NewRunner creates an idle Runner with a bounded log ring buffer.
func NewRunner() *Runner {
	return &Runner{
		selfLP: 8000,
		oppLP:  8000,
		logCap: defaultLogCapacity,
		logBuf: make([]string, defaultLogCapacity),
	}
}

func (r *Runner) appendLog(line string) {
	ts := time.Now().Format("15:04:05")
	entry := fmt.Sprintf("[%s] %s", ts, line)
	r.mu.Lock()
	if r.logCap > 0 {
		idx := (r.logHead + r.logLen) % r.logCap
		if r.logLen == r.logCap {
			r.logHead = (r.logHead + 1) % r.logCap
		} else {
			r.logLen++
		}
		r.logBuf[idx] = entry
	}
	r.mu.Unlock()
}

func (r *Runner) snapshotLogsLocked() []string {
	if r.logLen == 0 {
		return []string{}
	}
	out := make([]string, r.logLen)
	for i := 0; i < r.logLen; i++ {
		out[i] = r.logBuf[(r.logHead+i)%r.logCap]
	}
	return out
}

// Status returns a snapshot of the live duel state and log ring buffer.
func (r *Runner) Status() StatusSnapshot {
	if r == nil {
		return StatusSnapshot{Logs: []string{}}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	sideEv := append([]string(nil), r.sideEvents...)
	return StatusSnapshot{
		Running:              r.running,
		Connected:            r.connected,
		Protocol:             r.protocol,
		Turn:                 r.turn,
		SelfLP:               r.selfLP,
		OppLP:                r.oppLP,
		Phase:                r.phase,
		LastAction:           r.lastAction,
		Sims:                 r.sims,
		InferredOppDeck:      r.inferredOppArchetype,
		InferredOppArchetype: r.inferredOppArchetype,
		SideEvents:           sideEv,
		LastError:            r.lastError,
		Logs:                 r.snapshotLogsLocked(),
	}
}

// Start launches a live bot session in the background. Call Stop() to cancel cleanly.
func (r *Runner) Start(parentCtx context.Context, cfg RunConfig) error {
	if r == nil {
		return errors.New("botrunner: nil runner")
	}
	if len(cfg.Client.MainDeck) < 40 {
		return fmt.Errorf("botrunner: main deck must have at least 40 cards (got %d)", len(cfg.Client.MainDeck))
	}

	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return errors.New("bot session is already running")
	}
	cfg.Client.Protocol = protocol.NormalizeProtocolDialect(cfg.Client.Protocol)
	cfg.Client.Verbose = cfg.Verbose
	runCtx, cancel := context.WithCancel(parentCtx)
	done := make(chan struct{})
	r.running = true
	r.protocol = string(cfg.Client.Protocol)
	r.cancel = cancel
	r.done = done
	r.connected = false
	r.turn = 0
	r.selfLP = 8000
	r.oppLP = 8000
	r.phase = ""
	r.lastAction = ""
	r.sims = 0
	r.inferredOppArchetype = ""
	r.sideEvents = nil
	r.lastError = ""
	r.logHead = 0
	r.logLen = 0
	r.mu.Unlock()

	r.appendLog(fmt.Sprintf("Starting bot %q (%s %s:%d, %d Main / %d Extra / %d Side)",
		cfg.Client.Name, cfg.Client.Mode, cfg.Client.Host, cfg.Client.Port,
		len(cfg.Client.MainDeck), len(cfg.Client.ExtraDeck), len(cfg.Client.SideDeck)))

	go func() {
		defer close(done)
		defer func() {
			cancel()
			r.mu.Lock()
			r.running = false
			r.connected = false
			r.cancel = nil
			r.mu.Unlock()
		}()

		backoff := 2 * time.Second
		const maxBackoff = 30 * time.Second
		for {
			err := r.RunSession(runCtx, cfg)
			if err != nil && runCtx.Err() == nil {
				r.mu.Lock()
				r.lastError = err.Error()
				r.connected = false
				r.mu.Unlock()
				r.appendLog("Session error: " + err.Error())
				if cfg.OnLog != nil {
					cfg.OnLog("Session error: " + err.Error())
				}
			} else if err == nil {
				backoff = 2 * time.Second
			}
			if !cfg.Loop || runCtx.Err() != nil {
				r.appendLog("Bot session stopped.")
				return
			}
			wait := backoff
			if err != nil {
				backoff *= 2
				if backoff > maxBackoff {
					backoff = maxBackoff
				}
			}
			r.appendLog(fmt.Sprintf("Waiting %s before reconnecting for next duel...", wait))
			select {
			case <-runCtx.Done():
				return
			case <-time.After(wait):
			}
		}
	}()
	return nil
}

// Stop cancels any active bot session and waits for clean shutdown.
func (r *Runner) Stop() {
	if r == nil {
		return
	}
	r.mu.Lock()
	cancel := r.cancel
	done := r.done
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// RunSession executes a single synchronous live EDOPro TCP client session using the shared
// ISMCTS engine, opponent archetype inference, idle cycle guard, and Bo3 automatic side-decking.
func (r *Runner) RunSession(ctx context.Context, cfg RunConfig) error {
	cfg.Client.Protocol = protocol.NormalizeProtocolDialect(cfg.Client.Protocol)
	cfg.Client.Verbose = cfg.Verbose
	engine := cfg.Engine
	if engine == nil {
		think := cfg.ThinkBudget
		if think <= 0 {
			think = 400 * time.Millisecond
		}
		engine = search.NewEngine(cfg.Pool, cfg.Lookup, search.Config{
			ThinkBudget: think,
		})
	}

	var oppProfiles map[string][]uint32
	if cfg.Catalog != nil {
		oppProfiles = cfg.Catalog.BuildOppDeckProfiles(cfg.Lookup, cfg.Format)
	}
	liveCtx := &search.LiveContext{
		SelfMainDeck:    append([]uint32(nil), cfg.Client.MainDeck...),
		SelfExtraDeck:   append([]uint32(nil), cfg.Client.ExtraDeck...),
		OppDeckProfiles: oppProfiles,
	}

	board := state.NewBoardState()
	cycleGuard := NewIdleCycleDetector()
	var liveMu sync.Mutex
	matchOppSeen := make(map[uint32]int)
	mergeMatchOppSeen := func(codes []uint32) {
		if len(codes) == 0 {
			return
		}
		counts := make(map[uint32]int, len(codes))
		for _, c := range codes {
			if c != 0 {
				counts[c]++
			}
		}
		liveMu.Lock()
		for c, cnt := range counts {
			if cnt > matchOppSeen[c] {
				matchOppSeen[c] = cnt
			}
		}
		flat := make([]uint32, 0, len(matchOppSeen)*2)
		for c, cnt := range matchOppSeen {
			for i := 0; i < cnt; i++ {
				flat = append(flat, c)
			}
		}
		liveCtx.OppMatchSeenCards = flat
		liveMu.Unlock()
	}

	emitLog := func(line string) {
		if r != nil {
			r.appendLog(line)
		}
		if cfg.OnLog != nil {
			cfg.OnLog(line)
		}
	}

	var (
		recordedPkts []replay.Packet
		gameCount    int
		traceWriter  *search.TraceWriter
		traceStep    int
		curOppArch   string
	)
	closeTrace := func() {
		if traceWriter != nil {
			_ = traceWriter.Close()
			traceWriter = nil
		}
	}
	defer closeTrace()
	flushReplay := func() {
		if strings.TrimSpace(cfg.ReplayDir) == "" || len(recordedPkts) == 0 {
			return
		}
		if gameCount == 0 {
			gameCount = 1
		}
		now := time.Now()
		fileName := fmt.Sprintf("online_%s_g%03d.yrpX", now.Format("20060102_150405"), gameCount)
		fullPath := filepath.Join(cfg.ReplayDir, fileName)
		p0, p1 := cfg.Client.Name, "Opponent"
		if (board.SelfPlayer & 0x1) == 1 {
			p0, p1 = "Opponent", cfg.Client.Name
		}
		if err := replay.WriteYRPXWithMeta(fullPath, replay.YRPXMeta{
			Player0:   p0,
			Player1:   p1,
			Timestamp: uint32(now.Unix()),
		}, recordedPkts); err != nil {
			emitLog(fmt.Sprintf("[replay] Failed to save %s: %v", fullPath, err))
		} else {
			emitLog(fmt.Sprintf("[replay] Saved live duel (%d packets) -> %s", len(recordedPkts), fullPath))
		}
		recordedPkts = nil
	}

	updateFromBoard := func() {
		if r == nil {
			return
		}
		selfP := board.SelfPlayer & 0x1
		oppP := 1 - selfP
		r.mu.Lock()
		r.turn = board.Turn
		r.selfLP = board.Players[selfP].LP
		r.oppLP = board.Players[oppP].LP
		r.phase = formatPhaseName(board.Phase)
		r.mu.Unlock()
	}

	cli := protocol.NewClient(cfg.Client, protocol.ClientHandlers{
		OnLog: func(format string, args ...any) {
			msg := fmt.Sprintf(format, args...)
			if r != nil {
				if strings.HasPrefix(msg, "Connected to") || strings.HasPrefix(msg, "Joined room") || strings.HasPrefix(msg, "Joined classic room") || msg == "Duel started" {
					r.mu.Lock()
					r.connected = true
					r.mu.Unlock()
				}
			}
			emitLog("[" + string(cfg.Client.Protocol) + "] " + msg)
		},
		OnDuelStart: func() {
			board.Reset()
			cycleGuard.Reset()
			engine.ResetSearchMemory()
			engine.BeliefTracker().LoadOpponentPriorDeck(cfg.OpponentPrior, cfg.Lookup)
			recordedPkts = nil
			closeTrace()
			gameCount++
			traceStep = 0
			curOppArch = ""
			if strings.TrimSpace(cfg.TraceDir) != "" {
				tPath := filepath.Join(cfg.TraceDir, fmt.Sprintf("online_%s_g%03d.trace.jsonl", time.Now().Format("20060102_150405"), gameCount))
				if tw, err := search.NewTraceWriter(tPath); err == nil {
					traceWriter = tw
				} else {
					emitLog(fmt.Sprintf("[trace] Failed to open %s: %v", tPath, err))
				}
			}
			liveMu.Lock()
			carryover := append([]uint32(nil), liveCtx.OppMatchSeenCards...)
			liveMu.Unlock()
			if len(carryover) > 0 {
				engine.BeliefTracker().SeedMatchSeenCards(carryover, cfg.Lookup)
			}
			carriedArch := ""
			if len(carryover) > 0 {
				oppP := 1 - (board.SelfPlayer & 0x1)
				carriedArch, _ = search.InferOpponentArchetype(board, oppP, liveCtx, cfg.Lookup)
			}
			if r != nil {
				r.mu.Lock()
				r.connected = true
				r.turn = 0
				r.selfLP = 8000
				r.oppLP = 8000
				r.phase = "Start"
				r.inferredOppArchetype = carriedArch
				r.mu.Unlock()
			}
			if carriedArch != "" {
				emitLog(fmt.Sprintf("[intel] Bo3 carryover opponent archetype: %s (%d seen cards)", carriedArch, len(carryover)))
			}
		},
		OnDuelEnd: func() {
			flushReplay()
			closeTrace()
			updateFromBoard()
			oppP := 1 - (board.SelfPlayer & 0x1)
			mergeMatchOppSeen(collectRevealedPlayerCards(board, oppP))
			engine.ResetSearchMemory()
		},
		OnChangeSide: func(lastWon bool, oppSeenCards []uint32, main, extra, side []uint32) ([]uint32, []uint32, []uint32) {
			mergeMatchOppSeen(oppSeenCards)
			if cfg.Lookup == nil || len(side) == 0 {
				return main, extra, side
			}
			// After losing we pick turn order (PreferFirst); after winning we expect opponent to pick 1st.
			expectFirst := false
			if !lastWon {
				expectFirst = cfg.Client.PreferFirst
			}
			curDeck := &deckbuilder.Deck{
				Name:  "live",
				Main:  append([]uint32(nil), main...),
				Extra: append([]uint32(nil), extra...),
				Side:  append([]uint32(nil), side...),
			}
			sided := deckbuilder.ApplySidePlan(curDeck, nil, expectFirst, oppSeenCards, cfg.Lookup)
			if sided == nil || len(sided.Main) != len(main) || len(sided.Extra) != len(extra) || len(sided.Side) != len(side) {
				return main, extra, side
			}
			liveMu.Lock()
			liveCtx.SelfMainDeck = append([]uint32(nil), sided.Main...)
			liveCtx.SelfExtraDeck = append([]uint32(nil), sided.Extra...)
			liveMu.Unlock()

			swaps := countDeckDiffs(main, sided.Main)
			dir := "Going 2nd"
			if expectFirst {
				dir = "Going 1st"
			}
			ev := fmt.Sprintf("Bo3 Side (%s, lastWon=%v, oppSeen=%d): swapped %d cards", dir, lastWon, len(oppSeenCards), swaps)
			if r != nil {
				r.mu.Lock()
				r.sideEvents = append(r.sideEvents, ev)
				r.mu.Unlock()
			}
			emitLog("[side] " + ev)
			return sided.Main, sided.Extra, sided.Side
		},
		OnGameMsg: func(msg protocol.RawMsg) {
			if strings.TrimSpace(cfg.ReplayDir) != "" {
				// Record resolved duel frames (exclude interactive SELECT/ANNOUNCE prompts).
				if msg.Type == protocol.MsgStart || msg.Type == protocol.MsgWin || msg.Type == protocol.MsgHint || msg.Type >= protocol.MsgConfirmDeckTop {
					bodyCopy := make([]byte, len(msg.Body))
					copy(bodyCopy, msg.Body)
					recordedPkts = append(recordedPkts, replay.Packet{Message: msg.Type, Body: bodyCopy})
				}
			}
			board.ApplyMsgWithDialect(msg, cfg.Client.Protocol)
			engine.BeliefTracker().ObserveProtocolMsg(msg, cfg.Client.Protocol, board, board.SelfPlayer, cfg.Lookup)
			updateFromBoard()
			if msg.Type == protocol.MsgWin {
				emitLog(fmt.Sprintf("[duel] MSG_WIN: winner=%d reason=%d (Turn %d, LP %d vs %d)",
					board.Winner, board.WinReason, board.Turn, board.Players[0].LP, board.Players[1].LP))
				flushReplay()
			}
			if msg.Type == protocol.MsgMove || msg.Type == protocol.MsgChaining || msg.Type == protocol.MsgPosChange {
				oppP := 1 - (board.SelfPlayer & 0x1)
				if arch, _ := search.InferOpponentArchetype(board, oppP, liveCtx, cfg.Lookup); arch != "" {
					curOppArch = arch
					changed := false
					if r != nil {
						r.mu.Lock()
						if r.inferredOppArchetype != arch {
							r.inferredOppArchetype = arch
							changed = true
						}
						r.mu.Unlock()
					}
					if changed {
						emitLog(fmt.Sprintf("[intel] Inferred opponent archetype: %s", arch))
					}
				}
			}
		},
		OnPrompt: func(pCtx context.Context, prompt protocol.Prompt) ([]byte, error) {
			liveMu.Lock()
			curLive := liveCtx
			liveMu.Unlock()

			res, err := engine.ChooseAction(pCtx, board, prompt, nil, board.ActionLog, curLive)
			if err != nil {
				return nil, fmt.Errorf("engine.ChooseAction: %w", err)
			}
			resp := res.Response
			cycleBroke := false
			if idle, ok := prompt.(*protocol.SelectIdleCmdPrompt); ok {
				if override, broke := cycleGuard.Check(board, idle, resp); broke {
					resp = override
					cycleBroke = true
					emitLog(fmt.Sprintf("[guard] Broke repeated idle cycle on Turn %d", board.Turn))
				}
			}
			if traceWriter != nil {
				traceStep++
				_ = traceWriter.Record(search.BuildDecisionTraceEntry(traceStep, board, prompt, res, resp, cfg.Lookup, curOppArch, cycleBroke, engine.BeliefTracker()))
			}
			RecordDecision(board, prompt, resp, cfg.Lookup)
			actDesc := search.CanonicalActionKey(prompt, resp)
			if r != nil {
				r.mu.Lock()
				r.lastAction = actDesc
				r.sims = res.Simulations
				r.mu.Unlock()
			}
			if cfg.Verbose {
				alts := res.FormatCandidates(2)
				if alts != "" {
					emitLog(fmt.Sprintf("[bot] turn=%d phase=%s action=%s (%s; %s)",
						board.Turn, formatPhaseName(board.Phase), actDesc, res.String(), alts))
				} else {
					emitLog(fmt.Sprintf("[bot] turn=%d phase=%s action=%s (%s)",
						board.Turn, formatPhaseName(board.Phase), actDesc, res.String()))
				}
			} else if res.Simulations >= 4 {
				if alts := res.FormatCandidates(2); alts != "" {
					emitLog(fmt.Sprintf("[eval] T%d %s: %s (Q=%.2f, %d sims) | %s",
						board.Turn, formatPhaseName(board.Phase), actDesc, res.Score, res.Simulations, alts))
				}
			}
			return resp, nil
		},
	})
	return cli.Run(ctx)
}

func collectRevealedPlayerCards(st *state.BoardState, player uint8) []uint32 {
	if st == nil {
		return nil
	}
	ps := &st.Players[player&0x1]
	var out []uint32
	add := func(code uint32) {
		if code != 0 {
			out = append(out, code)
		}
	}
	for _, c := range ps.Hand {
		add(c.Code)
	}
	for _, c := range ps.MZone {
		if c != nil {
			add(c.Code)
		}
	}
	for _, c := range ps.SZone {
		if c != nil {
			add(c.Code)
		}
	}
	for _, c := range ps.Grave {
		add(c.Code)
	}
	for _, c := range ps.Removed {
		add(c.Code)
	}
	for _, c := range ps.Extra {
		add(c.Code)
	}
	return out
}

func countDeckDiffs(before, after []uint32) int {
	cA := make(map[uint32]int, len(before))
	for _, c := range before {
		cA[c]++
	}
	cB := make(map[uint32]int, len(after))
	for _, c := range after {
		cB[c]++
	}
	added := 0
	for k, v := range cB {
		if v > cA[k] {
			added += v - cA[k]
		}
	}
	return added
}

func formatPhaseName(phase uint16) string {
	switch phase {
	case protocol.PhaseDraw:
		return "DP"
	case protocol.PhaseStandby:
		return "SP"
	case protocol.PhaseMain1:
		return "MP1"
	case protocol.PhaseBattleStart, protocol.PhaseBattleStep, protocol.PhaseDamage, protocol.PhaseDamageCal, protocol.PhaseBattle:
		return "BP"
	case protocol.PhaseMain2:
		return "MP2"
	case protocol.PhaseEnd:
		return "EP"
	default:
		if phase == 0 {
			return ""
		}
		return fmt.Sprintf("0x%x", phase)
	}
}

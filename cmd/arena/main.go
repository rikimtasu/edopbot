package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"sort"
	"strings"
	"sync"
	"time"

	"edopbot/internal/botrunner"
	"edopbot/internal/deckbuilder"
	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/replay"
	"edopbot/internal/search"
	"edopbot/internal/state"
)

type arenaBot struct {
	name   string
	deck   *deckbuilder.Deck
	engine *search.Engine
}

type arenaStats struct {
	name       string
	wins       int
	losses     int
	draws      int
	games      int
	totalTurns int
}

type matchConfig struct {
	games         int
	swapFirst     bool
	pairedSeeds   bool
	maxSteps      int
	gameTimeout   time.Duration
	baseSeed      uint64
	replayDir     string
	traceDir      string
	datasetWriter *ptieDatasetWriter
	verbose       bool
}

type stepOutcome struct {
	res ocgcore.StepResult
	err error
}

type duelCmd struct {
	isStep bool
	resp   []byte
	stepCh chan stepOutcome
	errCh  chan error
}

// arenaDuelRunner owns a single ocgcore.Duel on one OS-locked goroutine so NewDuel,
// Respond, Step, and Close always execute on the same OS thread and Close still runs
// after an in-flight Step returns even if the game context timed out.
type arenaDuelRunner struct {
	dialect   protocol.ProtocolDialect
	cmds      chan duelCmd
	stop      chan struct{}
	closeOnce sync.Once
}

func (r *arenaDuelRunner) ProtocolDialect() protocol.ProtocolDialect {
	if r == nil || r.dialect == "" {
		return protocol.DialectEDOPro
	}
	return r.dialect
}

func poolForThink(pool *ocgcore.WorkerPool, budget time.Duration) *ocgcore.WorkerPool {
	if budget <= 0 {
		return nil
	}
	return pool
}

func startArenaDuel(ctx context.Context, env *ocgcore.Env, cfg ocgcore.DuelConfig) (*arenaDuelRunner, error) {
	r := &arenaDuelRunner{
		dialect: env.ProtocolDialect(),
		cmds:    make(chan duelCmd, 1),
		stop:    make(chan struct{}),
	}
	initErr := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		duel, err := env.NewDuel(cfg)
		initErr <- err
		if err != nil {
			return
		}
		defer duel.Close()

		for {
			select {
			case <-r.stop:
				return
			case cmd := <-r.cmds:
				if cmd.isStep {
					res, serr := duel.Step()
					cmd.stepCh <- stepOutcome{res: res, err: serr}
				} else {
					cmd.errCh <- duel.Respond(cmd.resp)
				}
			}
		}
	}()

	select {
	case err := <-initErr:
		if err != nil {
			return nil, err
		}
		return r, nil
	case <-ctx.Done():
		r.Close()
		return nil, ctx.Err()
	}
}

func (r *arenaDuelRunner) Step(ctx context.Context) (ocgcore.StepResult, error, bool) {
	if ctx.Err() != nil {
		return ocgcore.StepResult{}, ctx.Err(), true
	}
	ch := make(chan stepOutcome, 1)
	select {
	case r.cmds <- duelCmd{isStep: true, stepCh: ch}:
	case <-ctx.Done():
		return ocgcore.StepResult{}, ctx.Err(), true
	case <-r.stop:
		return ocgcore.StepResult{}, fmt.Errorf("duel runner closed"), false
	}
	select {
	case out := <-ch:
		return out.res, out.err, false
	case <-ctx.Done():
		return ocgcore.StepResult{}, ctx.Err(), true
	}
}

func (r *arenaDuelRunner) Respond(ctx context.Context, resp []byte) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	ch := make(chan error, 1)
	select {
	case r.cmds <- duelCmd{isStep: false, resp: resp, errCh: ch}:
	case <-ctx.Done():
		return ctx.Err()
	case <-r.stop:
		return fmt.Errorf("duel runner closed")
	}
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *arenaDuelRunner) Close() {
	if r == nil {
		return
	}
	r.closeOnce.Do(func() {
		close(r.stop)
	})
}

type matchResult struct {
	winsA        int
	winsB        int
	draws        int
	firstWins    int
	secondWins   int
	totalTurns   int
	savedReplays int
	pairSweepsA  int
	pairSweepsB  int
	pairSplits   int
	pairDeltas   []int
}

func loadOrBuildDeck(
	ctx context.Context,
	label string,
	deckPath string,
	autoBuild string,
	format string,
	lookup *search.CardLookup,
	catalog *deckbuilder.DeckTypeCatalog,
	banlists *deckbuilder.BanlistCatalog,
	seed uint64,
) (string, *deckbuilder.Deck, error) {
	if strings.TrimSpace(autoBuild) != "" {
		if catalog == nil {
			return "", nil, fmt.Errorf("%s: deck_types.json catalog required for -autobuild", label)
		}
		if banlists == nil {
			return "", nil, fmt.Errorf("%s: banlists required for -autobuild", label)
		}
		fmtChoice := format
		if fmtChoice == "" {
			fmtChoice = deckbuilder.FormatTCG
		}
		res, err := deckbuilder.AutoBuildDeck(ctx, lookup, catalog, banlists, nil, deckbuilder.AutoBuildConfig{
			DeckType:       autoBuild,
			Format:         fmtChoice,
			TargetMainSize: 40,
			TargetSideSize: 15,
			Optimize:       true,
			Generations:    20,
			Seed:           seed,
		})
		if err != nil {
			return "", nil, fmt.Errorf("%s: AutoBuildDeck(%q): %w", label, autoBuild, err)
		}
		return res.DeckTypeName, res.Deck, nil
	}
	deck, err := deckbuilder.LoadYDK(deckPath)
	if err != nil {
		return "", nil, fmt.Errorf("%s: LoadYDK(%q): %w", label, deckPath, err)
	}
	if strings.TrimSpace(format) != "" && banlists != nil {
		bl := banlists.Get(format)
		if issues := deckbuilder.ValidateWithBanlist(deck, lookup, bl); len(issues) > 0 {
			repaired, adjustments := deckbuilder.RepairDeckForBanlist(deck, lookup, bl)
			if repaired == nil {
				return "", nil, fmt.Errorf("%s: could not repair deck for %s", label, bl.Name)
			}
			if remaining := deckbuilder.ValidateWithBanlist(repaired, lookup, bl); len(remaining) > 0 {
				return "", nil, fmt.Errorf("%s: deck remains invalid for %s after repair: %s", label, bl.Name, strings.Join(remaining, "; "))
			}
			for _, adjustment := range adjustments {
				log.Printf("%s: %s", label, adjustment)
			}
			deck = repaired
		}
	}
	base := strings.TrimSuffix(filepath.Base(deckPath), filepath.Ext(deckPath))
	return base, deck, nil
}

func resolveRosterEntries(
	ctx context.Context,
	rosterCSV string,
	topMeta int,
	format string,
	lookup *search.CardLookup,
	catalog *deckbuilder.DeckTypeCatalog,
	banlists *deckbuilder.BanlistCatalog,
	pool *ocgcore.WorkerPool,
	think time.Duration,
	baseSeed uint64,
) ([]arenaBot, error) {
	var specs []string
	if strings.TrimSpace(rosterCSV) != "" {
		for _, part := range strings.Split(rosterCSV, ",") {
			s := strings.TrimSpace(part)
			if s == "" {
				continue
			}
			if st, serr := os.Stat(s); serr == nil && st.IsDir() {
				entries, rerr := os.ReadDir(s)
				if rerr != nil {
					return nil, fmt.Errorf("read roster dir %q: %w", s, rerr)
				}
				for _, ent := range entries {
					if !ent.IsDir() && strings.HasSuffix(strings.ToLower(ent.Name()), ".ydk") {
						specs = append(specs, filepath.Join(s, ent.Name()))
					}
				}
				continue
			}
			specs = append(specs, s)
		}
	} else if topMeta > 0 {
		if catalog == nil {
			return nil, fmt.Errorf("-top-meta requires a valid deck_types.json catalog")
		}
		summaries := catalog.Summaries(format)
		for _, sm := range summaries {
			if len(specs) >= topMeta {
				break
			}
			specs = append(specs, sm.Name)
		}
	}
	if len(specs) < 2 {
		return nil, fmt.Errorf("round-robin requires at least 2 decks (got %d)", len(specs))
	}

	bots := make([]arenaBot, 0, len(specs))
	seenNames := make(map[string]int, len(specs))
	for i, spec := range specs {
		var (
			name string
			deck *deckbuilder.Deck
			err  error
		)
		isYDK := strings.HasSuffix(strings.ToLower(spec), ".ydk")
		if !isYDK {
			if st, serr := os.Stat(spec); serr == nil && !st.IsDir() {
				isYDK = true
			}
		}
		if isYDK {
			name, deck, err = loadOrBuildDeck(ctx, fmt.Sprintf("Roster[%d]", i+1), spec, "", format, lookup, catalog, banlists, baseSeed+uint64(i)*997)
		} else {
			name, deck, err = loadOrBuildDeck(ctx, fmt.Sprintf("Roster[%d]", i+1), "", spec, format, lookup, catalog, banlists, baseSeed+uint64(i)*997)
		}
		if err != nil {
			log.Printf("Skipping roster entry %q: %v", spec, err)
			continue
		}
		seenNames[name]++
		if seenNames[name] > 1 {
			name = fmt.Sprintf("%s #%d", name, seenNames[name])
		}
		bots = append(bots, arenaBot{
			name:   name,
			deck:   deck,
			engine: search.NewEngine(pool, lookup, search.Config{ThinkBudget: think}),
		})
	}
	if len(bots) < 2 {
		return nil, fmt.Errorf("fewer than 2 roster decks built successfully")
	}
	return bots, nil
}

func playMatch(
	ctx context.Context,
	env *ocgcore.Env,
	lookup *search.CardLookup,
	oppProfiles map[string][]uint32,
	botA arenaBot,
	botB arenaBot,
	cfg matchConfig,
	replayPrefix string,
) matchResult {
	var out matchResult
	pairOutcomeFirst := 0 // +1 = A won, -1 = B won, 0 = draw
	for g := 1; g <= cfg.games; g++ {
		start := time.Now()
		seatBots := [2]arenaBot{botA, botB}
		aSeat := 0
		if (cfg.swapFirst || cfg.pairedSeeds) && g%2 == 0 {
			seatBots = [2]arenaBot{botB, botA}
			aSeat = 1
		}

		seedIdx := uint64(g)
		if cfg.pairedSeeds {
			// Reuse identical RNG seed across each (odd, even) game pair with seats swapped.
			seedIdx = uint64((g + 1) / 2)
		}
		gameSeed := [4]uint64{
			cfg.baseSeed + seedIdx*1009,
			cfg.baseSeed + seedIdx*2017 + 17,
			cfg.baseSeed + seedIdx*3023 + 31,
			cfg.baseSeed + seedIdx*4049 + 73,
		}
		duelCfg := ocgcore.DuelConfig{
			Seed:      gameSeed,
			Flags:     protocol.DuelModeMR5,
			LP:        [2]uint32{8000, 8000},
			StartHand: [2]uint32{5, 5},
			DrawCount: [2]uint32{1, 1},
			MainDeck:  [2][]uint32{deckbuilder.ShuffledMain(seatBots[0].deck.Main, gameSeed[0], gameSeed[1]), deckbuilder.ShuffledMain(seatBots[1].deck.Main, gameSeed[2], gameSeed[3])},
			ExtraDeck: [2][]uint32{seatBots[0].deck.Extra, seatBots[1].deck.Extra},
		}

		gameCtx := ctx
		var cancelGame context.CancelFunc
		if cfg.gameTimeout > 0 {
			gameCtx, cancelGame = context.WithTimeout(ctx, cfg.gameTimeout)
		}

		duel, err := startArenaDuel(gameCtx, env, duelCfg)
		if err != nil {
			if cancelGame != nil {
				cancelGame()
			}
			log.Printf("game %d NewDuel error: %v", g, err)
			out.draws++
			continue
		}

		var boards [2]*state.BoardState
		var liveCtxs [2]*search.LiveContext
		var guards [2]*botrunner.IdleCycleDetector
		for p := 0; p < 2; p++ {
			seatBots[p].engine.ResetSearchMemory()
			boards[p] = state.NewBoardState()
			boards[p].SelfPlayer = uint8(p)
			boards[p].Players[0].LP = 8000
			boards[p].Players[1].LP = 8000
			boards[p].Players[0].DeckCount = len(seatBots[0].deck.Main)
			boards[p].Players[1].DeckCount = len(seatBots[1].deck.Main)
			liveCtxs[p] = &search.LiveContext{
				SelfMainDeck:    append([]uint32(nil), seatBots[p].deck.Main...),
				SelfExtraDeck:   append([]uint32(nil), seatBots[p].deck.Extra...),
				OppDeckProfiles: oppProfiles,
			}
			guards[p] = botrunner.NewIdleCycleDetector()
		}

		startBody := make([]byte, 17)
		startBody[0] = 0
		binary.LittleEndian.PutUint32(startBody[1:5], 8000)
		binary.LittleEndian.PutUint32(startBody[5:9], 8000)
		binary.LittleEndian.PutUint16(startBody[9:11], uint16(len(seatBots[0].deck.Main)))
		binary.LittleEndian.PutUint16(startBody[11:13], uint16(len(seatBots[0].deck.Extra)))
		binary.LittleEndian.PutUint16(startBody[13:15], uint16(len(seatBots[1].deck.Main)))
		binary.LittleEndian.PutUint16(startBody[15:17], uint16(len(seatBots[1].deck.Extra)))
		recorded := []replay.Packet{{Message: protocol.MsgStart, Body: startBody}}

		var traceWriter *search.TraceWriter
		if cfg.traceDir != "" {
			tracePath := filepath.Join(cfg.traceDir, fmt.Sprintf("%s_g%03d.trace.jsonl", replayPrefix, g))
			if tw, terr := search.NewTraceWriter(tracePath); terr == nil {
				traceWriter = tw
			} else if cfg.verbose {
				fmt.Printf("  [%s G%02d] trace open error: %v\n", replayPrefix, g, terr)
			}
		}

		winner := -1
		res, err, _ := duel.Step(gameCtx)
		if err != nil {
			if traceWriter != nil {
				_ = traceWriter.Close()
			}
			duel.Close()
			if cancelGame != nil {
				cancelGame()
			}
			out.draws++
			fmt.Printf("[%s G%02d/%02d] Winner: %-26s | init err: %v\n", replayPrefix, g, cfg.games, "DRAW (timeout/err)", err)
			continue
		}

		var lastSig uint64
		repeatCount := 0
		decisionSteps := 0
		var duelSnaps []ptieSnapshot
		lastSnapKey := [2]int{-1, -1} // last (turn*4 + phaseBucket) recorded per player
		hardLimit := cfg.maxSteps * 6
		if hardLimit < 1200 {
			hardLimit = 1200
		}
		for step := 0; step < hardLimit && decisionSteps < cfg.maxSteps; step++ {
			if gameCtx.Err() != nil {
				break
			}
			if res.Status == ocgcore.StatusError {
				if cfg.verbose {
					fmt.Printf("  [%s G%02d] ocgcore StatusError on step %d\n", replayPrefix, g, step)
				}
				break
			}
			frames, ferr := protocol.SplitCoreBatch(res.Messages)
			if ferr != nil {
				break
			}
			var pendingPrompt protocol.Prompt
			sawRetry := false
			for _, f := range frames {
				if f.Type == protocol.MsgRetry {
					sawRetry = true
				}
				if f.Type == protocol.MsgWin && len(f.Body) >= 1 && (f.Body[0] == 0 || f.Body[0] == 1) {
					winner = int(f.Body[0])
				}
				if !protocol.IsPromptMsgType(f.Type) {
					bodyCopy := append([]byte(nil), f.Body...)
					recorded = append(recorded, replay.Packet{Message: f.Type, Body: bodyCopy})
					for p, board := range boards {
						if duel.ProtocolDialect() == protocol.DialectYGOPro {
							board.ApplyMsgWithDialect(f, duel.ProtocolDialect())
							seatBots[p].engine.BeliefTracker().ObserveProtocolMsg(f, duel.ProtocolDialect(), board, uint8(p), lookup)
						} else if visible, ok := protocol.ViewerMessage(f, byte(p)); ok {
							board.ApplyMsg(visible)
							seatBots[p].engine.BeliefTracker().ObserveProtocolMsg(visible, duel.ProtocolDialect(), board, uint8(p), lookup)
						}
					}
				} else {
					if pr, perr := protocol.DecodePromptWithDialect(f, duel.ProtocolDialect()); perr == nil {
						protocol.MaskSelection(pr)
						pendingPrompt = pr
					}
				}
			}
			if winner != -1 || res.Status == ocgcore.StatusEnd {
				break
			}
			if pendingPrompt == nil {
				if res.Status == ocgcore.StatusContinue {
					var steppedOut bool
					res, err, steppedOut = duel.Step(gameCtx)
					if steppedOut || err != nil {
						break
					}
					continue
				}
				break
			}
			ap := pendingPrompt.Player() & 0x1
			sig := (uint64(boards[ap].Turn) << 24) ^ (uint64(boards[ap].Phase) << 16) ^ (uint64(ap) << 8) ^ uint64(pendingPrompt.MsgType())
			if sig == lastSig {
				repeatCount++
			} else {
				lastSig = sig
				repeatCount = 0
			}
			if repeatCount >= 20 {
				break
			}
			var (
				sres search.SearchResult
				serr error
				resp []byte
			)
			if sawRetry || repeatCount >= 12 {
				resp = fallbackPromptResponse(pendingPrompt, lookup.Declarable)
			} else {
				sres, serr = seatBots[ap].engine.ChooseAction(gameCtx, boards[ap], pendingPrompt, nil, nil, liveCtxs[ap])
				resp = sres.Response
				if serr != nil || len(resp) == 0 {
					resp = fallbackPromptResponse(pendingPrompt, lookup.Declarable)
				}
			}
			cycleBroke := false
			if idle, ok := pendingPrompt.(*protocol.SelectIdleCmdPrompt); ok {
				if override, tripped := guards[ap].Check(boards[ap], idle, resp); tripped {
					resp = override
					cycleBroke = true
				}
			}
			// Trivial chain-window passes (14+ per Battle Step) should not burn the decision-step budget.
			isTrivialChainPass := false
			if ch, ok := pendingPrompt.(*protocol.SelectChainPrompt); ok && len(ch.Chains) == 0 {
				isTrivialChainPass = true
			}
			if !isTrivialChainPass {
				decisionSteps++
				// Record PTIE snapshot once per player per (turn, phase) on open Main/Battle states.
				if cfg.datasetWriter != nil && len(boards[ap].CurrentChain) == 0 {
					_, isIdleP := pendingPrompt.(*protocol.SelectIdleCmdPrompt)
					_, isBattleP := pendingPrompt.(*protocol.SelectBattleCmdPrompt)
					if isIdleP || isBattleP {
						pb := 0
						if isBattleP {
							pb = 1
						} else if boards[ap].Phase == protocol.PhaseMain2 {
							pb = 2
						}
						sKey := boards[ap].Turn*4 + pb
						if sKey != lastSnapKey[ap] && len(duelSnaps) < 40 {
							lastSnapKey[ap] = sKey
							omni := buildOmniscientBoard(boards[0], boards[1])
							duelSnaps = append(duelSnaps, ptieSnapshot{
								Player:      ap,
								Turn:        boards[ap].Turn,
								Archetype:   seatBots[ap].name,
								Features:    search.ExtractVisibleGBDTFeatures(boards[ap], ap, lookup, seatBots[ap].engine.BeliefTracker()),
								LinearScore: search.ScoreBoardLinear(boards[ap], ap, lookup),
								OracleScore: search.ScoreBoardLinear(omni, ap, lookup),
							})
						}
					}
				}
				if traceWriter != nil {
					oppArch := ""
					if liveCtxs[ap] != nil {
						oppArch, _ = search.InferOpponentArchetype(boards[ap], 1-ap, liveCtxs[ap], lookup)
					}
					_ = traceWriter.Record(search.BuildDecisionTraceEntry(decisionSteps, boards[ap], pendingPrompt, sres, resp, lookup, oppArch, cycleBroke))
				}
			}
			if cfg.verbose {
				alts := sres.FormatCandidates(2)
				if alts != "" {
					alts = " | " + alts
				}
				fmt.Printf("  [%s G%02d T%d P%d:%s] %s (%s)%s\n",
					replayPrefix, g, boards[ap].Turn, ap, seatBots[ap].name, chosenActionLabel(sres, pendingPrompt), sres.String(), alts)
			}
			if gameCtx.Err() != nil {
				break
			}
			if err := duel.Respond(gameCtx, resp); err != nil {
				if gameCtx.Err() != nil {
					break
				}
				resp = fallbackPromptResponse(pendingPrompt, lookup.Declarable)
				if err2 := duel.Respond(gameCtx, resp); err2 != nil {
					break
				}
			}
			if !isTrivialChainPass {
				botrunner.RecordDecision(boards[ap], pendingPrompt, resp, lookup)
			}
			var steppedOut bool
			res, err, steppedOut = duel.Step(gameCtx)
			if steppedOut || err != nil {
				break
			}
		}
		if cancelGame != nil {
			cancelGame()
		}

		if traceWriter != nil {
			_ = traceWriter.Close()
		}
		if cfg.datasetWriter != nil && len(duelSnaps) > 0 {
			cfg.datasetWriter.FlushDuel(fmt.Sprintf("%s_g%03d", replayPrefix, g), winner, duelSnaps)
		}
		turns := boards[0].Turn
		lp0 := boards[0].Players[0].LP
		lp1 := boards[0].Players[1].LP
		duel.Close()

		out.totalTurns += turns
		outcome := "Draw"
		gameResultA := 0
		if winner == 0 || winner == 1 {
			if winner == 0 {
				out.firstWins++
			} else {
				out.secondWins++
			}
			if winner == aSeat {
				out.winsA++
				gameResultA = 1
			} else {
				out.winsB++
				gameResultA = -1
			}
			orderTag := "1st"
			if winner == 1 {
				orderTag = "2nd"
			}
			outcome = fmt.Sprintf("%s (P%d/%s)", seatBots[winner].name, winner, orderTag)
		} else {
			out.draws++
		}
		if cfg.pairedSeeds {
			if g%2 == 1 {
				pairOutcomeFirst = gameResultA
			} else {
				sum := pairOutcomeFirst + gameResultA
				out.pairDeltas = append(out.pairDeltas, sum)
				switch {
				case sum > 0:
					out.pairSweepsA++
				case sum < 0:
					out.pairSweepsB++
				default:
					out.pairSplits++
				}
			}
		}

		replayNote := ""
		if strings.TrimSpace(cfg.replayDir) != "" && len(recorded) > 1 {
			fname := fmt.Sprintf("%s_g%03d.yrpX", replayPrefix, g)
			rpath := filepath.Join(cfg.replayDir, fname)
			if werr := replay.WriteYRPXWithMeta(rpath, replay.YRPXMeta{
				Player0:   seatBots[0].name,
				Player1:   seatBots[1].name,
				DuelFlags: duelCfg.Flags,
				Seed:      gameSeed,
				Timestamp: uint32(time.Now().Unix()),
			}, recorded); werr == nil {
				out.savedReplays++
				replayNote = " | " + fname
			}
		}

		fmt.Printf("[%s G%02d/%02d] Winner: %-26s | T%-2d | LP %d-%d | %s%s\n",
			replayPrefix, g, cfg.games, outcome, turns, lp0, lp1, time.Since(start).Round(time.Millisecond), replayNote)
	}
	return out
}

func main() {
	deckAPath := flag.String("deck-a", "./decks/starter_warrior.ydk", "Path to Bot A .ydk deck file")
	deckBPath := flag.String("deck-b", "./decks/starter_warrior.ydk", "Path to Bot B .ydk deck file")
	autoA := flag.String("autobuild-a", "", "Auto-build Bot A deck-type instead of -deck-a (e.g. 'Sky Striker')")
	autoB := flag.String("autobuild-b", "", "Auto-build Bot B deck-type instead of -deck-b (e.g. 'Blue-Eyes')")
	rosterCSV := flag.String("roster", "", "Round-robin mode: comma-separated archetype names, .ydk paths, and/or folders of .ydk files (e.g. './decks/meta_tcg')")
	topMeta := flag.Int("top-meta", 0, "Round-robin mode: automatically select top N meta archetypes for -format from deck_types.json")
	format := flag.String("format", "tcg", "Banlist/meta format: tcg, ocg, md, or empty")
	games := flag.Int("games", 4, "Number of games (1v1 total, or games per pair in round-robin mode)")
	swapFirst := flag.Bool("swap-first", true, "Alternate which bot goes first each game")
	paired := flag.Bool("paired", false, "Paired-seed benchmarking: play each RNG seed twice with seats swapped (reduces draw/first-turn variance)")
	think := flag.Duration("think", 250*time.Millisecond, "Max ISMCTS think budget per decision")
	thinkA := flag.Duration("think-a", -1, "Optional Bot A think budget override for 1v1 A/B tests (<0 = use -think, 0 = heuristic-only)")
	thinkB := flag.Duration("think-b", -1, "Optional Bot B think budget override for 1v1 A/B tests (<0 = use -think, 0 = heuristic-only)")
	pwA := flag.Float64("pw-a", 0, "Optional Bot A progressive widening W override (0 = default 2.5, <0 = disable)")
	pwB := flag.Float64("pw-b", 0, "Optional Bot B progressive widening W override (0 = default 2.5, <0 = disable)")
	beamA := flag.Int("beam-a", 0, "Optional Bot A Main Phase beam width override (0 = default 3, <0 = disable)")
	beamB := flag.Int("beam-b", 0, "Optional Bot B Main Phase beam width override (0 = default 3, <0 = disable)")
	maxSteps := flag.Int("max-steps", 600, "Max engine prompt steps per duel before declaring a draw")
	gameTimeout := flag.Duration("game-timeout", 30*time.Second, "Max wall-clock duration per duel before declaring a draw (0 = unlimited)")
	seed := flag.Uint64("seed", 1001, "Base deterministic RNG seed")
	workers := flag.Int("workers", 0, "ocgcore worker threads per pool (0 = auto, up to 16)")
	parallel := flag.Int("parallel", 0, "Concurrent matchups in round-robin mode (0 = auto, up to 8)")
	replayDir := flag.String("replay-dir", "./replay/arena", "Directory to save .yrpX replays (empty to disable)")
	traceDir := flag.String("trace-dir", "", "Optional directory to write per-duel decision trace JSONL files (empty to disable)")
	matrixOut := flag.String("matrix-out", "", "Optional path (.csv or .json) to export head-to-head matchup counter matrix in -round-robin mode")
	configA := flag.String("config-a", "", "Optional search_config.json snapshot path for Bot A (1v1 / gauntlet)")
	configB := flag.String("config-b", "", "Optional search_config.json snapshot path for Bot B (1v1)")
	weightsA := flag.String("weights-a", "", "Optional eval_weights.json snapshot path for Bot A (1v1 / gauntlet)")
	weightsB := flag.String("weights-b", "", "Optional eval_weights.json snapshot path for Bot B (1v1)")
	gbdtA := flag.String("gbdt-a", "", "Optional eval_gbdt.json path for Bot A ('none' disables auto-loaded GBDT)")
	gbdtB := flag.String("gbdt-b", "", "Optional eval_gbdt.json path for Bot B ('none' disables auto-loaded GBDT)")
	exportDataset := flag.String("export-dataset", "", "Optional JSONL output path to export PTIE-labeled training states")
	gauntletDir := flag.String("gauntlet-dir", "", "Optional directory of historical search_config/eval_weights .json snapshots to run a league gauntlet against")
	mineOut := flag.String("mine-out", "", "Optional output path (e.g. ./data/replay_priors.json) to auto-mine saved replays after the match")
	mineMerge := flag.Bool("mine-merge", true, "Merge into existing -mine-out replay_priors.json when mining")
	indexPath := flag.String("index", "./data/card_index.db", "Path to card_index.db")
	cdbPath := flag.String("cdb", "./data/cards.cdb", "Path to cards.cdb")
	scriptsDir := flag.String("scripts", "./third_party/scripts", "Path to CardScripts directory")
	coreName := flag.String("core", "edopro", "Simulation core: edopro or ygopro (Fluorohydride DLL)")
	coreDLL := flag.String("core-dll", "", "Optional path to Fluorohydride ygopro-core DLL (used with -core ygopro)")
	lflistsDir := flag.String("lflists", "./data/lflists", "Path to .lflist.conf directory")
	deckTypesPath := flag.String("deck-types", "./data/deck_types.json", "Path to offline deck_types.json")
	cpuProfile := flag.String("cpuprofile", "", "Optional path to write a Go CPU profile for the arena run")
	verbose := flag.Bool("verbose", false, "Print per-decision [eval] lines during each duel")
	tuneSPSA := flag.Bool("tune-spsa", false, "Run SPSA self-play tuning on Bot A hyperparameters (and eval weights if -tune-weights-out is set)")
	tuneNTBEA := flag.Bool("tune-ntbea", false, "Run NTBEA bandit hyperparameter tuning on Bot A vs baseline Bot B")
	tuneIters := flag.Int("tune-iters", 12, "Number of SPSA/NTBEA tuning iterations")
	tuneWeightsOut := flag.String("tune-weights-out", "", "Optional path (e.g. ./data/eval_weights.json) to save SPSA-tuned EvalWeights")
	tuneConfigOut := flag.String("tune-config-out", "./data/search_config.json", "Output path to save NTBEA/SPSA-tuned search_config.json (empty to disable)")
	flag.Parse()
	if *cpuProfile != "" {
		profile, err := os.Create(*cpuProfile)
		if err != nil {
			log.Fatalf("create CPU profile %q: %v", *cpuProfile, err)
		}
		if err := pprof.StartCPUProfile(profile); err != nil {
			_ = profile.Close()
			log.Fatalf("start CPU profile: %v", err)
		}
		defer func() {
			pprof.StopCPUProfile()
			if err := profile.Close(); err != nil {
				log.Printf("close CPU profile %q: %v", *cpuProfile, err)
			}
		}()
	}

	if *games <= 0 {
		log.Fatalf("-games must be >= 1")
	}

	ctx := context.Background()
	lookup, err := search.LoadCardLookup(*indexPath)
	if err != nil {
		log.Fatalf("LoadCardLookup(%q): %v", *indexPath, err)
	}
	catalog, err := deckbuilder.LoadDeckTypeCatalog(*deckTypesPath)
	if err != nil {
		log.Fatalf("LoadDeckTypeCatalog(%q): %v", *deckTypesPath, err)
	}
	banlists, err := deckbuilder.LoadBanlistCatalog(*lflistsDir)
	if err != nil {
		log.Fatalf("LoadBanlistCatalog(%q): %v", *lflistsDir, err)
	}

	coreKind, err := ocgcore.ParseCoreKind(*coreName)
	if err != nil {
		log.Fatalf("%v", err)
	}
	env, err := ocgcore.NewEnvWithOptions(*cdbPath, *scriptsDir, ocgcore.EnvOptions{
		Core:        coreKind,
		CoreDLLPath: *coreDLL,
	})
	if err != nil {
		log.Fatalf("ocgcore.NewEnvWithOptions(core=%s): %v", coreKind, err)
	}

	numWorkers := *workers
	if numWorkers <= 0 {
		numWorkers = runtime.NumCPU()
		if numWorkers < 2 {
			numWorkers = 2
		}
		if numWorkers > 16 {
			numWorkers = 16
		}
	}
	var pool *ocgcore.WorkerPool
	defer func() {
		if pool != nil && !pool.CloseWithTimeout(5*time.Second) {
			log.Printf("Warning: ocgcore worker pool timed out during shutdown; skipping env.Close() to avoid use-after-free")
			return
		}
		env.Close()
	}()
	if *think > 0 || *thinkA > 0 || *thinkB > 0 {
		pool, err = ocgcore.NewWorkerPool(env, numWorkers)
		if err != nil {
			log.Fatalf("ocgcore.NewWorkerPool: %v", err)
		}
	}

	var oppProfiles map[string][]uint32
	if catalog != nil {
		oppProfiles = catalog.BuildOppDeckProfiles(lookup, *format)
	}

	var datasetWriter *ptieDatasetWriter
	if strings.TrimSpace(*exportDataset) != "" {
		dw, dwErr := newPTIEDatasetWriter(*exportDataset)
		if dwErr != nil {
			log.Fatalf("newPTIEDatasetWriter(%q): %v", *exportDataset, dwErr)
		}
		datasetWriter = dw
		defer func() {
			rows := datasetWriter.Rows()
			_ = datasetWriter.Close()
			fmt.Printf("  Exported PTIE dataset    : %d rows -> %s\n", rows, *exportDataset)
		}()
	}

	isRoundRobin := strings.TrimSpace(*rosterCSV) != "" || *topMeta > 0
	totalSaved := 0

	if isRoundRobin {
		bots, rerr := resolveRosterEntries(ctx, *rosterCSV, *topMeta, *format, lookup, catalog, banlists, pool, *think, *seed)
		if rerr != nil {
			log.Fatalf("%v", rerr)
		}
		pairs := len(bots) * (len(bots) - 1) / 2
		totalGames := pairs * (*games)
		fmt.Printf("EDOPBot Round-Robin Arena: %d decks | %d matchups x %d games = %d total games (think=%s, workers=%d)\n",
			len(bots), pairs, *games, totalGames, *think, numWorkers)
		if lookup.ReplayPriors != nil {
			fmt.Printf("  Loaded replay priors: %d replays (%d choke points, %d openers)\n",
				lookup.ReplayPriors.ReplaysCount, len(lookup.ReplayPriors.ChokePoints), len(lookup.ReplayPriors.Openers))
		}

		standings := make([]arenaStats, len(bots))
		idxByName := make(map[string]int, len(bots))
		h2h := make([][]h2hCell, len(bots))
		for i, b := range bots {
			standings[i].name = b.name
			idxByName[b.name] = i
			h2h[i] = make([]h2hCell, len(bots))
		}
		par := *parallel
		if par <= 0 {
			par = numWorkers / 2
			if par < 1 {
				par = 1
			}
			if par > 8 {
				par = 8
			}
		}
		if par > pairs {
			par = pairs
		}
		fmt.Printf("  Running %d matchups with parallel=%d (game-timeout=%s)\n", pairs, par, *gameTimeout)

		type rrJob struct {
			matchNum int
			i, j     int
		}
		jobs := make(chan rrJob, pairs)
		mn := 0
		for i := 0; i < len(bots); i++ {
			for j := i + 1; j < len(bots); j++ {
				mn++
				jobs <- rrJob{matchNum: mn, i: i, j: j}
			}
		}
		close(jobs)

		firstWins, secondWins, totalTurns, totalDraws := 0, 0, 0, 0
		var mu sync.Mutex
		var wg sync.WaitGroup
		workersPerBot := numWorkers / par
		if workersPerBot < 1 {
			workersPerBot = 1
		}
		for w := 0; w < par; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for job := range jobs {
					botA := arenaBot{
						name:   bots[job.i].name,
						deck:   bots[job.i].deck,
						engine: search.NewEngine(pool, lookup, search.Config{ThinkBudget: *think, MaxWorkers: workersPerBot}),
					}
					botB := arenaBot{
						name:   bots[job.j].name,
						deck:   bots[job.j].deck,
						engine: search.NewEngine(pool, lookup, search.Config{ThinkBudget: *think, MaxWorkers: workersPerBot}),
					}
					mres := playMatch(ctx, env, lookup, oppProfiles, botA, botB, matchConfig{
						games:         *games,
						swapFirst:     *swapFirst,
						pairedSeeds:   *paired,
						maxSteps:      *maxSteps,
						gameTimeout:   *gameTimeout,
						baseSeed:      *seed + uint64(job.matchNum)*100003,
						replayDir:     *replayDir,
						traceDir:      *traceDir,
						datasetWriter: datasetWriter,
						verbose:       *verbose,
					}, fmt.Sprintf("rr_m%02d", job.matchNum))

					mu.Lock()
					standings[job.i].wins += mres.winsA
					standings[job.i].losses += mres.winsB
					standings[job.i].draws += mres.draws
					standings[job.i].games += *games
					standings[job.i].totalTurns += mres.totalTurns

					standings[job.j].wins += mres.winsB
					standings[job.j].losses += mres.winsA
					standings[job.j].draws += mres.draws
					standings[job.j].games += *games
					standings[job.j].totalTurns += mres.totalTurns

					h2h[job.i][job.j] = h2hCell{Wins: mres.winsA, Losses: mres.winsB, Draws: mres.draws, Games: *games}
					h2h[job.j][job.i] = h2hCell{Wins: mres.winsB, Losses: mres.winsA, Draws: mres.draws, Games: *games}

					firstWins += mres.firstWins
					secondWins += mres.secondWins
					totalTurns += mres.totalTurns
					totalDraws += mres.draws
					totalSaved += mres.savedReplays
					mu.Unlock()
				}
			}()
		}
		wg.Wait()

		sort.SliceStable(standings, func(i, j int) bool {
			wi := pct(standings[i].wins, standings[i].games)
			wj := pct(standings[j].wins, standings[j].games)
			if wi != wj {
				return wi > wj
			}
			if standings[i].wins != standings[j].wins {
				return standings[i].wins > standings[j].wins
			}
			return standings[i].name < standings[j].name
		})

		fmt.Printf("\nRound-Robin Standings (%d games, avg %.1f turns):\n", totalGames, float64(totalTurns)/float64(totalGames))
		for rank, st := range standings {
			avgT := 0.0
			if st.games > 0 {
				avgT = float64(st.totalTurns) / float64(st.games)
			}
			fmt.Printf("  #%d  %-24s  %2dW-%2dL-%2dD  (%5.1f%%)  avg %.1fT\n",
				rank+1, st.name, st.wins, st.losses, st.draws, pct(st.wins, st.games), avgT)
		}
		if totalDraws > 0 {
			fmt.Printf("  Draws / step-limit       : %d\n", totalDraws)
		}
		if decisive := firstWins + secondWins; decisive > 0 {
			fmt.Printf("  Going 1st vs Going 2nd   : %d (%.1f%%) vs %d (%.1f%%)\n",
				firstWins, pct(firstWins, decisive), secondWins, pct(secondWins, decisive))
		}
		if totalSaved > 0 {
			fmt.Printf("  Saved .yrpX replays      : %d in %s\n", totalSaved, *replayDir)
		}
		printMatchupMatrix(standings, idxByName, h2h)
		if *matrixOut != "" {
			if err := writeMatchupMatrix(*matrixOut, standings, idxByName, h2h); err != nil {
				log.Printf("writeMatchupMatrix(%q): %v", *matrixOut, err)
			} else {
				fmt.Printf("  Saved matchup matrix     : %s\n", *matrixOut)
			}
		}
	} else {
		nameA, deckA, err := loadOrBuildDeck(ctx, "Bot A", *deckAPath, *autoA, *format, lookup, catalog, banlists, *seed)
		if err != nil {
			log.Fatalf("%v", err)
		}
		nameB, deckB, err := loadOrBuildDeck(ctx, "Bot B", *deckBPath, *autoB, *format, lookup, catalog, banlists, *seed+997)
		if err != nil {
			log.Fatalf("%v", err)
		}
		if nameA == nameB {
			nameA += " (A)"
			nameB += " (B)"
		}
		budgetA, budgetB := *think, *think
		if *thinkA >= 0 {
			budgetA = *thinkA
		}
		if *thinkB >= 0 {
			budgetB = *thinkB
		}

		if *tuneSPSA || *tuneNTBEA {
			baseCfg := buildSearchConfigWithSnapshot(search.Config{ThinkBudget: budgetA, PWConstant: *pwA, BeamWidth: *beamA}, *configA)
			tuneLookupA := cloneLookupWithWeights(lookup, *weightsA)
			tuneLookupB := cloneLookupWithWeights(lookup, *weightsB)
			cfgB := buildSearchConfigWithSnapshot(search.Config{ThinkBudget: budgetB, PWConstant: *pwB, BeamWidth: *beamB}, *configB)
			tuneDeckA := deckA.Clone()
			tuneDeckB := deckB.Clone()
			baseW := tuneLookupA.Weights()
			evalCounter := uint64(0)
			evalCandidate := func(candCfg search.Config, candW *search.EvalWeights) float64 {
				evalCounter++
				origW := tuneLookupA.EvalWeights
				if candW != nil {
					tuneLookupA.EvalWeights = candW
				}
				defer func() { tuneLookupA.EvalWeights = origW }()
				cBotA := arenaBot{name: nameA, deck: tuneDeckA, engine: search.NewEngine(poolForThink(pool, candCfg.ThinkBudget), tuneLookupA, candCfg)}
				cBotB := arenaBot{name: nameB, deck: tuneDeckB, engine: search.NewEngine(poolForThink(pool, budgetB), tuneLookupB, cfgB)}
				res := playMatch(ctx, env, lookup, oppProfiles, cBotA, cBotB, matchConfig{
					games:       *games,
					swapFirst:   *swapFirst,
					pairedSeeds: *paired,
					maxSteps:    *maxSteps,
					gameTimeout: *gameTimeout,
					// Common random numbers make candidate scores comparable. Keep held-out seeds
					// separate when validating the selected configuration.
					baseSeed:  *seed,
					replayDir: "",
					traceDir:  "",
					verbose:   false,
				}, fmt.Sprintf("tune_%03d", evalCounter))
				tot := res.winsA + res.winsB + res.draws
				if tot == 0 {
					return 0.5
				}
				return (float64(res.winsA) + 0.5*float64(res.draws)) / float64(tot)
			}
			if *tuneSPSA {
				fmt.Printf("Running SPSA Self-Play Tuning (%d iters x %d games/eval)...\n", *tuneIters, *games)
				spsaRes := search.OptimizeSPSA(baseCfg, baseW, search.SPSAConfig{
					Iterations: *tuneIters,
					TuneEval:   *tuneWeightsOut != "",
					Seed:       int64(*seed),
				}, evalCandidate)
				fmt.Printf("SPSA Best WinRate: %.1f%% | C=%.3f PW=(%.2f, %.2f) SmoothGamma=%.3f\n",
					spsaRes.BestScore*100, spsaRes.BestConfig.ExplorationC, spsaRes.BestConfig.PWConstant, spsaRes.BestConfig.PWExponent, spsaRes.BestConfig.SmoothUCTGamma)
				if *tuneConfigOut != "" {
					tc := search.TunedConfigFromSearch(spsaRes.BestConfig, "spsa", spsaRes.BestScore)
					if err := search.SaveSearchConfig(*tuneConfigOut, tc); err != nil {
						log.Printf("SaveSearchConfig(%q): %v", *tuneConfigOut, err)
					} else {
						fmt.Printf("Saved SPSA-tuned search config to %s\n", *tuneConfigOut)
					}
				}
				if *tuneWeightsOut != "" && spsaRes.BestWeights != nil {
					if err := search.SaveEvalWeights(*tuneWeightsOut, spsaRes.BestWeights); err != nil {
						log.Printf("SaveEvalWeights(%q): %v", *tuneWeightsOut, err)
					} else {
						fmt.Printf("Saved SPSA-tuned EvalWeights to %s\n", *tuneWeightsOut)
					}
				}
				return
			}
			if *tuneNTBEA {
				fmt.Printf("Running NTBEA Self-Play Tuning (%d iters x %d games/eval)...\n", *tuneIters, *games)
				ntRes := search.OptimizeNTBEA(baseCfg, baseW, search.NTBEAConfig{
					Iterations: *tuneIters,
					Seed:       int64(*seed),
				}, evalCandidate)
				fmt.Printf("NTBEA Best WinRate: %.1f%% (%d evals) | C=%.3f PW=(%.2f, %.2f) Beam=%d SmoothGamma=%.3f RHEAGens=%d\n",
					ntRes.BestScore*100, ntRes.Evaluated, ntRes.BestConfig.ExplorationC, ntRes.BestConfig.PWConstant, ntRes.BestConfig.PWExponent, ntRes.BestConfig.BeamWidth, ntRes.BestConfig.SmoothUCTGamma, ntRes.BestConfig.RHEAGenerations)
				if *tuneConfigOut != "" {
					tc := search.TunedConfigFromSearch(ntRes.BestConfig, "ntbea", ntRes.BestScore)
					if err := search.SaveSearchConfig(*tuneConfigOut, tc); err != nil {
						log.Printf("SaveSearchConfig(%q): %v", *tuneConfigOut, err)
					} else {
						fmt.Printf("Saved NTBEA-tuned search config to %s\n", *tuneConfigOut)
					}
				}
				return
			}
		}

		lookupA := cloneLookupWithOverrides(lookup, *weightsA, *configA, *gbdtA)
		lookupB := cloneLookupWithOverrides(lookup, *weightsB, *configB, *gbdtB)
		cfgA := buildSearchConfigWithSnapshot(search.Config{ThinkBudget: budgetA, PWConstant: *pwA, BeamWidth: *beamA}, *configA)
		cfgB := buildSearchConfigWithSnapshot(search.Config{ThinkBudget: budgetB, PWConstant: *pwB, BeamWidth: *beamB}, *configB)
		botA := arenaBot{
			name:   nameA,
			deck:   deckA,
			engine: search.NewEngine(poolForThink(pool, budgetA), lookupA, cfgA),
		}
		if *gauntletDir != "" {
			totalSaved = runSnapshotGauntlet(ctx, env, pool, lookup, oppProfiles, botA, deckB, nameB, budgetB, *pwB, *beamB, *gauntletDir, matchConfig{
				games:       *games,
				swapFirst:   *swapFirst,
				pairedSeeds: *paired,
				maxSteps:    *maxSteps,
				gameTimeout: *gameTimeout,
				baseSeed:    *seed,
				replayDir:   *replayDir,
				traceDir:    *traceDir,
				verbose:     *verbose,
			})
		} else {
			botB := arenaBot{
				name:   nameB,
				deck:   deckB,
				engine: search.NewEngine(poolForThink(pool, budgetB), lookupB, cfgB),
			}

			modeTag := ""
			if *paired {
				modeTag = ", paired-seeds"
			}
			fmt.Printf("EDOPBot Headless Arena: %s vs %s (%d games, think=%s/%s, workers=%d%s)\n",
				botA.name, botB.name, *games, budgetA, budgetB, numWorkers, modeTag)
			if lookup.ReplayPriors != nil {
				fmt.Printf("  Loaded replay priors: %d replays (%d choke points, %d openers)\n",
					lookup.ReplayPriors.ReplaysCount, len(lookup.ReplayPriors.ChokePoints), len(lookup.ReplayPriors.Openers))
			}

			mres := playMatch(ctx, env, lookup, oppProfiles, botA, botB, matchConfig{
				games:         *games,
				swapFirst:     *swapFirst,
				pairedSeeds:   *paired,
				maxSteps:      *maxSteps,
				gameTimeout:   *gameTimeout,
				baseSeed:      *seed,
				replayDir:     *replayDir,
				traceDir:      *traceDir,
				datasetWriter: datasetWriter,
				verbose:       *verbose,
			}, "arena")
			totalSaved = mres.savedReplays

			decisive := mres.winsA + mres.winsB
			fmt.Printf("\nArena Summary (%d games, avg %.1f turns):\n", *games, float64(mres.totalTurns)/float64(*games))
			fmt.Printf("  %-24s : %d wins (%.1f%%)\n", botA.name, mres.winsA, pct(mres.winsA, *games))
			fmt.Printf("  %-24s : %d wins (%.1f%%)\n", botB.name, mres.winsB, pct(mres.winsB, *games))
			if mres.draws > 0 {
				fmt.Printf("  Draws / step-limit       : %d\n", mres.draws)
			}
			if *paired {
				pairs := mres.pairSweepsA + mres.pairSweepsB + mres.pairSplits
				fmt.Printf("  Paired seeds (%d pairs)  : %s %d sweeps | %s %d sweeps | %d splits\n",
					pairs, botA.name, mres.pairSweepsA, botB.name, mres.pairSweepsB, mres.pairSplits)
			}
			if decisive > 0 {
				scoreA := (float64(mres.winsA) + 0.5*float64(mres.draws)) / float64(*games)
				eloDiff, ci95 := estimateEloAndCI(scoreA, *games)
				fmt.Printf("  A vs B Score / Est. Elo  : %.1f%% +/- %.1f%% (95%% CI) | Elo %+.0f\n", scoreA*100.0, ci95*100.0, eloDiff)
				fmt.Printf("  Going 1st vs Going 2nd   : %d (%.1f%%) vs %d (%.1f%%)\n",
					mres.firstWins, pct(mres.firstWins, decisive), mres.secondWins, pct(mres.secondWins, decisive))
			}
			if totalSaved > 0 {
				fmt.Printf("  Saved .yrpX replays      : %d in %s\n", totalSaved, *replayDir)
			}
			if *paired {
				scoreA := 0.5
				if *games > 0 {
					scoreA = (float64(mres.winsA) + 0.5*float64(mres.draws)) / float64(*games)
				}
				payload := struct {
					WinsA       int     `json:"wins_a"`
					WinsB       int     `json:"wins_b"`
					Draws       int     `json:"draws"`
					ScoreA      float64 `json:"score_a"`
					PairSweepsA int     `json:"pair_sweeps_a"`
					PairSweepsB int     `json:"pair_sweeps_b"`
					PairSplits  int     `json:"pair_splits"`
					PairDeltas  []int   `json:"pair_deltas"`
				}{
					WinsA:       mres.winsA,
					WinsB:       mres.winsB,
					Draws:       mres.draws,
					ScoreA:      scoreA,
					PairSweepsA: mres.pairSweepsA,
					PairSweepsB: mres.pairSweepsB,
					PairSplits:  mres.pairSplits,
					PairDeltas:  mres.pairDeltas,
				}
				if raw, jerr := json.Marshal(payload); jerr == nil {
					fmt.Printf("PAIRED_RESULT %s\n", raw)
				}
			}
		}
	}

	if strings.TrimSpace(*mineOut) != "" && strings.TrimSpace(*replayDir) != "" && totalSaved > 0 {
		var base *search.ReplayPriors
		if *mineMerge {
			base = search.LoadReplayPriorsIfExists(*mineOut)
		}
		priors, sum, merr := replay.MineDirectory(*replayDir, base, 2)
		if merr != nil {
			fmt.Fprintf(os.Stderr, "Auto-mine warning: %v\n", merr)
			return
		}
		if serr := replay.SaveReplayPriors(*mineOut, priors); serr != nil {
			fmt.Fprintf(os.Stderr, "SaveReplayPriors warning: %v\n", serr)
			return
		}
		fmt.Printf("  Auto-mined replay priors : %s (%d replays, %d choke points, %d openers)\n",
			*mineOut, priors.ReplaysCount, sum.ChokePoints, sum.Openers)
	}
}

func pct(n, total int) float64 {
	if total <= 0 {
		return 0
	}
	return float64(n) * 100.0 / float64(total)
}

func estimateEloAndCI(score float64, n int) (float64, float64) {
	if n <= 0 {
		return 0, 0
	}
	clamped := score
	if clamped < 0.01 {
		clamped = 0.01
	} else if clamped > 0.99 {
		clamped = 0.99
	}
	elo := -400.0 * math.Log10(1.0/clamped-1.0)
	ci95 := 1.96 * math.Sqrt(score*(1.0-score)/float64(n))
	return elo, ci95
}

func chosenActionLabel(sres search.SearchResult, p protocol.Prompt) string {
	for _, c := range sres.Candidates {
		if c.Chosen && c.Key != "" {
			return c.Key
		}
	}
	if p != nil {
		return fmt.Sprintf("msg=%d", p.MsgType())
	}
	return "action"
}

func fallbackPromptResponse(p protocol.Prompt, declarable []protocol.DeclarableCard) []byte {
	cands, err := protocol.LegalResponses(p, declarable)
	if err == nil && len(cands) > 0 && len(cands[0]) > 0 {
		return cands[0]
	}
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, 0)
	return b
}

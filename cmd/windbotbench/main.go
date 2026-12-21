package main

import (
	"context"
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

type windbotSeat struct {
	conn       net.Conn
	seat       uint8
	name       string
	deckName   string
	surrender  bool
	retries    int
	disconnect bool
}

func (w *windbotSeat) close() {
	if w != nil && w.conn != nil {
		_ = writeClassicPacket(w.conn, stocDuelEnd, nil)
		_ = w.conn.Close()
		w.conn = nil
	}
}

func connectWindBot(ctx context.Context, windbotURL, botName, deckName string, seat uint8, oppName string) (*windbotSeat, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen ephemeral tcp: %w", err)
	}
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)

	// Trigger WindBot HTTP server to connect to our ephemeral TCP port.
	q := url.Values{}
	q.Set("name", botName)
	q.Set("deck", deckName)
	q.Set("host", "127.0.0.1")
	q.Set("port", fmt.Sprintf("%d", addr.Port))
	q.Set("password", "bench")
	q.Set("chat", "false")
	reqURL := strings.TrimRight(windbotURL, "/") + "/runbot?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", reqURL, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("WindBot /runbot HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	_ = ln.(*net.TCPListener).SetDeadline(time.Now().Add(10 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		return nil, fmt.Errorf("accept WindBot TCP: %w", err)
	}
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := handshakeWindBot(conn, seat, botName, oppName); err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return &windbotSeat{conn: conn, seat: seat, name: botName, deckName: deckName}, nil
}

func readWindBotResponse(w *windbotSeat, prompt protocol.Prompt, timeout time.Duration) ([]byte, error) {
	_ = w.conn.SetReadDeadline(time.Now().Add(timeout))
	defer w.conn.SetReadDeadline(time.Time{})
	for {
		op, payload, err := readClassicPacket(w.conn)
		if err != nil {
			w.disconnect = true
			return nil, err
		}
		switch op {
		case ctosResponse:
			return translateClassicResponseToEDOPro(prompt, payload), nil
		case ctosSurrender:
			w.surrender = true
			return nil, fmt.Errorf("windbot surrendered")
		case ctosChat, ctosTimeConfirm:
			continue
		default:
			continue
		}
	}
}

func fallbackPromptResponse(p protocol.Prompt, declarable []protocol.DeclarableCard) []byte {
	legal, err := protocol.LegalResponses(p, declarable)
	if err == nil && len(legal) > 0 {
		switch p.(type) {
		case *protocol.SelectChainPrompt, *protocol.SelectCardPrompt, *protocol.SelectTributePrompt, *protocol.SelectUnselectCardPrompt:
			return legal[len(legal)-1]
		}
		return legal[0]
	}
	return protocol.EncodeI32Response(0)
}

type gameStats struct {
	winner         int // 0 = seat 0, 1 = seat 1, -1 = draw
	edopbotWon     int // +1 edopbot, -1 windbot, 0 draw
	turns          int
	lp0, lp1       int32
	edopbotRetries int
	windbotRetries int
	elapsed        time.Duration
	reason         string
}

func playOneGame(
	ctx context.Context,
	env *ocgcore.Env,
	pool *ocgcore.WorkerPool,
	lookup *search.CardLookup,
	oppProfiles map[string][]uint32,
	windbotURL string,
	windbotDeckName string,
	ydkDeck *deckbuilder.Deck,
	mode string, // "edopbot-vs-windbot" or "windbot-vs-windbot"
	edopbotSeat int, // 0 or 1 (ignored in windbot-vs-windbot)
	gameSeed [4]uint64,
	think time.Duration,
	maxWorkers int,
	gameTimeout time.Duration,
	maxSteps int,
	replayPath string,
	tracePath string,
	verbose bool,
) gameStats {
	start := time.Now()
	gameCtx, cancel := context.WithTimeout(ctx, gameTimeout)
	defer cancel()

	var wb [2]*windbotSeat
	var engines [2]*search.Engine
	var boards [2]*state.BoardState
	var liveCtxs [2]*search.LiveContext
	var guards [2]*botrunner.IdleCycleDetector
	seatNames := [2]string{"EDOPBot", "WindBot"}

	if mode == "windbot-vs-windbot" {
		seatNames = [2]string{"WindBot0", "WindBot1"}
		for p := 0; p < 2; p++ {
			w, err := connectWindBot(gameCtx, windbotURL, seatNames[p], windbotDeckName, uint8(p), seatNames[1-p])
			if err != nil {
				for q := 0; q < p; q++ {
					wb[q].close()
				}
				return gameStats{winner: -1, elapsed: time.Since(start), reason: fmt.Sprintf("wb%d connect err: %v", p, err)}
			}
			wb[p] = w
		}
	} else {
		wbSeat := 1 - edopbotSeat
		seatNames[edopbotSeat] = "EDOPBot"
		seatNames[wbSeat] = "WindBot"
		w, err := connectWindBot(gameCtx, windbotURL, "WindBot", windbotDeckName, uint8(wbSeat), "EDOPBot")
		if err != nil {
			return gameStats{winner: -1, elapsed: time.Since(start), reason: fmt.Sprintf("wb connect err: %v", err)}
		}
		wb[wbSeat] = w
		engines[edopbotSeat] = search.NewEngine(pool, lookup, search.Config{ThinkBudget: think, MaxWorkers: maxWorkers})
		boards[edopbotSeat] = state.NewBoardState()
		boards[edopbotSeat].SelfPlayer = uint8(edopbotSeat)
		boards[edopbotSeat].Players[0].LP = 8000
		boards[edopbotSeat].Players[1].LP = 8000
		boards[edopbotSeat].Players[0].DeckCount = len(ydkDeck.Main)
		boards[edopbotSeat].Players[1].DeckCount = len(ydkDeck.Main)
		liveCtxs[edopbotSeat] = &search.LiveContext{
			SelfMainDeck:    append([]uint32(nil), ydkDeck.Main...),
			SelfExtraDeck:   append([]uint32(nil), ydkDeck.Extra...),
			OppDeckProfiles: oppProfiles,
		}
		guards[edopbotSeat] = botrunner.NewIdleCycleDetector()
	}
	defer func() {
		wb[0].close()
		wb[1].close()
	}()

	// Track canonical board state for turn/LP/replay reporting.
	obsBoard := state.NewBoardState()
	obsBoard.Players[0].LP = 8000
	obsBoard.Players[1].LP = 8000
	obsBoard.Players[0].DeckCount = len(ydkDeck.Main)
	obsBoard.Players[1].DeckCount = len(ydkDeck.Main)

	// Send MSG_START to WindBot seat(s).
	for p := 0; p < 2; p++ {
		if wb[p] != nil {
			if err := sendClassicStart(wb[p].conn, uint8(p), len(ydkDeck.Main), len(ydkDeck.Extra), len(ydkDeck.Main), len(ydkDeck.Extra)); err != nil {
				return gameStats{winner: -1, elapsed: time.Since(start), reason: fmt.Sprintf("sendStart err: %v", err)}
			}
		}
	}

	// Lock duel to one OS thread.
	duelCfg := ocgcore.DuelConfig{
		Seed:      gameSeed,
		Flags:     protocol.DuelModeMR5,
		LP:        [2]uint32{8000, 8000},
		StartHand: [2]uint32{5, 5},
		DrawCount: [2]uint32{1, 1},
		MainDeck:  [2][]uint32{ydkDeck.Main, ydkDeck.Main},
		ExtraDeck: [2][]uint32{ydkDeck.Extra, ydkDeck.Extra},
	}

	var result gameStats
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		duel, err := env.NewDuel(duelCfg)
		if err != nil {
			result = gameStats{winner: -1, elapsed: time.Since(start), reason: fmt.Sprintf("NewDuel: %v", err)}
			return
		}
		defer duel.Close()

		var traceWriter *search.TraceWriter
		if tracePath != "" {
			if tw, terr := search.NewTraceWriter(tracePath); terr == nil {
				traceWriter = tw
				defer traceWriter.Close()
			}
		}

		startBody := make([]byte, 17)
		binary.LittleEndian.PutUint32(startBody[1:5], 8000)
		binary.LittleEndian.PutUint32(startBody[5:9], 8000)
		binary.LittleEndian.PutUint16(startBody[9:11], uint16(len(ydkDeck.Main)))
		binary.LittleEndian.PutUint16(startBody[11:13], uint16(len(ydkDeck.Extra)))
		binary.LittleEndian.PutUint16(startBody[13:15], uint16(len(ydkDeck.Main)))
		binary.LittleEndian.PutUint16(startBody[15:17], uint16(len(ydkDeck.Extra)))
		recorded := []replay.Packet{{Message: protocol.MsgStart, Body: startBody}}

		res, err := duel.Step()
		if err != nil {
			result = gameStats{winner: -1, elapsed: time.Since(start), reason: fmt.Sprintf("init Step: %v", err)}
			return
		}

		winner := -1
		edopRetries := 0
		wbRetries := 0
		decisionSteps := 0
		var lastSig uint64
		repeatCount := 0
		hardLimit := maxSteps * 6
		if hardLimit < 1500 {
			hardLimit = 1500
		}

		for step := 0; step < hardLimit && decisionSteps < maxSteps; step++ {
			if gameCtx.Err() != nil {
				result.reason = "timeout"
				break
			}
			if res.Status == ocgcore.StatusError {
				result.reason = "ocgcore error"
				break
			}
			frames, ferr := protocol.SplitCoreBatch(res.Messages)
			if ferr != nil {
				result.reason = fmt.Sprintf("split batch: %v", ferr)
				break
			}

			var pendingPrompt protocol.Prompt
			sawRetry := false
			for _, f := range frames {
				if f.Type == protocol.MsgRetry {
					sawRetry = true
					continue
				}
				if f.Type == protocol.MsgWin && len(f.Body) >= 1 && (f.Body[0] == 0 || f.Body[0] == 1) {
					winner = int(f.Body[0])
				}
				if !protocol.IsPromptMsgType(f.Type) {
					bodyCopy := append([]byte(nil), f.Body...)
					recorded = append(recorded, replay.Packet{Message: f.Type, Body: bodyCopy})
					obsBoard.ApplyMsg(f)
					for p := 0; p < 2; p++ {
						if boards[p] != nil {
							boards[p].ApplyMsg(f)
						}
						if wb[p] != nil {
							if cBody, ok := translateNonPromptToClassic(f, uint8(p)); ok {
								_ = sendGameMsg(wb[p].conn, f.Type, cBody)
							}
						}
					}
				} else {
					if pr, perr := protocol.ParsePrompt(f); perr == nil {
						pendingPrompt = pr
					}
				}
			}

			if winner != -1 || res.Status == ocgcore.StatusEnd || pendingPrompt == nil {
				break
			}

			ap := pendingPrompt.Player() & 0x1
			if sawRetry {
				if wb[ap] != nil {
					wbRetries++
					wb[ap].retries++
					if verbose {
						log.Printf("  [RETRY] WindBot seat=%d prompt=%T", ap, pendingPrompt)
					}
				} else {
					edopRetries++
					if verbose {
						log.Printf("  [RETRY] EDOPBot seat=%d prompt=%T", ap, pendingPrompt)
					}
				}
			}

			sig := (uint64(obsBoard.Turn) << 24) ^ (uint64(obsBoard.Phase) << 16) ^ (uint64(ap) << 8) ^ uint64(pendingPrompt.MsgType())
			if sig == lastSig {
				repeatCount++
			} else {
				lastSig = sig
				repeatCount = 0
			}
			if repeatCount >= 24 {
				result.reason = fmt.Sprintf("repeat loop (%T)", pendingPrompt)
				break
			}

			var resp []byte
			if wb[ap] != nil {
				if sawRetry || repeatCount >= 12 {
					resp = fallbackPromptResponse(pendingPrompt, lookup.Declarable)
				} else {
					// Refresh WindBot's view of all zones before sending prompt.
					if err := sendRefreshAll(wb[ap].conn, duel, ap); err != nil {
						result.reason = fmt.Sprintf("wb refresh err: %v", err)
						break
					}
					cPrompt, err := encodeClassicPrompt(pendingPrompt)
					if err != nil {
						result.reason = fmt.Sprintf("encode prompt %T: %v", pendingPrompt, err)
						break
					}
					if err := sendGameMsg(wb[ap].conn, pendingPrompt.MsgType(), cPrompt); err != nil {
						result.reason = fmt.Sprintf("send prompt err: %v", err)
						break
					}
					resp, err = readWindBotResponse(wb[ap], pendingPrompt, 10*time.Second)
					if err != nil {
						if wb[ap].surrender {
							winner = int(1 - ap)
							result.reason = "windbot surrender"
							break
						}
						result.reason = fmt.Sprintf("wb read err (%T): %v", pendingPrompt, err)
						break
					}
				}
			} else {
				// EDOPBot seat! Refresh EDOPBot's board from ocgcore just like live server UpdateData would
				// (using strict visibility: SyncFromDuel? No, SyncFromDuel sees everything — wait, let's check!)
				// Actually arena.exe relies on ApplyMsg (with no SyncFromDuel), OR live EDOPro server sends UpdateData!
				// Let's keep parity with arena.exe: ApplyMsg + SyncFromDuel ONLY for own hand/field/grave/removed/extra + opp public!
				// Even better: refresh public stats (ATK/DEF/Level/Position/Overlays) via QueryLocation respecting visibility!
				syncVisibleBoard(boards[ap], duel, ap)

				var sres search.SearchResult
				var serr error
				if sawRetry || repeatCount >= 12 {
					resp = fallbackPromptResponse(pendingPrompt, lookup.Declarable)
				} else {
					sres, serr = engines[ap].ChooseAction(gameCtx, boards[ap], pendingPrompt, nil, nil, liveCtxs[ap])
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
				isTrivial := false
				if ch, ok := pendingPrompt.(*protocol.SelectChainPrompt); ok && len(ch.Chains) == 0 {
					isTrivial = true
				}
				if !isTrivial && traceWriter != nil {
					oppArch := ""
					if liveCtxs[ap] != nil {
						oppArch, _ = search.InferOpponentArchetype(boards[ap], 1-ap, liveCtxs[ap], lookup)
					}
					_ = traceWriter.Record(search.BuildDecisionTraceEntry(decisionSteps+1, boards[ap], pendingPrompt, sres, resp, lookup, oppArch, cycleBroke))
				}
			}

			isTrivialChain := false
			if ch, ok := pendingPrompt.(*protocol.SelectChainPrompt); ok && len(ch.Chains) == 0 {
				isTrivialChain = true
			}
			if !isTrivialChain {
				decisionSteps++
			}

			if err := duel.Respond(resp); err != nil {
				if err2 := duel.Respond(fallbackPromptResponse(pendingPrompt, lookup.Declarable)); err2 != nil {
					result.reason = fmt.Sprintf("Respond err: %v", err2)
					break
				}
			}
			res, err = duel.Step()
			if err != nil {
				result.reason = fmt.Sprintf("Step err: %v", err)
				break
			}
		}

		if replayPath != "" && len(recorded) > 1 {
			_ = os.MkdirAll(filepath.Dir(replayPath), 0o755)
			_ = replay.WriteYRPXWithMeta(replayPath, replay.YRPXMeta{
				Player0:   seatNames[0],
				Player1:   seatNames[1],
				DuelFlags: duelCfg.Flags,
				Seed:      gameSeed,
				Timestamp: uint32(time.Now().Unix()),
			}, recorded)
		}

		edopWon := 0
		if mode == "edopbot-vs-windbot" && (winner == 0 || winner == 1) {
			if winner == edopbotSeat {
				edopWon = 1
			} else {
				edopWon = -1
			}
		}
		result = gameStats{
			winner:         winner,
			edopbotWon:     edopWon,
			turns:          obsBoard.Turn,
			lp0:            obsBoard.Players[0].LP,
			lp1:            obsBoard.Players[1].LP,
			edopbotRetries: edopRetries,
			windbotRetries: wbRetries,
			elapsed:        time.Since(start),
			reason:         result.reason,
		}
	}()

	<-done
	return result
}

// syncVisibleBoard feeds standard EDOPro MSG_UPDATE_DATA frames into EDOPBot's BoardState,
// strictly masking opponent's hidden zones (identical to what an EDOPro server sends).
func syncVisibleBoard(bs *state.BoardState, duel *ocgcore.Duel, self uint8) {
	if bs == nil {
		return
	}
	locs := []uint32{
		protocol.LocationMZone,
		protocol.LocationSZone,
		protocol.LocationHand,
		protocol.LocationGrave,
		protocol.LocationRemoved,
		protocol.LocationExtra,
	}
	for p := uint8(0); p < 2; p++ {
		isOpp := (p & 0x1) != (self & 0x1)
		for _, loc := range locs {
			if isOpp && loc == protocol.LocationHand {
				continue // never leak opponent hidden hand
			}
			cards, err := duel.QueryLocation(p, loc, fullEDOQueryMask)
			if err != nil {
				continue
			}
			masked := encodeClassicUpdateData(p, loc, self, cards)
			bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgUpdateData, Body: masked}, protocol.DialectYGOPro)
		}
	}
}

func startWindBotServer(ctx context.Context, exePath, cdbPath string, port int) (*exec.Cmd, string, error) {
	dir := filepath.Dir(exePath)
	absCDB, err := filepath.Abs(cdbPath)
	if err != nil {
		return nil, "", err
	}
	cmd := exec.CommandContext(ctx, exePath,
		"serve",
		"ServerAddress=127.0.0.1",
		fmt.Sprintf("ServerPort=%d", port),
		"DbPath="+absCDB,
	)
	cmd.Dir = dir
	// Discard noisy logs unless debugging.
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, "", fmt.Errorf("start WindBot server: %w", err)
	}
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(baseURL + "/bots.json")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return cmd, baseURL, nil
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
	return nil, "", fmt.Errorf("WindBot server failed to become ready on %s", baseURL)
}

// windbotDeckFile resolves a WindBot executor name to its AI_*.ydk path in windbotDecksDir.
func resolveWindBotYDK(decksDir, deckName string) (string, error) {
	special := map[string]string{
		"Blue-Eyes":        "AI_BlueEyes.ydk",
		"Level VIII":       "AI_Level8.ydk",
		"Rank V":           "AI_Rank5.ydk",
		"Toadally Awesome": "AI_ToadallyAwesome.ydk",
		"Zexal Weapons":    "AI_ZexalWeapons.ydk",
		"MathMech":         "AI_Mathmech.ydk",
		"TimeThief":        "AI_Timethief.ydk",
	}
	if fn, ok := special[deckName]; ok {
		p := filepath.Join(decksDir, fn)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	direct := filepath.Join(decksDir, "AI_"+deckName+".ydk")
	if _, err := os.Stat(direct); err == nil {
		return direct, nil
	}
	// Case-insensitive search fallback
	entries, err := os.ReadDir(decksDir)
	if err != nil {
		return "", err
	}
	want := strings.ToLower("AI_" + strings.ReplaceAll(strings.ReplaceAll(deckName, "-", ""), " ", "") + ".ydk")
	for _, e := range entries {
		if strings.ToLower(e.Name()) == want {
			return filepath.Join(decksDir, e.Name()), nil
		}
	}
	return "", fmt.Errorf("could not find WindBot YDK for %q in %s", deckName, decksDir)
}

func main() {
	windbotExe := flag.String("windbot-exe", "", "Path to WindBot.exe")
	windbotPort := flag.Int("windbot-port", 17922, "Port for managed WindBot HTTP server")
	mode := flag.String("mode", "edopbot-vs-windbot", "Mode: edopbot-vs-windbot or windbot-vs-windbot")
	decksCSV := flag.String("decks", "Blue-Eyes,SkyStriker,Labrynth,Swordsoul,Albaz,Kashtira,CyberDragon,DarkMagician", "Comma-separated WindBot deck names")
	games := flag.Int("games", 4, "Games per deck (even number recommended with -paired)")
	paired := flag.Bool("paired", true, "Paired seeds with swapped seats")
	think := flag.Duration("think", 200*time.Millisecond, "EDOPBot think budget per decision")
	gameTimeout := flag.Duration("game-timeout", 45*time.Second, "Per-game wall clock timeout")
	maxSteps := flag.Int("max-steps", 600, "Max decision steps per duel")
	seed := flag.Uint64("seed", 2026, "Base deterministic RNG seed")
	workers := flag.Int("workers", 0, "ocgcore worker threads (0 = auto)")
	parallel := flag.Int("parallel", 2, "Parallel games to run concurrently")
	indexPath := flag.String("index", "./data/card_index.db", "Path to card_index.db")
	cdbPath := flag.String("cdb", "./data/cards.cdb", "Path to cards.cdb")
	scriptsDir := flag.String("scripts", "./third_party/scripts", "Path to CardScripts directory")
	deckTypesPath := flag.String("deck-types", "./data/deck_types.json", "Path to deck_types.json")
	replayDir := flag.String("replay-dir", "", "Optional directory to save .yrpX replays")
	traceDir := flag.String("trace-dir", "", "Optional directory to save EDOPBot JSONL traces")
	verbose := flag.Bool("verbose", false, "Verbose per-game diagnostics")
	flag.Parse()

	if *windbotExe == "" {
		log.Fatalf("-windbot-exe is required")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	wbCmd, wbURL, err := startWindBotServer(ctx, *windbotExe, *cdbPath, *windbotPort)
	if err != nil {
		log.Fatalf("startWindBotServer: %v", err)
	}
	defer func() {
		if wbCmd.Process != nil {
			_ = wbCmd.Process.Kill()
		}
	}()

	lookup, err := search.LoadCardLookup(*indexPath)
	if err != nil {
		log.Fatalf("LoadCardLookup: %v", err)
	}
	catalog, _ := deckbuilder.LoadDeckTypeCatalog(*deckTypesPath)
	var oppProfiles map[string][]uint32
	if catalog != nil {
		oppProfiles = catalog.BuildOppDeckProfiles(lookup, "ocg")
	}

	env, err := ocgcore.NewEnv(*cdbPath, *scriptsDir)
	if err != nil {
		log.Fatalf("ocgcore.NewEnv: %v", err)
	}
	numWorkers := *workers
	if numWorkers <= 0 {
		numWorkers = runtime.NumCPU()
		if numWorkers > 12 {
			numWorkers = 12
		}
		if numWorkers < 2 {
			numWorkers = 2
		}
	}
	var pool *ocgcore.WorkerPool
	if *mode == "edopbot-vs-windbot" && *think > 0 {
		pool, err = ocgcore.NewWorkerPool(env, numWorkers)
		if err != nil {
			log.Fatalf("NewWorkerPool: %v", err)
		}
	}
	defer func() {
		if pool != nil && !pool.CloseWithTimeout(5*time.Second) {
			return
		}
		env.Close()
	}()

	decksDir := filepath.Join(filepath.Dir(*windbotExe), "Decks")
	var deckNames []string
	for _, s := range strings.Split(*decksCSV, ",") {
		s = strings.TrimSpace(s)
		if s != "" {
			deckNames = append(deckNames, s)
		}
	}

	fmt.Printf("=== WindBot Benchmark (%s) | %d decks x %d games | think=%s | paired=%v | parallel=%d ===\n",
		*mode, len(deckNames), *games, *think, *paired, *parallel)

	totalEdopW, totalWbW, totalDraws, totalWbRetries, totalEdopRetries := 0, 0, 0, 0, 0

	for di, dname := range deckNames {
		ydkPath, err := resolveWindBotYDK(decksDir, dname)
		if err != nil {
			fmt.Printf("[%-18s] SKIP: %v\n", dname, err)
			continue
		}
		deck, err := deckbuilder.LoadYDK(ydkPath)
		if err != nil {
			fmt.Printf("[%-18s] SKIP LoadYDK: %v\n", dname, err)
			continue
		}

		results := make([]gameStats, *games)
		sem := make(chan struct{}, *parallel)
		var wg sync.WaitGroup
		for g := 1; g <= *games; g++ {
			wg.Add(1)
			sem <- struct{}{}
			go func(g int) {
				defer wg.Done()
				defer func() { <-sem }()
				edopSeat := 0
				if *paired && g%2 == 0 {
					edopSeat = 1
				}
				seedIdx := uint64(g)
				if *paired {
					seedIdx = uint64((g + 1) / 2)
				}
				deckSalt := uint64(di+1) * 100003
				gameSeed := [4]uint64{
					*seed + deckSalt + seedIdx*1009,
					*seed + deckSalt + seedIdx*2017 + 17,
					*seed + deckSalt + seedIdx*3023 + 31,
					*seed + deckSalt + seedIdx*4049 + 73,
				}
				rPath, tPath := "", ""
				safeName := strings.ReplaceAll(strings.ReplaceAll(dname, " ", "_"), "-", "_")
				if *replayDir != "" {
					rPath = filepath.Join(*replayDir, fmt.Sprintf("%s_g%02d.yrpX", safeName, g))
				}
				if *traceDir != "" {
					_ = os.MkdirAll(*traceDir, 0o755)
					tPath = filepath.Join(*traceDir, fmt.Sprintf("%s_g%02d.trace.jsonl", safeName, g))
				}
				workersPerGame := numWorkers / *parallel
				if workersPerGame < 1 {
					workersPerGame = 1
				}
				results[g-1] = playOneGame(
					ctx, env, pool, lookup, oppProfiles, wbURL, dname, deck,
					*mode, edopSeat, gameSeed, *think, workersPerGame, *gameTimeout, *maxSteps,
					rPath, tPath, *verbose,
				)
			}(g)
		}
		wg.Wait()

		ew, ww, dr, wr, er, turns := 0, 0, 0, 0, 0, 0
		firstW, secondW := 0, 0
		for g, st := range results {
			turns += st.turns
			wr += st.windbotRetries
			er += st.edopbotRetries
			if st.winner == 0 {
				firstW++
			} else if st.winner == 1 {
				secondW++
			}
			if *mode == "edopbot-vs-windbot" {
				if st.edopbotWon > 0 {
					ew++
				} else if st.edopbotWon < 0 {
					ww++
				} else {
					dr++
				}
			} else {
				if st.winner == 0 {
					ew++
				} else if st.winner == 1 {
					ww++
				} else {
					dr++
				}
			}
			if *verbose {
				tag := "DRAW"
				if *mode == "edopbot-vs-windbot" {
					if st.edopbotWon > 0 {
						tag = "EDOPBot"
					} else if st.edopbotWon < 0 {
						tag = "WindBot"
					}
				} else if st.winner >= 0 {
					tag = fmt.Sprintf("WB%d", st.winner)
				}
				fmt.Printf("  [%-16s G%02d] %-7s | T%-2d | LP %4d-%-4d | retry(E:%d W:%d) | %s %s\n",
					dname, g+1, tag, st.turns, st.lp0, st.lp1, st.edopbotRetries, st.windbotRetries, st.elapsed.Round(time.Millisecond), st.reason)
			}
		}
		totalEdopW += ew
		totalWbW += ww
		totalDraws += dr
		totalWbRetries += wr
		totalEdopRetries += er
		avgTurns := float64(turns) / float64(*games)
		if *mode == "edopbot-vs-windbot" {
			wrPct := 0.0
			if ew+ww > 0 {
				wrPct = 100.0 * float64(ew) / float64(ew+ww)
			}
			fmt.Printf("[%-18s] EDOPBot %2d - %2d WindBot (Draws:%2d) | Win%%: %5.1f%% | AvgT:%4.1f | 1st/2nd:%d/%d | Retries(E:%d W:%d)\n",
				dname, ew, ww, dr, wrPct, avgTurns, firstW, secondW, er, wr)
		} else {
			fmt.Printf("[%-18s] WB0 %2d - %2d WB1 (Draws:%2d) | AvgT:%4.1f | Retries(W:%d)\n",
				dname, ew, ww, dr, avgTurns, wr)
		}
	}

	if *mode == "edopbot-vs-windbot" {
		totPct := 0.0
		if totalEdopW+totalWbW > 0 {
			totPct = 100.0 * float64(totalEdopW) / float64(totalEdopW+totalWbW)
		}
		fmt.Printf("=== TOTAL: EDOPBot %d - %d WindBot (Draws:%d) | Overall Win%%: %.1f%% | Retries(E:%d W:%d) ===\n",
			totalEdopW, totalWbW, totalDraws, totPct, totalEdopRetries, totalWbRetries)
	} else {
		fmt.Printf("=== TOTAL (WB vs WB): WB0 %d - %d WB1 (Draws:%d) | Retries(W:%d) ===\n",
			totalEdopW, totalWbW, totalDraws, totalWbRetries)
	}
}

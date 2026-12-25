package main

import (
	"context"
	"encoding/binary"
	"encoding/csv"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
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
	conn net.Conn
	proc *exec.Cmd
}

func (w *windbotSeat) close() {
	if w == nil {
		return
	}
	if w.conn != nil {
		_ = writeClassicPacket(w.conn, stocDuelEnd, nil)
		_ = w.conn.Close()
		w.conn = nil
	}
	if w.proc != nil && w.proc.Process != nil {
		_ = w.proc.Process.Kill()
		_ = w.proc.Wait()
		w.proc = nil
	}
}

func connectWindBot(ctx context.Context, windbotURL, windbotExe, cdbPath, botName, deckName string, seat uint8, oppName string, deck *deckbuilder.Deck) (*windbotSeat, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen ephemeral tcp: %w", err)
	}
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)

	var proc *exec.Cmd
	if windbotURL == "" {
		absExe, err := filepath.Abs(windbotExe)
		if err != nil {
			return nil, err
		}
		absCDB, err := filepath.Abs(cdbPath)
		if err != nil {
			return nil, err
		}
		proc = exec.CommandContext(ctx, absExe,
			"Name="+botName,
			"Deck="+deckName,
			"Host=127.0.0.1",
			fmt.Sprintf("Port=%d", addr.Port),
			"HostInfo=bench",
			"Chat=false",
			"DbPath="+absCDB,
		)
		proc.Dir = filepath.Dir(absExe)
		if os.Getenv("WINDBOT_DEBUG") != "" {
			proc.Stdout = os.Stderr
			proc.Stderr = os.Stderr
		}
		if err := proc.Start(); err != nil {
			return nil, fmt.Errorf("start direct WindBot: %w", err)
		}
	} else {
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
	}

	_ = ln.(*net.TCPListener).SetDeadline(time.Now().Add(15 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		if proc != nil && proc.Process != nil {
			_ = proc.Process.Kill()
			_ = proc.Wait()
		}
		return nil, fmt.Errorf("accept WindBot TCP: %w", err)
	}
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := handshakeWindBot(conn, seat, botName, oppName, deck); err != nil {
		conn.Close()
		if proc != nil && proc.Process != nil {
			_ = proc.Process.Kill()
			_ = proc.Wait()
		}
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return &windbotSeat{conn: conn, proc: proc}, nil
}

func readWindBotResponse(w *windbotSeat, prompt protocol.Prompt, dialect protocol.ProtocolDialect, timeout time.Duration) ([]byte, error) {
	_ = w.conn.SetReadDeadline(time.Now().Add(timeout))
	defer w.conn.SetReadDeadline(time.Time{})
	for {
		op, payload, err := readClassicPacket(w.conn)
		if err != nil {
			return nil, err
		}
		switch op {
		case ctosResponse:
			if dialect == protocol.DialectYGOPro {
				return payload, nil
			}
			return translateClassicResponseToEDOPro(prompt, payload), nil
		case ctosSurrender:
			return nil, fmt.Errorf("WindBot surrendered without a core win message")
		case ctosChat, ctosTimeConfirm:
			continue
		default:
			continue
		}
	}
}

func duelSeed(base uint64, name string, pair uint64) [4]uint64 {
	h := fnv.New64a()
	h.Write([]byte(name))
	r := rand.NewPCG(base^h.Sum64(), pair)
	return [4]uint64{r.Uint64(), r.Uint64(), r.Uint64(), r.Uint64()}
}

type gameStats struct {
	decisions  int
	endCode    int
	winner     int // 0 or 1 = winning seat, 2 = draw, -1 = incomplete
	edopbotWon int // +1 edopbot, -1 windbot, 0 draw
	turns      int
	lp0, lp1   int32
	elapsed    time.Duration
	reason     string
}

func playOneGame(
	ctx context.Context,
	env *ocgcore.Env,
	pool *ocgcore.WorkerPool,
	lookup *search.CardLookup,
	oppProfiles map[string][]uint32,
	windbotURL string,
	windbotExe string,
	cdbPath string,
	windbotDeckName string,
	edopDeck *deckbuilder.Deck,
	windbotDeck *deckbuilder.Deck,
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
	gameDecks := [2]*deckbuilder.Deck{windbotDeck, windbotDeck}
	if mode == "edopbot-vs-windbot" {
		gameDecks[edopbotSeat] = edopDeck
	}
	seatNames := [2]string{"EDOPBot", "WindBot"}

	if mode == "windbot-vs-windbot" {
		seatNames = [2]string{"WindBot0", "WindBot1"}
		for p := 0; p < 2; p++ {
			w, err := connectWindBot(gameCtx, windbotURL, windbotExe, cdbPath, seatNames[p], windbotDeckName, uint8(p), seatNames[1-p], windbotDeck)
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
		w, err := connectWindBot(gameCtx, windbotURL, windbotExe, cdbPath, "WindBot", windbotDeckName, uint8(wbSeat), "EDOPBot", windbotDeck)
		if err != nil {
			return gameStats{winner: -1, elapsed: time.Since(start), reason: fmt.Sprintf("wb connect err: %v", err)}
		}
		wb[wbSeat] = w
		engines[edopbotSeat] = search.NewEngine(pool, lookup, search.Config{ThinkBudget: think, MaxWorkers: maxWorkers})
		boards[edopbotSeat] = state.NewBoardState()
		boards[edopbotSeat].SelfPlayer = uint8(edopbotSeat)
		boards[edopbotSeat].Players[0].LP = 8000
		boards[edopbotSeat].Players[1].LP = 8000
		boards[edopbotSeat].Players[0].DeckCount = len(gameDecks[0].Main)
		boards[edopbotSeat].Players[1].DeckCount = len(gameDecks[1].Main)
		liveCtxs[edopbotSeat] = &search.LiveContext{
			SelfMainDeck:    append([]uint32(nil), gameDecks[edopbotSeat].Main...),
			SelfExtraDeck:   append([]uint32(nil), gameDecks[edopbotSeat].Extra...),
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
	obsBoard.Players[0].DeckCount = len(gameDecks[0].Main)
	obsBoard.Players[1].DeckCount = len(gameDecks[1].Main)

	// Send MSG_START to WindBot seat(s).
	for p := 0; p < 2; p++ {
		if wb[p] != nil {
			if err := sendClassicStart(wb[p].conn, uint8(p), len(gameDecks[0].Main), len(gameDecks[0].Extra), len(gameDecks[1].Main), len(gameDecks[1].Extra)); err != nil {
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
		MainDeck:  [2][]uint32{deckbuilder.ShuffledMain(gameDecks[0].Main, gameSeed[0], gameSeed[1]), deckbuilder.ShuffledMain(gameDecks[1].Main, gameSeed[2], gameSeed[3])},
		ExtraDeck: [2][]uint32{gameDecks[0].Extra, gameDecks[1].Extra},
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
			traceWriter, err = search.NewTraceWriter(tracePath)
			if err != nil {
				result = gameStats{winner: -1, elapsed: time.Since(start), reason: fmt.Sprintf("open trace: %v", err)}
				return
			}
			defer func() {
				if err := traceWriter.Close(); err != nil {
					result.winner = -1
					result.reason = fmt.Sprintf("close trace: %v", err)
				}
			}()
		}

		startBody := make([]byte, 17)
		binary.LittleEndian.PutUint32(startBody[1:5], 8000)
		binary.LittleEndian.PutUint32(startBody[5:9], 8000)
		binary.LittleEndian.PutUint16(startBody[9:11], uint16(len(gameDecks[0].Main)))
		binary.LittleEndian.PutUint16(startBody[11:13], uint16(len(gameDecks[0].Extra)))
		binary.LittleEndian.PutUint16(startBody[13:15], uint16(len(gameDecks[1].Main)))
		binary.LittleEndian.PutUint16(startBody[15:17], uint16(len(gameDecks[1].Extra)))
		recorded := []replay.Packet{{Message: protocol.MsgStart, Body: startBody}}

		res, err := duel.Step()
		if err != nil {
			result = gameStats{winner: -1, elapsed: time.Since(start), reason: fmt.Sprintf("init Step: %v", err)}
			return
		}

		winner := -1
		decisionSteps := 0
		var previousPlayer byte
		var recent [6]string
		var previousPrompt protocol.Prompt
		endCode := -1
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
				if f.Type == protocol.MsgWin && len(f.Body) >= 2 && f.Body[0] <= 2 {
					endCode = int(f.Body[1])
					winner = int(f.Body[0])
				}
				dialect := duel.ProtocolDialect()
				if !protocol.IsPromptMsgType(f.Type) {
					bodyCopy := append([]byte(nil), f.Body...)
					recorded = append(recorded, replay.Packet{Message: f.Type, Body: bodyCopy})
					obsBoard.ApplyMsgWithDialect(f, dialect)
					for p := 0; p < 2; p++ {
						var visible protocol.RawMsg
						var ok bool
						if dialect == protocol.DialectYGOPro {
							visible, ok = viewerMessageYGOPro(f, byte(p))
						} else {
							visible, ok = protocol.ViewerMessage(f, byte(p))
						}
						if !ok {
							continue
						}
						if boards[p] != nil {
							boards[p].ApplyMsgWithDialect(visible, dialect)
						}
						if wb[p] != nil {
							if dialect == protocol.DialectYGOPro {
								if err := sendGameMsg(wb[p].conn, f.Type, visible.Body); err != nil && winner == -1 {
									result.reason = fmt.Sprintf("WindBot message %d: %v", f.Type, err)
								}
							} else if cBody, ok := translateNonPromptToClassic(visible, uint8(p)); ok {
								if err := sendGameMsg(wb[p].conn, f.Type, cBody); err != nil && winner == -1 {
									result.reason = fmt.Sprintf("WindBot message %d: %v", f.Type, err)
								}
							}
						}
					}
				} else {
					if pr, perr := protocol.DecodePromptWithDialect(f, dialect); perr == nil {
						pendingPrompt = pr
						protocol.MaskSelection(pr)
					} else {
						result.reason = fmt.Sprintf("parse prompt %d: %v", f.Type, perr)
					}
				}
			}

			if sawRetry {
				result.reason = fmt.Sprintf("rejected response from seat %d (%T)", previousPlayer, previousPrompt)
				winner = -1
				break
			}
			if winner != -1 || res.Status == ocgcore.StatusEnd || result.reason != "" {
				break
			}
			if pendingPrompt == nil {
				if res.Status == ocgcore.StatusContinue {
					res, err = duel.Step()
					if err != nil {
						result.reason = fmt.Sprintf("Step err: %v", err)
						break
					}
					continue
				}
				break
			}
			ap := pendingPrompt.Player() & 1
			previousPlayer, previousPrompt = ap, pendingPrompt
			dialect := duel.ProtocolDialect()
			var resp []byte
			if ch, ok := pendingPrompt.(*protocol.SelectChainPrompt); ok && len(ch.Chains) == 0 {
				// Both clients have exactly one legal response to an empty chain.
				resp = protocol.EncodeI32Response(-1)
			} else if wb[ap] != nil {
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
				resp, err = readWindBotResponse(wb[ap], pendingPrompt, dialect, 10*time.Second)
				if err != nil {
					result.reason = fmt.Sprintf("wb read err (%T): %v", pendingPrompt, err)
					break
				}
			} else {
				if err := syncVisibleBoard(boards[ap], duel, ap); err != nil {
					result.reason = fmt.Sprintf("CPU refresh: %v", err)
					break
				}

				sres, serr := engines[ap].ChooseAction(gameCtx, boards[ap], pendingPrompt, nil, nil, liveCtxs[ap])
				resp = sres.Response
				if serr != nil || len(resp) == 0 {
					result.reason = fmt.Sprintf("CPU choice %T: %v", pendingPrompt, serr)
					break
				}
				cycleBroke := false
				if idle, ok := pendingPrompt.(*protocol.SelectIdleCmdPrompt); ok {
					if override, tripped := guards[ap].Check(boards[ap], idle, resp); tripped {
						resp = override
						cycleBroke = true
					}
				}
				if traceWriter != nil {
					oppArch := ""
					if liveCtxs[ap] != nil {
						oppArch, _ = search.InferOpponentArchetype(boards[ap], 1-ap, liveCtxs[ap], lookup)
					}
					if err := traceWriter.Record(search.BuildDecisionTraceEntry(decisionSteps+1, boards[ap], pendingPrompt, sres, resp, lookup, oppArch, cycleBroke)); err != nil {
						result.reason = fmt.Sprintf("write trace: %v", err)
						break
					}
				}
				botrunner.RecordDecision(boards[ap], pendingPrompt, resp, lookup)
				if dialect == protocol.DialectYGOPro {
					resp = protocol.TranslateResponseForDialect(pendingPrompt, resp, dialect)
				}
			}

			isTrivialChain := false
			if ch, ok := pendingPrompt.(*protocol.SelectChainPrompt); ok && len(ch.Chains) == 0 {
				isTrivialChain = true
			}
			if !isTrivialChain {
				if verbose {
					recent[decisionSteps%len(recent)] = fmt.Sprintf("%d/%s", ap, search.CanonicalActionKey(pendingPrompt, resp))
				}
				decisionSteps++
			}

			if err := duel.Respond(resp); err != nil {
				result.reason = fmt.Sprintf("Respond: %v", err)
				break
			}
			res, err = duel.Step()
			if err != nil {
				result.reason = fmt.Sprintf("Step err: %v", err)
				break
			}
		}

		if winner < 0 && result.reason == "" {
			result.reason = "no win message"
			if decisionSteps >= maxSteps {
				result.reason = "decision limit"
			}
			if verbose {
				result.reason += fmt.Sprintf(" (last actions %v)", recent)
			}
		}
		if replayPath != "" && len(recorded) > 1 {
			if err := replay.WriteYRPXWithMeta(replayPath, replay.YRPXMeta{
				Player0:   seatNames[0],
				Player1:   seatNames[1],
				DuelFlags: duelCfg.Flags,
				Seed:      gameSeed,
				Timestamp: uint32(time.Now().Unix()),
			}, recorded); err != nil {
				winner = -1
				result.reason = fmt.Sprintf("write replay: %v", err)
			}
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
			decisions: decisionSteps, endCode: endCode,
			winner:     winner,
			edopbotWon: edopWon,
			turns:      obsBoard.Turn,
			lp0:        obsBoard.Players[0].LP,
			lp1:        obsBoard.Players[1].LP,
			elapsed:    time.Since(start),
			reason:     result.reason,
		}
	}()

	<-done
	return result
}

// syncVisibleBoard feeds standard EDOPro MSG_UPDATE_DATA frames into EDOPBot's BoardState,
// strictly masking opponent's hidden zones (identical to what an EDOPro server sends).
func syncVisibleBoard(bs *state.BoardState, duel *ocgcore.Duel, self uint8) error {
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
			cards, err := duel.QueryLocation(p, loc, queryMaskForDuel(duel))
			if err != nil {
				return fmt.Errorf("player %d location %d: %w", p, loc, err)
			}
			masked := encodeClassicUpdateData(p, loc, self, cards)
			bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgUpdateData, Body: masked}, protocol.DialectYGOPro)
		}
	}
	return nil
}

func viewerMessageYGOPro(f protocol.RawMsg, viewer byte) (protocol.RawMsg, bool) {
	b := f.Body
	hide := func(at int) {
		if at+4 <= len(b) {
			if &f.Body[0] == &b[0] {
				f.Body = append([]byte(nil), b...)
			}
			clear(f.Body[at : at+4])
		}
	}
	switch f.Type {
	case protocol.MsgHint:
		if len(b) < 2 {
			return f, false
		}
		switch b[0] {
		case protocol.HintSkill, protocol.HintEvent, protocol.HintMessage, protocol.HintSelectMsg, protocol.HintEffect:
			return f, b[1] == viewer
		case protocol.HintOpSelected, protocol.HintRace, protocol.HintAttrib, protocol.HintCode, protocol.HintNumber, protocol.HintZone:
			return f, b[1] != viewer
		}
	case protocol.MsgDraw:
		if len(b) >= 2 && b[0] != viewer {
			for off := 2; off+4 <= len(b); off += 4 {
				hide(off)
			}
		}
	case protocol.MsgShuffleHand, protocol.MsgShuffleExtra:
		if len(b) >= 2 && b[0] != viewer {
			for off := 2; off+4 <= len(b); off += 4 {
				hide(off)
			}
		}
	case protocol.MsgSet:
		hide(0)
	case protocol.MsgMove:
		if len(b) >= 12 && b[8] != viewer {
			loc, pos := uint32(b[9]), uint32(b[11])
			if (loc&protocol.LocationOverlay) == 0 && (loc == protocol.LocationDeck || loc == protocol.LocationHand || ((loc == protocol.LocationMZone || loc == protocol.LocationSZone || loc == protocol.LocationRemoved || loc == protocol.LocationExtra) && (pos&protocol.PosFaceDown) != 0)) {
				hide(0)
			}
		}
	}
	return f, true
}

func startWindBotServer(ctx context.Context, exePath, cdbPath string, port int) (*exec.Cmd, string, error) {
	exePath, err := filepath.Abs(exePath)
	if err != nil {
		return nil, "", err
	}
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
	if os.Getenv("WINDBOT_DEBUG") != "" {
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
	}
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

// WindBot selects executors by exact, case-sensitive attribute names.
func windbotRoster(dir string) (map[string]string, error) {
	aliases := map[string]string{"BlueEyes": "Blue-Eyes", "Level8": "Level VIII", "Rank5": "Rank V", "ToadallyAwesome": "Toadally Awesome", "ZexalWeapons": "Zexal Weapons", "Mathmech": "MathMech", "Timethief": "TimeThief"}
	paths, err := filepath.Glob(filepath.Join(dir, "AI_*.ydk"))
	if err != nil {
		return nil, err
	}
	roster := make(map[string]string)
	for _, path := range paths {
		name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "AI_"), ".ydk")
		if alias := aliases[name]; alias != "" {
			name = alias
		}
		roster[name] = path
	}
	if len(roster) == 0 {
		return nil, fmt.Errorf("no AI decks in %s", dir)
	}
	return roster, nil
}

func gamePath(dir, name string, game int, ext string) string {
	if dir == "" {
		return ""
	}
	stem := strings.NewReplacer(" ", "_", "-", "_").Replace(name)
	return filepath.Join(dir, fmt.Sprintf("%s_g%02d.%s", stem, game, ext))
}

func main() {
	windbotExe := flag.String("windbot-exe", "", "Path to WindBot.exe")
	windbotPort := flag.Int("windbot-port", 17922, "Port for managed WindBot HTTP server")
	windbotDirect := flag.Bool("windbot-direct", false, "Launch WindBot.exe directly per game over TCP instead of HTTP ServerMode (no admin URLACL needed)")
	mode := flag.String("mode", "edopbot-vs-windbot", "Mode: edopbot-vs-windbot or windbot-vs-windbot")
	decksCSV := flag.String("decks", "Blue-Eyes,SkyStriker,Labrynth,Swordsoul,Albaz,Kashtira,CyberDragon,DarkMagician", "Comma-separated executor names or all")
	edopDeckPath := flag.String("edop-deck", "", "Optional .ydk path for EDOPBot; defaults to the selected WindBot deck")
	games := flag.Int("games", 4, "Games per deck (even number recommended with -paired)")
	paired := flag.Bool("paired", true, "Paired seeds with swapped seats")
	think := flag.Duration("think", 200*time.Millisecond, "Search budget per decision (0 = tactical scoring without simulations)")
	gameTimeout := flag.Duration("game-timeout", 45*time.Second, "Per-game wall clock timeout")
	maxSteps := flag.Int("max-steps", 600, "Max decision steps per duel")
	seed := flag.Uint64("seed", 2026, "Base deterministic RNG seed")
	workers := flag.Int("workers", 0, "ocgcore worker threads (0 = auto)")
	parallel := flag.Int("parallel", 2, "Parallel games to run concurrently")
	indexPath := flag.String("index", "./data/card_index.db", "Path to card_index.db")
	cdbPath := flag.String("cdb", "./data/cards.cdb", "Path to cards.cdb")
	scriptsDir := flag.String("scripts", "./third_party/scripts", "Path to CardScripts directory")
	coreFlag := flag.String("core", "edopro", "Simulation core: edopro or ygopro (Fluorohydride DLL)")
	coreDLL := flag.String("core-dll", "", "Optional path to Fluorohydride ygopro-core DLL (used with -core ygopro)")
	deckTypesPath := flag.String("deck-types", "./data/deck_types.json", "Path to deck_types.json")
	replayDir := flag.String("replay-dir", "", "Optional directory to save .yrpX replays")
	traceDir := flag.String("trace-dir", "", "Optional directory to save EDOPBot JSONL traces")
	verbose := flag.Bool("verbose", false, "Verbose per-game diagnostics")
	csvPath := flag.String("csv", "", "Per-duel CSV results")
	audit := flag.String("audit", "", "Verify an existing full paired run and write a per-executor CSV to this path")
	source := flag.String("windbot-source", "third_party/ice-windbot", "IceYGO/windbot source checkout for -audit")
	flag.Parse()
	if *games <= 0 || *parallel <= 0 || *maxSteps <= 0 || *gameTimeout <= 0 || *think < 0 || (*mode != "edopbot-vs-windbot" && *mode != "windbot-vs-windbot") {
		log.Fatal("invalid benchmark settings")
	}

	if *windbotExe == "" {
		log.Fatalf("-windbot-exe is required")
	}
	decksDir := filepath.Join(filepath.Dir(*windbotExe), "Decks")
	if *audit != "" {
		if *mode != "edopbot-vs-windbot" || !*paired || *games%2 != 0 || *csvPath == "" || *replayDir == "" || *csvPath == *audit {
			log.Fatal("-audit needs a paired CPU run, even -games, -csv, -replay-dir and a separate output file")
		}
		if err := auditRun(*source, decksDir, *edopDeckPath, *csvPath, *replayDir, *audit, *seed, *games); err != nil {
			log.Fatal(err)
		}
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lookup, err := search.LoadCardLookup(*indexPath)
	if err != nil {
		log.Fatalf("LoadCardLookup: %v", err)
	}
	catalog, _ := deckbuilder.LoadDeckTypeCatalog(*deckTypesPath)
	var oppProfiles map[string][]uint32
	if catalog != nil {
		oppProfiles = catalog.BuildOppDeckProfiles(lookup, "ocg")
	}

	coreKind, err := ocgcore.ParseCoreKind(*coreFlag)
	if err != nil {
		log.Fatal(err)
	}
	env, err := ocgcore.NewEnvWithOptions(*cdbPath, *scriptsDir, ocgcore.EnvOptions{Core: coreKind, CoreDLLPath: *coreDLL})
	if err != nil {
		log.Fatalf("ocgcore.NewEnvWithOptions: %v", err)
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

	var customEdopDeck *deckbuilder.Deck
	if strings.TrimSpace(*edopDeckPath) != "" {
		customEdopDeck, err = deckbuilder.LoadYDK(*edopDeckPath)
		if err != nil {
			log.Fatalf("LoadYDK(-edop-deck=%s): %v", *edopDeckPath, err)
		}
	}
	roster, err := windbotRoster(decksDir)
	if err != nil {
		log.Fatal(err)
	}
	var deckNames []string
	for _, s := range strings.Split(*decksCSV, ",") {
		s = strings.TrimSpace(s)
		if s == "all" {
			for name := range roster {
				deckNames = append(deckNames, name)
			}
			slices.Sort(deckNames)
		} else if s != "" {
			deckNames = append(deckNames, s)
		}
	}

	edopDeckLabel := "selected WindBot deck"
	if customEdopDeck != nil {
		edopDeckLabel = *edopDeckPath
	}
	fmt.Printf("=== WindBot Benchmark (%s) | %d decks x %d games | EDOP deck=%s | think=%s | paired=%v | parallel=%d ===\n",
		*mode, len(deckNames), *games, edopDeckLabel, *think, *paired, *parallel)

	if len(deckNames) == 0 {
		log.Fatal("empty roster")
	}
	decks := map[string]*deckbuilder.Deck{}
	validate := func(deck *deckbuilder.Deck) {
		for _, list := range [][]uint32{deck.Main, deck.Extra} {
			for _, id := range list {
				if lookup.Get(id) == nil {
					log.Fatalf("%s: missing card %d in index", deck.Name, id)
				}
			}
		}
	}
	if customEdopDeck != nil {
		validate(customEdopDeck)
	}
	for _, name := range deckNames {
		path, ok := roster[name]
		if !ok || decks[name] != nil {
			log.Fatalf("unknown or duplicate WindBot executor %q", name)
		}
		deck, err := deckbuilder.LoadYDK(path)
		if err != nil {
			log.Fatal(err)
		}
		validate(deck)
		decks[name] = deck
	}
	var report *csv.Writer
	if *csvPath != "" {
		file, err := os.Create(*csvPath)
		if err != nil {
			log.Fatal(err)
		}
		defer file.Close()
		report = csv.NewWriter(file)
		report.Write([]string{"executor", "game", "seed", "seat", "result", "turns", "lp0", "lp1", "decisions", "win_reason", "error"})
	}
	var wbURL string
	if !*windbotDirect {
		wbCmd, urlStr, err := startWindBotServer(ctx, *windbotExe, *cdbPath, *windbotPort)
		if err != nil {
			log.Fatal(err)
		}
		wbURL = urlStr
		defer func() { wbCmd.Process.Kill(); wbCmd.Wait() }()
	}
	type match struct {
		name       string
		game, seat int
		stats      gameStats
	}
	results := make(chan match, *parallel)
	jobs := make(chan match)
	var wg sync.WaitGroup
	for range *parallel {
		wg.Go(func() {
			for m := range jobs {
				deck := decks[m.name]
				botDeck := deck
				if customEdopDeck != nil {
					botDeck = customEdopDeck
				}
				pair := m.game
				if *paired {
					pair = (m.game + 1) / 2
					m.seat = (m.game - 1) % 2
				}
				gameSeed := duelSeed(*seed, m.name, uint64(pair))
				m.stats = playOneGame(ctx, env, pool, lookup, oppProfiles, wbURL, *windbotExe, *cdbPath, m.name, botDeck, deck, *mode, m.seat, gameSeed, *think, max(1, numWorkers / *parallel), *gameTimeout, *maxSteps, gamePath(*replayDir, m.name, m.game, "yrpX"), gamePath(*traceDir, m.name, m.game, "trace.jsonl"), *verbose)
				results <- m
			}
		})
	}
	go func() {
		for _, name := range deckNames {
			for g := 1; g <= *games; g++ {
				jobs <- match{name: name, game: g}
			}
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()
	totals := map[string]int{}
	first, second := "EDOPBot", "WindBot"
	if *mode == "windbot-vs-windbot" {
		first, second = "WB0", "WB1"
	}
	counts := map[string]map[string]int{}
	str := strconv.Itoa
	for m := range results {
		st := m.stats
		tag := "ERROR"
		switch st.winner {
		case 0, 1:
			if (*mode == "windbot-vs-windbot" && st.winner == 0) || st.edopbotWon > 0 {
				tag = first
			} else {
				tag = second
			}
		case 2:
			tag = "DRAW"
		}
		if report != nil {
			code := ""
			if st.winner >= 0 && st.endCode >= 0 {
				code = str(st.endCode)
			}
			report.Write([]string{m.name, str(m.game), strconv.FormatUint(*seed, 10), str(m.seat), tag, str(st.turns), str(int(st.lp0)), str(int(st.lp1)), str(st.decisions), code, st.reason})
			report.Flush()
			if err := report.Error(); err != nil {
				panic(err)
			}
		}
		if *verbose || tag == "ERROR" {
			fmt.Printf("  [%-16s G%02d] %-7s | T%-2d | LP %4d-%-4d | %s %s\n", m.name, m.game, tag, st.turns, st.lp0, st.lp1, st.elapsed.Round(time.Millisecond), st.reason)
		}
		if counts[m.name] == nil {
			counts[m.name] = map[string]int{}
		}
		c := counts[m.name]
		c[tag]++
		totals[tag]++
		if c[first]+c[second]+c["DRAW"]+c["ERROR"] == *games {
			fmt.Printf("[%-18s] %s %d - %d %s | Draws %d Errors %d\n", m.name, first, c[first], c[second], second, c["DRAW"], c["ERROR"])
		}
	}
	beaten := 0
	for _, c := range counts {
		if c[first] > 0 {
			beaten++
		}
	}
	fmt.Printf("=== TOTAL %s %d - %d %s | Draws %d Errors %d | %s won against %d/%d ===\n", first, totals[first], totals[second], second, totals["DRAW"], totals["ERROR"], first, beaten, len(deckNames))
}

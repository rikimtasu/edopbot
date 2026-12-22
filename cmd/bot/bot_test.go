package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"edopbot/internal/deckbuilder"
	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
	"edopbot/internal/state"
)

// TestFullLiveTCPDuelWithOCGCore spins up a real local TCP EDOPro-protocol server backed by
// internal/ocgcore and plays two cmd/bot sessions against each other over loopback TCP to MSG_WIN.
func TestFullLiveTCPDuelWithOCGCore(t *testing.T) {
	testLiveDeck(t, "starter_warrior.ydk", 50*time.Millisecond)
}

func TestLiveTacticalMorganite(t *testing.T) {
	testLiveDeck(t, "morganite_control_ocg.ydk", 0)
}

func testLiveDeck(t *testing.T, name string, budget time.Duration) {
	t.Helper()
	cdb := filepath.Join("..", "..", "data", "cards.cdb")
	scripts := filepath.Join("..", "..", "third_party", "scripts")
	idxPath := filepath.Join("..", "..", "data", "card_index.db")
	ydkPath := filepath.Join("..", "..", "decks", name)

	deck, err := deckbuilder.LoadYDK(ydkPath)
	if err != nil {
		t.Fatalf("LoadYDK(%s): %v", ydkPath, err)
	}
	lookup, err := search.LoadCardLookup(idxPath)
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}
	if issues := deckbuilder.Validate(deck, lookup); len(issues) > 0 {
		t.Fatalf("%s has validation issues: %v", name, issues)
	}

	env, err := ocgcore.NewEnv(cdb, scripts)
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	defer env.Close()
	var pool *ocgcore.WorkerPool
	if budget > 0 {
		pool, err = ocgcore.NewWorkerPool(env, 2)
		if err != nil {
			t.Fatalf("NewWorkerPool: %v", err)
		}
		defer pool.Close()
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	// Run minimal EDOPro-protocol server handling 2 TCP bot clients with real ocgcore duel.
	serverDone := make(chan error, 1)
	go func() {
		serverDone <- runMockEDOProServer(ln, env)
	}()

	port := ln.Addr().(*net.TCPAddr).Port

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	liveCtx := &search.LiveContext{
		SelfMainDeck:  deck.Main,
		SelfExtraDeck: deck.Extra,
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			engine := search.NewEngine(pool, lookup, search.Config{ThinkBudget: budget})
			errs[idx] = runSession(ctx, protocol.ClientConfig{
				Host:        "127.0.0.1",
				Port:        port,
				Name:        fmt.Sprintf("Bot%d", idx+1),
				Mode:        "join",
				MainDeck:    deck.Main,
				ExtraDeck:   deck.Extra,
				SideDeck:    deck.Side,
				HandChoice:  uint8(idx + 1), // Bot1=1 (Scissors), Bot2=2 (Rock) -> Bot2 wins RPS
				PreferFirst: true,
				AutoRematch: false,
				WaitForHost: false,
			}, engine, liveCtx, false)
		}(i)
	}
	wg.Wait()
	if err := <-serverDone; err != nil {
		t.Fatalf("mock EDOPro server error: %v", err)
	}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("bot %d session error: %v", i+1, err)
		}
	}
}

func runMockEDOProServer(ln net.Listener, env *ocgcore.Env) error {
	var conns [2]net.Conn
	var mainDecks [2][]uint32
	var extraDecks [2][]uint32
	ver := protocol.DefaultClientVersion()

	for p := 0; p < 2; p++ {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		defer c.Close()
		conns[p] = c

		// Expect CTOS_PLAYER_INFO + CTOS_JOIN_GAME
		proto, _, err := protocol.ReadFrame(c)
		if err != nil || proto != protocol.CTOSPlayerInfo {
			return fmt.Errorf("p%d expected CTOS_PLAYER_INFO, got %d err=%v", p, proto, err)
		}
		proto, _, err = protocol.ReadFrame(c)
		if err != nil || proto != protocol.CTOSJoinGame {
			return fmt.Errorf("p%d expected CTOS_JOIN_GAME, got %d err=%v", p, proto, err)
		}
		_ = protocol.WriteFrame(c, protocol.STOCJoinGame, protocol.EncodeHostInfo(protocol.DefaultHostInfo(ver)))
		_ = protocol.WriteFrame(c, protocol.STOCTypeChange, []byte{uint8(p)})

		// Expect CTOS_UPDATE_DECK + CTOS_HS_READY
		proto, payload, err := protocol.ReadFrame(c)
		if err != nil || proto != protocol.CTOSUpdateDeck || len(payload) < 8 {
			return fmt.Errorf("p%d expected CTOS_UPDATE_DECK, got %d err=%v", p, proto, err)
		}
		mainPlusExtra := int(binary.LittleEndian.Uint32(payload[0:4]))
		codes := make([]uint32, mainPlusExtra)
		for i := 0; i < mainPlusExtra; i++ {
			codes[i] = binary.LittleEndian.Uint32(payload[8+4*i : 12+4*i])
		}
		// Both fixtures have a 40-card main deck.
		mainDecks[p] = deckbuilder.ShuffledMain(codes[:40], 101, uint64(202+p))
		extraDecks[p] = codes[40:]

		proto, _, err = protocol.ReadFrame(c)
		if err != nil || proto != protocol.CTOSHSReady {
			return fmt.Errorf("p%d expected CTOS_HS_READY, got %d err=%v", p, proto, err)
		}
	}

	// RPS
	for p := 0; p < 2; p++ {
		_ = protocol.WriteFrame(conns[p], protocol.STOCSelectHand, nil)
		proto, _, err := protocol.ReadFrame(conns[p])
		if err != nil || proto != protocol.CTOSHandResult {
			return fmt.Errorf("p%d expected CTOS_HAND_RESULT", p)
		}
	}
	// TP to player 0
	_ = protocol.WriteFrame(conns[0], protocol.STOCSelectTP, nil)
	if proto, _, err := protocol.ReadFrame(conns[0]); err != nil || proto != protocol.CTOSTPResult {
		return fmt.Errorf("expected CTOS_TP_RESULT")
	}

	// Start duel
	for p := 0; p < 2; p++ {
		_ = protocol.WriteFrame(conns[p], protocol.STOCDuelStart, nil)
		startMsg := make([]byte, 18)
		startMsg[0] = protocol.MsgStart
		startMsg[1] = uint8(p)
		binary.LittleEndian.PutUint32(startMsg[2:6], 8000)
		binary.LittleEndian.PutUint32(startMsg[6:10], 8000)
		binary.LittleEndian.PutUint16(startMsg[10:12], uint16(len(mainDecks[0])))
		binary.LittleEndian.PutUint16(startMsg[12:14], uint16(len(extraDecks[0])))
		binary.LittleEndian.PutUint16(startMsg[14:16], uint16(len(mainDecks[1])))
		binary.LittleEndian.PutUint16(startMsg[16:18], uint16(len(extraDecks[1])))
		_ = protocol.WriteFrame(conns[p], protocol.STOCGameMsg, startMsg)
	}

	duel, err := env.NewDuel(ocgcore.DuelConfig{
		Seed:      [4]uint64{101, 202, 303, 404},
		Flags:     protocol.DuelModeMR5,
		LP:        [2]uint32{8000, 8000},
		StartHand: [2]uint32{5, 5},
		DrawCount: [2]uint32{1, 1},
		MainDeck:  mainDecks,
		ExtraDeck: extraDecks,
	})
	if err != nil {
		return err
	}
	defer duel.Close()

	res, err := duel.Step()
	if err != nil {
		return err
	}

	sawWin := false
	// The clients already have a session timeout. Counting empty chain
	// prompts as decisions can cut off a legitimate game before deck-out.
	for step := 0; ; step++ {
		if res.Status == ocgcore.StatusRetry {
			return fmt.Errorf("server received invalid CTOS_RESPONSE (MSG_RETRY) on step %d", step)
		}
		if res.Status == ocgcore.StatusError {
			return fmt.Errorf("ocgcore StatusError on step %d", step)
		}
		frames, err := protocol.SplitCoreBatch(res.Messages)
		if err != nil {
			return err
		}
		for _, f := range frames {
			raw := append([]byte{f.Type}, f.Body...)
			if protocol.IsPromptMsgType(f.Type) {
				targetP := f.Body[0] & 0x1
				_ = protocol.WriteFrame(conns[targetP], protocol.STOCGameMsg, raw)
			} else {
				if f.Type == protocol.MsgWin {
					sawWin = true
				}
				for p, conn := range conns {
					if visible, ok := protocol.ViewerMessage(f, byte(p)); ok {
						_ = protocol.WriteFrame(conn, protocol.STOCGameMsg, append([]byte{f.Type}, visible.Body...))
					}
				}
			}
		}
		if sawWin || res.Status == ocgcore.StatusEnd {
			break
		}
		ap := res.AwaitingPlayer & 0x1
		proto, resp, err := protocol.ReadFrame(conns[ap])
		if err != nil || proto != protocol.CTOSResponse {
			return fmt.Errorf("expected CTOS_RESPONSE from p%d, got %d err=%v", ap, proto, err)
		}
		if err := duel.Respond(resp); err != nil {
			return err
		}
		res, err = duel.Step()
		if err != nil {
			return err
		}
	}

	for p := 0; p < 2; p++ {
		_ = protocol.WriteFrame(conns[p], protocol.STOCDuelEnd, nil)
	}
	if !sawWin {
		return fmt.Errorf("live duel ended without MSG_WIN")
	}
	return nil
}

func TestIdleCycleDetectorAllowsLongCombosAndBreaksRepeatedLoops(t *testing.T) {
	guard := newIdleCycleDetector()
	bs := state.NewBoardState()
	bs.Turn = 1
	bs.Phase = protocol.PhaseMain1
	bs.Players[0].DeckCount = 40

	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		Activatables: []protocol.ActivatableCard{
			{Code: 55144522, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0, Desc: 1},
		},
		CanBP: false,
		CanEP: true,
	}
	actResp := protocol.EncodeCmdResponse(5, 0)

	// 1. 40 distinct combo steps in Turn 1 (each moving a card / updating board state) must NOT trigger.
	for step := 0; step < 40; step++ {
		bs.Players[0].Grave = append(bs.Players[0].Grave, state.CardInstance{Code: uint32(10000 + step)})
		got, broke := guard.Check(bs, idle, actResp)
		if broke {
			t.Fatalf("combo step %d with distinct state unexpectedly triggered cycle cutoff", step)
		}
		if binary.LittleEndian.Uint32(got) != binary.LittleEndian.Uint32(actResp) {
			t.Fatalf("combo step %d modified response: got %x want %x", step, got, actResp)
		}
	}

	// 2. Repeating the exact same (stateHash, action) pair on Turn 1 breaks on the 3rd occurrence -> CanEP (7).
	bs.Players[0].MZone[0] = &state.CardInstance{Code: 55144522, Position: protocol.PosFaceUpAttack}
	for rep := 1; rep <= 2; rep++ {
		if _, broke := guard.Check(bs, idle, actResp); broke {
			t.Fatalf("cycle detector triggered prematurely on repeat %d", rep)
		}
	}
	got, broke := guard.Check(bs, idle, actResp)
	if !broke {
		t.Fatalf("expected cycle detector to trigger on 3rd identical (stateHash, action)")
	}
	if binary.LittleEndian.Uint32(got) != binary.LittleEndian.Uint32(protocol.EncodeCmdResponse(7, 0)) {
		t.Fatalf("expected CanEP fallback (7, 0) when CanBP=false, got %x", got)
	}

	// 3. New turn resets seen counts and prefers CanBP (6) when CanBP=true.
	bs.Turn = 2
	idle.CanBP = true
	for rep := 1; rep <= 2; rep++ {
		if _, broke := guard.Check(bs, idle, actResp); broke {
			t.Fatalf("expected fresh counts on Turn 2, triggered on repeat %d", rep)
		}
	}
	got, broke = guard.Check(bs, idle, actResp)
	if !broke {
		t.Fatalf("expected cycle detector to trigger on Turn 2 repeat 3")
	}
	if binary.LittleEndian.Uint32(got) != binary.LittleEndian.Uint32(protocol.EncodeCmdResponse(6, 0)) {
		t.Fatalf("expected CanBP fallback (6, 0) when CanBP=true, got %x", got)
	}
}

func TestResolveProtocolAndWindBotArgs(t *testing.T) {
	host := "127.0.0.1"
	port := 7911
	pass := ""
	name := "EDOPBot"
	deckPath := "./decks/starter_warrior.ydk"
	hand := 2
	protoName := "edopro"
	ver := protocol.DefaultClientVersion()

	args := []string{
		"Host=233.mycard.moe",
		"Port=7922",
		"HostInfo=M#12345",
		"Name=SrvBot",
		"Deck=./decks/starter_warrior.ydk",
		"Hand=3",
		"Version=0x1360",
		"Protocol=ygopro",
	}
	dialect, proVer, _, err := resolveProtocolArgs(args, &host, &port, &pass, &name, &deckPath, &hand, &protoName, "", ver)
	if err != nil {
		t.Fatalf("resolveProtocolArgs: %v", err)
	}
	if dialect != protocol.DialectYGOPro || proVer != 0x1360 {
		t.Fatalf("dialect=%q proVer=%#x, want ygopro 0x1360", dialect, proVer)
	}
	if host != "233.mycard.moe" || port != 7922 || pass != "M#12345" || name != "SrvBot" || hand != 3 {
		t.Fatalf("WindBot args mismatch: host=%q port=%d pass=%q name=%q hand=%d", host, port, pass, name, hand)
	}

	// Explicit -pro-ver overrides WindBot Version=
	dialect2, proVer2, _, err := resolveProtocolArgs(args, &host, &port, &pass, &name, &deckPath, &hand, &protoName, "0x1372", ver)
	if err != nil || dialect2 != protocol.DialectYGOPro || proVer2 != 0x1372 {
		t.Fatalf("explicit -pro-ver override failed: dialect=%q proVer=%#x err=%v", dialect2, proVer2, err)
	}

	// Invalid -pro-ver returns an error
	if _, _, _, err := resolveProtocolArgs(nil, &host, &port, &pass, &name, &deckPath, &hand, &protoName, "not-a-ver", ver); err == nil {
		t.Fatal("expected error for invalid -pro-ver")
	}
}

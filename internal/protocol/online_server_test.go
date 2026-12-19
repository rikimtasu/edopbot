package protocol

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestOnlineEDOProServerCreateMatchChatAndDuel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	ver := DefaultClientVersion()
	wantGreet := "[AI] EDOPBot online EDOPro test"
	wantGG := "GG!"
	gotChats := make([]string, 0, 2)
	serverErrCh := make(chan error, 1)

	go func() {
		defer close(serverErrCh)
		conn, err := ln.Accept()
		if err != nil {
			serverErrCh <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

		p, payload, err := ReadFrame(conn)
		if err != nil || p != CTOSPlayerInfo || DecodeUTF16Fixed(payload) != "EDOPBot" {
			serverErrCh <- fmt.Errorf("expected CTOSPlayerInfo(EDOPBot), got proto=%#x err=%v", p, err)
			return
		}
		p, payload, err = ReadFrame(conn)
		if err != nil || p != CTOSCreateGame || len(payload) != 348 {
			serverErrCh <- fmt.Errorf("expected CTOSCreateGame(348), got proto=%#x len=%d err=%v", p, len(payload), err)
			return
		}
		hi, decErr := DecodeHostInfo(payload[:68])
		if decErr != nil {
			serverErrCh <- fmt.Errorf("DecodeHostInfo: %w", decErr)
			return
		}
		if hi.Mode != 1 || hi.BestOf != 3 {
			serverErrCh <- fmt.Errorf("expected Bo3 match HostInfo (mode=1, bestOf=3), got mode=%d bestOf=%d", hi.Mode, hi.BestOf)
			return
		}
		if room := DecodeUTF16Fixed(payload[68:108]); room != "EDOPBot Online Bo3" {
			serverErrCh <- fmt.Errorf("unexpected room name %q", room)
			return
		}
		if pass := DecodeUTF16Fixed(payload[108:148]); pass != "pass123" {
			serverErrCh <- fmt.Errorf("unexpected pass %q", pass)
			return
		}

		// Server accepts room creation and assigns host slot 0.
		_ = WriteFrame(conn, STOCJoinGame, EncodeHostInfo(hi))
		_ = WriteFrame(conn, STOCTypeChange, []byte{0x10}) // Host, Player 0

		// Expect greeting chat, deck update, and ready.
		var sawDeck, sawReady bool
		for !(sawDeck && sawReady && len(gotChats) >= 1) {
			p, payload, err = ReadFrame(conn)
			if err != nil {
				serverErrCh <- fmt.Errorf("lobby read: %w", err)
				return
			}
			switch p {
			case CTOSChat:
				gotChats = append(gotChats, DecodeUTF16Fixed(payload))
			case CTOSUpdateDeck:
				sawDeck = true
			case CTOSHSReady:
				sawReady = true
			}
		}

		// Opponent readies -> host starts duel.
		_ = WriteFrame(conn, STOCPlayerChange, []byte{(0 << 4) | 0x9})
		_ = WriteFrame(conn, STOCPlayerChange, []byte{(1 << 4) | 0x9})
		p, _, err = ReadFrame(conn)
		if err != nil || p != CTOSHSStart {
			serverErrCh <- fmt.Errorf("expected CTOSHSStart, got proto=%#x err=%v", p, err)
			return
		}

		// RPS -> TP -> DuelStart -> SelectYesNo -> DuelEnd -> GG chat.
		_ = WriteFrame(conn, STOCSelectHand, nil)
		if p, _, err = ReadFrame(conn); err != nil || p != CTOSHandResult {
			serverErrCh <- fmt.Errorf("expected CTOSHandResult, got proto=%#x err=%v", p, err)
			return
		}
		_ = WriteFrame(conn, STOCSelectTP, nil)
		if p, _, err = ReadFrame(conn); err != nil || p != CTOSTPResult {
			serverErrCh <- fmt.Errorf("expected CTOSTPResult, got proto=%#x err=%v", p, err)
			return
		}
		_ = WriteFrame(conn, STOCDuelStart, nil)
		yesno := make([]byte, 10)
		yesno[0] = MsgSelectYesNo
		yesno[1] = 0
		_ = WriteFrame(conn, STOCGameMsg, yesno)
		if p, resp, err := ReadFrame(conn); err != nil || p != CTOSResponse || len(resp) != 4 {
			serverErrCh <- fmt.Errorf("expected CTOSResponse(4), got proto=%#x len=%d err=%v", p, len(resp), err)
			return
		}
		_ = WriteFrame(conn, STOCDuelEnd, nil)
		if p, payload, err = ReadFrame(conn); err != nil || p != CTOSChat {
			serverErrCh <- fmt.Errorf("expected GG CTOSChat after STOCDuelEnd, got proto=%#x err=%v", p, err)
			return
		}
		gotChats = append(gotChats, DecodeUTF16Fixed(payload))
	}()

	tcpAddr := ln.Addr().(*net.TCPAddr)
	cli := NewClient(ClientConfig{
		Protocol:     DialectEDOPro,
		Host:         "127.0.0.1",
		Port:         tcpAddr.Port,
		Name:         "EDOPBot",
		Pass:         "pass123",
		RoomName:     "EDOPBot Online Bo3",
		Mode:         "create",
		Match:        true,
		ChatGreeting: wantGreet,
		ChatDuelEnd:  wantGG,
		LobbyTimeout: 4 * time.Second,
		MainDeck:     make([]uint32, 40),
		HandChoice:   2,
		PreferFirst:  true,
		Version:      ver,
	}, ClientHandlers{
		OnPrompt: func(_ context.Context, p Prompt) ([]byte, error) {
			return EncodeI32Response(1), nil
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cli.Run(ctx); err != nil {
		t.Fatalf("EDOPro online client.Run: %v", err)
	}
	if err := <-serverErrCh; err != nil {
		t.Fatalf("EDOPro mock server: %v", err)
	}
	if len(gotChats) != 2 || gotChats[0] != wantGreet || gotChats[1] != wantGG {
		t.Fatalf("unexpected EDOPro chats: got %q, want [%q, %q]", gotChats, wantGreet, wantGG)
	}
}

func TestOnlineYGOProClassicServerCreateMatchChatAndDuel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	wantGreet := "[AI] EDOPBot classic srvpro test"
	wantGG := "GG!"
	gotChats := make([]string, 0, 2)
	serverErrCh := make(chan error, 1)

	go func() {
		defer close(serverErrCh)
		conn, err := ln.Accept()
		if err != nil {
			serverErrCh <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

		p, payload, err := ReadFrame(conn)
		if err != nil || p != CTOSPlayerInfo || DecodeUTF16Fixed(payload) != "ClassicBot" {
			serverErrCh <- fmt.Errorf("expected CTOSPlayerInfo(ClassicBot), got proto=%#x err=%v", p, err)
			return
		}
		p, payload, err = ReadFrame(conn)
		if err != nil || p != CTOSCreateGame || len(payload) != 112 {
			serverErrCh <- fmt.Errorf("expected classic CTOSCreateGame(112), got proto=%#x len=%d err=%v", p, len(payload), err)
			return
		}
		chi, decErr := DecodeClassicHostInfo(payload[:32])
		if decErr != nil {
			serverErrCh <- fmt.Errorf("DecodeClassicHostInfo: %w", decErr)
			return
		}
		if chi.Mode != 1 {
			serverErrCh <- fmt.Errorf("expected classic Match mode=1, got %d", chi.Mode)
			return
		}
		if pass := DecodeUTF16Fixed(payload[72:112]); pass != "M#edopbot" {
			serverErrCh <- fmt.Errorf("unexpected classic pass %q", pass)
			return
		}

		// Standard 20-byte srvpro STOC_JOIN_GAME + host slot.
		_ = WriteFrame(conn, STOCJoinGame, EncodeClassicHostInfo(chi)[:20])
		_ = WriteFrame(conn, STOCTypeChange, []byte{0x10})

		var sawDeck, sawReady bool
		for !(sawDeck && sawReady && len(gotChats) >= 1) {
			p, payload, err = ReadFrame(conn)
			if err != nil {
				serverErrCh <- fmt.Errorf("classic lobby read: %w", err)
				return
			}
			switch p {
			case CTOSChat:
				gotChats = append(gotChats, DecodeUTF16Fixed(payload))
			case CTOSUpdateDeck:
				sawDeck = true
			case CTOSHSReady:
				sawReady = true
			}
		}

		// Both players ready -> start.
		_ = WriteFrame(conn, STOCPlayerChange, []byte{(0 << 4) | 0x9})
		_ = WriteFrame(conn, STOCPlayerChange, []byte{(1 << 4) | 0x9})
		if p, _, err = ReadFrame(conn); err != nil || p != CTOSHSStart {
			serverErrCh <- fmt.Errorf("expected CTOSHSStart, got proto=%#x err=%v", p, err)
			return
		}

		_ = WriteFrame(conn, STOCSelectHand, nil)
		if p, _, err = ReadFrame(conn); err != nil || p != CTOSHandResult {
			serverErrCh <- fmt.Errorf("expected CTOSHandResult, got proto=%#x err=%v", p, err)
			return
		}
		_ = WriteFrame(conn, STOCSelectTP, nil)
		if p, _, err = ReadFrame(conn); err != nil || p != CTOSTPResult {
			serverErrCh <- fmt.Errorf("expected CTOSTPResult, got proto=%#x err=%v", p, err)
			return
		}
		_ = WriteFrame(conn, STOCDuelStart, nil)

		// Classic MSG_SELECT_YESNO uses 4-byte desc instead of 8-byte desc.
		yesno := make([]byte, 6)
		yesno[0] = MsgSelectYesNo
		yesno[1] = 0
		binary.LittleEndian.PutUint32(yesno[2:6], 0x1234)
		_ = WriteFrame(conn, STOCGameMsg, yesno)
		if p, resp, err := ReadFrame(conn); err != nil || p != CTOSResponse || len(resp) != 4 {
			serverErrCh <- fmt.Errorf("expected classic CTOSResponse(4), got proto=%#x len=%d err=%v", p, len(resp), err)
			return
		}
		_ = WriteFrame(conn, STOCDuelEnd, nil)
		if p, payload, err = ReadFrame(conn); err != nil || p != CTOSChat {
			serverErrCh <- fmt.Errorf("expected GG CTOSChat after classic STOCDuelEnd, got proto=%#x err=%v", p, err)
			return
		}
		gotChats = append(gotChats, DecodeUTF16Fixed(payload))
	}()

	tcpAddr := ln.Addr().(*net.TCPAddr)
	cli := NewClient(ClientConfig{
		Protocol:     DialectYGOPro,
		ProVersion:   0x1360,
		Host:         "127.0.0.1",
		Port:         tcpAddr.Port,
		Name:         "ClassicBot",
		Pass:         "M#edopbot",
		RoomName:     "Classic Online Bo3",
		Mode:         "create",
		Match:        true,
		ChatGreeting: wantGreet,
		ChatDuelEnd:  wantGG,
		LobbyTimeout: 4 * time.Second,
		MainDeck:     make([]uint32, 40),
		HandChoice:   2,
		PreferFirst:  true,
	}, ClientHandlers{
		OnPrompt: func(_ context.Context, p Prompt) ([]byte, error) {
			return EncodeI32Response(1), nil
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cli.Run(ctx); err != nil {
		t.Fatalf("YGOPro classic online client.Run: %v", err)
	}
	if err := <-serverErrCh; err != nil {
		t.Fatalf("YGOPro classic mock server: %v", err)
	}
	if len(gotChats) != 2 || gotChats[0] != wantGreet || gotChats[1] != wantGG {
		t.Fatalf("unexpected classic chats: got %q, want [%q, %q]", gotChats, wantGreet, wantGG)
	}
}

func TestOnlineServerLobbyTimeout(t *testing.T) {
	for _, dialect := range []ProtocolDialect{DialectEDOPro, DialectYGOPro} {
		t.Run(string(dialect), func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			defer ln.Close()

			done := make(chan struct{})
			go func() {
				defer close(done)
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _, _ = ReadFrame(conn) // CTOSPlayerInfo
				_, _, _ = ReadFrame(conn) // CTOSJoinGame
				if dialect == DialectYGOPro {
					_ = WriteFrame(conn, STOCJoinGame, EncodeClassicHostInfo(DefaultClassicHostInfo())[:20])
				} else {
					_ = WriteFrame(conn, STOCJoinGame, EncodeHostInfo(DefaultHostInfo(DefaultClientVersion())))
				}
				// Real servers immediately follow STOCJoinGame with STOCTypeChange;
				// verify STOCTypeChange does not wipe LobbyTimeout.
				_ = WriteFrame(conn, STOCTypeChange, []byte{0x00})
				_, _, _ = ReadFrame(conn) // CTOSUpdateDeck
				_, _, _ = ReadFrame(conn) // CTOSHSReady
				// Hold connection open silently so LobbyTimeout fires.
				time.Sleep(1 * time.Second)
			}()

			tcpAddr := ln.Addr().(*net.TCPAddr)
			cli := NewClient(ClientConfig{
				Protocol:     dialect,
				Host:         "127.0.0.1",
				Port:         tcpAddr.Port,
				Name:         "TimeoutBot",
				Mode:         "join",
				LobbyTimeout: 150 * time.Millisecond,
				MainDeck:     make([]uint32, 40),
			}, ClientHandlers{})

			start := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := cli.Run(ctx); err != nil {
				t.Fatalf("client.Run(%s) expected clean lobby timeout exit, got err=%v", dialect, err)
			}
			if elapsed := time.Since(start); elapsed > 1200*time.Millisecond {
				t.Fatalf("client.Run(%s) took %v, expected ~150ms lobby timeout", dialect, elapsed)
			}
			<-done
		})
	}
}

func TestAutoFixDeckErrorDoesNotShrinkBelow40(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	// 40-card main deck with 3 copies of every built-in filler (27 cards) + 13 other cards.
	fillers := []uint32{
		14087893, 5318639, 25789292, 29401950, 44095762,
		53582587, 94192409, 1362589, 423705,
	}
	mainDeck := make([]uint32, 0, 40)
	for _, f := range fillers {
		mainDeck = append(mainDeck, f, f, f)
	}
	const badCard uint32 = 99999999
	for i := 0; i < 13; i++ {
		mainDeck = append(mainDeck, badCard+uint32(i))
	}

	deckUploads := 0
	serverDone := make(chan error, 1)
	go func() {
		defer close(serverDone)
		conn, err := ln.Accept()
		if err != nil {
			serverDone <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

		_, _, _ = ReadFrame(conn) // CTOSPlayerInfo
		_, _, _ = ReadFrame(conn) // CTOSJoinGame
		_ = WriteFrame(conn, STOCJoinGame, EncodeHostInfo(DefaultHostInfo(DefaultClientVersion())))
		_ = WriteFrame(conn, STOCTypeChange, []byte{0x00})

		for {
			p, _, err := ReadFrame(conn)
			if err != nil {
				return
			}
			if p == CTOSUpdateDeck {
				deckUploads++
				if deckUploads == 1 {
					// Reject badCard via 24-byte DeckError.
					em := make([]byte, 24)
					em[0] = ErrTypeDeck
					binary.LittleEndian.PutUint32(em[4:8], 1) // LFLIST
					binary.LittleEndian.PutUint32(em[20:24], badCard)
					_ = WriteFrame(conn, STOCErrorMsg, em)
				}
			}
		}
	}()

	tcpAddr := ln.Addr().(*net.TCPAddr)
	cli := NewClient(ClientConfig{
		Protocol:     DialectEDOPro,
		Host:         "127.0.0.1",
		Port:         tcpAddr.Port,
		Name:         "DeckFixBot",
		Mode:         "join",
		LobbyTimeout: 2 * time.Second,
		MainDeck:     mainDeck,
	}, ClientHandlers{})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err = cli.Run(ctx)
	if err == nil || !strings.Contains(err.Error(), "DECKERROR") {
		t.Fatalf("expected DECKERROR when no legal filler is available, got %v", err)
	}
	<-serverDone
	if deckUploads != 1 {
		t.Fatalf("expected exactly 1 deck upload (no 39-card retry), got %d", deckUploads)
	}
}

func TestProbeServerLocalAndLive(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	tcpAddr := ln.Addr().(*net.TCPAddr)
	for _, dialect := range []ProtocolDialect{DialectEDOPro, DialectYGOPro} {
		res := ProbeServer(context.Background(), dialect, "127.0.0.1", tcpAddr.Port, 2*time.Second)
		if !res.Reachable || res.Protocol != dialect {
			t.Fatalf("ProbeServer(%s) expected reachable=true, got %+v", dialect, res)
		}
	}

	// Optional live online server smoke checks (skipped unless env vars are configured).
	liveTargets := []struct {
		env     string
		dialect ProtocolDialect
	}{
		{"EDOPBOT_LIVE_EDOPRO_ADDR", DialectEDOPro},
		{"EDOPBOT_LIVE_YGOPRO_ADDR", DialectYGOPro},
	}
	for _, target := range liveTargets {
		raw := strings.TrimSpace(os.Getenv(target.env))
		if raw == "" {
			continue
		}
		host, portStr, err := net.SplitHostPort(raw)
		if err != nil {
			t.Fatalf("invalid %s=%q (want host:port): %v", target.env, raw, err)
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port <= 0 || port > 65535 {
			t.Fatalf("invalid port in %s=%q", target.env, raw)
		}
		res := ProbeServer(context.Background(), target.dialect, host, port, 5*time.Second)
		if !res.Reachable {
			t.Fatalf("live %s server %s unreachable: %+v", target.dialect, raw, res)
		}
		t.Logf("live %s server reachable: %s", target.dialect, res.Detail)
	}
}

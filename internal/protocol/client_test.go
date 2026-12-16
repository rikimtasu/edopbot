package protocol

import (
	"context"
	"encoding/binary"
	"net"
	"testing"
	"time"
)

func TestPacketABISizesAndLayouts(t *testing.T) {
	if got := len(EncodePlayerInfo("EDOPBot")); got != 40 {
		t.Fatalf("CTOS_PlayerInfo len = %d, want 40", got)
	}
	ver := DefaultClientVersion()
	jg := EncodeJoinGame(ProVersion, 0x12345678, "pass", ver)
	if len(jg) != 52 {
		t.Fatalf("CTOS_JoinGame len = %d, want 52", len(jg))
	}
	if binary.LittleEndian.Uint16(jg[0:2]) != ProVersion {
		t.Fatalf("CTOS_JoinGame version mismatch")
	}
	if jg[2] != 0 || jg[3] != 0 {
		t.Fatalf("CTOS_JoinGame padding bytes 2..3 must be zero")
	}
	if binary.LittleEndian.Uint32(jg[4:8]) != 0x12345678 {
		t.Fatalf("CTOS_JoinGame gameid offset mismatch")
	}
	if DecodeUTF16Fixed(jg[8:48]) != "pass" {
		t.Fatalf("CTOS_JoinGame pass decode mismatch: %q", DecodeUTF16Fixed(jg[8:48]))
	}
	if jg[48] != ver.ClientMajor || jg[49] != ver.ClientMinor || jg[50] != ver.CoreMajor || jg[51] != ver.CoreMinor {
		t.Fatalf("CTOS_JoinGame version2 offset mismatch: %v", jg[48:52])
	}

	hi := DefaultHostInfo(ver)
	hiBytes := EncodeHostInfo(hi)
	if len(hiBytes) != 68 {
		t.Fatalf("HostInfo len = %d, want 68", len(hiBytes))
	}
	hi2, err := DecodeHostInfo(hiBytes)
	if err != nil {
		t.Fatalf("DecodeHostInfo: %v", err)
	}
	if hi2.StartLP != 8000 || hi2.Handshake != ServerHandshake || hi2.Version != ver || hi2.Sizes.Main.Min != 40 {
		t.Fatalf("DecodeHostInfo round-trip mismatch: %+v", hi2)
	}

	cg := EncodeCreateGame(hi, "Room", "secret", "notes")
	if len(cg) != 348 {
		t.Fatalf("CTOS_CreateGame len = %d, want 348", len(cg))
	}

	// VERERROR2 layout: [ErrTypeVer2, 0, 0, 0, major, minor, coreMajor, coreMinor]
	verErrPkt := []byte{ErrTypeVer2, 0, 0, 0, 42, 1, 11, 0}
	em, err := DecodeErrorMsg(verErrPkt)
	if err != nil || em.ServerVersion == nil || em.ServerVersion.ClientMajor != 42 || em.ServerVersion.ClientMinor != 1 {
		t.Fatalf("DecodeErrorMsg VERERROR2 failed: %+v err=%v", em, err)
	}

	// STOC_TimeLimit layout: [player, pad, leftTimeLE(2)]
	tl, err := DecodeTimeLimit([]byte{1, 0, 0xf0, 0x00})
	if err != nil || tl.Player != 1 || tl.LeftTime != 240 {
		t.Fatalf("DecodeTimeLimit failed: %+v err=%v", tl, err)
	}
}

func TestClientTCPHandshakeAndVersionNegotiation(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	serverVer := ClientVersion{ClientMajor: 40, ClientMinor: 3, CoreMajor: 11, CoreMinor: 0}
	serverErrCh := make(chan error, 1)

	go func() {
		defer close(serverErrCh)
		// Connection 1: client sends default version -> reject with VERERROR2(serverVer)
		c1, err := ln.Accept()
		if err != nil {
			serverErrCh <- err
			return
		}
		p, _, err := ReadFrame(c1)
		if err != nil || p != CTOSPlayerInfo {
			c1.Close()
			serverErrCh <- err
			return
		}
		p, _, err = ReadFrame(c1)
		if err != nil || p != CTOSJoinGame {
			c1.Close()
			serverErrCh <- err
			return
		}
		_ = WriteFrame(c1, STOCErrorMsg, []byte{ErrTypeVer2, 0, 0, 0, serverVer.ClientMajor, serverVer.ClientMinor, serverVer.CoreMajor, serverVer.CoreMinor})
		c1.Close()

		// Connection 2: client retries with negotiated version -> complete lobby + 1 game prompt
		c2, err := ln.Accept()
		if err != nil {
			serverErrCh <- err
			return
		}
		defer c2.Close()
		_, _, _ = ReadFrame(c2) // CTOS_PLAYER_INFO
		p, payload, err := ReadFrame(c2)
		if err != nil || p != CTOSJoinGame || len(payload) != 52 {
			serverErrCh <- err
			return
		}
		if payload[48] != 40 || payload[49] != 3 {
			serverErrCh <- err
			return
		}
		_ = WriteFrame(c2, STOCJoinGame, EncodeHostInfo(DefaultHostInfo(serverVer)))
		_ = WriteFrame(c2, STOCTypeChange, []byte{1}) // Player 2, not host

		// Expect CTOS_UPDATE_DECK + CTOS_HS_READY
		p, _, err = ReadFrame(c2)
		if err != nil || p != CTOSUpdateDeck {
			serverErrCh <- err
			return
		}
		p, _, err = ReadFrame(c2)
		if err != nil || p != CTOSHSReady {
			serverErrCh <- err
			return
		}

		// RPS -> TP -> DuelStart -> TimeLimit -> SelectYesNo -> DuelEnd
		_ = WriteFrame(c2, STOCSelectHand, nil)
		p, _, err = ReadFrame(c2)
		if err != nil || p != CTOSHandResult {
			serverErrCh <- err
			return
		}
		_ = WriteFrame(c2, STOCSelectTP, nil)
		p, _, err = ReadFrame(c2)
		if err != nil || p != CTOSTPResult {
			serverErrCh <- err
			return
		}
		_ = WriteFrame(c2, STOCDuelStart, nil)
		_ = WriteFrame(c2, STOCTimeLimit, []byte{0, 0, 0xf0, 0x00})
		p, _, err = ReadFrame(c2)
		if err != nil || p != CTOSTimeConfirm {
			serverErrCh <- err
			return
		}

		// Send MSG_SELECT_YESNO
		yesno := make([]byte, 1+1+8)
		yesno[0] = MsgSelectYesNo
		yesno[1] = 0
		_ = WriteFrame(c2, STOCGameMsg, yesno)
		p, resp, err := ReadFrame(c2)
		if err != nil || p != CTOSResponse || len(resp) != 4 {
			serverErrCh <- err
			return
		}
		_ = WriteFrame(c2, STOCDuelEnd, nil)
	}()

	tcpAddr := ln.Addr().(*net.TCPAddr)
	promptHandled := false
	cli := NewClient(ClientConfig{
		Host:        "127.0.0.1",
		Port:        tcpAddr.Port,
		Name:        "TestBot",
		MainDeck:    []uint32{14558127, 32807846},
		PreferFirst: true,
	}, ClientHandlers{
		OnPrompt: func(ctx context.Context, prompt Prompt) ([]byte, error) {
			promptHandled = true
			return EncodeI32Response(1), nil
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cli.Run(ctx); err != nil {
		t.Fatalf("Client.Run: %v", err)
	}
	if err := <-serverErrCh; err != nil {
		t.Fatalf("mock server error: %v", err)
	}
	if !promptHandled {
		t.Fatalf("expected OnPrompt to be invoked")
	}
}

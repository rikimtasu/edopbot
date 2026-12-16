package protocol

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// ClientConfig configures a live EDOPro TCP client session.
type ClientConfig struct {
	Host        string
	Port        int
	Name        string
	Pass        string
	RoomName    string
	Mode        string // "join" (default) or "create"
	GameID      uint32
	MainDeck    []uint32
	ExtraDeck   []uint32
	SideDeck    []uint32
	HandChoice  uint8 // 1=scissors, 2=rock, 3=paper; 0 defaults to 2
	PreferFirst bool
	AutoRematch bool
	WaitForHost bool
	Version     ClientVersion
}

// ClientHandlers receives lifecycle and duel events from Client.Run.
type ClientHandlers struct {
	OnLog       func(format string, args ...any)
	OnDuelStart func()
	OnDuelEnd   func()
	OnGameMsg   func(msg RawMsg)
	// OnPrompt is called when an interactive MSG_SELECT_* / MSG_ANNOUNCE_* / MSG_SORT_* arrives.
	// It returns the raw CTOS_RESPONSE bytes to send back to the server.
	OnPrompt func(ctx context.Context, prompt Prompt) ([]byte, error)
}

// Client manages a TCP connection to an EDOPro LAN host or room server.
type Client struct {
	cfg      ClientConfig
	handlers ClientHandlers
}

func NewClient(cfg ClientConfig, handlers ClientHandlers) *Client {
	if cfg.Host == "" {
		cfg.Host = "127.0.0.1"
	}
	if cfg.Port <= 0 {
		cfg.Port = 7911
	}
	if cfg.Name == "" {
		cfg.Name = "EDOPBot"
	}
	if cfg.Mode == "" {
		cfg.Mode = "join"
	}
	if cfg.RoomName == "" {
		cfg.RoomName = "EDOPBot Room"
	}
	if cfg.HandChoice < 1 || cfg.HandChoice > 3 {
		cfg.HandChoice = 2
	}
	if cfg.Version == (ClientVersion{}) {
		cfg.Version = DefaultClientVersion()
	}
	return &Client{cfg: cfg, handlers: handlers}
}

func (c *Client) logf(format string, args ...any) {
	if c.handlers.OnLog != nil {
		c.handlers.OnLog(format, args...)
	}
}

// Run connects to the EDOPro host, automatically negotiates ClientVersion on VERERROR/VERERROR2,
// joins/creates the room, uploads the deck, readies up, and plays until duel end or ctx cancel.
func (c *Client) Run(ctx context.Context) error {
	ver := c.cfg.Version
	proVer := ProVersion
	for attempt := 0; attempt < 10; attempt++ {
		res, err := c.runOnce(ctx, proVer, ver)
		if res.retryVer != nil {
			c.logf("Server requested version %s (was %s); reconnecting...", res.retryVer.String(), ver.String())
			ver = *res.retryVer
			continue
		}
		if res.retryProVer != 0 {
			c.logf("Server requested legacy PRO_VERSION 0x%04x (was 0x%04x); reconnecting...", res.retryProVer, proVer)
			proVer = res.retryProVer
			continue
		}
		if res.roomNotReady {
			c.logf("Host TCP open but room not initialized yet; retrying in 1s...")
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(1 * time.Second):
				continue
			}
		}
		return err
	}
	return errors.New("protocol: exceeded connection/version negotiation retries")
}

type runOnceOutcome struct {
	retryVer     *ClientVersion
	retryProVer  uint16
	roomNotReady bool
}

func (c *Client) dial(ctx context.Context) (net.Conn, string, error) {
	portStr := fmt.Sprintf("%d", c.cfg.Port)
	targets := []string{net.JoinHostPort(c.cfg.Host, portStr)}
	if c.cfg.Host == "127.0.0.1" || c.cfg.Host == "localhost" {
		targets = []string{
			net.JoinHostPort("127.0.0.1", portStr),
			net.JoinHostPort("::1", portStr),
		}
	}
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	for {
		var lastErr error
		for _, addr := range targets {
			conn, err := dialer.DialContext(ctx, "tcp", addr)
			if err == nil {
				return conn, addr, nil
			}
			lastErr = err
		}
		if !c.cfg.WaitForHost || ctx.Err() != nil {
			return nil, "", fmt.Errorf("protocol: dial %s: %w", targets[0], lastErr)
		}
		c.logf("Waiting for EDOPro host at %s...", targets[0])
		select {
		case <-ctx.Done():
			return nil, "", ctx.Err()
		case <-time.After(1 * time.Second):
		}
	}
}

func (c *Client) runOnce(ctx context.Context, proVer uint16, ver ClientVersion) (runOnceOutcome, error) {
	conn, dialedAddr, err := c.dial(ctx)
	if err != nil {
		return runOnceOutcome{}, err
	}
	defer conn.Close()

	// Ensure context cancellation unblocks any ReadFrame call.
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stopWatch:
		}
	}()

	c.logf("Connected to %s as %q (%s, mode=%s)", dialedAddr, c.cfg.Name, ver.String(), c.cfg.Mode)

	// 1. Send CTOS_PLAYER_INFO
	if err := WriteFrame(conn, CTOSPlayerInfo, EncodePlayerInfo(c.cfg.Name)); err != nil {
		return runOnceOutcome{}, fmt.Errorf("send CTOS_PLAYER_INFO: %w", err)
	}

	// 2. Send CTOS_CREATE_GAME or CTOS_JOIN_GAME
	if c.cfg.Mode == "create" {
		hi := DefaultHostInfo(ver)
		if err := WriteFrame(conn, CTOSCreateGame, EncodeCreateGame(hi, c.cfg.RoomName, c.cfg.Pass, "EDOPBot")); err != nil {
			return runOnceOutcome{}, fmt.Errorf("send CTOS_CREATE_GAME: %w", err)
		}
	} else {
		if err := WriteFrame(conn, CTOSJoinGame, EncodeJoinGame(proVer, c.cfg.GameID, c.cfg.Pass, ver)); err != nil {
			return runOnceOutcome{}, fmt.Errorf("send CTOS_JOIN_GAME: %w", err)
		}
	}

	// Guard against EDOPro NetServer silently ignoring CTOS_JOIN_GAME before duel_mode is created.
	joinedRoom := false
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))

	var (
		isHost         bool
		myPos          uint8 = 0xff
		sentDeck       bool
		readyPlayers   = make(map[uint8]bool)
		catchingUp     bool
		inDuel         bool
		handChoice     = c.cfg.HandChoice
		mainDeck       = append([]uint32(nil), c.cfg.MainDeck...)
		extraDeck      = append([]uint32(nil), c.cfg.ExtraDeck...)
		sideDeck       = append([]uint32(nil), c.cfg.SideDeck...)
		rejectedCodes  = make(map[uint32]bool)
		deckAutoFixes  int
	)

	sendDeckAndReady := func() error {
		deckPayload := EncodeUpdateDeck(mainDeck, extraDeck, sideDeck)
		if err := WriteFrame(conn, CTOSUpdateDeck, deckPayload); err != nil {
			return fmt.Errorf("send CTOS_UPDATE_DECK: %w", err)
		}
		if err := WriteFrame(conn, CTOSHSReady, nil); err != nil {
			return fmt.Errorf("send CTOS_HS_READY: %w", err)
		}
		sentDeck = true
		c.logf("Uploaded deck (%d main / %d extra / %d side) and marked Ready", len(mainDeck), len(extraDeck), len(sideDeck))
		return nil
	}

	autoFixDeckError := func(badCode uint32) bool {
		if badCode == 0 || deckAutoFixes >= 20 {
			return false
		}
		rejectedCodes[badCode] = true
		removeOne := func(s []uint32) ([]uint32, bool) {
			for i := len(s) - 1; i >= 0; i-- {
				if s[i] == badCode {
					return append(s[:i], s[i+1:]...), true
				}
			}
			return s, false
		}
		var removedFromMain bool
		if ns, ok := removeOne(sideDeck); ok {
			sideDeck = ns
		} else if ns, ok := removeOne(extraDeck); ok {
			extraDeck = ns
		} else if ns, ok := removeOne(mainDeck); ok {
			mainDeck = ns
			removedFromMain = true
		} else {
			return false
		}

		// Keep Main Deck >= 40 by adding an unlimited staple with < 3 copies.
		if removedFromMain && len(mainDeck) < 40 {
			counts := make(map[uint32]int, len(mainDeck)+len(sideDeck))
			for _, id := range mainDeck {
				counts[id]++
			}
			for _, id := range sideDeck {
				counts[id]++
			}
			fillers := []uint32{
				14087893, // Book of Moon
				5318639,  // Mystical Space Typhoon
				25789292, // Forbidden Chalice
				29401950, // Bottomless Trap Hole
				44095762, // Mirror Force
				53582587, // Torrential Tribute
				94192409, // Compulsory Evacuation Device
				1362589,  // Photon Crusher
				423705,   // Gearfried the Iron Knight
			}
			for _, f := range fillers {
				if !rejectedCodes[f] && counts[f] < 3 {
					mainDeck = append(mainDeck, f)
					break
				}
			}
		}
		deckAutoFixes++
		return true
	}

	for {
		proto, payload, err := ReadFrame(conn)
		if err != nil {
			if ctx.Err() != nil {
				return runOnceOutcome{}, ctx.Err()
			}
			var netErr net.Error
			if !joinedRoom && errors.As(err, &netErr) && netErr.Timeout() {
				return runOnceOutcome{roomNotReady: true}, nil
			}
			if errors.Is(err, io.EOF) {
				c.logf("Disconnected by host (EOF)")
				return runOnceOutcome{}, nil
			}
			return runOnceOutcome{}, fmt.Errorf("read frame: %w", err)
		}

		switch proto {
		case STOCJoinGame:
			joinedRoom = true
			_ = conn.SetReadDeadline(time.Time{})
			hi, decErr := DecodeHostInfo(payload)
			if decErr == nil {
				c.logf("Joined room (LP=%d, Hand=%d, BestOf=%d, %s)", hi.StartLP, hi.StartHand, hi.BestOf, hi.Version.String())
			}

		case STOCTypeChange:
			joinedRoom = true
			_ = conn.SetReadDeadline(time.Time{})
			if len(payload) >= 1 {
				t := payload[0]
				isHost = (t & 0x10) != 0
				myPos = t & 0x0f
				c.logf("Assigned slot=%d (host=%v)", myPos, isHost)
				if myPos == 7 {
					// Observer slot -> try switching to duelist
					_ = WriteFrame(conn, CTOSHSToDuelist, nil)
				} else if !sentDeck {
					if err := sendDeckAndReady(); err != nil {
						return runOnceOutcome{}, err
					}
				}
			}

		case STOCPlayerEnter:
			if len(payload) >= 41 {
				pname := DecodeUTF16Fixed(payload[:40])
				pos := payload[40]
				c.logf("Player entered slot %d: %q", pos, pname)
			}

		case STOCPlayerChange:
			if len(payload) >= 1 {
				st := payload[0]
				pos := (st >> 4) & 0x0f
				state := st & 0x0f
				switch state {
				case PlayerChangeReady:
					readyPlayers[pos] = true
				case PlayerChangeNotReady, PlayerChangeLeave, PlayerChangeObserve:
					delete(readyPlayers, pos)
				}
				if isHost && !inDuel && len(readyPlayers) >= 2 {
					c.logf("All players ready -> sending CTOS_HS_START")
					_ = WriteFrame(conn, CTOSHSStart, nil)
				}
			}

		case STOCErrorMsg:
			em, _ := DecodeErrorMsg(payload)
			if em.Type == ErrTypeVer2 && em.ServerVersion != nil {
				return runOnceOutcome{retryVer: em.ServerVersion}, nil
			}
			if em.Type == ErrTypeVer && em.Code > 0 && em.Code <= 0xffff {
				return runOnceOutcome{retryProVer: uint16(em.Code)}, nil
			}
			if em.Type == ErrTypeDeck && !inDuel && autoFixDeckError(em.DeckCardCode) {
				c.logf("Host %s -> auto-trimmed 1 copy of card %d and retrying Ready", em.Describe(), em.DeckCardCode)
				if err := sendDeckAndReady(); err != nil {
					return runOnceOutcome{}, err
				}
				continue
			}
			return runOnceOutcome{}, fmt.Errorf("server %s", em.Describe())

		case STOCSelectHand:
			c.logf("RPS prompt -> sending hand=%d", handChoice)
			if err := WriteFrame(conn, CTOSHandResult, EncodeHandResult(handChoice)); err != nil {
				return runOnceOutcome{}, err
			}
			// Rotate next RPS choice in case of tie
			handChoice = (handChoice % 3) + 1

		case STOCHandResult:
			if len(payload) >= 2 {
				c.logf("RPS result: self=%d opp=%d", payload[0], payload[1])
			}

		case STOCSelectTP:
			c.logf("Turn order prompt -> preferFirst=%v", c.cfg.PreferFirst)
			if err := WriteFrame(conn, CTOSTPResult, EncodeTPResult(c.cfg.PreferFirst)); err != nil {
				return runOnceOutcome{}, err
			}

		case STOCChangeSide:
			c.logf("Siding phase -> submitting deck unchanged")
			deckPayload := EncodeUpdateDeck(mainDeck, extraDeck, sideDeck)
			if err := WriteFrame(conn, CTOSUpdateDeck, deckPayload); err != nil {
				return runOnceOutcome{}, err
			}

		case STOCDuelStart:
			inDuel = true
			c.logf("Duel started")
			if c.handlers.OnDuelStart != nil {
				c.handlers.OnDuelStart()
			}

		case STOCDuelEnd:
			inDuel = false
			c.logf("Duel ended")
			if c.handlers.OnDuelEnd != nil {
				c.handlers.OnDuelEnd()
			}
			return runOnceOutcome{}, nil

		case STOCRematch:
			c.logf("Rematch prompt -> accept=%v", c.cfg.AutoRematch)
			if err := WriteFrame(conn, CTOSRematchResponse, EncodeRematchResponse(c.cfg.AutoRematch)); err != nil {
				return runOnceOutcome{}, err
			}
			if !c.cfg.AutoRematch {
				return runOnceOutcome{}, nil
			}

		case STOCCatchup:
			if len(payload) >= 1 {
				catchingUp = payload[0] != 0
			}

		case STOCTimeLimit:
			if tl, decErr := DecodeTimeLimit(payload); decErr == nil {
				_ = tl
				// Always confirm time packets promptly so the server timer does not stall.
				_ = WriteFrame(conn, CTOSTimeConfirm, nil)
			}

		case STOCGameMsg:
			if len(payload) == 0 {
				continue
			}
			raw := RawMsg{
				Type: payload[0],
				Body: payload[1:],
			}
			if c.handlers.OnGameMsg != nil {
				c.handlers.OnGameMsg(raw)
			}
			if raw.Type == MsgRetry {
				c.logf("WARNING: server returned MSG_RETRY!")
				continue
			}
			if !catchingUp && IsPromptMsgType(raw.Type) && c.handlers.OnPrompt != nil {
				prompt, perr := ParsePrompt(raw)
				if perr != nil {
					return runOnceOutcome{}, fmt.Errorf("parse prompt type=%d: %w", raw.Type, perr)
				}
				resp, rerr := c.handlers.OnPrompt(ctx, prompt)
				if rerr != nil {
					return runOnceOutcome{}, fmt.Errorf("choose response for type=%d: %w", raw.Type, rerr)
				}
				if err := WriteFrame(conn, CTOSResponse, resp); err != nil {
					return runOnceOutcome{}, fmt.Errorf("send CTOS_RESPONSE: %w", err)
				}
			}
		}
	}
}

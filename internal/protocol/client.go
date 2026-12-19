package protocol

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// ClientConfig configures a live EDOPro TCP client session.
type ClientConfig struct {
	Protocol     ProtocolDialect
	ProVersion   uint16 // Classic YGOPro legacy PRO_VERSION; 0 selects the dialect default.
	Verbose      bool
	Host         string
	Port         int
	Name         string
	Pass         string
	RoomName     string
	Mode         string // "join" (default) or "create"
	GameID       uint32
	MainDeck     []uint32
	ExtraDeck    []uint32
	SideDeck     []uint32
	HandChoice   uint8 // 1=scissors, 2=rock, 3=paper; 0 defaults to 2
	PreferFirst  bool
	AutoRematch  bool
	WaitForHost  bool
	Match        bool          // When Mode=="create", create a Best-of-3 Match room instead of Single
	ChatGreeting string        // Optional CTOS_CHAT greeting sent once upon joining the room
	ChatDuelEnd  string        // Optional CTOS_CHAT message sent on STOC_DUEL_END (e.g. "GG!")
	LobbyTimeout time.Duration // Optional idle timeout in lobby before duel starts
	Version      ClientVersion
}

// ClientHandlers receives lifecycle and duel events from Client.Run.
type ClientHandlers struct {
	OnLog       func(format string, args ...any)
	OnDuelStart func()
	OnDuelEnd   func()
	OnGameMsg   func(msg RawMsg)
	// OnChangeSide is invoked on STOC_CHANGE_SIDE between games in a Best-of-3 match.
	// It receives whether the bot won the last game, revealed opponent card codes, and current
	// Main/Extra/Side slices, returning updated slices preserving exact Main/Extra/Side counts.
	OnChangeSide func(lastWon bool, oppSeenCards []uint32, main, extra, side []uint32) (newMain, newExtra, newSide []uint32)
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
	cfg.Protocol = cfg.Protocol.normalized()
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
	if c.cfg.Protocol == DialectYGOPro {
		proVer = 0x1360
	}
	if c.cfg.ProVersion != 0 {
		proVer = c.cfg.ProVersion
	}
	verAttempts := 0
	for verAttempts < 10 {
		res, err := c.runOnce(ctx, proVer, ver)
		if res.retryVer != nil {
			verAttempts++
			c.logf("Server requested version %s (was %s); reconnecting...", res.retryVer.String(), ver.String())
			ver = *res.retryVer
			continue
		}
		if res.retryProVer != 0 && res.retryProVer != proVer {
			verAttempts++
			c.logf("Server requested legacy PRO_VERSION 0x%04x (was 0x%04x); reconnecting...", res.retryProVer, proVer)
			proVer = res.retryProVer
			continue
		}
		if res.roomNotReady {
			if !c.cfg.WaitForHost {
				verAttempts++
			}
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

	if c.cfg.Protocol == DialectYGOPro {
		c.logf("Connected to %s as %q (protocol=%s, pro_ver=0x%04x, mode=%s)", dialedAddr, c.cfg.Name, c.cfg.Protocol, proVer, c.cfg.Mode)
	} else {
		c.logf("Connected to %s as %q (protocol=%s, %s, mode=%s)", dialedAddr, c.cfg.Name, c.cfg.Protocol, ver.String(), c.cfg.Mode)
	}

	// 1. Send CTOS_PLAYER_INFO
	if err := WriteFrame(conn, CTOSPlayerInfo, EncodePlayerInfo(c.cfg.Name)); err != nil {
		return runOnceOutcome{}, fmt.Errorf("send CTOS_PLAYER_INFO: %w", err)
	}

	// 2. Send CTOS_CREATE_GAME or CTOS_JOIN_GAME
	if c.cfg.Mode == "create" {
		var payload []byte
		if c.cfg.Protocol == DialectYGOPro {
			chi := DefaultClassicHostInfo()
			if c.cfg.Match {
				chi.Mode = 1 // Match (Bo3)
			}
			payload = EncodeCreateGameClassic(chi, c.cfg.RoomName, c.cfg.Pass)
		} else {
			hi := DefaultHostInfo(ver)
			if c.cfg.Match {
				hi.Mode = 1
				hi.BestOf = 3
			}
			payload = EncodeCreateGame(hi, c.cfg.RoomName, c.cfg.Pass, "EDOPBot")
		}
		if err := WriteFrame(conn, CTOSCreateGame, payload); err != nil {
			return runOnceOutcome{}, fmt.Errorf("send CTOS_CREATE_GAME: %w", err)
		}
	} else {
		var payload []byte
		if c.cfg.Protocol == DialectYGOPro {
			payload = EncodeJoinGameClassic(proVer, c.cfg.GameID, c.cfg.Pass)
		} else {
			payload = EncodeJoinGame(proVer, c.cfg.GameID, c.cfg.Pass, ver)
		}
		if err := WriteFrame(conn, CTOSJoinGame, payload); err != nil {
			return runOnceOutcome{}, fmt.Errorf("send CTOS_JOIN_GAME: %w", err)
		}
	}

	// Guard against EDOPro NetServer silently ignoring CTOS_JOIN_GAME before duel_mode is created.
	// Use a longer handshake window for remote online servers to avoid false timeouts on high-latency links.
	joinedRoom := false
	joinTimeout := 8 * time.Second
	if c.cfg.Host == "" || c.cfg.Host == "127.0.0.1" || c.cfg.Host == "localhost" || c.cfg.Host == "::1" {
		joinTimeout = 3 * time.Second
	}
	_ = conn.SetReadDeadline(time.Now().Add(joinTimeout))

	var (
		isHost           bool
		myPos            uint8 = 0xff
		sentDeck         bool
		requestedDuelist bool
		startSent        bool
		greeted          bool
		readyPlayers     = make(map[uint8]bool)
		catchingUp       bool
		inDuel           bool
		siding           bool
		lobbyDeadline    time.Time
		prevMain         []uint32
		prevExtra        []uint32
		prevSide         []uint32
		lastPrompt       Prompt
		triedWireResps   map[string]bool
		handChoice       = c.cfg.HandChoice
		mainDeck         = append([]uint32(nil), c.cfg.MainDeck...)
		extraDeck        = append([]uint32(nil), c.cfg.ExtraDeck...)
		sideDeck         = append([]uint32(nil), c.cfg.SideDeck...)
		rejectedCodes    = make(map[uint32]bool)
		deckAutoFixes    int
		selfPlayer       uint8
		lastWon          bool
		oppSeenSet       = make(map[uint32]bool)
		oppSeenCards     []uint32
	)
	recordOppCard := func(code uint32) {
		if code != 0 && !oppSeenSet[code] {
			oppSeenSet[code] = true
			oppSeenCards = append(oppSeenCards, code)
		}
	}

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
			replaced := false
			for _, f := range fillers {
				if !rejectedCodes[f] && counts[f] < 3 {
					mainDeck = append(mainDeck, f)
					replaced = true
					break
				}
			}
			if !replaced {
				mainDeck = append(mainDeck, badCode)
				return false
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
			if errors.As(err, &netErr) && netErr.Timeout() {
				if !joinedRoom {
					return runOnceOutcome{roomNotReady: true}, nil
				}
				if !inDuel && c.cfg.LobbyTimeout > 0 {
					c.logf("Lobby idle timeout (%v) reached before duel start; disconnecting", c.cfg.LobbyTimeout)
					return runOnceOutcome{}, nil
				}
			}
			if errors.Is(err, io.EOF) {
				c.logf("Disconnected by host (EOF)")
				return runOnceOutcome{}, nil
			}
			return runOnceOutcome{}, fmt.Errorf("read frame: %w", err)
		}

		applyLobbyDeadline := func() {
			if !inDuel && c.cfg.LobbyTimeout > 0 {
				if lobbyDeadline.IsZero() {
					lobbyDeadline = time.Now().Add(c.cfg.LobbyTimeout)
				}
				_ = conn.SetReadDeadline(lobbyDeadline)
			} else {
				_ = conn.SetReadDeadline(time.Time{})
			}
		}

		switch proto {
		case STOCJoinGame:
			joinedRoom = true
			applyLobbyDeadline()
			if c.cfg.Protocol == DialectYGOPro {
				if hi, decErr := DecodeClassicHostInfo(payload); decErr == nil {
					c.logf("Joined classic room (LP=%d, Hand=%d)", hi.StartLP, hi.StartHand)
				}
			} else if hi, decErr := DecodeHostInfo(payload); decErr == nil {
				c.logf("Joined room (LP=%d, Hand=%d, BestOf=%d, %s)", hi.StartLP, hi.StartHand, hi.BestOf, hi.Version.String())
			}
			if !greeted && c.cfg.ChatGreeting != "" {
				greeted = true
				_ = WriteFrame(conn, CTOSChat, EncodeChat(c.cfg.ChatGreeting))
			}

		case STOCTypeChange:
			joinedRoom = true
			applyLobbyDeadline()
			if len(payload) >= 1 {
				t := payload[0]
				isHost = (t & 0x10) != 0
				myPos = t & 0x0f
				c.logf("Assigned slot=%d (host=%v)", myPos, isHost)
				if myPos == 7 && !requestedDuelist {
					// Observer slot -> try switching to duelist
					if err := WriteFrame(conn, CTOSHSToDuelist, nil); err != nil {
						return runOnceOutcome{}, err
					}
					requestedDuelist = true
				} else if myPos != 7 && !sentDeck {
					if err := sendDeckAndReady(); err != nil {
						return runOnceOutcome{}, err
					}
				}
				if myPos == 7 {
					c.logf("Assigned as observer; requested duelist seat")
				}
				if isHost && !inDuel && readyPlayers[0] && readyPlayers[1] && !startSent {
					c.logf("All players ready -> sending CTOS_HS_START")
					if err := WriteFrame(conn, CTOSHSStart, nil); err != nil {
						return runOnceOutcome{}, err
					}
					startSent = true
				}
			}

		case STOCPlayerEnter:
			if len(payload) >= 41 {
				pname := DecodeUTF16Fixed(payload[:40])
				pos := payload[40]
				c.logf("Player entered slot %d: %q", pos, pname)
			} else if len(payload) >= 21 {
				pname := DecodeUTF16Fixed(payload[:20])
				pos := payload[20]
				c.logf("Player entered slot %d: %q", pos, pname)
			}
			if isHost && !inDuel && readyPlayers[0] && readyPlayers[1] && !startSent {
				if err := WriteFrame(conn, CTOSHSStart, nil); err != nil {
					return runOnceOutcome{}, err
				}
				startSent = true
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
					startSent = false
				default:
					if state < 8 {
						// Player moved from slot pos to slot state; clear ready status.
						delete(readyPlayers, pos)
						delete(readyPlayers, state)
						startSent = false
					}
				}
				if isHost && !inDuel && readyPlayers[0] && readyPlayers[1] && !startSent {
					c.logf("All players ready -> sending CTOS_HS_START")
					if err := WriteFrame(conn, CTOSHSStart, nil); err != nil {
						return runOnceOutcome{}, err
					}
					startSent = true
				}
			}

		case STOCErrorMsg:
			em, _ := DecodeErrorMsg(payload)
			if em.Type == ErrTypeVer2 && em.ServerVersion != nil {
				return runOnceOutcome{retryVer: em.ServerVersion}, nil
			}
			if em.Type == ErrTypeVer && em.Code > 0 && em.Code <= 0xffff && uint16(em.Code) != proVer {
				return runOnceOutcome{retryProVer: uint16(em.Code)}, nil
			}
			if em.Type == ErrTypeSide && siding && len(prevMain) > 0 {
				c.logf("Host %s -> reverting Bo3 side swap and submitting pre-side deck", em.Describe())
				mainDeck = append([]uint32(nil), prevMain...)
				extraDeck = append([]uint32(nil), prevExtra...)
				sideDeck = append([]uint32(nil), prevSide...)
				siding = false
				if err := WriteFrame(conn, CTOSUpdateDeck, EncodeUpdateDeck(mainDeck, extraDeck, sideDeck)); err != nil {
					return runOnceOutcome{}, err
				}
				continue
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
			prevMain = append([]uint32(nil), mainDeck...)
			prevExtra = append([]uint32(nil), extraDeck...)
			prevSide = append([]uint32(nil), sideDeck...)
			siding = true
			if c.handlers.OnChangeSide != nil {
				seenCopy := append([]uint32(nil), oppSeenCards...)
				newMain, newExtra, newSide := c.handlers.OnChangeSide(lastWon, seenCopy, mainDeck, extraDeck, sideDeck)
				if len(newMain) == len(mainDeck) && len(newExtra) == len(extraDeck) && len(newSide) == len(sideDeck) && len(newMain) > 0 {
					mainDeck = append([]uint32(nil), newMain...)
					extraDeck = append([]uint32(nil), newExtra...)
					sideDeck = append([]uint32(nil), newSide...)
					c.logf("Siding phase -> applied Bo3 side plan (lastWon=%v, oppSeen=%d, main=%d/extra=%d/side=%d)",
						lastWon, len(seenCopy), len(mainDeck), len(extraDeck), len(sideDeck))
				} else {
					c.logf("Siding phase -> ignored invalid side swap counts; submitting deck unchanged")
				}
			} else {
				c.logf("Siding phase -> submitting deck unchanged")
			}
			deckPayload := EncodeUpdateDeck(mainDeck, extraDeck, sideDeck)
			if err := WriteFrame(conn, CTOSUpdateDeck, deckPayload); err != nil {
				return runOnceOutcome{}, err
			}

		case STOCDuelStart:
			inDuel = true
			siding = false
			lastPrompt = nil
			triedWireResps = nil
			lobbyDeadline = time.Time{}
			_ = conn.SetReadDeadline(time.Time{})
			c.logf("Duel started")
			if c.handlers.OnDuelStart != nil {
				c.handlers.OnDuelStart()
			}

		case STOCDuelEnd:
			inDuel = false
			startSent = false
			c.logf("Duel ended")
			if c.cfg.ChatDuelEnd != "" {
				_ = WriteFrame(conn, CTOSChat, EncodeChat(c.cfg.ChatDuelEnd))
			}
			if c.handlers.OnDuelEnd != nil {
				c.handlers.OnDuelEnd()
			}
			return runOnceOutcome{}, nil

		case STOCLeaveGame:
			c.logf("Removed from room (STOC_LEAVE_GAME)")
			return runOnceOutcome{}, nil

		case STOCWaitingSide:
			if c.cfg.Verbose {
				c.logf("Waiting for opponent to finish siding...")
			}

		case STOCReplay:
			c.logf("Server sent replay data (%d bytes)", len(payload))

		case STOCChat:
			if c.cfg.Verbose {
				c.logf("Lobby chat: %s", decodeChatNotice(payload))
			}

		case STOCWatchChange:
			if len(payload) >= 2 {
				c.logf("Lobby observers: %d", binary.LittleEndian.Uint16(payload[:2]))
			}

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
			// Track match outcome and revealed opponent cards for Bo3 OnChangeSide siding.
			switch raw.Type {
			case MsgStart:
				if len(raw.Body) >= 1 {
					selfPlayer = raw.Body[0] & 0x1
				}
			case MsgWin:
				if len(raw.Body) >= 1 {
					lastWon = (raw.Body[0] & 0x1) == selfPlayer
				}
			case MsgMove:
				if c.cfg.Protocol == DialectYGOPro && len(raw.Body) >= 12 {
					code := binary.LittleEndian.Uint32(raw.Body[0:4])
					prevCon := raw.Body[4] & 0x1
					currCon := raw.Body[8] & 0x1
					if prevCon != selfPlayer || currCon != selfPlayer {
						recordOppCard(code)
					}
				} else if len(raw.Body) >= 24 {
					code := binary.LittleEndian.Uint32(raw.Body[0:4])
					prevCon := raw.Body[4] & 0x1
					currCon := raw.Body[14] & 0x1
					if prevCon != selfPlayer || currCon != selfPlayer {
						recordOppCard(code)
					}
				}
			case MsgPosChange:
				if len(raw.Body) >= 9 {
					code := binary.LittleEndian.Uint32(raw.Body[0:4])
					if (raw.Body[4] & 0x1) != selfPlayer {
						recordOppCard(code)
					}
				}
			case MsgChaining:
				if c.cfg.Protocol == DialectYGOPro && len(raw.Body) >= 12 {
					code := binary.LittleEndian.Uint32(raw.Body[0:4])
					if (raw.Body[8] & 0x1) != selfPlayer {
						recordOppCard(code)
					}
				} else if len(raw.Body) >= 20 {
					code := binary.LittleEndian.Uint32(raw.Body[0:4])
					if (raw.Body[14] & 0x1) != selfPlayer {
						recordOppCard(code)
					}
				}
			case MsgDraw:
				if c.cfg.Protocol == DialectYGOPro && len(raw.Body) >= 2 && (raw.Body[0]&0x1) != selfPlayer {
					cnt := int(raw.Body[1])
					off := 2
					for i := 0; i < cnt && off+4 <= len(raw.Body); i++ {
						code := binary.LittleEndian.Uint32(raw.Body[off:off+4]) & 0x7fffffff
						recordOppCard(code)
						off += 4
					}
				} else if len(raw.Body) >= 5 && (raw.Body[0]&0x1) != selfPlayer {
					cnt := int(binary.LittleEndian.Uint32(raw.Body[1:5]))
					off := 5
					for i := 0; i < cnt && off+8 <= len(raw.Body); i++ {
						recordOppCard(binary.LittleEndian.Uint32(raw.Body[off : off+4]))
						off += 8
					}
				}
			case MsgConfirmCards:
				if c.cfg.Protocol == DialectYGOPro {
					hdrOff, cnt := 0, 0
					if len(raw.Body) >= 3 && len(raw.Body) == 3+int(raw.Body[2])*7 {
						hdrOff, cnt = 3, int(raw.Body[2])
					} else if len(raw.Body) >= 2 && len(raw.Body) == 2+int(raw.Body[1])*7 {
						hdrOff, cnt = 2, int(raw.Body[1])
					}
					for i := 0; i < cnt && hdrOff+i*7+7 <= len(raw.Body); i++ {
						off := hdrOff + i*7
						code := binary.LittleEndian.Uint32(raw.Body[off : off+4])
						if (raw.Body[off+4] & 0x1) != selfPlayer {
							recordOppCard(code)
						}
					}
				}
			}
			if c.handlers.OnGameMsg != nil {
				c.handlers.OnGameMsg(raw)
			}
			if raw.Type == MsgRetry {
				c.logf("WARNING: server returned MSG_RETRY!")
				if lastPrompt != nil {
					if legal, lerr := LegalResponses(lastPrompt, nil); lerr == nil {
						for _, cand := range legal {
							wireCand := TranslateResponseForDialect(lastPrompt, cand, c.cfg.Protocol)
							if triedWireResps[string(wireCand)] {
								continue
							}
							triedWireResps[string(wireCand)] = true
							c.logf("MSG_RETRY recovery -> sending fallback legal response (%d bytes)", len(wireCand))
							if err := WriteFrame(conn, CTOSResponse, wireCand); err != nil {
								return runOnceOutcome{}, fmt.Errorf("send MSG_RETRY fallback CTOS_RESPONSE: %w", err)
							}
							break
						}
					}
				}
				continue
			}
			if !catchingUp && IsPromptMsgType(raw.Type) && c.handlers.OnPrompt != nil {
				prompt, perr := DecodePromptWithDialect(raw, c.cfg.Protocol)
				if perr != nil {
					return runOnceOutcome{}, fmt.Errorf("parse prompt type=%d: %w", raw.Type, perr)
				}
				resp, rerr := c.handlers.OnPrompt(ctx, prompt)
				if rerr != nil {
					return runOnceOutcome{}, fmt.Errorf("choose response for type=%d: %w", raw.Type, rerr)
				}
				wireResp := TranslateResponseForDialect(prompt, resp, c.cfg.Protocol)
				lastPrompt = prompt
				triedWireResps = map[string]bool{string(wireResp): true}
				if err := WriteFrame(conn, CTOSResponse, wireResp); err != nil {
					return runOnceOutcome{}, fmt.Errorf("send CTOS_RESPONSE: %w", err)
				}
			}
		}
	}
}

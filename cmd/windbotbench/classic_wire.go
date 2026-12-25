package main

import (
	"edopbot/internal/deckbuilder"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"slices"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
)

// Classic YGOPro STOC / CTOS opcodes matching IceYGO/windbot YGOSharp.Network.Enums.
const (
	stocGameMsg        = 0x01
	stocErrorMsg       = 0x02
	stocSelectHand     = 0x03
	stocSelectTp       = 0x04
	stocDuelStart      = 0x15
	stocDuelEnd        = 0x16
	stocJoinGame       = 0x12
	stocTypeChange     = 0x13
	stocHsPlayerEnter  = 0x20
	stocHsPlayerChange = 0x21

	ctosResponse        = 0x01
	ctosUpdateDeck      = 0x02
	ctosHandResult      = 0x03
	ctosTpResult        = 0x04
	ctosPlayerInfo      = 0x10
	ctosJoinGame        = 0x12
	ctosLeaveGame       = 0x13
	ctosSurrender       = 0x14
	ctosTimeConfirm     = 0x15
	ctosChat            = 0x16
	ctosExternalAddress = 0x17
	ctosHsReady         = 0x22
	ctosHsStart         = 0x25
)

// Classic YGOPro Query flags matching YGOSharp.OCGWrapper.Enums.Query.
const (
	classicQueryCode        = 0x000001
	classicQueryPosition    = 0x000002
	classicQueryAlias       = 0x000004
	classicQueryType        = 0x000008
	classicQueryLevel       = 0x000010
	classicQueryRank        = 0x000020
	classicQueryAttribute   = 0x000040
	classicQueryRace        = 0x000080
	classicQueryAttack      = 0x000100
	classicQueryDefence     = 0x000200
	classicQueryBaseAttack  = 0x000400
	classicQueryBaseDefence = 0x000800
	classicQueryReason      = 0x001000
	classicQueryReasonCard  = 0x002000
	classicQueryEquipCard   = 0x004000
	classicQueryTargetCard  = 0x008000
	classicQueryOverlayCard = 0x010000
	classicQueryCounters    = 0x020000
	classicQueryOwner       = 0x040000
	classicQueryStatus      = 0x080000
	classicQueryLScale      = 0x200000
	classicQueryRScale      = 0x400000
	classicQueryLink        = 0x800000
)

const fullClassicQueryMask = classicQueryCode | classicQueryPosition | classicQueryAlias |
	classicQueryType | classicQueryLevel | classicQueryRank | classicQueryAttribute |
	classicQueryRace | classicQueryAttack | classicQueryDefence |
	classicQueryBaseAttack | classicQueryBaseDefence |
	classicQueryEquipCard | classicQueryTargetCard | classicQueryOverlayCard |
	classicQueryCounters | classicQueryOwner | classicQueryStatus |
	classicQueryLScale | classicQueryRScale | classicQueryLink

// writeClassicPacket writes a 2-byte length-prefixed YGOPro packet: [u16 len][u8 opcode][payload].
func writeClassicPacket(conn net.Conn, opcode byte, payload []byte) error {
	pktLen := 1 + len(payload)
	if pktLen > 0xffff {
		return fmt.Errorf("classic packet too large: %d", pktLen)
	}
	buf := make([]byte, 2+pktLen)
	binary.LittleEndian.PutUint16(buf[0:2], uint16(pktLen))
	buf[2] = opcode
	copy(buf[3:], payload)
	_, err := conn.Write(buf)
	return err
}

// readClassicPacket reads one 2-byte length-prefixed CTOS packet from WindBot.
func readClassicPacket(conn net.Conn) (byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return 0, nil, err
	}
	pktLen := int(binary.LittleEndian.Uint16(hdr[:]))
	if pktLen < 1 {
		return 0, nil, fmt.Errorf("empty classic packet")
	}
	buf := make([]byte, pktLen)
	if _, err := io.ReadFull(conn, buf); err != nil {
		return 0, nil, err
	}
	return buf[0], buf[1:], nil
}

func sendGameMsg(conn net.Conn, msgType byte, body []byte) error {
	payload := make([]byte, 1+len(body))
	payload[0] = msgType
	copy(payload[1:], body)
	return writeClassicPacket(conn, stocGameMsg, payload)
}

func writeUTF16Fixed(s string, chars int) []byte {
	out := make([]byte, chars*2)
	i := 0
	for _, r := range s {
		if i >= chars-1 {
			break
		}
		binary.LittleEndian.PutUint16(out[i*2:], uint16(r))
		i++
	}
	return out
}

func handshakeWindBot(conn net.Conn, seat uint8, selfName, oppName string, deck *deckbuilder.Deck) error {
	// Wait for JoinGame from WindBot (preceded by ExternalAddress and PlayerInfo).
	gotJoin := false
	for !gotJoin {
		op, _, err := readClassicPacket(conn)
		if err != nil {
			return fmt.Errorf("handshake waiting for JoinGame: %w", err)
		}
		if op == ctosJoinGame {
			gotJoin = true
		}
	}

	// STOC_JOIN_GAME (20 bytes): lflist(4), rule(1), mode(1), duel_rule(1), no_check(1), no_shuffle(1), pad(3), lp(4), hand(1), draw(1), time(2)
	joinBody := make([]byte, 20)
	joinBody[4] = 2 // OCG/TCG
	joinBody[5] = 0 // Single
	joinBody[6] = 5 // Master Rule 5 (2020)
	joinBody[7] = 1 // no_check_deck
	binary.LittleEndian.PutUint32(joinBody[12:16], 8000)
	joinBody[16] = 5
	joinBody[17] = 1
	binary.LittleEndian.PutUint16(joinBody[18:20], 240)
	if err := writeClassicPacket(conn, stocJoinGame, joinBody); err != nil {
		return err
	}

	// STOC_TYPE_CHANGE: low nibble = seat, high nibble = 0 (not host so it won't send HsStart)
	if err := writeClassicPacket(conn, stocTypeChange, []byte{seat & 0x0f}); err != nil {
		return err
	}

	// STOC_HS_PLAYER_ENTER for both seats.
	enter0 := append(writeUTF16Fixed(selfName, 20), seat)
	if err := writeClassicPacket(conn, stocHsPlayerEnter, enter0); err != nil {
		return err
	}
	enter1 := append(writeUTF16Fixed(oppName, 20), 1-seat)
	if err := writeClassicPacket(conn, stocHsPlayerEnter, enter1); err != nil {
		return err
	}

	// Wait for WindBot to upload deck + ready up.
	gotReady := false
	verified := false
	for !gotReady {
		op, payload, err := readClassicPacket(conn)
		if err != nil {
			return fmt.Errorf("handshake waiting for HsReady: %w", err)
		}
		if op == ctosUpdateDeck {
			if err := checkUpload(payload, deck); err != nil {
				return err
			}
			verified = true
		}
		if op == ctosHsReady {
			if !verified {
				return fmt.Errorf("WindBot ready without deck upload")
			}
			gotReady = true
		}
	}

	// Mark both ready & start duel.
	_ = writeClassicPacket(conn, stocHsPlayerChange, []byte{(seat << 4) | 0x09})
	_ = writeClassicPacket(conn, stocHsPlayerChange, []byte{((1 - seat) << 4) | 0x09})
	return writeClassicPacket(conn, stocDuelStart, nil)
}

// WindBot silently skips unknown cards when loading a YDK. Refuse to
// play if its uploaded main and extra cards differ from the local lists.
func checkUpload(b []byte, d *deckbuilder.Deck) error {
	expected := append(slices.Clone(d.Main), d.Extra...)
	if len(b) < 8 || int(binary.LittleEndian.Uint32(b)) != len(expected) || len(b) < 8+4*len(expected) {
		return fmt.Errorf("WindBot deck size mismatch, check cards.cdb")
	}
	got := make([]uint32, len(expected))
	for i := range got {
		got[i] = binary.LittleEndian.Uint32(b[8+4*i:])
	}
	slices.Sort(expected)
	slices.Sort(got)
	if !slices.Equal(got, expected) {
		return fmt.Errorf("WindBot uploaded different cards")
	}
	return nil
}

func sendClassicStart(conn net.Conn, windbotSeat uint8, main0, extra0, main1, extra1 int) error {
	body := make([]byte, 18)
	body[0] = windbotSeat & 0x1 // 0 => IsFirst=true, 1 => IsFirst=false
	body[1] = 5                 // MR5
	binary.LittleEndian.PutUint32(body[2:6], 8000)
	binary.LittleEndian.PutUint32(body[6:10], 8000)
	binary.LittleEndian.PutUint16(body[10:12], uint16(main0))
	binary.LittleEndian.PutUint16(body[12:14], uint16(extra0))
	binary.LittleEndian.PutUint16(body[14:16], uint16(main1))
	binary.LittleEndian.PutUint16(body[16:18], uint16(extra1))
	return sendGameMsg(conn, protocol.MsgStart, body)
}

const fullEDOQueryMask = protocol.QueryCode | protocol.QueryPosition | protocol.QueryAlias |
	protocol.QueryType | protocol.QueryLevel | protocol.QueryRank | protocol.QueryAttribute |
	protocol.QueryRace | protocol.QueryAttack | protocol.QueryDefense |
	protocol.QueryBaseAttack | protocol.QueryBaseDefense |
	protocol.QueryEquipCard | protocol.QueryTargetCard | protocol.QueryOverlayCard |
	protocol.QueryCounters | protocol.QueryOwner | protocol.QueryStatus |
	protocol.QueryIsPublic | protocol.QueryLScale | protocol.QueryRScale | protocol.QueryLink

const fullYGOQueryMask = protocol.QueryCode | protocol.QueryPosition |
	protocol.QueryType | protocol.QueryLevel | protocol.QueryRank | protocol.QueryAttribute |
	protocol.QueryRace | protocol.QueryAttack | protocol.QueryDefense |
	protocol.QueryBaseAttack | protocol.QueryBaseDefense |
	protocol.QueryOverlayCard | protocol.QueryIsPublic | protocol.QueryLink

func queryMaskForDuel(duel *ocgcore.Duel) uint32 {
	if duel != nil && duel.ProtocolDialect() == protocol.DialectYGOPro {
		return fullYGOQueryMask
	}
	return fullEDOQueryMask
}

// sendRefreshAll pushes classic MSG_UPDATE_DATA for all visible zones of both players,
// masking opponent hidden information identically to a standard YGOPro server.
func sendRefreshAll(conn net.Conn, duel *ocgcore.Duel, viewer uint8) error {
	locs := []uint32{
		protocol.LocationMZone,
		protocol.LocationSZone,
		protocol.LocationHand,
		protocol.LocationGrave,
		protocol.LocationRemoved,
		protocol.LocationExtra,
	}
	qMask := queryMaskForDuel(duel)
	for p := uint8(0); p < 2; p++ {
		for _, loc := range locs {
			cards, err := duel.QueryLocation(p, loc, qMask)
			if err != nil {
				return fmt.Errorf("player %d location %d: %w", p, loc, err)
			}
			body := encodeClassicUpdateData(p, loc, viewer, cards)
			if err := sendGameMsg(conn, protocol.MsgUpdateData, body); err != nil {
				return err
			}
		}
	}
	return nil
}

func encodeClassicUpdateData(owner uint8, loc uint32, viewer uint8, cards []protocol.QueriedCard) []byte {
	out := make([]byte, 0, 2+len(cards)*96)
	out = append(out, owner&0x1, byte(loc))
	isOpp := (owner & 0x1) != (viewer & 0x1)

	for seq, qc := range cards {
		if qc.Empty {
			out = binary.LittleEndian.AppendUint32(out, 4)
			continue
		}
		hidden := false
		if isOpp {
			switch loc {
			case protocol.LocationHand:
				hidden = qc.IsPublic == 0
			case protocol.LocationExtra:
				hidden = (qc.Position & protocol.PosFaceUp) == 0
			case protocol.LocationMZone, protocol.LocationSZone:
				hidden = (qc.Position & protocol.PosFaceDown) != 0
			case protocol.LocationRemoved:
				hidden = (qc.Position & protocol.PosFaceDown) != 0
			}
		}
		if hidden {
			// Classic YGOPro empty/hidden update block: len=8, flags=0.
			out = binary.LittleEndian.AppendUint32(out, 8)
			out = binary.LittleEndian.AppendUint32(out, 0)
			continue
		}

		// Encode full classic TLV card query block.
		cardBuf := make([]byte, 0, 128)
		flags := uint32(0)
		flags |= classicQueryCode | classicQueryPosition | classicQueryAlias |
			classicQueryType | classicQueryLevel | classicQueryRank |
			classicQueryAttribute | classicQueryRace |
			classicQueryAttack | classicQueryDefence |
			classicQueryBaseAttack | classicQueryBaseDefence |
			classicQueryOwner | classicQueryStatus |
			classicQueryLScale | classicQueryRScale | classicQueryLink

		if qc.EquipCard.Location != 0 {
			flags |= classicQueryEquipCard
		}
		if len(qc.TargetCards) > 0 {
			flags |= classicQueryTargetCard
		}
		if len(qc.Overlays) > 0 || loc == protocol.LocationMZone {
			flags |= classicQueryOverlayCard
		}
		if len(qc.Counters) > 0 {
			flags |= classicQueryCounters
		}

		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, flags)
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, qc.Code)
		// Query.Position: u8 controller, u8 location, u8 sequence, u8 position
		cardBuf = append(cardBuf, owner&0x1, byte(loc), byte(seq), byte(qc.Position))
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, qc.Alias)
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, qc.Type)
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, qc.Level)
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, qc.Rank)
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, qc.Attribute)
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, uint32(qc.Race))
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, uint32(qc.Attack))
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, uint32(qc.Defense))
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, uint32(qc.BaseAttack))
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, uint32(qc.BaseDefense))

		if (flags & classicQueryEquipCard) != 0 {
			cardBuf = append(cardBuf, qc.EquipCard.Controller, qc.EquipCard.Location, byte(qc.EquipCard.Sequence), byte(qc.EquipCard.Position))
		}
		if (flags & classicQueryTargetCard) != 0 {
			cardBuf = binary.LittleEndian.AppendUint32(cardBuf, uint32(len(qc.TargetCards)))
			for _, tc := range qc.TargetCards {
				cardBuf = append(cardBuf, tc.Controller, tc.Location, byte(tc.Sequence), byte(tc.Position))
			}
		}
		if (flags & classicQueryOverlayCard) != 0 {
			cardBuf = binary.LittleEndian.AppendUint32(cardBuf, uint32(len(qc.Overlays)))
			for _, ov := range qc.Overlays {
				cardBuf = binary.LittleEndian.AppendUint32(cardBuf, ov)
			}
		}
		if (flags & classicQueryCounters) != 0 {
			cardBuf = binary.LittleEndian.AppendUint32(cardBuf, uint32(len(qc.Counters)))
			for _, cnt := range qc.Counters {
				cardBuf = binary.LittleEndian.AppendUint32(cardBuf, cnt)
			}
		}
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, uint32(qc.Owner))
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, qc.Status)
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, qc.LScale)
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, qc.RScale)
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, qc.Link)
		cardBuf = binary.LittleEndian.AppendUint32(cardBuf, qc.LinkMarker)

		out = binary.LittleEndian.AppendUint32(out, uint32(4+len(cardBuf)))
		out = append(out, cardBuf...)
	}
	return out
}

func readEDOLoc(b []byte) (con, loc uint8, seq, pos uint32) {
	con = b[0]
	loc = b[1]
	seq = binary.LittleEndian.Uint32(b[2:6])
	pos = binary.LittleEndian.Uint32(b[6:10])
	return
}

// translateNonPromptToClassic converts one EDOPro core message to Classic YGOPro bytes for viewer.
// Returns (classicBody, send).
func translateNonPromptToClassic(msg protocol.RawMsg, viewer uint8) ([]byte, bool) {
	b := msg.Body
	switch msg.Type {
	case protocol.MsgWin:
		if len(b) < 2 {
			return nil, false
		}
		return []byte{b[0], b[1]}, true

	case protocol.MsgHint:
		// EDOPro: u8 type, u8 player, u64 data -> Classic: u8 type, u8 player, u32 data
		if len(b) < 10 {
			return nil, false
		}
		hintType := b[0]
		player := b[1]
		data := binary.LittleEndian.Uint64(b[2:10])
		// HINT_SELECTMSG (3), HINT_CARD (6), HINT_ZONE (11) etc.
		// Only send HINT_SELECTMSG to the player who is selecting.
		if hintType == protocol.HintSelectMsg && (player&0x1) != (viewer&0x1) {
			return nil, false
		}
		out := make([]byte, 6)
		out[0] = hintType
		out[1] = player
		value := uint32(data)
		if hintType == protocol.HintOpSelected || hintType == protocol.HintEffect || hintType == protocol.HintMessage {
			value = classicDesc(data)
		}
		binary.LittleEndian.PutUint32(out[2:6], value)
		return out, true

	case protocol.MsgPlayerHint:
		// EDOPro: u8 player, u8 hintType, u64 desc -> Classic: u8 player, u8 hintType, u32 desc
		if len(b) < 10 {
			return nil, false
		}
		out := make([]byte, 6)
		out[0] = b[0]
		out[1] = b[1]
		binary.LittleEndian.PutUint32(out[2:6], classicDesc(binary.LittleEndian.Uint64(b[2:10])))
		return out, true

	case protocol.MsgDraw:
		// EDOPro: u8 player, u32 count, count*(u32 code, u32 pos)
		// Classic: u8 player, u8 count, count*u32 code (bit 31 = face-up)
		if len(b) < 5 {
			return nil, false
		}
		p := b[0]
		cnt := int(binary.LittleEndian.Uint32(b[1:5]))
		out := make([]byte, 0, 2+cnt*4)
		out = append(out, p, byte(cnt))
		for i := 0; i < cnt && 5+(i+1)*8 <= len(b); i++ {
			code := binary.LittleEndian.Uint32(b[5+i*8 : 9+i*8])
			pos := binary.LittleEndian.Uint32(b[9+i*8 : 13+i*8])
			isPublic := (pos & protocol.PosFaceUp) != 0
			if (p&0x1) != (viewer&0x1) && !isPublic {
				code = 0
			} else if isPublic {
				code |= 0x80000000
			}
			out = binary.LittleEndian.AppendUint32(out, code)
		}
		return out, true

	case protocol.MsgShuffleDeck:
		if len(b) < 1 {
			return nil, false
		}
		return []byte{b[0]}, true

	case protocol.MsgShuffleHand:
		if len(b) < 5 {
			return nil, false
		}
		p := b[0]
		cnt := int(binary.LittleEndian.Uint32(b[1:5]))
		out := make([]byte, 0, 2+cnt*4)
		out = append(out, p, byte(cnt))
		for i := 0; i < cnt && 5+(i+1)*4 <= len(b); i++ {
			code := binary.LittleEndian.Uint32(b[5+i*4 : 9+i*4])
			if (p & 0x1) != (viewer & 0x1) {
				code = 0
			}
			out = binary.LittleEndian.AppendUint32(out, code)
		}
		return out, true

	case protocol.MsgShuffleExtra:
		if len(b) < 5 {
			return nil, false
		}
		p := b[0]
		cnt := int(binary.LittleEndian.Uint32(b[1:5]))
		out := make([]byte, 0, 2+cnt*4)
		out = append(out, p, byte(cnt))
		for i := 0; i < cnt && 5+(i+1)*4 <= len(b); i++ {
			code := binary.LittleEndian.Uint32(b[5+i*4 : 9+i*4])
			if (p & 0x1) != (viewer & 0x1) {
				code = 0
			}
			out = binary.LittleEndian.AppendUint32(out, code)
		}
		return out, true

	case protocol.MsgShuffleSetCard:
		// EDOPro: u8 loc, u8 count, count*LocInfo(10B), count*LocInfo(10B)
		// Classic: u8 loc, u8 count, count*4B, count*4B
		if len(b) < 2 {
			return nil, false
		}
		loc := b[0]
		cnt := int(b[1])
		if len(b) < 2+cnt*20 {
			return nil, false
		}
		out := make([]byte, 0, 2+cnt*8)
		out = append(out, loc, byte(cnt))
		for i := 0; i < cnt*2; i++ {
			c, l, s, p := readEDOLoc(b[2+i*10 : 12+i*10])
			out = append(out, c, l, byte(s), byte(p))
		}
		return out, true

	case protocol.MsgSwapGraveDeck:
		if len(b) < 1 {
			return nil, false
		}
		return []byte{b[0]}, true

	case protocol.MsgReverseDeck:
		return nil, true

	case protocol.MsgNewTurn:
		if len(b) < 1 {
			return nil, false
		}
		return []byte{b[0]}, true

	case protocol.MsgNewPhase:
		if len(b) < 2 {
			return nil, false
		}
		return append([]byte(nil), b[:2]...), true

	case protocol.MsgDamage, protocol.MsgPayLPCost, protocol.MsgRecover, protocol.MsgLPUpdate:
		if len(b) < 5 {
			return nil, false
		}
		return append([]byte(nil), b[:5]...), true

	case protocol.MsgMove:
		// EDOPro: u32 code, LocInfo prev(10B), LocInfo curr(10B), u32 reason (28B)
		// Classic: u32 code, 4B prev, 4B curr, u32 reason (16B)
		if len(b) < 28 {
			return nil, false
		}
		code := binary.LittleEndian.Uint32(b[0:4])
		pc, pl, ps, pp := readEDOLoc(b[4:14])
		cc, cl, cs, cp := readEDOLoc(b[14:24])
		reason := binary.LittleEndian.Uint32(b[24:28])
		out := make([]byte, 16)
		binary.LittleEndian.PutUint32(out[0:4], code)
		out[4], out[5], out[6], out[7] = pc, pl, byte(ps), byte(pp)
		out[8], out[9], out[10], out[11] = cc, cl, byte(cs), byte(cp)
		binary.LittleEndian.PutUint32(out[12:16], reason)
		return out, true

	case protocol.MsgSwap:
		if len(b) < 28 {
			return nil, false
		}
		code1 := binary.LittleEndian.Uint32(b[0:4])
		c1, l1, s1, p1 := readEDOLoc(b[4:14])
		code2 := binary.LittleEndian.Uint32(b[14:18])
		c2, l2, s2, p2 := readEDOLoc(b[18:28])
		out := make([]byte, 16)
		binary.LittleEndian.PutUint32(out[0:4], code1)
		out[4], out[5], out[6], out[7] = c1, l1, byte(s1), byte(p1)
		binary.LittleEndian.PutUint32(out[8:12], code2)
		out[12], out[13], out[14], out[15] = c2, l2, byte(s2), byte(p2)
		return out, true

	case protocol.MsgAttack:
		if len(b) < 20 {
			return nil, false
		}
		c1, l1, s1, p1 := readEDOLoc(b[0:10])
		c2, l2, s2, p2 := readEDOLoc(b[10:20])
		return []byte{c1, l1, byte(s1), byte(p1), c2, l2, byte(s2), byte(p2)}, true

	case protocol.MsgBattle, protocol.MsgAttackDisabled, protocol.MsgDamageStepEnd:
		return nil, true

	case protocol.MsgPosChange:
		if len(b) < 9 {
			return nil, false
		}
		return append([]byte(nil), b[:9]...), true

	case protocol.MsgChaining:
		// EDOPro: u32 code, LocInfo(10B), u8 cc, u8 cl, u32 cs, u64 desc, u32 ct (32B)
		// Classic: u32 code, 4B prevLoc, u8 cc, u8 cl, u8 cs, u32 desc (15B)
		if len(b) < 28 {
			return nil, false
		}
		code := binary.LittleEndian.Uint32(b[0:4])
		pc, pl, ps, pp := readEDOLoc(b[4:14])
		cc := b[14]
		cl := b[15]
		cs := binary.LittleEndian.Uint32(b[16:20])
		desc := binary.LittleEndian.Uint64(b[20:28])
		out := make([]byte, 15)
		binary.LittleEndian.PutUint32(out[0:4], code)
		out[4], out[5], out[6], out[7] = pc, pl, byte(ps), byte(pp)
		out[8], out[9], out[10] = cc, cl, byte(cs)
		binary.LittleEndian.PutUint32(out[11:15], classicDesc(desc))
		return out, true

	case protocol.MsgChainSolving, protocol.MsgChainNegated, protocol.MsgChainDisabled, protocol.MsgChainSolved:
		if len(b) < 1 {
			return nil, false
		}
		return []byte{b[0]}, true

	case protocol.MsgChainEnd:
		return nil, true

	case protocol.MsgBecomeTarget:
		// EDOPro: u32 count, count*LocInfo(10B) -> Classic: u8 count, count*4B
		if len(b) < 4 {
			return nil, false
		}
		cnt := int(binary.LittleEndian.Uint32(b[0:4]))
		out := make([]byte, 0, 1+cnt*4)
		out = append(out, byte(cnt))
		for i := 0; i < cnt && 4+(i+1)*10 <= len(b); i++ {
			c, l, s, p := readEDOLoc(b[4+i*10 : 14+i*10])
			out = append(out, c, l, byte(s), byte(p))
		}
		return out, true

	case protocol.MsgEquip, protocol.MsgCardTarget, protocol.MsgCancelTarget:
		if len(b) < 20 {
			return nil, false
		}
		c1, l1, s1, p1 := readEDOLoc(b[0:10])
		c2, l2, s2, p2 := readEDOLoc(b[10:20])
		return []byte{c1, l1, byte(s1), byte(p1), c2, l2, byte(s2), byte(p2)}, true

	case protocol.MsgUnequip:
		if len(b) < 10 {
			return nil, false
		}
		c1, l1, s1, p1 := readEDOLoc(b[0:10])
		return []byte{c1, l1, byte(s1), byte(p1)}, true

	case protocol.MsgSummoning, protocol.MsgSpSummoning, protocol.MsgFlipSummoning:
		if len(b) < 14 {
			return nil, false
		}
		code := binary.LittleEndian.Uint32(b[0:4])
		c, l, s, p := readEDOLoc(b[4:14])
		out := make([]byte, 8)
		binary.LittleEndian.PutUint32(out[0:4], code)
		out[4], out[5], out[6], out[7] = c, l, byte(s), byte(p)
		return out, true

	case protocol.MsgSummoned, protocol.MsgSpSummoned, protocol.MsgFlipSummoned:
		return nil, true

	case protocol.MsgConfirmCards:
		// EDOPro: u8 player, u32 count, count*(u32 code, u8 c, u8 l, u32 s)
		// Classic: u8 player, u8 skip_panel(0), u8 count, count*(u32 code, u8 c, u8 l, u8 s)
		if len(b) < 5 {
			return nil, false
		}
		p := b[0]
		cnt := int(binary.LittleEndian.Uint32(b[1:5]))
		out := make([]byte, 0, 3+cnt*7)
		out = append(out, p, 0, byte(cnt))
		for i := 0; i < cnt && 5+(i+1)*10 <= len(b); i++ {
			off := 5 + i*10
			out = append(out, b[off:off+4]...) // code
			out = append(out, b[off+4], b[off+5], byte(binary.LittleEndian.Uint32(b[off+6:off+10])))
		}
		return out, true

	default:
		return nil, false
	}
}

func boolU8(v bool) byte {
	if v {
		return 1
	}
	return 0
}

// Auxiliary.Stringid uses 20 index bits in EDOPro and 4 in YGOPro.
// System prompts are literal IDs and must not be shifted.
func classicDesc(d uint64) uint32 {
	if d < 1<<20 || d == ^uint64(0) {
		return uint32(d)
	}
	return uint32((d>>20)<<4 | d&15)
}

// encodeClassicPrompt encodes a parsed protocol.Prompt into classic YGOPro MSG_SELECT_* bytes for WindBot.
func encodeClassicPrompt(p protocol.Prompt) ([]byte, error) {
	switch pr := p.(type) {
	case *protocol.SelectIdleCmdPrompt:
		var out []byte
		out = append(out, pr.PlayerID)
		writeIdleList := func(list []protocol.IdleCard) {
			out = append(out, byte(len(list)))
			for _, c := range list {
				out = binary.LittleEndian.AppendUint32(out, c.Code)
				out = append(out, c.Controller, c.Location, byte(c.Sequence))
			}
		}
		writeIdleList(pr.Summonable)
		writeIdleList(pr.SpSummonable)
		writeIdleList(pr.Reposable)
		writeIdleList(pr.MSetable)
		writeIdleList(pr.SSetable)
		out = append(out, byte(len(pr.Activatables)))
		for _, a := range pr.Activatables {
			out = binary.LittleEndian.AppendUint32(out, a.Code)
			out = append(out, a.Controller, a.Location, byte(a.Sequence))
			out = binary.LittleEndian.AppendUint32(out, classicDesc(a.Desc))
		}
		out = append(out, boolU8(pr.CanBP), boolU8(pr.CanEP), boolU8(pr.CanShuffle))
		return out, nil

	case *protocol.SelectBattleCmdPrompt:
		var out []byte
		out = append(out, pr.PlayerID)
		out = append(out, byte(len(pr.Activatables)))
		for _, a := range pr.Activatables {
			out = binary.LittleEndian.AppendUint32(out, a.Code)
			out = append(out, a.Controller, a.Location, byte(a.Sequence))
			out = binary.LittleEndian.AppendUint32(out, classicDesc(a.Desc))
		}
		out = append(out, byte(len(pr.Attackables)))
		for _, a := range pr.Attackables {
			out = binary.LittleEndian.AppendUint32(out, a.Code)
			out = append(out, a.Controller, a.Location, a.Sequence, boolU8(a.DirectAttackable))
		}
		out = append(out, boolU8(pr.CanM2), boolU8(pr.CanEP))
		return out, nil

	case *protocol.SelectCardPrompt:
		var out []byte
		out = append(out, pr.PlayerID, boolU8(pr.Cancelable), byte(pr.Min), byte(pr.Max), byte(len(pr.Cards)))
		for _, c := range pr.Cards {
			out = binary.LittleEndian.AppendUint32(out, c.Code)
			out = append(out, c.Loc.Controller, c.Loc.Location, byte(c.Loc.Sequence), byte(c.Loc.Position))
		}
		return out, nil

	case *protocol.SelectUnselectCardPrompt:
		var out []byte
		out = append(out, pr.PlayerID, boolU8(pr.Finishable), boolU8(pr.Cancelable), byte(pr.Min), byte(pr.Max))
		out = append(out, byte(len(pr.SelectCards)))
		for _, c := range pr.SelectCards {
			out = binary.LittleEndian.AppendUint32(out, c.Code)
			out = append(out, c.Loc.Controller, c.Loc.Location, byte(c.Loc.Sequence), byte(c.Loc.Position))
		}
		out = append(out, byte(len(pr.UnselectCards)))
		for _, c := range pr.UnselectCards {
			out = binary.LittleEndian.AppendUint32(out, c.Code)
			out = append(out, c.Loc.Controller, c.Loc.Location, byte(c.Loc.Sequence), byte(c.Loc.Position))
		}
		return out, nil

	case *protocol.SelectTributePrompt:
		var out []byte
		out = append(out, pr.PlayerID, boolU8(pr.Cancelable), byte(pr.Min), byte(pr.Max), byte(len(pr.Cards)))
		for _, c := range pr.Cards {
			out = binary.LittleEndian.AppendUint32(out, c.Code)
			out = append(out, c.Controller, c.Location, byte(c.Sequence), c.ReleaseParam)
		}
		return out, nil

	case *protocol.SelectChainPrompt:
		var out []byte
		out = append(out, pr.PlayerID, byte(len(pr.Chains)), pr.SpeCount)
		out = binary.LittleEndian.AppendUint32(out, pr.HintSelf)
		out = binary.LittleEndian.AppendUint32(out, pr.HintOppo)
		forcedByte := boolU8(pr.Forced)
		for _, ch := range pr.Chains {
			out = append(out, ch.ClientMode, forcedByte)
			out = binary.LittleEndian.AppendUint32(out, ch.Code)
			out = append(out, ch.Loc.Controller, ch.Loc.Location, byte(ch.Loc.Sequence), byte(ch.Loc.Position))
			out = binary.LittleEndian.AppendUint32(out, classicDesc(ch.Desc))
		}
		return out, nil

	case *protocol.SelectSumPrompt:
		var out []byte
		out = append(out, pr.SelectMode, pr.PlayerID)
		out = binary.LittleEndian.AppendUint32(out, pr.TargetSum)
		out = append(out, byte(pr.Min), byte(pr.Max))
		writeSum := func(list []protocol.SumCardItem) {
			out = append(out, byte(len(list)))
			for _, c := range list {
				out = binary.LittleEndian.AppendUint32(out, c.Code)
				out = append(out, c.Loc.Controller, c.Loc.Location, byte(c.Loc.Sequence))
				out = binary.LittleEndian.AppendUint32(out, c.SumParam)
			}
		}
		writeSum(pr.MustCards)
		writeSum(pr.SelectCards)
		return out, nil

	case *protocol.SelectEffectYNPrompt:
		var out []byte
		out = append(out, pr.PlayerID)
		out = binary.LittleEndian.AppendUint32(out, pr.Code)
		out = append(out, pr.Loc.Controller, pr.Loc.Location, byte(pr.Loc.Sequence), byte(pr.Loc.Position))
		out = binary.LittleEndian.AppendUint32(out, classicDesc(pr.Desc))
		return out, nil

	case *protocol.SelectYesNoPrompt:
		var out []byte
		out = append(out, pr.PlayerID)
		out = binary.LittleEndian.AppendUint32(out, classicDesc(pr.Desc))
		return out, nil

	case *protocol.SelectOptionPrompt:
		var out []byte
		out = append(out, pr.PlayerID, byte(len(pr.Options)))
		for _, opt := range pr.Options {
			out = binary.LittleEndian.AppendUint32(out, classicDesc(opt))
		}
		return out, nil

	case *protocol.SelectPlacePrompt:
		var out []byte
		out = append(out, pr.PlayerID, pr.Count)
		out = binary.LittleEndian.AppendUint32(out, pr.Flag)
		return out, nil

	case *protocol.SelectPositionPrompt:
		var out []byte
		out = append(out, pr.PlayerID)
		out = binary.LittleEndian.AppendUint32(out, pr.Code)
		out = append(out, pr.Positions)
		return out, nil

	case *protocol.SelectCounterPrompt:
		var out []byte
		out = append(out, pr.PlayerID)
		out = binary.LittleEndian.AppendUint16(out, pr.CounterType)
		out = binary.LittleEndian.AppendUint16(out, pr.Count)
		out = append(out, byte(len(pr.Cards)))
		for _, c := range pr.Cards {
			out = binary.LittleEndian.AppendUint32(out, c.Code)
			out = append(out, c.Controller, c.Location, c.Sequence)
			out = binary.LittleEndian.AppendUint16(out, c.CounterCount)
		}
		return out, nil

	case *protocol.SortCardPrompt:
		var out []byte
		out = append(out, pr.PlayerID, byte(len(pr.Cards)))
		for _, c := range pr.Cards {
			out = binary.LittleEndian.AppendUint32(out, c.Code)
			out = append(out, c.Controller, byte(c.Location), byte(c.Sequence))
		}
		return out, nil

	case *protocol.AnnounceRacePrompt:
		var out []byte
		out = append(out, pr.PlayerID, pr.Count)
		out = binary.LittleEndian.AppendUint32(out, uint32(pr.Available))
		return out, nil

	case *protocol.AnnounceAttribPrompt:
		var out []byte
		out = append(out, pr.PlayerID, pr.Count)
		out = binary.LittleEndian.AppendUint32(out, pr.Available)
		return out, nil

	case *protocol.AnnounceCardPrompt:
		var out []byte
		out = append(out, pr.PlayerID, byte(len(pr.Opcodes)))
		for _, op := range pr.Opcodes {
			var v uint32
			if op >= 0x4000000000000000 {
				v = uint32(op >> 32)
			} else {
				v = uint32(op)
			}
			out = binary.LittleEndian.AppendUint32(out, v)
		}
		return out, nil

	case *protocol.AnnounceNumberPrompt:
		var out []byte
		out = append(out, pr.PlayerID, byte(len(pr.Options)))
		for _, opt := range pr.Options {
			out = binary.LittleEndian.AppendUint32(out, classicDesc(opt))
		}
		return out, nil

	case *protocol.RockPaperScissorsPrompt:
		return []byte{pr.PlayerID}, nil

	default:
		return nil, fmt.Errorf("unsupported prompt for classic encoding: %T", p)
	}
}

// translateClassicResponseToEDOPro converts WindBot's classic CTOS_RESPONSE payload into EDOPro ocgcore response bytes.
func translateClassicResponseToEDOPro(p protocol.Prompt, classicResp []byte) []byte {
	switch pr := p.(type) {
	case *protocol.SelectCardPrompt, *protocol.SelectTributePrompt:
		if len(classicResp) == 4 && int32(binary.LittleEndian.Uint32(classicResp)) == -1 {
			return protocol.EncodeI32Response(-1)
		}
		if len(classicResp) >= 1 {
			cnt := int(classicResp[0])
			if 1+cnt <= len(classicResp) {
				indices := make([]uint32, cnt)
				for i := 0; i < cnt; i++ {
					indices[i] = uint32(classicResp[1+i])
				}
				return protocol.EncodeCardListResponse(indices)
			}
		}
		return classicResp

	case *protocol.SelectSumPrompt:
		if len(classicResp) == 4 && int32(binary.LittleEndian.Uint32(classicResp)) == -1 {
			return protocol.EncodeI32Response(-1)
		}
		if len(classicResp) >= 1 {
			total := int(classicResp[0])
			must := len(pr.MustCards)
			if 1+total <= len(classicResp) && total >= must {
				selCnt := total - must
				indices := make([]uint32, selCnt)
				for i := 0; i < selCnt; i++ {
					indices[i] = uint32(classicResp[1+must+i])
				}
				return protocol.EncodeCardListResponse(indices)
			}
		}
		return classicResp

	case *protocol.SelectUnselectCardPrompt:
		if len(classicResp) == 4 && int32(binary.LittleEndian.Uint32(classicResp)) == -1 {
			return protocol.EncodeI32Response(-1)
		}
		if len(classicResp) >= 2 && classicResp[0] == 1 {
			return protocol.EncodeUnselectCardResponse(int32(classicResp[1]))
		}
		return classicResp

	case *protocol.SortCardPrompt:
		if len(classicResp) == 4 && int32(binary.LittleEndian.Uint32(classicResp)) == -1 {
			return []byte{0xff}
		}
		return classicResp

	case *protocol.AnnounceRacePrompt:
		if len(classicResp) == 4 {
			v := binary.LittleEndian.Uint32(classicResp)
			out := make([]byte, 8)
			binary.LittleEndian.PutUint64(out, uint64(v))
			return out
		}
		return classicResp

	default:
		// IdleCmd, BattleCmd, EffectYN, YesNo, Option, Chain, Position, Place, Counter, AnnounceAttrib, AnnounceCard, AnnounceNumber, RPS
		return classicResp
	}
}

package state

import (
	"encoding/binary"
	"math/rand"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
)

// CardInstance tracks a single visible or face-down card slot in a duel.
type CardInstance struct {
	Code         uint32
	Alias        uint32
	Type         uint32
	Level        uint32
	Rank         uint32
	Link         uint32
	Attribute    uint32
	Race         uint64
	Attack       int32
	Defense      int32
	BaseAttack   int32
	BaseDefense  int32
	Position     uint32
	OverlayCount int
	Public       bool
}

// PlayerState holds one player's visible zones and life points.
type PlayerState struct {
	LP        int32
	DeckCount int
	Hand      []CardInstance
	MZone     [7]*CardInstance
	SZone     [8]*CardInstance
	Grave     []CardInstance
	Removed   []CardInstance
	Extra     []CardInstance
}

// ChainLink records an active chain entry for disruption/negation decisions.
type ChainLink struct {
	Code       uint32
	Controller uint8
	Location   uint8
	Sequence   uint32
	Desc       uint64
}

// BoardState tracks visible duel state from either live EDOPro TCP messages or headless ocgcore.
type BoardState struct {
	SelfPlayer                uint8
	Turn                      int
	TurnPlayer                uint8
	Phase                     uint16
	Players                   [2]PlayerState
	CurrentChain              []ChainLink
	AttackedThisTurn          map[uint32]bool // keyed by (uint32(controller)<<8) | uint32(seq)
	OppNormalSummoned         bool
	OppExtraSummons           int
	SelfBoardBreakersUsed     int
	OpponentInterruptionCount int
	SelfActionsThisTurn       int
	ActivatedThisTurn         map[uint32]int
	LastHintType              uint8
	LastSelectHint            [2]uint64
	Winner                    int8 // -1 ongoing, 0/1 player win, 2 draw
	WinReason                 uint8
	ActionLog                 [][]byte
}

func NewBoardState() *BoardState {
	bs := &BoardState{
		AttackedThisTurn:  make(map[uint32]bool),
		ActivatedThisTurn: make(map[uint32]int),
		Winner:            -1,
	}
	bs.Players[0].LP = 8000
	bs.Players[1].LP = 8000
	return bs
}

// Reset clears per-duel fields for a fresh duel/rematch.
func (bs *BoardState) Reset() {
	bs.Turn = 0
	bs.TurnPlayer = 0
	bs.Phase = 0
	bs.CurrentChain = nil
	clear(bs.AttackedThisTurn)
	bs.OppNormalSummoned = false
	bs.OppExtraSummons = 0
	bs.SelfBoardBreakersUsed = 0
	bs.OpponentInterruptionCount = 0
	bs.SelfActionsThisTurn = 0
	clear(bs.ActivatedThisTurn)
	bs.LastHintType = 0
	bs.LastSelectHint = [2]uint64{}
	bs.Winner = -1
	bs.WinReason = 0
	bs.ActionLog = nil
	for p := 0; p < 2; p++ {
		bs.Players[p] = PlayerState{LP: 8000}
	}
}

// RecordAction appends a compact copy of a binary response to ActionLog for deterministic replay.
func (bs *BoardState) RecordAction(resp []byte) {
	cp := make([]byte, len(resp))
	copy(cp, resp)
	bs.ActionLog = append(bs.ActionLog, cp)
	bs.SelfActionsThisTurn++
}

// StateHash computes a lightweight, allocation-free 64-bit FNV-1a hash of the visible board state
// (Turn, Phase, both players' LP, DeckCount, Hand codes, MZone/SZone codes+positions, Grave codes,
// and Removed codes) for cycle detection.
func (bs *BoardState) StateHash() uint64 {
	if bs == nil {
		return 0
	}
	const (
		fnvOffset64 uint64 = 14695981039346656037
		fnvPrime64  uint64 = 1099511628211
	)
	mixU32 := func(h uint64, v uint32) uint64 {
		h ^= uint64(v & 0xff)
		h *= fnvPrime64
		h ^= uint64((v >> 8) & 0xff)
		h *= fnvPrime64
		h ^= uint64((v >> 16) & 0xff)
		h *= fnvPrime64
		h ^= uint64((v >> 24) & 0xff)
		h *= fnvPrime64
		return h
	}
	mixU8 := func(h uint64, v uint8) uint64 {
		h ^= uint64(v)
		h *= fnvPrime64
		return h
	}

	h := fnvOffset64
	h = mixU32(h, uint32(bs.Turn))
	h = mixU8(h, bs.TurnPlayer)
	h = mixU32(h, uint32(bs.Phase))
	h = mixU8(h, boolByte(bs.OppNormalSummoned))
	h = mixU32(h, uint32(bs.OppExtraSummons))
	h = mixU32(h, uint32(bs.SelfBoardBreakersUsed))

	for p := 0; p < 2; p++ {
		ps := &bs.Players[p]
		h = mixU32(h, uint32(ps.LP))
		h = mixU32(h, uint32(ps.DeckCount))

		h = mixU32(h, uint32(len(ps.Hand)))
		for _, c := range ps.Hand {
			h = mixU32(h, c.Code)
		}

		for _, c := range ps.MZone {
			if c == nil {
				h = mixU8(h, 0)
				continue
			}
			h = mixU8(h, 1)
			h = mixU32(h, c.Code)
			h = mixU32(h, c.Position)
		}

		for _, c := range ps.SZone {
			if c == nil {
				h = mixU8(h, 0)
				continue
			}
			h = mixU8(h, 1)
			h = mixU32(h, c.Code)
			h = mixU32(h, c.Position)
		}

		h = mixU32(h, uint32(len(ps.Grave)))
		for _, c := range ps.Grave {
			h = mixU32(h, c.Code)
		}

		h = mixU32(h, uint32(len(ps.Removed)))
		for _, c := range ps.Removed {
			h = mixU32(h, c.Code)
		}
	}
	return h
}

// ApplyBatch decodes a concatenated OCG_DuelGetMessage buffer and applies all frames.
func (bs *BoardState) ApplyBatch(batch []byte) error {
	frames, err := protocol.SplitCoreBatch(batch)
	if err != nil {
		return err
	}
	for _, f := range frames {
		bs.ApplyMsg(f)
	}
	return nil
}

// ApplyMsg updates visible board state from a single OCG/EDOPro MSG_* frame.
func (bs *BoardState) ApplyMsg(msg protocol.RawMsg) {
	b := msg.Body
	switch msg.Type {
	case protocol.MsgHint:
		// u8 hintType, u8 player, u64 data = 10 bytes
		if len(b) >= 10 {
			hintType := b[0]
			player := b[1] & 0x1
			data := binary.LittleEndian.Uint64(b[2:10])
			bs.LastHintType = hintType
			if hintType == protocol.HintSelectMsg {
				bs.LastSelectHint[player] = data
			}
		}

	case protocol.MsgStart:
		if len(b) >= 17 {
			bs.Reset()
			pt := b[0]
			bs.SelfPlayer = pt & 0x1
			bs.Players[0].LP = int32(binary.LittleEndian.Uint32(b[1:5]))
			bs.Players[1].LP = int32(binary.LittleEndian.Uint32(b[5:9]))
			bs.Players[0].DeckCount = int(binary.LittleEndian.Uint16(b[9:11]))
			ex0 := int(binary.LittleEndian.Uint16(b[11:13]))
			bs.Players[1].DeckCount = int(binary.LittleEndian.Uint16(b[13:15]))
			ex1 := int(binary.LittleEndian.Uint16(b[15:17]))
			bs.Players[0].Extra = make([]CardInstance, ex0)
			bs.Players[1].Extra = make([]CardInstance, ex1)
		}

	case protocol.MsgWin:
		if len(b) >= 2 {
			bs.Winner = int8(b[0])
			bs.WinReason = b[1]
		}

	case protocol.MsgNewTurn:
		if len(b) >= 1 {
			bs.Turn++
			bs.TurnPlayer = b[0] & 0x1
			clear(bs.AttackedThisTurn)
			bs.OppNormalSummoned = false
			bs.OppExtraSummons = 0
			bs.SelfBoardBreakersUsed = 0
			bs.OpponentInterruptionCount = 0
			bs.SelfActionsThisTurn = 0
			clear(bs.ActivatedThisTurn)
			bs.LastHintType = 0
			bs.LastSelectHint = [2]uint64{}
		}

	case protocol.MsgAttack:
		// LocInfo attacker(10B), LocInfo target(10B)
		if len(b) >= 10 {
			att := readLocInfoBytes(b[0:10])
			if bs.AttackedThisTurn == nil {
				bs.AttackedThisTurn = make(map[uint32]bool)
			}
			bs.AttackedThisTurn[(uint32(att.Controller&0x1)<<8)|att.Sequence] = true
		}

	case protocol.MsgNewPhase:
		if len(b) >= 2 {
			bs.Phase = binary.LittleEndian.Uint16(b[:2])
		}

	case protocol.MsgDamage, protocol.MsgPayLPCost:
		if len(b) >= 5 {
			p := b[0] & 0x1
			val := int32(binary.LittleEndian.Uint32(b[1:5]))
			bs.Players[p].LP -= val
			if bs.Players[p].LP < 0 {
				bs.Players[p].LP = 0
			}
		}

	case protocol.MsgRecover:
		if len(b) >= 5 {
			p := b[0] & 0x1
			val := int32(binary.LittleEndian.Uint32(b[1:5]))
			bs.Players[p].LP += val
		}

	case protocol.MsgLPUpdate:
		if len(b) >= 5 {
			p := b[0] & 0x1
			bs.Players[p].LP = int32(binary.LittleEndian.Uint32(b[1:5]))
		}

	case protocol.MsgDraw:
		if len(b) >= 5 {
			p := b[0] & 0x1
			cnt := int(binary.LittleEndian.Uint32(b[1:5]))
			off := 5
			for i := 0; i < cnt && off+8 <= len(b); i++ {
				code := binary.LittleEndian.Uint32(b[off : off+4])
				pos := binary.LittleEndian.Uint32(b[off+4 : off+8])
				off += 8
				if bs.Players[p].DeckCount > 0 {
					bs.Players[p].DeckCount--
				}
				bs.Players[p].Hand = append(bs.Players[p].Hand, CardInstance{
					Code:     code,
					Position: pos,
					Public:   code != 0,
				})
				if p != bs.SelfPlayer && code != 0 {
					bs.OpponentInterruptionCount++
				}
			}
		}

	case protocol.MsgMove:
		// u32 code, LocInfo prev(10B), LocInfo curr(10B), u32 reason = 28 bytes
		if len(b) >= 24 {
			code := binary.LittleEndian.Uint32(b[0:4])
			prev := readLocInfoBytes(b[4:14])
			curr := readLocInfoBytes(b[14:24])
			moved := bs.removeCard(prev.Controller, prev.Location, prev.Sequence)
			if prev.Controller != bs.SelfPlayer && moved.Code == 0 && code != 0 {
				bs.OpponentInterruptionCount++
			}
			if code != 0 {
				moved.Code = code
			}
			moved.Position = curr.Position
			if (curr.Position & protocol.PosFaceUp) != 0 {
				moved.Public = true
			}
			bs.addCard(curr.Controller, curr.Location, curr.Sequence, moved)
		}

	case protocol.MsgPosChange:
		if len(b) >= 9 {
			code := binary.LittleEndian.Uint32(b[0:4])
			con, loc, seq := b[4]&0x1, b[5], uint32(b[6])
			cp := uint32(b[8])
			if c := bs.getCard(con, loc, seq); c != nil {
				if code != 0 {
					c.Code = code
				}
				c.Position = cp
				if (cp & protocol.PosFaceUp) != 0 {
					c.Public = true
				}
			}
		}

	case protocol.MsgSwap:
		// u32 code1, LocInfo info1(10B), u32 code2, LocInfo info2(10B) = 28 bytes
		if len(b) >= 28 {
			info1 := readLocInfoBytes(b[4:14])
			info2 := readLocInfoBytes(b[18:28])
			c1 := bs.removeCard(info1.Controller, info1.Location, info1.Sequence)
			c2 := bs.removeCard(info2.Controller, info2.Location, info2.Sequence)
			bs.addCard(info2.Controller, info2.Location, info2.Sequence, c1)
			bs.addCard(info1.Controller, info1.Location, info1.Sequence, c2)
		}

	case protocol.MsgUpdateData:
		if len(b) >= 6 {
			p := b[0] & 0x1
			loc := uint32(b[1])
			if cards, err := protocol.ParseLocationQuery(b[2:]); err == nil {
				bs.noteNewOpponentReveals(p, loc, cards)
				bs.applyLocationQuery(p, loc, cards)
			}
		}

	case protocol.MsgUpdateCard:
		if len(b) >= 5 {
			p := b[0] & 0x1
			loc := b[1]
			seq := uint32(b[2])
			// Wrap single card query body in synthetic 4-byte length header for ParseLocationQuery
			wrapped := make([]byte, 4+len(b[3:]))
			binary.LittleEndian.PutUint32(wrapped[:4], uint32(len(b[3:])))
			copy(wrapped[4:], b[3:])
			if cards, err := protocol.ParseLocationQuery(wrapped); err == nil && len(cards) > 0 && !cards[0].Empty {
				if dst := bs.getCard(p, loc, seq); dst != nil {
					oldCode := dst.Code
					mergeQueriedCard(dst, cards[0])
					if p != bs.SelfPlayer && oldCode == 0 && dst.Code != 0 {
						bs.OpponentInterruptionCount++
					}
				}
			}
		}

	case protocol.MsgSummoning:
		if len(b) >= 5 {
			controller := b[4] & 0x1
			if controller != bs.SelfPlayer {
				bs.OppNormalSummoned = true
				bs.OpponentInterruptionCount++
			}
		}

	case protocol.MsgSpSummoning:
		if len(b) >= 5 {
			controller := b[4] & 0x1
			if controller != bs.SelfPlayer {
				bs.OppExtraSummons++
				bs.OpponentInterruptionCount++
			}
		}

	case protocol.MsgChaining:
		// u32 code, LocInfo(10B), u8 cc, u8 cl, u32 cs, u64 desc, u32 ct
		if len(b) >= 28 {
			code := binary.LittleEndian.Uint32(b[0:4])
			cc := b[14] & 0x1
			cl := b[15]
			cs := binary.LittleEndian.Uint32(b[16:20])
			desc := binary.LittleEndian.Uint64(b[20:28])
			bs.CurrentChain = append(bs.CurrentChain, ChainLink{
				Code:       code,
				Controller: cc,
				Location:   cl,
				Sequence:   cs,
				Desc:       desc,
			})
			if cc == bs.SelfPlayer {
				if bs.ActivatedThisTurn == nil {
					bs.ActivatedThisTurn = make(map[uint32]int)
				}
				bs.ActivatedThisTurn[code]++
			} else {
				bs.OpponentInterruptionCount++
			}
		}

	case protocol.MsgChainEnd:
		bs.CurrentChain = bs.CurrentChain[:0]
	}
}

func boolByte(v bool) uint8 {
	if v {
		return 1
	}
	return 0
}

func (bs *BoardState) noteNewOpponentReveals(player uint8, location uint32, cards []protocol.QueriedCard) {
	if player == bs.SelfPlayer {
		return
	}
	for seq, card := range cards {
		if card.Empty || card.Code == 0 {
			continue
		}
		previous := bs.getCard(player, uint8(location), uint32(seq))
		if previous == nil || previous.Code == 0 {
			bs.OpponentInterruptionCount++
		}
	}
}

// SyncFromDuel refreshes all visible zones and LP from a local ocgcore.Duel snapshot.
func (bs *BoardState) SyncFromDuel(d *ocgcore.Duel) error {
	// Parse LP from QueryField: u32 duel_options, then per player: u32 lp, 7 mzone slots, 8 szone slots, 6 u32 counts
	if fieldBuf, err := d.QueryField(); err == nil && len(fieldBuf) >= 8 {
		off := 4
		for p := 0; p < 2; p++ {
			if off+4 > len(fieldBuf) {
				break
			}
			bs.Players[p].LP = int32(binary.LittleEndian.Uint32(fieldBuf[off : off+4]))
			off += 4
			// Skip 7 MZone slots (each: u8 occupied; if 1 -> u8 pos, u32 overlay_cnt)
			for i := 0; i < 7 && off < len(fieldBuf); i++ {
				occ := fieldBuf[off]
				off++
				if occ != 0 {
					off += 5
				}
			}
			// Skip 8 SZone slots
			for i := 0; i < 8 && off < len(fieldBuf); i++ {
				occ := fieldBuf[off]
				off++
				if occ != 0 {
					off += 5
				}
			}
			if off+24 <= len(fieldBuf) {
				bs.Players[p].DeckCount = int(binary.LittleEndian.Uint32(fieldBuf[off : off+4]))
				off += 24
			}
		}
	}

	const qFlags = protocol.QueryCode | protocol.QueryPosition | protocol.QueryType |
		protocol.QueryLevel | protocol.QueryRank | protocol.QueryAttribute | protocol.QueryRace |
		protocol.QueryAttack | protocol.QueryDefense | protocol.QueryBaseAttack | protocol.QueryBaseDefense |
		protocol.QueryOverlayCard | protocol.QueryLink | protocol.QueryIsPublic

	locs := []uint32{
		protocol.LocationHand,
		protocol.LocationMZone,
		protocol.LocationSZone,
		protocol.LocationGrave,
		protocol.LocationRemoved,
		protocol.LocationExtra,
	}
	for p := uint8(0); p < 2; p++ {
		for _, loc := range locs {
			cards, err := d.QueryLocation(p, loc, qFlags)
			if err != nil {
				return err
			}
			bs.applyLocationQuery(p, loc, cards)
		}
	}
	return nil
}

// DeterminizeRemainingDeck builds a shuffled slice of unseen cards remaining in player's deck.
func (bs *BoardState) DeterminizeRemainingDeck(player uint8, fullMainDeck []uint32, rng *rand.Rand) []uint32 {
	p := player & 0x1
	counts := make(map[uint32]int, len(fullMainDeck))
	for _, code := range fullMainDeck {
		counts[code]++
	}
	consume := func(code uint32) {
		if code != 0 && counts[code] > 0 {
			counts[code]--
		}
	}
	for _, c := range bs.Players[p].Hand {
		consume(c.Code)
	}
	for _, c := range bs.Players[p].MZone {
		if c != nil {
			consume(c.Code)
		}
	}
	for _, c := range bs.Players[p].SZone {
		if c != nil {
			consume(c.Code)
		}
	}
	for _, c := range bs.Players[p].Grave {
		consume(c.Code)
	}
	for _, c := range bs.Players[p].Removed {
		consume(c.Code)
	}

	rem := make([]uint32, 0, len(fullMainDeck))
	for _, code := range fullMainDeck {
		if counts[code] > 0 {
			rem = append(rem, code)
			counts[code]--
		}
	}
	if rng != nil {
		rng.Shuffle(len(rem), func(i, j int) { rem[i], rem[j] = rem[j], rem[i] })
	}
	return rem
}

func readLocInfoBytes(b []byte) protocol.LocInfo {
	return protocol.LocInfo{
		Controller: b[0] & 0x1,
		Location:   b[1],
		Sequence:   binary.LittleEndian.Uint32(b[2:6]),
		Position:   binary.LittleEndian.Uint32(b[6:10]),
	}
}

func (bs *BoardState) getCard(con, loc uint8, seq uint32) *CardInstance {
	ps := &bs.Players[con&0x1]
	switch uint32(loc) {
	case protocol.LocationMZone:
		if seq < 7 {
			return ps.MZone[seq]
		}
	case protocol.LocationSZone:
		if seq < 8 {
			return ps.SZone[seq]
		}
	case protocol.LocationHand:
		if int(seq) < len(ps.Hand) {
			return &ps.Hand[seq]
		}
	case protocol.LocationGrave:
		if int(seq) < len(ps.Grave) {
			return &ps.Grave[seq]
		}
	case protocol.LocationRemoved:
		if int(seq) < len(ps.Removed) {
			return &ps.Removed[seq]
		}
	case protocol.LocationExtra:
		if int(seq) < len(ps.Extra) {
			return &ps.Extra[seq]
		}
	}
	return nil
}

func (bs *BoardState) removeCard(con, loc uint8, seq uint32) CardInstance {
	ps := &bs.Players[con&0x1]
	if loc == 0 || (uint32(loc)&protocol.LocationOverlay) != 0 {
		return CardInstance{}
	}
	switch uint32(loc) {
	case protocol.LocationDeck:
		if ps.DeckCount > 0 {
			ps.DeckCount--
		}
	case protocol.LocationMZone:
		if seq < 7 && ps.MZone[seq] != nil {
			c := *ps.MZone[seq]
			ps.MZone[seq] = nil
			return c
		}
	case protocol.LocationSZone:
		if seq < 8 && ps.SZone[seq] != nil {
			c := *ps.SZone[seq]
			ps.SZone[seq] = nil
			return c
		}
	case protocol.LocationHand:
		if int(seq) < len(ps.Hand) {
			c := ps.Hand[seq]
			ps.Hand = append(ps.Hand[:seq], ps.Hand[seq+1:]...)
			return c
		}
	case protocol.LocationGrave:
		if int(seq) < len(ps.Grave) {
			c := ps.Grave[seq]
			ps.Grave = append(ps.Grave[:seq], ps.Grave[seq+1:]...)
			return c
		}
	case protocol.LocationRemoved:
		if int(seq) < len(ps.Removed) {
			c := ps.Removed[seq]
			ps.Removed = append(ps.Removed[:seq], ps.Removed[seq+1:]...)
			return c
		}
	case protocol.LocationExtra:
		if int(seq) < len(ps.Extra) {
			c := ps.Extra[seq]
			ps.Extra = append(ps.Extra[:seq], ps.Extra[seq+1:]...)
			return c
		}
	}
	return CardInstance{}
}

func (bs *BoardState) addCard(con, loc uint8, seq uint32, card CardInstance) {
	ps := &bs.Players[con&0x1]
	if loc == 0 || (uint32(loc)&protocol.LocationOverlay) != 0 {
		return
	}
	switch uint32(loc) {
	case protocol.LocationDeck:
		ps.DeckCount++
	case protocol.LocationMZone:
		if seq < 7 {
			cp := card
			ps.MZone[seq] = &cp
		}
	case protocol.LocationSZone:
		if seq < 8 {
			cp := card
			ps.SZone[seq] = &cp
		}
	case protocol.LocationHand:
		ps.Hand = append(ps.Hand, card)
	case protocol.LocationGrave:
		ps.Grave = append(ps.Grave, card)
	case protocol.LocationRemoved:
		ps.Removed = append(ps.Removed, card)
	case protocol.LocationExtra:
		ps.Extra = append(ps.Extra, card)
	}
}

func (bs *BoardState) applyLocationQuery(con uint8, loc uint32, qcards []protocol.QueriedCard) {
	ps := &bs.Players[con&0x1]
	switch loc {
	case protocol.LocationMZone:
		for i := 0; i < 7; i++ {
			if i >= len(qcards) || qcards[i].Empty {
				ps.MZone[i] = nil
				continue
			}
			var ci CardInstance
			mergeQueriedCard(&ci, qcards[i])
			ps.MZone[i] = &ci
		}
	case protocol.LocationSZone:
		for i := 0; i < 8; i++ {
			if i >= len(qcards) || qcards[i].Empty {
				ps.SZone[i] = nil
				continue
			}
			var ci CardInstance
			mergeQueriedCard(&ci, qcards[i])
			ps.SZone[i] = &ci
		}
	case protocol.LocationHand:
		ps.Hand = make([]CardInstance, 0, len(qcards))
		for _, q := range qcards {
			if q.Empty {
				continue
			}
			var ci CardInstance
			mergeQueriedCard(&ci, q)
			ps.Hand = append(ps.Hand, ci)
		}
	case protocol.LocationGrave:
		ps.Grave = make([]CardInstance, 0, len(qcards))
		for _, q := range qcards {
			if q.Empty {
				continue
			}
			var ci CardInstance
			mergeQueriedCard(&ci, q)
			ps.Grave = append(ps.Grave, ci)
		}
	case protocol.LocationRemoved:
		ps.Removed = make([]CardInstance, 0, len(qcards))
		for _, q := range qcards {
			if q.Empty {
				continue
			}
			var ci CardInstance
			mergeQueriedCard(&ci, q)
			ps.Removed = append(ps.Removed, ci)
		}
	case protocol.LocationExtra:
		ps.Extra = make([]CardInstance, 0, len(qcards))
		for _, q := range qcards {
			if q.Empty {
				continue
			}
			var ci CardInstance
			mergeQueriedCard(&ci, q)
			ps.Extra = append(ps.Extra, ci)
		}
	}
}

func mergeQueriedCard(dst *CardInstance, q protocol.QueriedCard) {
	if (q.Flags & protocol.QueryCode) != 0 {
		dst.Code = q.Code
	}
	if (q.Flags & protocol.QueryAlias) != 0 {
		dst.Alias = q.Alias
	}
	if (q.Flags & protocol.QueryPosition) != 0 {
		dst.Position = q.Position
	}
	if (q.Flags & protocol.QueryType) != 0 {
		dst.Type = q.Type
	}
	if (q.Flags & protocol.QueryLevel) != 0 {
		dst.Level = q.Level
	}
	if (q.Flags & protocol.QueryRank) != 0 {
		dst.Rank = q.Rank
	}
	if (q.Flags & protocol.QueryAttribute) != 0 {
		dst.Attribute = q.Attribute
	}
	if (q.Flags & protocol.QueryRace) != 0 {
		dst.Race = q.Race
	}
	if (q.Flags & protocol.QueryAttack) != 0 {
		dst.Attack = q.Attack
	}
	if (q.Flags & protocol.QueryDefense) != 0 {
		dst.Defense = q.Defense
	}
	if (q.Flags & protocol.QueryBaseAttack) != 0 {
		dst.BaseAttack = q.BaseAttack
	}
	if (q.Flags & protocol.QueryBaseDefense) != 0 {
		dst.BaseDefense = q.BaseDefense
	}
	if (q.Flags & protocol.QueryOverlayCard) != 0 {
		dst.OverlayCount = len(q.Overlays)
	}
	if (q.Flags & protocol.QueryLink) != 0 {
		dst.Link = q.Link
	}
	if (q.Flags & protocol.QueryIsPublic) != 0 {
		dst.Public = q.IsPublic != 0
	}
	if (dst.Position & protocol.PosFaceUp) != 0 {
		dst.Public = true
	}
}

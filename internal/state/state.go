package state

import (
	"encoding/binary"
	"math/rand"
	"slices"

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
	Status       uint32
	EquipTarget  protocol.LocInfo
	OverlayCount int
	Overlays     []uint32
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
	Code         uint32
	Controller   uint8
	Location     uint8
	Sequence     uint32
	Desc         uint64
	Negated      bool
	GraveTargets []protocol.SelectCardItem // public targets declared by this link
}

// BoardState tracks visible duel state from either live EDOPro TCP messages or headless ocgcore.
type BoardState struct {
	SelfPlayer                uint8
	Turn                      int
	TurnPlayer                uint8
	Phase                     uint16
	Players                   [2]PlayerState
	CurrentChain              []ChainLink
	ResolvingChainIndex       int             // 1-based index of currently resolving chain link (0 = not resolving)
	AttackedThisTurn          map[uint32]bool // keyed by (uint32(controller)<<8) | uint32(seq)
	ActiveAttackerSeq         int             // MZone sequence of the currently declaring attacker, or -1
	PendingAttack             bool            // MSG_ATTACK arrived, damage not yet applied
	AttackTargetSeq           int             // -1 for a direct attack
	OppNormalSummoned         bool
	OppExtraSummons           int
	SelfBoardBreakersUsed     int
	OpponentInterruptionCount int
	SelfActionsThisTurn       int
	SelfSummonsThisTurn       int
	LiveTurn                  int      // live duel turn number preserved across shadow simulations
	NormalSummonedThisTurn    [2]bool  // whether player p used Normal Summon / Monster Set this turn
	LingeringDrawActive       [2]uint8 // resolved Maxx "C" / Mulcharmy count per player this turn
	ActivatedThisTurn         map[uint32]int
	ActivatedEffectsThisTurn  map[uint64]int // (code<<32)|(desc&0xffffffff) activated by SelfPlayer this turn
	SpecialSummonedThisTurn   map[uint32]int // monster codes Special Summoned by SelfPlayer this turn
	OppKnownHand              [2][]uint32    // revealed/known hand codes per player (multiset)
	LastHintType              uint8
	LastHintCardCode          uint32
	PendingEffect             uint32 // own activation whose costs/targets precede MSG_CHAINING
	LastSelectHint            [2]uint64
	Winner                    int8 // -1 ongoing, 0/1 player win, 2 draw
	WinReason                 uint8
	ActionLog                 [][]byte
}

func NewBoardState() *BoardState {
	bs := &BoardState{
		AttackedThisTurn:         make(map[uint32]bool),
		ActiveAttackerSeq:        -1,
		ActivatedThisTurn:        make(map[uint32]int),
		ActivatedEffectsThisTurn: make(map[uint64]int),
		SpecialSummonedThisTurn:  make(map[uint32]int),
		Winner:                   -1,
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
	bs.ResolvingChainIndex = 0
	clear(bs.AttackedThisTurn)
	bs.ActiveAttackerSeq = -1
	bs.PendingAttack = false
	bs.OppNormalSummoned = false
	bs.OppExtraSummons = 0
	bs.SelfBoardBreakersUsed = 0
	bs.OpponentInterruptionCount = 0
	bs.SelfActionsThisTurn = 0
	bs.SelfSummonsThisTurn = 0
	bs.LiveTurn = 0
	bs.NormalSummonedThisTurn = [2]bool{}
	bs.LingeringDrawActive = [2]uint8{}
	clear(bs.ActivatedThisTurn)
	clear(bs.ActivatedEffectsThisTurn)
	clear(bs.SpecialSummonedThisTurn)
	bs.OppKnownHand = [2][]uint32{}
	bs.LastHintType = 0
	bs.LastHintCardCode = 0
	bs.PendingEffect = 0
	bs.LastSelectHint = [2]uint64{}
	bs.Winner = -1
	bs.WinReason = 0
	bs.ActionLog = nil
	for p := 0; p < 2; p++ {
		bs.Players[p] = PlayerState{LP: 8000}
	}
}

// Clone returns a deep copy of BoardState suitable for isolated search simulations.
func (bs *BoardState) Clone() *BoardState {
	if bs == nil {
		return NewBoardState()
	}

	cp := &BoardState{
		SelfPlayer:                bs.SelfPlayer,
		Turn:                      bs.Turn,
		TurnPlayer:                bs.TurnPlayer,
		Phase:                     bs.Phase,
		AttackedThisTurn:          make(map[uint32]bool, len(bs.AttackedThisTurn)),
		ActiveAttackerSeq:         bs.ActiveAttackerSeq,
		PendingAttack:             bs.PendingAttack,
		AttackTargetSeq:           bs.AttackTargetSeq,
		OppNormalSummoned:         bs.OppNormalSummoned,
		OppExtraSummons:           bs.OppExtraSummons,
		SelfBoardBreakersUsed:     bs.SelfBoardBreakersUsed,
		OpponentInterruptionCount: bs.OpponentInterruptionCount,
		SelfActionsThisTurn:       bs.SelfActionsThisTurn,
		SelfSummonsThisTurn:       bs.SelfSummonsThisTurn,
		LiveTurn:                  bs.LiveTurn,
		NormalSummonedThisTurn:    bs.NormalSummonedThisTurn,
		LingeringDrawActive:       bs.LingeringDrawActive,
		ActivatedThisTurn:         make(map[uint32]int, len(bs.ActivatedThisTurn)),
		ActivatedEffectsThisTurn:  make(map[uint64]int, len(bs.ActivatedEffectsThisTurn)),
		SpecialSummonedThisTurn:   make(map[uint32]int, len(bs.SpecialSummonedThisTurn)),
		LastHintType:              bs.LastHintType,
		LastHintCardCode:          bs.LastHintCardCode,
		PendingEffect:             bs.PendingEffect,
		LastSelectHint:            bs.LastSelectHint,
		Winner:                    bs.Winner,
		WinReason:                 bs.WinReason,
		ResolvingChainIndex:       bs.ResolvingChainIndex,
	}
	if len(bs.CurrentChain) > 0 {
		cp.CurrentChain = make([]ChainLink, len(bs.CurrentChain))
		copy(cp.CurrentChain, bs.CurrentChain)
		for i := range cp.CurrentChain {
			cp.CurrentChain[i].GraveTargets = slices.Clone(bs.CurrentChain[i].GraveTargets)
		}
	}
	for k, v := range bs.AttackedThisTurn {
		cp.AttackedThisTurn[k] = v
	}
	for k, v := range bs.ActivatedThisTurn {
		cp.ActivatedThisTurn[k] = v
	}
	for k, v := range bs.ActivatedEffectsThisTurn {
		cp.ActivatedEffectsThisTurn[k] = v
	}
	for k, v := range bs.SpecialSummonedThisTurn {
		cp.SpecialSummonedThisTurn[k] = v
	}

	// Count total CardInstances and uint32 slice elements across both players so we can
	// pack all zones/hands/GY/removed/extra into a single contiguous slab allocation.
	totalCards := 0
	totalU32 := len(bs.OppKnownHand[0]) + len(bs.OppKnownHand[1])
	for p := 0; p < 2; p++ {
		srcP := &bs.Players[p]
		totalCards += len(srcP.Hand) + len(srcP.Grave) + len(srcP.Removed) + len(srcP.Extra)
		for i := range srcP.MZone {
			if c := srcP.MZone[i]; c != nil {
				totalCards++
				totalU32 += len(c.Overlays)
			}
		}
		for i := range srcP.SZone {
			if c := srcP.SZone[i]; c != nil {
				totalCards++
				totalU32 += len(c.Overlays)
			}
		}
		for i := range srcP.Hand {
			totalU32 += len(srcP.Hand[i].Overlays)
		}
		for i := range srcP.Grave {
			totalU32 += len(srcP.Grave[i].Overlays)
		}
		for i := range srcP.Removed {
			totalU32 += len(srcP.Removed[i].Overlays)
		}
		for i := range srcP.Extra {
			totalU32 += len(srcP.Extra[i].Overlays)
		}
	}

	var cardSlab []CardInstance
	if totalCards > 0 {
		cardSlab = make([]CardInstance, totalCards)
	}
	var u32Slab []uint32
	if totalU32 > 0 {
		u32Slab = make([]uint32, totalU32)
	}
	cardOff := 0
	u32Off := 0

	cloneU32 := func(src []uint32) []uint32 {
		if len(src) == 0 {
			return nil
		}
		end := u32Off + len(src)
		dst := u32Slab[u32Off:end:end]
		copy(dst, src)
		u32Off = end
		return dst
	}
	cloneCards := func(src []CardInstance) []CardInstance {
		if len(src) == 0 {
			return nil
		}
		end := cardOff + len(src)
		dst := cardSlab[cardOff:end:end]
		copy(dst, src)
		for i := range dst {
			if len(dst[i].Overlays) > 0 {
				dst[i].Overlays = cloneU32(dst[i].Overlays)
			}
		}
		cardOff = end
		return dst
	}

	for p := 0; p < 2; p++ {
		if len(bs.OppKnownHand[p]) > 0 {
			cp.OppKnownHand[p] = cloneU32(bs.OppKnownHand[p])
		}
		srcP := &bs.Players[p]
		dstP := &cp.Players[p]
		dstP.LP = srcP.LP
		dstP.DeckCount = srcP.DeckCount
		dstP.Hand = cloneCards(srcP.Hand)
		dstP.Grave = cloneCards(srcP.Grave)
		dstP.Removed = cloneCards(srcP.Removed)
		dstP.Extra = cloneCards(srcP.Extra)
		for i := range srcP.MZone {
			if srcP.MZone[i] != nil {
				cardSlab[cardOff] = *srcP.MZone[i]
				if len(cardSlab[cardOff].Overlays) > 0 {
					cardSlab[cardOff].Overlays = cloneU32(cardSlab[cardOff].Overlays)
				}
				dstP.MZone[i] = &cardSlab[cardOff]
				cardOff++
			}
		}
		for i := range srcP.SZone {
			if srcP.SZone[i] != nil {
				cardSlab[cardOff] = *srcP.SZone[i]
				if len(cardSlab[cardOff].Overlays) > 0 {
					cardSlab[cardOff].Overlays = cloneU32(cardSlab[cardOff].Overlays)
				}
				dstP.SZone[i] = &cardSlab[cardOff]
				cardOff++
			}
		}
	}
	if len(bs.ActionLog) > 0 {
		totalLogBytes := 0
		for _, b := range bs.ActionLog {
			totalLogBytes += len(b)
		}
		cp.ActionLog = make([][]byte, len(bs.ActionLog))
		if totalLogBytes > 0 {
			byteSlab := make([]byte, totalLogBytes)
			off := 0
			for i, b := range bs.ActionLog {
				if len(b) > 0 {
					end := off + len(b)
					dst := byteSlab[off:end:end]
					copy(dst, b)
					cp.ActionLog[i] = dst
					off = end
				}
			}
		}
	}
	return cp
}

// RecordAction appends a compact copy of a binary response to ActionLog for deterministic replay.
func (bs *BoardState) RecordAction(resp []byte) {
	cp := make([]byte, len(resp))
	copy(cp, resp)
	bs.ActionLog = append(bs.ActionLog, cp)
	bs.SelfActionsThisTurn++
}

// RecordPromptAction records a prompt response and updates prompt-derived transient state
// such as ActiveAttackerSeq when a SelectBattleCmd attack is declared.
func (bs *BoardState) RecordPromptAction(prompt protocol.Prompt, resp []byte) {
	bs.RecordAction(resp)
	if chain, ok := prompt.(*protocol.SelectChainPrompt); ok && len(resp) >= 4 && chain.Player()&1 == bs.SelfPlayer&1 {
		bs.PendingEffect = 0
		if idx := binary.LittleEndian.Uint32(resp); uint64(idx) < uint64(len(chain.Chains)) {
			bs.PendingEffect = chain.Chains[idx].Code
		}
	}
	if idle, ok := prompt.(*protocol.SelectIdleCmdPrompt); ok && len(resp) >= 4 {
		bs.PendingEffect = 0
		v := binary.LittleEndian.Uint32(resp[:4])
		cmdType := v & 0xffff
		idx := int(v >> 16)
		switch cmdType {
		case 0:
			bs.NormalSummonedThisTurn[idle.Player()&0x1] = true
			if idx >= 0 && idx < len(idle.Summonable) && idle.Summonable[idx].Code != 0 {
				bs.LastHintCardCode = idle.Summonable[idx].Code
			}
		case 1:
			if idx >= 0 && idx < len(idle.SpSummonable) && idle.SpSummonable[idx].Code != 0 {
				bs.LastHintCardCode = idle.SpSummonable[idx].Code
			}
		case 3:
			bs.NormalSummonedThisTurn[idle.Player()&0x1] = true
			if idx >= 0 && idx < len(idle.MSetable) && idle.MSetable[idx].Code != 0 {
				bs.LastHintCardCode = idle.MSetable[idx].Code
			}
		case 5:
			if idx < len(idle.Activatables) && idle.Player()&1 == bs.SelfPlayer&1 {
				bs.PendingEffect = idle.Activatables[idx].Code
			}
		}
		return
	}
	if bp, ok := prompt.(*protocol.SelectBattleCmdPrompt); ok {
		if len(resp) >= 4 {
			v := binary.LittleEndian.Uint32(resp[:4])
			cmdType := v & 0xffff
			idx := int(v >> 16)
			if cmdType == 1 && idx < len(bp.Attackables) && bp.Attackables[idx].Sequence < 7 {
				bs.ActiveAttackerSeq = int(bp.Attackables[idx].Sequence)
				return
			}
		}
		bs.ActiveAttackerSeq = -1
	}
}

// StateHash computes an allocation-free 64-bit hash of the board and tactical information state
// for cycle detection and search-state matching.
func (bs *BoardState) StateHash() uint64 {
	if bs == nil {
		return 0
	}
	const (
		fnvOffset64 uint64 = 14695981039346656037
		fnvPrime64  uint64 = 1099511628211
	)
	mixU32 := func(h uint64, v uint32) uint64 {
		return (h ^ uint64(v)) * fnvPrime64
	}
	mixU8 := func(h uint64, v uint8) uint64 {
		return (h ^ uint64(v)) * fnvPrime64
	}
	mixU64 := func(h uint64, v uint64) uint64 {
		return (h ^ v) * fnvPrime64
	}
	mixCard := func(h uint64, c CardInstance) uint64 {
		h = mixU64(h, uint64(c.Code)|uint64(c.Alias)<<32)
		h = mixU64(h, uint64(c.Type)|uint64(c.Level)<<32)
		h = mixU64(h, uint64(c.Rank)|uint64(c.Link)<<32)
		h = mixU32(h, c.Attribute)
		h = mixU64(h, c.Race)
		h = mixU64(h, uint64(uint32(c.Attack))|uint64(uint32(c.Defense))<<32)
		h = mixU64(h, uint64(uint32(c.BaseAttack))|uint64(uint32(c.BaseDefense))<<32)
		h = mixU64(h, uint64(c.Position)|uint64(uint32(c.OverlayCount))<<32)
		h = mixU64(h, uint64(len(c.Overlays))|uint64(boolByte(c.Public))<<32)
		if c.EquipTarget.Location != 0 {
			h = mixU8(h, c.EquipTarget.Controller)
			h = mixU8(h, c.EquipTarget.Location)
			h = mixU32(h, c.EquipTarget.Sequence)
		}
		for _, code := range c.Overlays {
			h = mixU32(h, code)
		}
		return h
	}
	mixCards := func(h uint64, cards []CardInstance) uint64 {
		h = mixU32(h, uint32(len(cards)))
		for _, c := range cards {
			h = mixCard(h, c)
		}
		return h
	}
	mapEntryHash := func(key uint32, value uint32) uint64 {
		z := uint64(key) ^ (uint64(value) + 0x9e3779b97f4a7c15)
		z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
		z = (z ^ (z >> 27)) * 0x94d049bb133111eb
		return z ^ (z >> 31)
	}
	mapEntryHash64 := func(key uint64, value uint32) uint64 {
		z := key ^ (uint64(value) + 0x9e3779b97f4a7c15)
		z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
		z = (z ^ (z >> 27)) * 0x94d049bb133111eb
		return z ^ (z >> 31)
	}

	h := fnvOffset64
	h = mixU8(h, bs.SelfPlayer)
	h = mixU32(h, uint32(bs.Turn))
	h = mixU8(h, bs.TurnPlayer)
	h = mixU32(h, uint32(bs.Phase))
	h = mixU32(h, uint32(bs.ResolvingChainIndex))
	h = mixU32(h, uint32(bs.ActiveAttackerSeq))
	if bs.PendingAttack {
		h = mixU32(h, uint32(bs.AttackTargetSeq+2))
	}
	h = mixU8(h, boolByte(bs.OppNormalSummoned))
	h = mixU32(h, uint32(bs.OppExtraSummons))
	h = mixU32(h, uint32(bs.SelfBoardBreakersUsed))
	h = mixU32(h, uint32(bs.OpponentInterruptionCount))
	h = mixU32(h, uint32(bs.SelfActionsThisTurn))
	h = mixU32(h, uint32(bs.SelfSummonsThisTurn))
	h = mixU8(h, boolByte(bs.NormalSummonedThisTurn[0]))
	h = mixU8(h, boolByte(bs.NormalSummonedThisTurn[1]))
	h = mixU8(h, bs.LingeringDrawActive[0])
	h = mixU8(h, bs.LingeringDrawActive[1])
	h = mixU8(h, bs.LastHintType)
	h = mixU32(h, bs.LastHintCardCode)
	// This hash also seeds the sampled worlds. Preserve the samples for
	// ordinary open boards when no activation is waiting for a target.
	if bs.PendingEffect != 0 {
		h = mixU32(h, bs.PendingEffect)
	}
	for _, hint := range bs.LastSelectHint {
		h = mixU64(h, hint)
	}
	h = mixU8(h, uint8(bs.Winner))
	h = mixU8(h, bs.WinReason)

	var attackedXOR, attackedSum uint64
	attackedCount := uint32(0)
	for key, attacked := range bs.AttackedThisTurn {
		if !attacked {
			continue
		}
		entry := mapEntryHash(key, 1)
		attackedXOR ^= entry
		attackedSum += entry
		attackedCount++
	}
	h = mixU32(h, attackedCount)
	h = mixU64(h, attackedXOR)
	h = mixU64(h, attackedSum)

	var activatedXOR, activatedSum uint64
	activatedCount := uint32(0)
	for code, count := range bs.ActivatedThisTurn {
		if count == 0 {
			continue
		}
		entry := mapEntryHash(code, uint32(count))
		activatedXOR ^= entry
		activatedSum += entry
		activatedCount++
	}
	h = mixU32(h, activatedCount)
	h = mixU64(h, activatedXOR)
	h = mixU64(h, activatedSum)

	var effectXOR, effectSum uint64
	effectCount := uint32(0)
	for key, count := range bs.ActivatedEffectsThisTurn {
		if count == 0 {
			continue
		}
		entry := mapEntryHash64(key, uint32(count))
		effectXOR ^= entry
		effectSum += entry
		effectCount++
	}
	h = mixU32(h, effectCount)
	h = mixU64(h, effectXOR)
	h = mixU64(h, effectSum)

	var specialSummonXOR, specialSummonSum uint64
	specialSummonCount := uint32(0)
	for code, count := range bs.SpecialSummonedThisTurn {
		if count == 0 {
			continue
		}
		entry := mapEntryHash(code, uint32(count))
		specialSummonXOR ^= entry
		specialSummonSum += entry
		specialSummonCount++
	}
	h = mixU32(h, specialSummonCount)
	h = mixU64(h, specialSummonXOR)
	h = mixU64(h, specialSummonSum)

	h = mixU32(h, uint32(len(bs.CurrentChain)))
	for _, link := range bs.CurrentChain {
		h = mixU32(h, link.Code)
		h = mixU8(h, link.Controller)
		h = mixU8(h, link.Location)
		h = mixU32(h, link.Sequence)
		h = mixU64(h, link.Desc)
		h = mixU8(h, boolByte(link.Negated))
		for _, target := range link.GraveTargets {
			h = mixU8(h, target.Loc.Controller)
			h = mixU32(h, target.Loc.Sequence)
			h = mixU32(h, target.Code)
		}
	}

	for p := 0; p < 2; p++ {
		h = mixU32(h, uint32(len(bs.OppKnownHand[p])))
		for _, code := range bs.OppKnownHand[p] {
			h = mixU32(h, code)
		}
	}

	for p := 0; p < 2; p++ {
		ps := &bs.Players[p]
		h = mixU32(h, uint32(ps.LP))
		h = mixU32(h, uint32(ps.DeckCount))

		h = mixU32(h, uint32(len(ps.Hand)))
		for _, c := range ps.Hand {
			h = mixCard(h, c)
		}

		for _, c := range ps.MZone {
			if c == nil {
				h = mixU8(h, 0)
				continue
			}
			h = mixU8(h, 1)
			h = mixCard(h, *c)
		}

		for _, c := range ps.SZone {
			if c == nil {
				h = mixU8(h, 0)
				continue
			}
			h = mixU8(h, 1)
			h = mixCard(h, *c)
		}

		h = mixCards(h, ps.Grave)
		h = mixCards(h, ps.Removed)
		h = mixCards(h, ps.Extra)
	}
	h ^= h >> 30
	h *= 0xbf58476d1ce4e5b9
	h ^= h >> 27
	h *= 0x94d049bb133111eb
	return h ^ (h >> 31)
}

// ApplyBatch decodes a concatenated OCG_DuelGetMessage buffer and applies all frames.
func (bs *BoardState) ApplyBatch(batch []byte) error {
	return bs.ApplyBatchWithDialect(batch, protocol.DialectEDOPro)
}

// ApplyBatchWithDialect decodes a concatenated core message buffer using dialect and applies all frames.
func (bs *BoardState) ApplyBatchWithDialect(batch []byte, dialect protocol.ProtocolDialect) error {
	frames, err := protocol.SplitCoreBatch(batch)
	if err != nil {
		return err
	}
	for _, f := range frames {
		bs.ApplyMsgWithDialect(f, dialect)
	}
	return nil
}

// ApplyMsgWithDialect updates board state from one wire message using the server's OCG layout.
func (bs *BoardState) ApplyMsgWithDialect(msg protocol.RawMsg, dialect protocol.ProtocolDialect) {
	if dialect != protocol.DialectYGOPro {
		bs.ApplyMsg(msg)
		return
	}
	b := msg.Body
	switch msg.Type {
	case protocol.MsgStart:
		// Classic: player, duel rule, LP0, LP1, deck0, extra0, deck1, extra1 (18-byte body).
		// Legacy pre-MR4 servers omit duel rule (17-byte body, matching EDOPro layout).
		if len(b) == 17 {
			bs.ApplyMsg(msg)
			return
		}
		if len(b) < 18 {
			return
		}
		canonical := make([]byte, 17)
		canonical[0] = b[0]
		copy(canonical[1:9], b[2:10])
		copy(canonical[9:17], b[10:18])
		bs.ApplyMsg(protocol.RawMsg{Type: msg.Type, Body: canonical})
	case protocol.MsgDraw:
		if len(b) < 2 {
			return
		}
		count := int(b[1])
		if count > (len(b)-2)/4 {
			return
		}
		canonical := make([]byte, 5+count*8)
		canonical[0] = b[0]
		binary.LittleEndian.PutUint32(canonical[1:5], uint32(count))
		for i := 0; i < count; i++ {
			code := binary.LittleEndian.Uint32(b[2+i*4 : 6+i*4])
			pos := uint32(0)
			if code&0x80000000 != 0 {
				code &= 0x7fffffff
				pos = uint32(protocol.PosFaceUpAttack)
			}
			binary.LittleEndian.PutUint32(canonical[5+i*8:9+i*8], code)
			binary.LittleEndian.PutUint32(canonical[9+i*8:13+i*8], pos)
		}
		bs.ApplyMsg(protocol.RawMsg{Type: msg.Type, Body: canonical})
	case protocol.MsgEquip, protocol.MsgUnequip:
		n := 1
		if msg.Type == protocol.MsgEquip {
			n = 2
		}
		if len(b) < 4*n {
			return
		}
		canonical := make([]byte, 10*n)
		for i := 0; i < n; i++ {
			v := b[i*4:]
			writeClassicLocCanonical(canonical[i*10:], v[0], v[1], v[2], v[3])
		}
		bs.ApplyMsg(protocol.RawMsg{Type: msg.Type, Body: canonical})
	case protocol.MsgMove:
		if len(b) < 16 {
			return
		}
		canonical := make([]byte, 28)
		copy(canonical[:4], b[:4])
		writeClassicLocCanonical(canonical[4:14], b[4], b[5], b[6], b[7])
		writeClassicLocCanonical(canonical[14:24], b[8], b[9], b[10], b[11])
		copy(canonical[24:28], b[12:16])
		bs.ApplyMsg(protocol.RawMsg{Type: msg.Type, Body: canonical})
	case protocol.MsgSet:
		if len(b) < 8 {
			return
		}
		code := binary.LittleEndian.Uint32(b[:4])
		controller, location, sequence, position := b[4], b[5], uint32(b[6]), uint32(b[7])
		card := bs.getCard(controller, location, sequence)
		var instance CardInstance
		if card != nil {
			instance = *card
		} else {
			instance = bs.removeHandCardByCode(controller, code)
			if instance.Code == 0 {
				instance.Code = code
			}
			if controller != bs.SelfPlayer {
				bs.removeOppKnownHand(controller, code)
			}
		}
		if uint32(location) == protocol.LocationMZone {
			bs.NormalSummonedThisTurn[controller&0x1] = true
			if (controller & 0x1) != (bs.SelfPlayer & 0x1) {
				bs.OppNormalSummoned = true
			}
		}
		instance.Position = position
		instance.Public = (position & protocol.PosFaceUp) != 0
		bs.addCard(controller, location, sequence, instance)
	case protocol.MsgSwap:
		if len(b) < 16 {
			return
		}
		canonical := make([]byte, 28)
		copy(canonical[:4], b[:4])
		writeClassicLocCanonical(canonical[4:14], b[4], b[5], b[6], b[7])
		copy(canonical[14:18], b[8:12])
		writeClassicLocCanonical(canonical[18:28], b[12], b[13], b[14], b[15])
		bs.ApplyMsg(protocol.RawMsg{Type: msg.Type, Body: canonical})
	case protocol.MsgAttack:
		if len(b) < 8 {
			return
		}
		canonical := make([]byte, 20)
		writeClassicLocCanonical(canonical[:10], b[0], b[1], b[2], b[3])
		writeClassicLocCanonical(canonical[10:], b[4], b[5], b[6], b[7])
		bs.ApplyMsg(protocol.RawMsg{Type: msg.Type, Body: canonical})
	case protocol.MsgBecomeTarget:
		if len(b) == 0 || len(b) != 1+4*int(b[0]) {
			return
		}
		for i := 1; i < len(b); i += 4 {
			bs.recordGraveTarget(protocol.LocInfo{Controller: b[i] & 1, Location: b[i+1], Sequence: uint32(b[i+2])})
		}
	case protocol.MsgChaining:
		// Classic: code u32, handler info_location u32, trigger controller/location/sequence
		// as three u8s, description u32, and optional chain count u8 (15 or 16 bytes total).
		if len(b) < 15 {
			return
		}
		canonical := make([]byte, 32)
		copy(canonical[:4], b[:4])
		writeClassicLocCanonical(canonical[4:14], b[4], b[5], b[6], b[7])
		canonical[14] = b[8]
		canonical[15] = b[9]
		binary.LittleEndian.PutUint32(canonical[16:20], uint32(b[10]))
		binary.LittleEndian.PutUint64(canonical[20:28], uint64(binary.LittleEndian.Uint32(b[11:15])))
		if len(b) >= 16 {
			binary.LittleEndian.PutUint32(canonical[28:32], uint32(b[15]))
		}
		bs.ApplyMsg(protocol.RawMsg{Type: msg.Type, Body: canonical})
	case protocol.MsgConfirmCards:
		bs.confirmHand(msg, dialect)
	case protocol.MsgHint:
		if len(b) < 6 {
			return
		}
		canonical := make([]byte, 10)
		copy(canonical[:2], b[:2])
		binary.LittleEndian.PutUint64(canonical[2:10], uint64(binary.LittleEndian.Uint32(b[2:6])))
		bs.ApplyMsg(protocol.RawMsg{Type: msg.Type, Body: canonical})
	case protocol.MsgUpdateData:
		// Classic: player u8, location u8, then concatenated per-card query blocks.
		// An empty query buffer is valid and clears the location.
		// Classic Refresh* sends delta blocks (len==8/flags==0 for unchanged slots),
		// so merge into existing slot metadata instead of wiping unchanged fields.
		if len(b) < 2 {
			return
		}
		player, location := b[0]&1, b[1]
		cards, err := protocol.ParseLocationQueryClassic(b[2:])
		if err != nil {
			return
		}
		bs.noteNewOpponentReveals(player, uint32(location), cards)
		bs.applyClassicLocationQuery(player, uint32(location), cards)
		if player != bs.SelfPlayer && uint32(location) == protocol.LocationHand {
			hasCodeUpdate := len(cards) == 0
			for _, card := range cards {
				if (card.Flags & protocol.QueryCode) != 0 {
					hasCodeUpdate = true
					break
				}
			}
			if hasCodeUpdate {
				bs.clearOppKnownHand(player)
				for _, ci := range bs.Players[player].Hand {
					if ci.Code != 0 {
						bs.addOppKnownHand(player, ci.Code)
					}
				}
			}
		}
	case protocol.MsgUpdateCard:
		if len(b) < 7 {
			return
		}
		player, location, sequence := b[0]&1, b[1], uint32(b[2])
		cards, err := protocol.ParseLocationQueryClassic(b[3:])
		if err != nil || len(cards) == 0 || cards[0].Empty {
			return
		}
		if dst := bs.getCard(player, location, sequence); dst != nil {
			oldCode := dst.Code
			mergeQueriedCard(dst, cards[0])
			if player != bs.SelfPlayer && oldCode == 0 && dst.Code != 0 {
				bs.OpponentInterruptionCount++
			}
		}
	case protocol.MsgShuffleHand:
		// Classic: player u8, count u8, then count * u32 card codes.
		if len(b) < 2 {
			return
		}
		count := int(b[1])
		if count > (len(b)-2)/4 {
			return
		}
		canonical := make([]byte, 5+count*4)
		canonical[0] = b[0]
		binary.LittleEndian.PutUint32(canonical[1:5], uint32(count))
		copy(canonical[5:], b[2:2+count*4])
		bs.ApplyMsg(protocol.RawMsg{Type: msg.Type, Body: canonical})
	default:
		// The remaining listed state messages share their scalar layout across dialects.
		bs.ApplyMsg(msg)
	}
}

func writeClassicLocCanonical(dst []byte, controller, location, sequence, position uint8) {
	dst[0], dst[1] = controller, location
	binary.LittleEndian.PutUint32(dst[2:6], uint32(sequence))
	binary.LittleEndian.PutUint32(dst[6:10], uint32(position))
}

func (bs *BoardState) removeHandCardByCode(player uint8, code uint32) CardInstance {
	p := player & 1
	hand := bs.Players[p].Hand
	for i, card := range hand {
		if card.Code == code {
			bs.Players[p].Hand = append(hand[:i], hand[i+1:]...)
			return card
		}
	}
	return CardInstance{}
}

// The core announces targets between CHAINING and CHAINED. Save both slot
// and identity so that removing a different card cannot silently retarget it.
func (bs *BoardState) recordGraveTarget(loc protocol.LocInfo) {
	if len(bs.CurrentChain) == 0 || bs.ResolvingChainIndex != 0 || uint32(loc.Location) != protocol.LocationGrave {
		return
	}
	card := bs.getCard(loc.Controller, loc.Location, loc.Sequence)
	if card == nil || card.Code == 0 {
		return
	}
	link := &bs.CurrentChain[len(bs.CurrentChain)-1]
	link.GraveTargets = append(link.GraveTargets, protocol.SelectCardItem{Code: card.Code, Loc: loc})
}

// ApplyMsg updates visible board state from a single OCG/EDOPro MSG_* frame.
func (bs *BoardState) ApplyMsg(msg protocol.RawMsg) {
	b := msg.Body
	switch msg.Type {
	case protocol.MsgSelectIdleCmd, protocol.MsgSelectBattleCmd, protocol.MsgRetry:
		bs.PendingEffect = 0
	case protocol.MsgBecomeTarget:
		if len(b) < 4 || (len(b)-4)%10 != 0 || binary.LittleEndian.Uint32(b) != uint32((len(b)-4)/10) {
			return
		}
		for i := 4; i < len(b); i += 10 {
			bs.recordGraveTarget(readLocInfoBytes(b[i:]))
		}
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
			if hintType == protocol.HintCode || hintType == protocol.HintCard {
				bs.LastHintCardCode = uint32(data)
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
			bs.LiveTurn = bs.Turn
			bs.TurnPlayer = b[0] & 0x1
			clear(bs.AttackedThisTurn)
			bs.ActiveAttackerSeq = -1
			bs.PendingAttack = false
			bs.OppNormalSummoned = false
			bs.OppExtraSummons = 0
			bs.SelfBoardBreakersUsed = 0
			bs.OpponentInterruptionCount = 0
			bs.SelfActionsThisTurn = 0
			bs.SelfSummonsThisTurn = 0
			bs.NormalSummonedThisTurn = [2]bool{}
			bs.LingeringDrawActive = [2]uint8{}
			clear(bs.ActivatedThisTurn)
			clear(bs.ActivatedEffectsThisTurn)
			clear(bs.SpecialSummonedThisTurn)
			bs.LastHintType = 0
			bs.LastHintCardCode = 0
			bs.PendingEffect = 0
			bs.LastSelectHint = [2]uint64{}
		}

	case protocol.MsgAttack:
		// LocInfo attacker(10B), LocInfo target(10B)
		bs.PendingAttack = false
		if len(b) >= 10 {
			att := readLocInfoBytes(b[0:10])
			if bs.AttackedThisTurn == nil {
				bs.AttackedThisTurn = make(map[uint32]bool)
			}
			bs.AttackedThisTurn[(uint32(att.Controller&0x1)<<8)|att.Sequence] = true
			if uint32(att.Location) == protocol.LocationMZone && att.Sequence < 7 {
				bs.ActiveAttackerSeq = int(att.Sequence)
				if len(b) >= 20 {
					target := readLocInfoBytes(b[10:20])
					bs.PendingAttack = true
					bs.AttackTargetSeq = -1
					if uint32(target.Location) == protocol.LocationMZone {
						bs.AttackTargetSeq = int(target.Sequence)
					}
				}
			}
		}

	case protocol.MsgAttackDisabled, protocol.MsgDamageStepEnd, protocol.MsgBattle:
		bs.PendingAttack = false

	case protocol.MsgNewPhase:
		if len(b) >= 2 {
			bs.Phase = binary.LittleEndian.Uint16(b[:2])
			bs.ActiveAttackerSeq = -1
			bs.PendingAttack = false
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
					bs.addOppKnownHand(p, code)
				}
			}
		}

	case protocol.MsgEquip, protocol.MsgUnequip:
		if len(b) >= 10 {
			from := readLocInfoBytes(b[:10])
			if c := bs.getCard(from.Controller, from.Location, from.Sequence); c != nil {
				if msg.Type == protocol.MsgUnequip {
					c.EquipTarget = protocol.LocInfo{}
				} else if len(b) >= 20 {
					c.EquipTarget = readLocInfoBytes(b[10:20])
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
			prevOnField := (uint32(prev.Location)&protocol.LocationOnField) != 0 && (uint32(prev.Location)&protocol.LocationOverlay) == 0
			currOnField := (uint32(curr.Location)&protocol.LocationOnField) != 0 && (uint32(curr.Location)&protocol.LocationOverlay) == 0
			if prevOnField && !currOnField {
				moved.Attack = moved.BaseAttack
				moved.Defense = moved.BaseDefense
				moved.EquipTarget = protocol.LocInfo{}
				moved.OverlayCount = 0
				moved.Overlays = nil
				moved.Public = false
			}
			moved.Position = curr.Position
			if (curr.Position & protocol.PosFaceUp) != 0 {
				moved.Public = true
			}
			bs.addCard(curr.Controller, curr.Location, curr.Sequence, moved)

			knownCode := code
			if knownCode == 0 {
				knownCode = moved.Code
			}
			if knownCode != 0 {
				if uint32(prev.Location) == protocol.LocationHand {
					bs.removeOppKnownHand(prev.Controller, knownCode)
				}
				if uint32(curr.Location) == protocol.LocationHand && uint32(prev.Location) != protocol.LocationHand {
					switch uint32(prev.Location) {
					case protocol.LocationDeck, protocol.LocationExtra, protocol.LocationGrave,
						protocol.LocationRemoved, protocol.LocationMZone, protocol.LocationSZone:
						bs.addOppKnownHand(curr.Controller, knownCode)
					}
				}
			}
		}

	case protocol.MsgShuffleHand:
		// u8 player, u32 count, count * u32 card codes.
		// Normal hidden opponent hand shuffles send all-zero codes; preserve known hand codes
		// and clamp to count unless count == 0 or at least one revealed non-zero code is sent.
		if len(b) >= 5 {
			player := b[0] & 0x1
			count := int(binary.LittleEndian.Uint32(b[1:5]))
			if count <= (len(b)-5)/4 {
				hasNonZero := false
				for i, off := 0, 5; i < count; i, off = i+1, off+4 {
					if binary.LittleEndian.Uint32(b[off:off+4]) != 0 {
						hasNonZero = true
						break
					}
				}
				if count == 0 || hasNonZero {
					bs.clearOppKnownHand(player)
					for i, off := 0, 5; i < count; i, off = i+1, off+4 {
						bs.addOppKnownHand(player, binary.LittleEndian.Uint32(b[off:off+4]))
					}
				} else if len(bs.OppKnownHand[player]) > count {
					bs.OppKnownHand[player] = bs.OppKnownHand[player][len(bs.OppKnownHand[player])-count:]
				}
			}
		}

	case protocol.MsgConfirmCards:
		bs.confirmHand(msg, protocol.DialectEDOPro)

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
				c.Public = (cp & protocol.PosFaceUp) != 0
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

	case protocol.MsgSet:
		// EDOPro MSG_SET: u32 code, LocInfo(10B) = 14 bytes (card placement itself arrived via MSG_MOVE).
		if len(b) >= 14 {
			loc := readLocInfoBytes(b[4:14])
			if uint32(loc.Location) == protocol.LocationMZone {
				bs.NormalSummonedThisTurn[loc.Controller&0x1] = true
				if (loc.Controller & 0x1) != (bs.SelfPlayer & 0x1) {
					bs.OppNormalSummoned = true
				}
			}
		}

	case protocol.MsgSummoning:
		if len(b) >= 5 {
			if code := binary.LittleEndian.Uint32(b[0:4]); code != 0 {
				bs.LastHintCardCode = code
			}
			controller := b[4] & 0x1
			bs.NormalSummonedThisTurn[controller] = true
			if controller == bs.TurnPlayer {
				bs.SelfSummonsThisTurn++
			}
			if controller != bs.SelfPlayer {
				bs.OppNormalSummoned = true
				bs.OpponentInterruptionCount++
			}
		}

	case protocol.MsgSpSummoning:
		if len(b) >= 5 {
			code := binary.LittleEndian.Uint32(b[0:4])
			if code != 0 {
				bs.LastHintCardCode = code
			}
			controller := b[4] & 0x1
			if controller == bs.TurnPlayer {
				bs.SelfSummonsThisTurn++
			}
			if controller == bs.SelfPlayer && code != 0 {
				if bs.SpecialSummonedThisTurn == nil {
					bs.SpecialSummonedThisTurn = make(map[uint32]int)
				}
				bs.SpecialSummonedThisTurn[code]++
			}
			if controller != bs.SelfPlayer {
				bs.OppExtraSummons++
				bs.OpponentInterruptionCount++
			}
		}

	case protocol.MsgChaining:
		// u32 code, LocInfo(10B), u8 cc, u8 cl, u32 cs, u64 desc, u32 ct
		bs.PendingEffect = 0
		if len(b) >= 28 {
			code := binary.LittleEndian.Uint32(b[0:4])
			if code != 0 {
				bs.LastHintCardCode = code
			}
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
				if bs.ActivatedEffectsThisTurn == nil {
					bs.ActivatedEffectsThisTurn = make(map[uint64]int)
				}
				bs.ActivatedEffectsThisTurn[(uint64(code)<<32)|(desc&0xffffffff)]++
			} else {
				bs.OpponentInterruptionCount++
			}
		}

	case protocol.MsgChainSolving:
		if len(b) >= 1 {
			bs.ResolvingChainIndex = int(b[0])
		}
	case protocol.MsgChainNegated, protocol.MsgChainDisabled:
		if len(b) >= 1 {
			idx := int(b[0]) - 1
			if idx >= 0 && idx < len(bs.CurrentChain) {
				bs.CurrentChain[idx].Negated = true
				if msg.Type == protocol.MsgChainDisabled {
					cl := bs.CurrentChain[idx]
					p := cl.Controller & 0x1
					switch uint32(cl.Location) {
					case protocol.LocationMZone:
						if int(cl.Sequence) < len(bs.Players[p].MZone) && bs.Players[p].MZone[cl.Sequence] != nil {
							bs.Players[p].MZone[cl.Sequence].Status |= protocol.StatusDisabled
						}
					case protocol.LocationSZone:
						if int(cl.Sequence) < len(bs.Players[p].SZone) && bs.Players[p].SZone[cl.Sequence] != nil {
							bs.Players[p].SZone[cl.Sequence].Status |= protocol.StatusDisabled
						}
					}
				}
			}
		}
	case protocol.MsgChainEnd:
		bs.PendingEffect = 0
		bs.ResolvingChainIndex = 0
		bs.CurrentChain = bs.CurrentChain[:0]
	case protocol.MsgChainSolved:
		if len(b) >= 1 {
			idx := int(b[0]) - 1
			if idx >= 0 && idx < len(bs.CurrentChain) {
				solved := bs.CurrentChain[idx]
				if !solved.Negated && isLingeringDrawEffectCode(solved.Code) {
					p := solved.Controller & 0x1
					if bs.LingeringDrawActive[p] < 10 {
						bs.LingeringDrawActive[p]++
					}
				}
			}
		} else if len(bs.CurrentChain) > 0 {
			solved := bs.CurrentChain[len(bs.CurrentChain)-1]
			if !solved.Negated && isLingeringDrawEffectCode(solved.Code) {
				p := solved.Controller & 0x1
				if bs.LingeringDrawActive[p] < 10 {
					bs.LingeringDrawActive[p]++
				}
			}
		}
		bs.ResolvingChainIndex = 0
		if len(bs.CurrentChain) > 0 {
			bs.CurrentChain = bs.CurrentChain[:len(bs.CurrentChain)-1]
		}
	}
}

func isLingeringDrawEffectCode(code uint32) bool {
	switch code {
	case 23434538, // Maxx "C"
		42141493, // Mulcharmy Fuwalos
		84192580, // Mulcharmy Purulia
		87126721: // Mulcharmy Meowls
		return true
	}
	return false
}

// ResolvingLink returns the ChainLink currently being resolved (from MsgChainSolving),
// or nil if no chain link is actively resolving.
func (bs *BoardState) ResolvingLink() *ChainLink {
	if bs == nil || bs.ResolvingChainIndex < 1 || bs.ResolvingChainIndex > len(bs.CurrentChain) {
		return nil
	}
	return &bs.CurrentChain[bs.ResolvingChainIndex-1]
}

func boolByte(v bool) uint8 {
	if v {
		return 1
	}
	return 0
}

func (bs *BoardState) confirmHand(msg protocol.RawMsg, dialect protocol.ProtocolDialect) {
	// A card can be shown on MOVE and confirmed again, or revealed by two
	// different effects. Only simultaneous copies prove a higher count.
	counts := [2]map[uint32]int{{}, {}}
	protocol.VisitConfirmedCards(msg, dialect, bs.SelfPlayer, func(code uint32, p, loc uint8) {
		if uint32(loc) != protocol.LocationHand {
			return
		}
		counts[p][code]++
		known := 0
		for _, existing := range bs.OppKnownHand[p] {
			if existing == code {
				known++
			}
		}
		if counts[p][code] > known {
			bs.addOppKnownHand(p, code)
		}
	})
}

func (bs *BoardState) addOppKnownHand(player uint8, code uint32) {
	if code == 0 {
		return
	}
	p := player & 0x1
	bs.OppKnownHand[p] = append(bs.OppKnownHand[p], code)
	handN := len(bs.Players[p].Hand)
	if handN <= 0 {
		bs.OppKnownHand[p] = bs.OppKnownHand[p][:0]
		return
	}
	if len(bs.OppKnownHand[p]) > handN {
		bs.OppKnownHand[p] = bs.OppKnownHand[p][len(bs.OppKnownHand[p])-handN:]
	}
}

func (bs *BoardState) removeOppKnownHand(player uint8, code uint32) {
	if code == 0 {
		return
	}
	p := player & 0x1
	known := bs.OppKnownHand[p]
	for i, c := range known {
		if c == code {
			bs.OppKnownHand[p] = append(known[:i], known[i+1:]...)
			return
		}
	}
}

func (bs *BoardState) clearOppKnownHand(player uint8) {
	p := player & 0x1
	bs.OppKnownHand[p] = bs.OppKnownHand[p][:0]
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
	if loc == 0 {
		return CardInstance{}
	}
	if (uint32(loc) & protocol.LocationOverlay) != 0 {
		baseLoc := uint32(loc) &^ protocol.LocationOverlay
		if baseLoc == protocol.LocationMZone && seq < 7 && ps.MZone[seq] != nil {
			if ps.MZone[seq].OverlayCount > 0 {
				ps.MZone[seq].OverlayCount--
			}
			if len(ps.MZone[seq].Overlays) > 0 {
				ps.MZone[seq].Overlays = ps.MZone[seq].Overlays[:len(ps.MZone[seq].Overlays)-1]
			}
		}
		return CardInstance{}
	}
	switch uint32(loc) {
	case protocol.LocationDeck:
		if ps.DeckCount > 0 {
			ps.DeckCount--
		}
	case protocol.LocationMZone:
		delete(bs.AttackedThisTurn, (uint32(con&0x1)<<8)|seq)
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
	if loc == 0 {
		return
	}
	if (uint32(loc) & protocol.LocationOverlay) != 0 {
		baseLoc := uint32(loc) &^ protocol.LocationOverlay
		if baseLoc == protocol.LocationMZone && seq < 7 && ps.MZone[seq] != nil {
			ps.MZone[seq].OverlayCount++
			if card.Code != 0 {
				ps.MZone[seq].Overlays = append(ps.MZone[seq].Overlays, card.Code)
			}
		}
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

func (bs *BoardState) applyClassicLocationQuery(con uint8, loc uint32, qcards []protocol.QueriedCard) {
	ps := &bs.Players[con&0x1]
	mergeList := func(existing []CardInstance) []CardInstance {
		if len(qcards) == 0 {
			return existing[:0]
		}
		out := make([]CardInstance, 0, len(qcards))
		for i, q := range qcards {
			if q.Empty {
				continue
			}
			var ci CardInstance
			if i < len(existing) {
				ci = existing[i]
			}
			mergeQueriedCard(&ci, q)
			out = append(out, ci)
		}
		return out
	}

	switch loc {
	case protocol.LocationMZone:
		for i := 0; i < 7; i++ {
			if i >= len(qcards) {
				if len(qcards) == 0 {
					ps.MZone[i] = nil
				}
				continue
			}
			if qcards[i].Empty {
				ps.MZone[i] = nil
				continue
			}
			var ci CardInstance
			if ps.MZone[i] != nil {
				ci = *ps.MZone[i]
			}
			mergeQueriedCard(&ci, qcards[i])
			ps.MZone[i] = &ci
		}
	case protocol.LocationSZone:
		for i := 0; i < 8; i++ {
			if i >= len(qcards) {
				if len(qcards) == 0 {
					ps.SZone[i] = nil
				}
				continue
			}
			if qcards[i].Empty {
				ps.SZone[i] = nil
				continue
			}
			var ci CardInstance
			if ps.SZone[i] != nil {
				ci = *ps.SZone[i]
			}
			mergeQueriedCard(&ci, qcards[i])
			ps.SZone[i] = &ci
		}
	case protocol.LocationHand:
		ps.Hand = mergeList(ps.Hand)
	case protocol.LocationGrave:
		ps.Grave = mergeList(ps.Grave)
	case protocol.LocationRemoved:
		ps.Removed = mergeList(ps.Removed)
	case protocol.LocationExtra:
		ps.Extra = mergeList(ps.Extra)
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
	if q.Flags&protocol.QueryEquipCard != 0 {
		dst.EquipTarget = q.EquipCard
	}
	if (q.Flags & protocol.QueryOverlayCard) != 0 {
		dst.OverlayCount = len(q.Overlays)
		if len(q.Overlays) > 0 {
			dst.Overlays = append([]uint32(nil), q.Overlays...)
		} else {
			dst.Overlays = nil
		}
	}
	if (q.Flags & protocol.QueryStatus) != 0 {
		dst.Status = q.Status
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

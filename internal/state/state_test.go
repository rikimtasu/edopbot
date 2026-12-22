package state

import (
	"encoding/binary"
	"math/rand"
	"testing"

	"edopbot/internal/protocol"
)

func TestEquipmentStateAcrossDialects(t *testing.T) {
	for _, dialect := range []protocol.ProtocolDialect{protocol.DialectEDOPro, protocol.DialectYGOPro} {
		bs := NewBoardState()
		bs.Players[1].SZone[2] = &CardInstance{Code: 19508728}
		before := bs.StateHash()
		body := []byte{1, byte(protocol.LocationSZone), 2, 0, 1, byte(protocol.LocationMZone), 3, 0}
		width := 4
		if dialect == protocol.DialectEDOPro {
			width = 10
			body = make([]byte, 20)
			writeClassicLocCanonical(body, 1, byte(protocol.LocationSZone), 2, 0)
			writeClassicLocCanonical(body[10:], 1, byte(protocol.LocationMZone), 3, 0)
		}
		bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgEquip, Body: body}, dialect)
		want := protocol.LocInfo{Controller: 1, Location: byte(protocol.LocationMZone), Sequence: 3}
		clone := bs.Clone()
		if bs.StateHash() == before || clone.Players[1].SZone[2].EquipTarget != want || bs.StateHash() != clone.StateHash() {
			t.Fatalf("%s: equipment missing from state or hash", dialect)
		}
		bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgUnequip, Body: body[:width]}, dialect)
		if bs.StateHash() != before || clone.Players[1].SZone[2].EquipTarget != want {
			t.Fatalf("%s: unequip did not restore original state or mutated clone", dialect)
		}
	}
}

func TestStateHashTracksTacticalHistory(t *testing.T) {
	newState := func() *BoardState {
		st := NewBoardState()
		st.CurrentChain = []ChainLink{{Code: 123, Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 2, Desc: 456}}
		return st
	}

	cases := []struct {
		name   string
		mutate func(*BoardState)
	}{
		{"per-effect once per turn", func(st *BoardState) { st.ActivatedEffectsThisTurn[(uint64(123)<<32)|456] = 1 }},
		{"special summons this turn", func(st *BoardState) { st.SpecialSummonedThisTurn[123] = 1 }},
		{"resolving chain link", func(st *BoardState) { st.ResolvingChainIndex = 1 }},
		{"negated chain link", func(st *BoardState) { st.CurrentChain[0].Negated = true }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := newState().StateHash()
			st := newState()
			tc.mutate(st)
			if after := st.StateHash(); after == before {
				t.Fatalf("tactical state change kept StateHash at %x", before)
			}
		})
	}
}

func TestStateHashTacticalHistoryIsOrderIndependentAndCloneStable(t *testing.T) {
	left := NewBoardState()
	left.ResolvingChainIndex = 2
	left.CurrentChain = []ChainLink{{Code: 1, Negated: true}, {Code: 2}}
	left.ActivatedEffectsThisTurn[uint64(1)<<32|2] = 1
	left.ActivatedEffectsThisTurn[uint64(3)<<32|4] = 2
	left.SpecialSummonedThisTurn[10] = 1
	left.SpecialSummonedThisTurn[20] = 2

	right := NewBoardState()
	right.ResolvingChainIndex = 2
	right.CurrentChain = []ChainLink{{Code: 1, Negated: true}, {Code: 2}}
	right.SpecialSummonedThisTurn[20] = 2
	right.SpecialSummonedThisTurn[10] = 1
	right.ActivatedEffectsThisTurn[uint64(3)<<32|4] = 2
	right.ActivatedEffectsThisTurn[uint64(1)<<32|2] = 1

	want := left.StateHash()
	if got := right.StateHash(); got != want {
		t.Fatalf("equivalent tactical history hashed differently: %x != %x", got, want)
	}
	if got := left.Clone().StateHash(); got != want {
		t.Fatalf("cloned tactical history changed StateHash: %x != %x", got, want)
	}

	changedCount := left.Clone()
	changedCount.ActivatedEffectsThisTurn[uint64(1)<<32|2]++
	if got := changedCount.StateHash(); got == want {
		t.Fatalf("changing an effect activation count kept StateHash at %x", want)
	}
}

func TestBoardStateMsgTrackingAndDeterminize(t *testing.T) {
	bs := NewBoardState()

	// MSG_START: self=0, lp=8000/8000, deck=40/40, extra=15/15
	startBody := make([]byte, 17)
	startBody[0] = 0
	binary.LittleEndian.PutUint32(startBody[1:5], 8000)
	binary.LittleEndian.PutUint32(startBody[5:9], 8000)
	binary.LittleEndian.PutUint16(startBody[9:11], 40)
	binary.LittleEndian.PutUint16(startBody[11:13], 15)
	binary.LittleEndian.PutUint16(startBody[13:15], 40)
	binary.LittleEndian.PutUint16(startBody[15:17], 15)
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgStart, Body: startBody})

	if bs.Players[0].DeckCount != 40 || len(bs.Players[0].Extra) != 15 {
		t.Fatalf("MSG_START failed: %+v", bs.Players[0])
	}

	// MSG_DRAW: player 0 draws 2 cards
	drawBody := make([]byte, 5+16)
	drawBody[0] = 0
	binary.LittleEndian.PutUint32(drawBody[1:5], 2)
	binary.LittleEndian.PutUint32(drawBody[5:9], 14558127)
	binary.LittleEndian.PutUint32(drawBody[9:13], protocol.PosFaceDown)
	binary.LittleEndian.PutUint32(drawBody[13:17], 32807846)
	binary.LittleEndian.PutUint32(drawBody[17:21], protocol.PosFaceDown)
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgDraw, Body: drawBody})

	if bs.Players[0].DeckCount != 38 || len(bs.Players[0].Hand) != 2 {
		t.Fatalf("MSG_DRAW failed: deck=%d hand=%d", bs.Players[0].DeckCount, len(bs.Players[0].Hand))
	}

	// MSG_MOVE: hand[0] -> MZone[2] face-up attack
	moveBody := make([]byte, 28)
	binary.LittleEndian.PutUint32(moveBody[0:4], 14558127)
	moveBody[4] = 0
	moveBody[5] = uint8(protocol.LocationHand)
	binary.LittleEndian.PutUint32(moveBody[6:10], 0)
	moveBody[14] = 0
	moveBody[15] = uint8(protocol.LocationMZone)
	binary.LittleEndian.PutUint32(moveBody[16:20], 2)
	binary.LittleEndian.PutUint32(moveBody[20:24], protocol.PosFaceUpAttack)
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgMove, Body: moveBody})

	if len(bs.Players[0].Hand) != 1 || bs.Players[0].MZone[2] == nil || bs.Players[0].MZone[2].Code != 14558127 {
		t.Fatalf("MSG_MOVE failed: hand=%d mzone2=%+v", len(bs.Players[0].Hand), bs.Players[0].MZone[2])
	}

	// MSG_DAMAGE: player 1 takes 2000 damage
	dmgBody := make([]byte, 5)
	dmgBody[0] = 1
	binary.LittleEndian.PutUint32(dmgBody[1:5], 2000)
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgDamage, Body: dmgBody})
	if bs.Players[1].LP != 6000 {
		t.Fatalf("expected LP 6000, got %d", bs.Players[1].LP)
	}

	// DeterminizeRemainingDeck removes the 2 seen cards from a 5-card list
	full := []uint32{14558127, 32807846, 12580477, 83764718, 82732705}
	rem := bs.DeterminizeRemainingDeck(0, full, rand.New(rand.NewSource(1)))
	if len(rem) != 3 {
		t.Fatalf("expected 3 remaining deck cards, got %d (%v)", len(rem), rem)
	}
}

func makeHintMsg(hintType, player uint8, data uint64) protocol.RawMsg {
	body := make([]byte, 10)
	body[0] = hintType
	body[1] = player
	binary.LittleEndian.PutUint64(body[2:10], data)
	return protocol.RawMsg{Type: protocol.MsgHint, Body: body}
}

func TestBoardStateMsgHintTracking(t *testing.T) {
	bs := NewBoardState()

	// Player 0 receives HINT_SELECTMSG = HINTMSG_DISCARD (501)
	bs.ApplyMsg(makeHintMsg(protocol.HintSelectMsg, 0, protocol.HintMsgDiscard))
	if bs.LastHintType != protocol.HintSelectMsg {
		t.Fatalf("expected LastHintType=%d, got %d", protocol.HintSelectMsg, bs.LastHintType)
	}
	if bs.LastSelectHint[0] != protocol.HintMsgDiscard || bs.LastSelectHint[1] != 0 {
		t.Fatalf("unexpected LastSelectHint after p0 discard hint: %v", bs.LastSelectHint)
	}

	// Player 1 receives HINT_SELECTMSG = HINTMSG_ATOHAND (506) -> must NOT clobber player 0!
	bs.ApplyMsg(makeHintMsg(protocol.HintSelectMsg, 1, protocol.HintMsgAToHand))
	if bs.LastSelectHint[0] != protocol.HintMsgDiscard || bs.LastSelectHint[1] != protocol.HintMsgAToHand {
		t.Fatalf("opponent hint clobbered player 0 hint: %v", bs.LastSelectHint)
	}

	// Non-select hint (HINT_OPSELECTED) updates LastHintType but preserves LastSelectHint
	bs.ApplyMsg(makeHintMsg(protocol.HintOpSelected, 1, 999))
	if bs.LastHintType != protocol.HintOpSelected {
		t.Fatalf("expected LastHintType=%d, got %d", protocol.HintOpSelected, bs.LastHintType)
	}
	if bs.LastSelectHint[0] != protocol.HintMsgDiscard || bs.LastSelectHint[1] != protocol.HintMsgAToHand {
		t.Fatalf("non-select hint should not overwrite LastSelectHint: %v", bs.LastSelectHint)
	}

	// MSG_NEW_TURN clears hints
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgNewTurn, Body: []byte{1}})
	if bs.LastHintType != 0 || bs.LastSelectHint[0] != 0 || bs.LastSelectHint[1] != 0 {
		t.Fatalf("expected hints cleared on MSG_NEW_TURN, got type=%d hints=%v", bs.LastHintType, bs.LastSelectHint)
	}

	// Reset() clears hints
	bs.ApplyMsg(makeHintMsg(protocol.HintSelectMsg, 0, protocol.HintMsgDestroy))
	bs.Reset()
	if bs.LastHintType != 0 || bs.LastSelectHint[0] != 0 || bs.LastSelectHint[1] != 0 {
		t.Fatalf("expected hints cleared on Reset(), got type=%d hints=%v", bs.LastHintType, bs.LastSelectHint)
	}
}

func TestBoardStateHashChangesOnCardMovement(t *testing.T) {
	bs := NewBoardState()
	bs.Turn = 1
	bs.Phase = protocol.PhaseMain1
	bs.Players[0].DeckCount = 35
	bs.Players[1].DeckCount = 35
	bs.Players[0].Hand = []CardInstance{
		{Code: 1362589, Position: protocol.PosFaceDown},
		{Code: 32807846, Position: protocol.PosFaceDown},
	}

	h0 := bs.StateHash()
	if h0 == 0 {
		t.Fatalf("expected non-zero StateHash")
	}
	if bs.StateHash() != h0 {
		t.Fatalf("expected deterministic StateHash on identical state")
	}

	// Move card from Hand -> MZone[0]
	bs.Players[0].Hand = bs.Players[0].Hand[1:]
	bs.Players[0].MZone[0] = &CardInstance{Code: 1362589, Position: protocol.PosFaceUpAttack}
	h1 := bs.StateHash()
	if h1 == h0 {
		t.Fatalf("expected StateHash to change after Hand -> MZone[0] move")
	}

	// Change monster battle position (ATK -> DEF)
	bs.Players[0].MZone[0].Position = protocol.PosFaceUpDefense
	h2 := bs.StateHash()
	if h2 == h1 {
		t.Fatalf("expected StateHash to change after MZone position change")
	}

	// Shift monster from MZone[0] -> MZone[1]
	bs.Players[0].MZone[1] = bs.Players[0].MZone[0]
	bs.Players[0].MZone[0] = nil
	h3 := bs.StateHash()
	if h3 == h2 {
		t.Fatalf("expected StateHash to change after MZone[0] -> MZone[1] move")
	}

	// Move monster from MZone[1] -> Grave
	bs.Players[0].MZone[1] = nil
	bs.Players[0].Grave = append(bs.Players[0].Grave, CardInstance{Code: 1362589})
	h4 := bs.StateHash()
	if h4 == h3 {
		t.Fatalf("expected StateHash to change after MZone -> Grave move")
	}

	// Move card from Grave -> Removed
	bs.Players[0].Grave = nil
	bs.Players[0].Removed = append(bs.Players[0].Removed, CardInstance{Code: 1362589})
	h5 := bs.StateHash()
	if h5 == h4 {
		t.Fatalf("expected StateHash to change after Grave -> Removed move")
	}

	// Set a Spell/Trap in SZone[0]
	bs.Players[0].SZone[0] = &CardInstance{Code: 32807846, Position: protocol.PosFaceDown}
	h6 := bs.StateHash()
	if h6 == h5 {
		t.Fatalf("expected StateHash to change after SZone placement")
	}

	// Change LP and DeckCount
	bs.Players[1].LP -= 1000
	h7 := bs.StateHash()
	if h7 == h6 {
		t.Fatalf("expected StateHash to change after LP change")
	}
	bs.Players[0].DeckCount--
	h8 := bs.StateHash()
	if h8 == h7 {
		t.Fatalf("expected StateHash to change after DeckCount change")
	}
}

func TestBoardStateAttackedThisTurnTracking(t *testing.T) {
	bs := NewBoardState()
	bs.Turn = 2

	// Build 20-byte MSG_ATTACK body: attacker LocInfo(10B: controller=0, loc=MZone, seq=2) + target LocInfo(10B)
	atkBody := make([]byte, 20)
	atkBody[0] = 0
	atkBody[1] = uint8(protocol.LocationMZone)
	binary.LittleEndian.PutUint32(atkBody[2:6], 2)
	binary.LittleEndian.PutUint32(atkBody[6:10], protocol.PosFaceUpAttack)
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgAttack, Body: atkBody})

	key0 := (uint32(0) << 8) | 2
	if !bs.AttackedThisTurn[key0] {
		t.Fatalf("expected AttackedThisTurn[%#x] == true after MSG_ATTACK", key0)
	}
	if bs.AttackedThisTurn[(uint32(0)<<8)|0] {
		t.Fatalf("unexpected AttackedThisTurn entry for unattacked slot 0")
	}

	// MSG_NEW_TURN clears AttackedThisTurn
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgNewTurn, Body: []byte{1}})
	if len(bs.AttackedThisTurn) != 0 {
		t.Fatalf("expected AttackedThisTurn cleared on MSG_NEW_TURN, got %v", bs.AttackedThisTurn)
	}

	// Player 1 attack recorded then cleared on Reset()
	atkBody[0] = 1
	binary.LittleEndian.PutUint32(atkBody[2:6], 4)
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgAttack, Body: atkBody})
	if !bs.AttackedThisTurn[(uint32(1)<<8)|4] {
		t.Fatalf("expected player 1 seq 4 marked attacked")
	}
	bs.Reset()
	if len(bs.AttackedThisTurn) != 0 {
		t.Fatalf("expected AttackedThisTurn cleared on Reset(), got %v", bs.AttackedThisTurn)
	}
}

func TestTurnCommitmentTrackingAndReset(t *testing.T) {
	bs := NewBoardState()
	bs.SelfPlayer = 0
	bs.OppNormalSummoned = true
	bs.OppExtraSummons = 3
	bs.SelfBoardBreakersUsed = 2
	bs.OpponentInterruptionCount = 4
	bs.SelfActionsThisTurn = 5
	bs.SelfSummonsThisTurn = 7
	bs.ActivatedThisTurn[1234] = 1

	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgNewTurn, Body: []byte{1}})
	if bs.Turn != 1 || bs.OppNormalSummoned || bs.OppExtraSummons != 0 || bs.SelfBoardBreakersUsed != 0 ||
		bs.OpponentInterruptionCount != 0 || bs.SelfActionsThisTurn != 0 || bs.SelfSummonsThisTurn != 0 || len(bs.ActivatedThisTurn) != 0 {
		t.Fatalf("new turn did not reset commitments: %+v", bs)
	}

	// MSG_SUMMONING and MSG_SPSUMMONING carry the controller byte after the card code.
	normalSummoning := make([]byte, 14)
	normalSummoning[4] = 1
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgSummoning, Body: normalSummoning})
	specialSummoning := make([]byte, 14)
	specialSummoning[4] = 1
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgSpSummoning, Body: specialSummoning})
	if !bs.OppNormalSummoned || bs.OppExtraSummons != 1 || bs.OpponentInterruptionCount != 2 || bs.SelfSummonsThisTurn != 2 {
		t.Fatalf("summons were not tracked: normal=%v extra=%d interruptions=%d self=%d", bs.OppNormalSummoned, bs.OppExtraSummons, bs.OpponentInterruptionCount, bs.SelfSummonsThisTurn)
	}

	bs.RecordAction([]byte{1, 2, 3})
	if bs.SelfActionsThisTurn != 1 {
		t.Fatalf("RecordAction should count self actions this turn, got %d", bs.SelfActionsThisTurn)
	}

	bs.Reset()
	if bs.OppNormalSummoned || bs.OppExtraSummons != 0 || bs.SelfBoardBreakersUsed != 0 || bs.OpponentInterruptionCount != 0 ||
		bs.SelfActionsThisTurn != 0 || bs.SelfSummonsThisTurn != 0 || len(bs.ActivatedThisTurn) != 0 {
		t.Fatalf("Reset did not clear turn commitments: %+v", bs)
	}
}

func TestOpponentKnownHandTracking(t *testing.T) {
	bs := NewBoardState()
	bs.SelfPlayer = 0

	makeMove := func(code uint32, prevLoc uint8, prevSeq uint32, currLoc uint8, currSeq uint32) []byte {
		body := make([]byte, 28)
		binary.LittleEndian.PutUint32(body[:4], code)
		body[4] = 1
		body[5] = prevLoc
		binary.LittleEndian.PutUint32(body[6:10], prevSeq)
		body[14] = 1
		body[15] = currLoc
		binary.LittleEndian.PutUint32(body[16:20], currSeq)
		return body
	}

	// A revealed move into the opponent hand becomes a known copy, and leaving that hand removes it.
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgMove, Body: makeMove(123456, uint8(protocol.LocationDeck), 0, uint8(protocol.LocationHand), 0)})
	if len(bs.OppKnownHand[1]) != 1 || bs.OppKnownHand[1][0] != 123456 {
		t.Fatalf("known draw was not recorded: %v", bs.OppKnownHand[1])
	}
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgMove, Body: makeMove(123456, uint8(protocol.LocationHand), 0, uint8(protocol.LocationGrave), 0)})
	if len(bs.OppKnownHand[1]) != 0 {
		t.Fatalf("known card leaving hand was not removed: %v", bs.OppKnownHand[1])
	}

	// MSG_CONFIRM_CARDS records revealed hand copies and caps the multiset at current hand size.
	bs.Players[1].Hand = []CardInstance{{}, {}}
	confirm := make([]byte, 5+3*10)
	confirm[0] = 0
	binary.LittleEndian.PutUint32(confirm[1:5], 3)
	for i, code := range []uint32{7001, 7002, 7003} {
		off := 5 + i*10
		binary.LittleEndian.PutUint32(confirm[off:off+4], code)
		confirm[off+4] = 1
		confirm[off+5] = uint8(protocol.LocationHand)
	}
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgConfirmCards, Body: confirm})
	if got := bs.OppKnownHand[1]; len(got) != 2 || got[0] != 7002 || got[1] != 7003 {
		t.Fatalf("confirmed hand cards were not capped correctly: %v", got)
	}

	// MSG_SHUFFLE_HAND with all-zero codes (normal hidden opponent shuffle) preserves known cards and clamps to count.
	bs.Players[1].Hand = []CardInstance{{}, {}}
	hiddenShuffle := make([]byte, 1+4+4*2)
	hiddenShuffle[0] = 1
	binary.LittleEndian.PutUint32(hiddenShuffle[1:5], 2)
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgShuffleHand, Body: hiddenShuffle})
	if got := bs.OppKnownHand[1]; len(got) != 2 || got[0] != 7002 || got[1] != 7003 {
		t.Fatalf("hidden all-zero MSG_SHUFFLE_HAND cleared known hand: %v", got)
	}
	// Clamping when hand count shrinks on an all-zero shuffle.
	hiddenShuffle1 := make([]byte, 1+4+4*1)
	hiddenShuffle1[0] = 1
	binary.LittleEndian.PutUint32(hiddenShuffle1[1:5], 1)
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgShuffleHand, Body: hiddenShuffle1})
	if got := bs.OppKnownHand[1]; len(got) != 1 || got[0] != 7003 {
		t.Fatalf("hidden MSG_SHUFFLE_HAND did not clamp known hand to count=1: %v", got)
	}

	// MSG_SHUFFLE_HAND replaces known codes when revealed non-zero codes are sent.
	shuffle := make([]byte, 1+4+4*3)
	shuffle[0] = 1
	binary.LittleEndian.PutUint32(shuffle[1:5], 3)
	for i, code := range []uint32{8001, 8002, 8003} {
		binary.LittleEndian.PutUint32(shuffle[5+i*4:9+i*4], code)
	}
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgShuffleHand, Body: shuffle})
	if got := bs.OppKnownHand[1]; len(got) != 2 || got[0] != 8002 || got[1] != 8003 {
		t.Fatalf("shuffled hand did not replace known codes within hand size: %v", got)
	}
	bs.Reset()
	if len(bs.OppKnownHand[0]) != 0 || len(bs.OppKnownHand[1]) != 0 {
		t.Fatalf("Reset left known hand cards: %v", bs.OppKnownHand)
	}
}

func TestClassicYGOProMessageStateSync(t *testing.T) {
	bs := NewBoardState()
	start := make([]byte, 18)
	start[0], start[1] = 0, 5
	binary.LittleEndian.PutUint32(start[2:6], 8000)
	binary.LittleEndian.PutUint32(start[6:10], 8000)
	binary.LittleEndian.PutUint16(start[10:12], 40)
	binary.LittleEndian.PutUint16(start[12:14], 15)
	binary.LittleEndian.PutUint16(start[14:16], 35)
	binary.LittleEndian.PutUint16(start[16:18], 10)
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgStart, Body: start}, protocol.DialectYGOPro)
	if bs.SelfPlayer != 0 || bs.Players[0].LP != 8000 || bs.Players[1].DeckCount != 35 || len(bs.Players[0].Extra) != 15 {
		t.Fatalf("classic MSG_START not applied: self=%d players=%+v", bs.SelfPlayer, bs.Players)
	}
	deckToHand := make([]byte, 0, 16)
	deckToHand = binary.LittleEndian.AppendUint32(deckToHand, 9001)
	deckToHand = append(deckToHand, 0, uint8(protocol.LocationDeck), 0, uint8(protocol.PosFaceDownDefense))
	deckToHand = append(deckToHand, 0, uint8(protocol.LocationHand), 0, 0)
	deckToHand = binary.LittleEndian.AppendUint32(deckToHand, 0)
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgMove, Body: deckToHand}, protocol.DialectYGOPro)
	if bs.Players[0].DeckCount != 39 || len(bs.Players[0].Hand) != 1 || bs.Players[0].Hand[0].Code != 9001 {
		t.Fatalf("classic deck-to-hand move state mismatch: deck=%d hand=%+v", bs.Players[0].DeckCount, bs.Players[0].Hand)
	}

	draw := []byte{1, 1}
	draw = binary.LittleEndian.AppendUint32(draw, 7777)
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgDraw, Body: draw}, protocol.DialectYGOPro)
	if len(bs.Players[1].Hand) != 1 || bs.Players[1].Hand[0].Code != 7777 || bs.Players[1].DeckCount != 34 {
		t.Fatalf("classic MSG_DRAW not applied: opponent=%+v", bs.Players[1])
	}
	if len(bs.OppKnownHand[1]) != 1 || bs.OppKnownHand[1][0] != 7777 {
		t.Fatalf("classic revealed draw missing from known hand: %v", bs.OppKnownHand[1])
	}

	move := make([]byte, 16)
	binary.LittleEndian.PutUint32(move[:4], 7777)
	move[4], move[5], move[6], move[7] = 1, uint8(protocol.LocationHand), 0, 0
	move[8], move[9], move[10], move[11] = 1, uint8(protocol.LocationMZone), 0, uint8(protocol.PosFaceUpAttack)
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgMove, Body: move}, protocol.DialectYGOPro)
	if len(bs.Players[1].Hand) != 0 || bs.Players[1].MZone[0] == nil || bs.Players[1].MZone[0].Code != 7777 || len(bs.OppKnownHand[1]) != 0 {
		t.Fatalf("classic MSG_MOVE or known-hand removal failed: opponent=%+v known=%v", bs.Players[1], bs.OppKnownHand[1])
	}

	// Classic query blocks are [u32 total card length][u32 flags][field values...].
	queryData := make([]byte, 0, 32)
	flags := protocol.QueryCode | protocol.QueryPosition | protocol.QueryType | protocol.QueryAttack | protocol.QueryDefense | protocol.QueryIsPublic
	queryData = binary.LittleEndian.AppendUint32(queryData, flags)
	queryData = binary.LittleEndian.AppendUint32(queryData, 8888)
	queryData = binary.LittleEndian.AppendUint32(queryData, 1<<24|uint32(protocol.LocationMZone)<<8|uint32(protocol.PosFaceUpAttack)<<24)
	queryData = binary.LittleEndian.AppendUint32(queryData, protocol.TypeMonster|protocol.TypeEffect)
	queryData = binary.LittleEndian.AppendUint32(queryData, 2800)
	queryData = binary.LittleEndian.AppendUint32(queryData, 2000)
	queryData = binary.LittleEndian.AppendUint32(queryData, 1)
	queryBlock := binary.LittleEndian.AppendUint32(nil, uint32(4+len(queryData)))
	queryBlock = append(queryBlock, queryData...)
	update := append([]byte{1, uint8(protocol.LocationMZone)}, queryBlock...)
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgUpdateData, Body: update}, protocol.DialectYGOPro)
	card := bs.Players[1].MZone[0]
	if card == nil || card.Code != 8888 || card.Attack != 2800 || card.Defense != 2000 || card.Position != protocol.PosFaceUpAttack || !card.Public {
		t.Fatalf("classic MSG_UPDATE_DATA query not applied: %+v", card)
	}

	// Classic RefreshMzone delta with LEN_HEADER (8B, flags=0) must preserve existing card data.
	deltaNoChange := append(binary.LittleEndian.AppendUint32(nil, 8), binary.LittleEndian.AppendUint32(nil, 0)...)
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgUpdateData, Body: append([]byte{1, uint8(protocol.LocationMZone)}, deltaNoChange...)}, protocol.DialectYGOPro)
	if bs.Players[1].MZone[0] == nil || bs.Players[1].MZone[0].Code != 8888 || bs.Players[1].MZone[0].Attack != 2800 {
		t.Fatalf("classic zero-flag delta wiped MZone card: %+v", bs.Players[1].MZone[0])
	}

	// Classic MSG_UPDATE_CARD updates a single card's ATK without wiping other fields.
	atkDelta := binary.LittleEndian.AppendUint32(nil, protocol.QueryAttack)
	atkDelta = binary.LittleEndian.AppendUint32(atkDelta, 3200)
	atkBlock := append(binary.LittleEndian.AppendUint32(nil, uint32(4+len(atkDelta))), atkDelta...)
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgUpdateCard, Body: append([]byte{1, uint8(protocol.LocationMZone), 0}, atkBlock...)}, protocol.DialectYGOPro)
	if bs.Players[1].MZone[0] == nil || bs.Players[1].MZone[0].Code != 8888 || bs.Players[1].MZone[0].Attack != 3200 {
		t.Fatalf("classic MSG_UPDATE_CARD failed: %+v", bs.Players[1].MZone[0])
	}

	// Classic MSG_SET + MSG_POS_CHANGE + MSG_HINT
	setBody := binary.LittleEndian.AppendUint32(nil, 4444)
	setBody = append(setBody, 0, uint8(protocol.LocationSZone), 2, uint8(protocol.PosFaceDown))
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgSet, Body: setBody}, protocol.DialectYGOPro)
	if bs.Players[0].SZone[2] == nil || bs.Players[0].SZone[2].Code != 4444 || bs.Players[0].SZone[2].Public {
		t.Fatalf("classic MSG_SET failed: %+v", bs.Players[0].SZone[2])
	}
	hintBody := append([]byte{protocol.HintSelectMsg, 0}, binary.LittleEndian.AppendUint32(nil, uint32(protocol.HintMsgDestroy))...)
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgHint, Body: hintBody}, protocol.DialectYGOPro)
	if bs.LastHintType != protocol.HintSelectMsg || bs.LastSelectHint[0] != protocol.HintMsgDestroy {
		t.Fatalf("classic MSG_HINT failed: type=%d select=%d", bs.LastHintType, bs.LastSelectHint[0])
	}

	chain := make([]byte, 0, 16)
	chain = binary.LittleEndian.AppendUint32(chain, 8888)
	chain = append(chain, 1, uint8(protocol.LocationMZone), 0, 0, 1, uint8(protocol.LocationMZone), 0)
	chain = binary.LittleEndian.AppendUint32(chain, 0x12345678)
	chain = append(chain, 1) // chain count
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgChaining, Body: chain}, protocol.DialectYGOPro)
	if len(bs.CurrentChain) != 1 || bs.CurrentChain[0].Code != 8888 || bs.CurrentChain[0].Controller != 1 || bs.CurrentChain[0].Location != uint8(protocol.LocationMZone) || bs.CurrentChain[0].Sequence != 0 || bs.CurrentChain[0].Desc != 0x12345678 {
		t.Fatalf("classic MSG_CHAINING not applied: %+v", bs.CurrentChain)
	}
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgChainSolved}, protocol.DialectYGOPro)
	if len(bs.CurrentChain) != 0 {
		t.Fatalf("classic MSG_CHAIN_SOLVED did not pop chain: %+v", bs.CurrentChain)
	}

	// Classic draw: player u8, count u8, u32 codes with 0x80000000 marking face-up.
	draw2 := []byte{1, 2}
	draw2 = binary.LittleEndian.AppendUint32(draw2, 0x80000000|5555)
	draw2 = binary.LittleEndian.AppendUint32(draw2, 6666)
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgDraw, Body: draw2}, protocol.DialectYGOPro)
	if len(bs.Players[1].Hand) != 2 || bs.Players[1].Hand[0].Code != 5555 || bs.Players[1].Hand[0].Position != protocol.PosFaceUpAttack || bs.Players[1].Hand[1].Code != 6666 {
		t.Fatalf("classic face-up draw mismatch: %+v", bs.Players[1].Hand)
	}
	if len(bs.OppKnownHand[1]) != 2 {
		t.Fatalf("classic draw known hand=%v, want two cards", bs.OppKnownHand[1])
	}

	// MSG_CONFIRM_CARDS classic header has viewer, skip-panel, count bytes.
	bs.clearOppKnownHand(1)
	confirm := []byte{0, 0, 1}
	confirm = binary.LittleEndian.AppendUint32(confirm, 5555)
	confirm = append(confirm, 1, uint8(protocol.LocationHand), 0)
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgConfirmCards, Body: confirm}, protocol.DialectYGOPro)
	if len(bs.OppKnownHand[1]) != 1 || bs.OppKnownHand[1][0] != 5555 {
		t.Fatalf("classic MSG_CONFIRM_CARDS (3B header) known hand=%v, want [5555]", bs.OppKnownHand[1])
	}
	// Older classic MSG_CONFIRM_CARDS (2B header: viewer, count) must also decode cleanly.
	bs.clearOppKnownHand(1)
	confirm2 := []byte{0, 1}
	confirm2 = binary.LittleEndian.AppendUint32(confirm2, 6666)
	confirm2 = append(confirm2, 1, uint8(protocol.LocationHand), 1)
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgConfirmCards, Body: confirm2}, protocol.DialectYGOPro)
	if len(bs.OppKnownHand[1]) != 1 || bs.OppKnownHand[1][0] != 6666 {
		t.Fatalf("classic MSG_CONFIRM_CARDS (2B header) known hand=%v, want [6666]", bs.OppKnownHand[1])
	}

	// MSG_SHUFFLE_HAND classic count is u8 and reveals the new order.
	shuffle := []byte{1, 2}
	shuffle = binary.LittleEndian.AppendUint32(shuffle, 6666)
	shuffle = binary.LittleEndian.AppendUint32(shuffle, 5555)
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgShuffleHand, Body: shuffle}, protocol.DialectYGOPro)
	if len(bs.OppKnownHand[1]) != 2 || bs.OppKnownHand[1][0] != 6666 || bs.OppKnownHand[1][1] != 5555 {
		t.Fatalf("classic MSG_SHUFFLE_HAND known hand=%v, want [6666 5555]", bs.OppKnownHand[1])
	}

	// An empty classic query buffer is valid and clears the location.
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgUpdateData, Body: []byte{1, uint8(protocol.LocationHand)}}, protocol.DialectYGOPro)
	if len(bs.Players[1].Hand) != 0 || len(bs.OppKnownHand[1]) != 0 {
		t.Fatalf("empty classic MSG_UPDATE_DATA did not clear hand: hand=%+v known=%v", bs.Players[1].Hand, bs.OppKnownHand[1])
	}

	attack := []byte{1, uint8(protocol.LocationMZone), 0, 0, 0, 0, 0, 0}
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgAttack, Body: attack}, protocol.DialectYGOPro)
	if !bs.AttackedThisTurn[(uint32(1)<<8)|0] {
		t.Fatalf("classic MSG_ATTACK did not mark attacker sequence: %v", bs.AttackedThisTurn)
	}

	damage := append([]byte{1}, binary.LittleEndian.AppendUint32(nil, 500)...)
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgDamage, Body: damage}, protocol.DialectYGOPro)
	if bs.Players[1].LP != 7500 {
		t.Fatalf("classic MSG_DAMAGE LP=%d, want 7500", bs.Players[1].LP)
	}
	recover := append([]byte{1}, binary.LittleEndian.AppendUint32(nil, 100)...)
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgRecover, Body: recover}, protocol.DialectYGOPro)
	if bs.Players[1].LP != 7600 {
		t.Fatalf("classic MSG_RECOVER LP=%d, want 7600", bs.Players[1].LP)
	}
	lpUpdate := append([]byte{0}, binary.LittleEndian.AppendUint32(nil, 6500)...)
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgLPUpdate, Body: lpUpdate}, protocol.DialectYGOPro)
	if bs.Players[0].LP != 6500 {
		t.Fatalf("classic MSG_LPUPDATE LP=%d, want 6500", bs.Players[0].LP)
	}
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgNewTurn, Body: []byte{1}}, protocol.DialectYGOPro)
	if bs.Turn != 1 || bs.TurnPlayer != 1 || len(bs.AttackedThisTurn) != 0 {
		t.Fatalf("classic MSG_NEW_TURN was not applied: turn=%d player=%d attacks=%v", bs.Turn, bs.TurnPlayer, bs.AttackedThisTurn)
	}
	bs.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgWin, Body: []byte{1, 3}}, protocol.DialectYGOPro)
	if bs.Winner != 1 || bs.WinReason != 3 {
		t.Fatalf("classic MSG_WIN was not applied: winner=%d reason=%d", bs.Winner, bs.WinReason)
	}
}

func TestActiveAttackerSeqAndHintCardCodePreservation(t *testing.T) {
	bs := NewBoardState()
	if bs.ActiveAttackerSeq != -1 {
		t.Fatalf("expected initial ActiveAttackerSeq=-1, got %d", bs.ActiveAttackerSeq)
	}
	// RecordPromptAction captures attacking monster sequence from SelectBattleCmdPrompt.
	bp := &protocol.SelectBattleCmdPrompt{
		PlayerID: 0,
		Attackables: []protocol.AttackableCard{
			{Code: 1001, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 2},
		},
	}
	bs.RecordPromptAction(bp, protocol.EncodeCmdResponse(1, 0))
	if bs.ActiveAttackerSeq != 2 {
		t.Fatalf("expected ActiveAttackerSeq=2 after battle attack action, got %d", bs.ActiveAttackerSeq)
	}
	// MsgNewPhase resets ActiveAttackerSeq.
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgNewPhase, Body: binary.LittleEndian.AppendUint16(nil, protocol.PhaseMain2)})
	if bs.ActiveAttackerSeq != -1 {
		t.Fatalf("expected ActiveAttackerSeq=-1 on MSG_NEW_PHASE, got %d", bs.ActiveAttackerSeq)
	}
	// MsgAttack updates ActiveAttackerSeq; MsgNewTurn resets it.
	atk := make([]byte, 20)
	atk[0], atk[1] = 0, uint8(protocol.LocationMZone)
	binary.LittleEndian.PutUint32(atk[2:6], 4)
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgAttack, Body: atk})
	if bs.ActiveAttackerSeq != 4 {
		t.Fatalf("expected ActiveAttackerSeq=4 on MSG_ATTACK, got %d", bs.ActiveAttackerSeq)
	}
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgNewTurn, Body: []byte{1}})
	if bs.ActiveAttackerSeq != -1 {
		t.Fatalf("expected ActiveAttackerSeq=-1 on MSG_NEW_TURN, got %d", bs.ActiveAttackerSeq)
	}

	// HintSelectMsg must NOT overwrite LastHintCardCode set by HintCard / SpSummoning.
	spBody := make([]byte, 14)
	binary.LittleEndian.PutUint32(spBody[0:4], 6011)
	spBody[4] = 0
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgSpSummoning, Body: spBody})
	if bs.LastHintCardCode != 6011 {
		t.Fatalf("expected LastHintCardCode=6011 after MSG_SPSUMMONING, got %d", bs.LastHintCardCode)
	}
	selHint := make([]byte, 10)
	selHint[0] = protocol.HintSelectMsg
	selHint[1] = 0
	binary.LittleEndian.PutUint64(selHint[2:10], 500)
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgHint, Body: selHint})
	if bs.LastSelectHint[0] != 500 || bs.LastHintCardCode != 6011 {
		t.Fatalf("HintSelectMsg clobbered LastHintCardCode: select=%d code=%d", bs.LastSelectHint[0], bs.LastHintCardCode)
	}
}

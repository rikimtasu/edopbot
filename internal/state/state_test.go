package state

import (
	"encoding/binary"
	"math/rand"
	"testing"

	"edopbot/internal/protocol"
)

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
	bs.ActivatedThisTurn[1234] = 1

	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgNewTurn, Body: []byte{1}})
	if bs.Turn != 1 || bs.OppNormalSummoned || bs.OppExtraSummons != 0 || bs.SelfBoardBreakersUsed != 0 ||
		bs.OpponentInterruptionCount != 0 || bs.SelfActionsThisTurn != 0 || len(bs.ActivatedThisTurn) != 0 {
		t.Fatalf("new turn did not reset commitments: %+v", bs)
	}

	// MSG_SUMMONING and MSG_SPSUMMONING carry the controller byte after the card code.
	normalSummoning := make([]byte, 14)
	normalSummoning[4] = 1
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgSummoning, Body: normalSummoning})
	specialSummoning := make([]byte, 14)
	specialSummoning[4] = 1
	bs.ApplyMsg(protocol.RawMsg{Type: protocol.MsgSpSummoning, Body: specialSummoning})
	if !bs.OppNormalSummoned || bs.OppExtraSummons != 1 || bs.OpponentInterruptionCount != 2 {
		t.Fatalf("opponent summons were not tracked: normal=%v extra=%d interruptions=%d", bs.OppNormalSummoned, bs.OppExtraSummons, bs.OpponentInterruptionCount)
	}

	bs.RecordAction([]byte{1, 2, 3})
	if bs.SelfActionsThisTurn != 1 {
		t.Fatalf("RecordAction should count self actions this turn, got %d", bs.SelfActionsThisTurn)
	}

	bs.Reset()
	if bs.OppNormalSummoned || bs.OppExtraSummons != 0 || bs.SelfBoardBreakersUsed != 0 || bs.OpponentInterruptionCount != 0 ||
		bs.SelfActionsThisTurn != 0 || len(bs.ActivatedThisTurn) != 0 {
		t.Fatalf("Reset did not clear turn commitments: %+v", bs)
	}
}

package search

import (
	"encoding/binary"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func encodeSelectSingle(idx uint32) []byte {
	b := make([]byte, 12)
	binary.LittleEndian.PutUint32(b[0:4], 0)
	binary.LittleEndian.PutUint32(b[4:8], 1)
	binary.LittleEndian.PutUint32(b[8:12], idx)
	return b
}

func TestZeroSelfHarmTargetingUnicornBLSAndBaronne(t *testing.T) {
	const (
		unicorn uint32 = 38342335
		bls     uint32 = 72989439
		baronne uint32 = 84815190
		oppMon  uint32 = 55550001
	)

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			unicorn: {
				ID: unicorn, Name: "Knightmare Unicorn",
				Type:     protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
				ATK:      2200,
				Desc:     "If this card is Link Summoned: You can discard 1 card, then target 1 card on the field; shuffle it into the Deck, then, if this card was co-linked when this effect was activated, you can draw 1 card.",
				RoleMask: carddb.RoleQuickDisruption | carddb.RoleBoardBreaker,
			},
			bls: {
				ID: bls, Name: "Black Luster Soldier - Envoy of the Beginning",
				Type:     protocol.TypeMonster | protocol.TypeEffect,
				ATK:      3000,
				Desc:     "Once per turn, you can activate 1 of these effects. ● Target 1 monster on the field; banish it. This card cannot attack the turn this effect is activated.",
				RoleMask: carddb.RoleBossPayoff | carddb.RoleBoardBreaker,
			},
			baronne: {
				ID: baronne, Name: "Baronne de Fleur",
				Type:     protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
				ATK:      3000,
				Desc:     "Once per turn: You can target 1 card on the field; destroy it.",
				RoleMask: carddb.RoleOmniNegate | carddb.RoleBossPayoff,
			},
			oppMon: {
				ID: oppMon, Name: "Opponent Boss",
				Type: protocol.TypeMonster | protocol.TypeEffect,
				ATK:  2500,
			},
		},
	}

	// 1. Knightmare Unicorn on empty opponent board: SelectEffectYN must decline (No > Yes).
	stEmpty := state.NewBoardState()
	stEmpty.Turn = 1
	stEmpty.TurnPlayer = 0
	stEmpty.SelfPlayer = 0
	stEmpty.Phase = protocol.PhaseMain1
	stEmpty.Players[0].MZone[5] = &state.CardInstance{Code: unicorn, Attack: 2200, Position: protocol.PosFaceUpAttack}
	ynPr := &protocol.SelectEffectYNPrompt{PlayerID: 0, Code: unicorn}
	yesScore := ScorePromptAction(ynPr, protocol.EncodeI32Response(1), stEmpty, lookup)
	noScore := ScorePromptAction(ynPr, protocol.EncodeI32Response(0), stEmpty, lookup)
	if yesScore >= noScore {
		t.Fatalf("expected Knightmare Unicorn to decline on empty opponent board (yes=%.2f >= no=%.2f)", yesScore, noScore)
	}

	// 2. Knightmare Unicorn resolving with HINTMSG_TARGET and both own Unicorn + opponent monster:
	// must strongly prefer opponent monster over spinning itself.
	stUnicornTarget := stEmpty.Clone()
	stUnicornTarget.Players[1].MZone[0] = &state.CardInstance{Code: oppMon, Attack: 2500, Position: protocol.PosFaceUpAttack}
	stUnicornTarget.CurrentChain = []state.ChainLink{{Code: unicorn, Controller: 0, Location: uint8(protocol.LocationMZone)}}
	stUnicornTarget.LastSelectHint[0] = protocol.HintMsgTarget
	selPr := &protocol.SelectCardPrompt{
		PlayerID:   0,
		Cancelable: true,
		Min:        1,
		Max:        1,
		Cards: []protocol.SelectCardItem{
			{Code: unicorn, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 5}},
			{Code: oppMon, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 0}},
		},
	}
	scSelf := ScorePromptAction(selPr, encodeSelectSingle(0), stUnicornTarget, lookup)
	scOpp := ScorePromptAction(selPr, encodeSelectSingle(1), stUnicornTarget, lookup)
	if scOpp <= scSelf+10.0 {
		t.Fatalf("expected Unicorn to strongly prefer opponent target over self (opp=%.2f, self=%.2f)", scOpp, scSelf)
	}

	// 3. Cancelable SelectCardPrompt when ONLY own Unicorn is targetable: must Cancel instead of spinning itself!
	selOwnOnly := &protocol.SelectCardPrompt{
		PlayerID:   0,
		Cancelable: true,
		Min:        1,
		Max:        1,
		Cards: []protocol.SelectCardItem{
			{Code: unicorn, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 5}},
		},
	}
	scSpinSelf := ScorePromptAction(selOwnOnly, encodeSelectSingle(0), stUnicornTarget, lookup)
	scCancel := ScorePromptAction(selOwnOnly, protocol.EncodeI32Response(-1), stUnicornTarget, lookup)
	if scSpinSelf >= scCancel {
		t.Fatalf("expected cancelable Unicorn prompt to CANCEL instead of spinning itself (self=%.2f >= cancel=%.2f)", scSpinSelf, scCancel)
	}

	// 4. BLS Envoy of the Beginning on empty opponent board: must NOT banish itself under HINTMSG_REMOVE or HINTMSG_TARGET.
	stBLS := state.NewBoardState()
	stBLS.Turn = 2
	stBLS.TurnPlayer = 0
	stBLS.SelfPlayer = 0
	stBLS.Phase = protocol.PhaseMain1
	stBLS.Players[0].MZone[0] = &state.CardInstance{Code: bls, Attack: 3000, Position: protocol.PosFaceUpAttack}
	stBLS.CurrentChain = []state.ChainLink{{Code: bls, Controller: 0, Location: uint8(protocol.LocationMZone)}}
	stBLS.LastSelectHint[0] = protocol.HintMsgRemove
	selBLS := &protocol.SelectCardPrompt{
		PlayerID:   0,
		Cancelable: true,
		Min:        1,
		Max:        1,
		Cards: []protocol.SelectCardItem{
			{Code: bls, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}},
		},
	}
	scBLSSelf := ScorePromptAction(selBLS, encodeSelectSingle(0), stBLS, lookup)
	scBLSCancel := ScorePromptAction(selBLS, protocol.EncodeI32Response(-1), stBLS, lookup)
	if scBLSSelf >= scBLSCancel {
		t.Fatalf("expected BLS banish prompt to CANCEL instead of banishing itself (self=%.2f >= cancel=%.2f)", scBLSSelf, scBLSCancel)
	}

	// 5. BLS SelectEffectYN / empty board guard.
	if !isEmptyBoardFieldDestructOrNegate(lookup.Get(bls), 0, lookup) {
		t.Fatalf("expected isEmptyBoardFieldDestructOrNegate to detect BLS single-target field banish")
	}
	if !isEmptyBoardFieldDestructOrNegate(lookup.Get(baronne), 0, lookup) {
		t.Fatalf("expected isEmptyBoardFieldDestructOrNegate to detect Baronne single-target field destroy")
	}
}

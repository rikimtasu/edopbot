package search

import (
	"bytes"
	"context"
	"testing"

	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// Exercise the same engine and binary responses used by the TCP runner.
func expectTactic(t *testing.T, st *state.BoardState, p protocol.Prompt, want []byte) {
	t.Helper()
	engine := NewEngine(nil, &CardLookup{}, Config{})
	got, err := engine.ChooseAction(context.Background(), st, p, nil, nil, nil)
	if err != nil || !bytes.Equal(got.Response, want) || got.Simulations != 0 {
		t.Fatalf("%T: got %x, want %x, error %v", p, got.Response, want, err)
	}
}

func TestControlSummonAndBreakingOrder(t *testing.T) {
	s := state.NewBoardState()
	s.Turn, s.Phase = 2, protocol.PhaseMain1
	q := &protocol.SelectIdleCmdPrompt{
		Summonable:   []protocol.IdleCard{{Code: thunderKing}},
		Activatables: []protocol.ActivatableCard{{Code: potOfDuality}, {Code: lightningStorm}, {Code: raigeki}},
		CanBP:        true, CanEP: true,
	}
	// Neither mass removal spell has a target. Search before Rai-Oh locks it out.
	expectTactic(t, s, q, protocol.EncodeCmdResponse(5, 0))
	s.Players[1].MZone[0] = &state.CardInstance{Attack: 3000, Position: protocol.PosFaceUpAttack}
	s.Players[1].SZone[0] = &state.CardInstance{Position: protocol.PosFaceDownDefense}
	expectTactic(t, s, q, protocol.EncodeCmdResponse(5, 1))
	// Keep Raigeki for monsters and spend Lightning Storm on backrow.
	s.Players[0].Hand = []state.CardInstance{{Code: raigeki}}
	for _, shift := range []uint{4, 20} {
		base := uint64(lightningStorm) << shift
		expectTactic(t, s, &protocol.SelectOptionPrompt{Options: []uint64{base, base + 1}}, protocol.EncodeI32Response(1))
	}
	s.Players[0].Hand = []state.CardInstance{{Code: evenlyMatched}}
	s.Players[1].MZone[1] = &state.CardInstance{Attack: 2500, Position: protocol.PosFaceUpAttack}
	expectTactic(t, s, q, protocol.EncodeCmdResponse(6, 0))
	s.Phase = protocol.PhaseBattle
	ch := &protocol.SelectChainPrompt{Chains: []protocol.ChainItem{{Code: evenlyMatched, Loc: protocol.LocInfo{Location: byte(protocol.LocationHand)}}}}
	expectTactic(t, s, ch, protocol.EncodeI32Response(0))
	s.Players[1].MZone[0], s.Players[1].MZone[1] = nil, nil
	expectTactic(t, s, ch, protocol.EncodeI32Response(-1))
}

func TestSolemnRespectsChainOwnership(t *testing.T) {
	s := state.NewBoardState()
	s.TurnPlayer = 1
	q := &protocol.SelectChainPrompt{Chains: []protocol.ChainItem{{Code: solemnJudgment}, {Code: solemnStrike}}}
	// Negating an inherent summon is legal without an existing chain.
	expectTactic(t, s, q, protocol.EncodeI32Response(1))
	s.CurrentChain = []state.ChainLink{{Controller: 0, Code: raigeki}}
	expectTactic(t, s, q, protocol.EncodeI32Response(-1))
}

func TestEquipSelectionAndDamage(t *testing.T) {
	s := state.NewBoardState()
	s.Turn = 2
	s.Players[0].MZone[2] = &state.CardInstance{Code: fossilDyna, Attack: 1200, Position: protocol.PosFaceUpAttack}
	s.Players[1].MZone[0] = &state.CardInstance{Code: 100, Attack: 3200, Defense: 3500, Position: protocol.PosFaceUpAttack}
	target := protocol.LocInfo{Location: byte(protocol.LocationMZone), Sequence: 2}
	opp := protocol.LocInfo{Controller: 1, Location: byte(protocol.LocationMZone)}
	s.LastHintCardCode = moonMirrorShield
	s.LastSelectHint[0] = protocol.HintMsgEquip
	q := &protocol.SelectCardPrompt{Min: 1, Max: 1, Cards: []protocol.SelectCardItem{{Loc: opp}, {Code: fossilDyna, Loc: target}}}
	expectTactic(t, s, q, protocol.EncodeCardListResponse([]uint32{1}))
	s.Players[0].SZone[1] = &state.CardInstance{Code: moonMirrorShield, Position: protocol.PosFaceUpAttack, EquipTarget: target}
	s.Players[1].LP = 400
	bp := &protocol.SelectBattleCmdPrompt{Attackables: []protocol.AttackableCard{{Sequence: 2, Location: byte(protocol.LocationMZone)}}, CanM2: true}
	plan := SolveBattlePhase(s, 0, bp, nil)
	if !plan.Lethal || len(plan.Attacks) != 1 || !plan.Attacks[0].DestroyedDefender || plan.Damage != 400 || !hasClearBoardLethal(s, 0, nil) {
		t.Fatalf("expected 3600 vs 3200 with Shield, got %+v", plan)
	}
	s.Players[1].MZone[0] = nil
	bp.Attackables[0].DirectAttackable = true
	s.Players[1].LP = 1600
	if plan = SolveBattlePhase(s, 0, bp, nil); plan.Lethal || plan.Damage != 1200 {
		t.Fatalf("Shield must not boost direct attacks: %+v", plan)
	}
	s.Players[0].SZone[1].Code = powerOfGuardians
	if plan = SolveBattlePhase(s, 0, bp, nil); !plan.Lethal || plan.Damage != 1700 {
		t.Fatalf("missing declaration counter: %+v", plan)
	}
}

func TestAvoidAttackIntoOpponentShield(t *testing.T) {
	s := state.NewBoardState()
	s.Players[0].MZone[0] = &state.CardInstance{Attack: 3000, Defense: 3500, Position: protocol.PosFaceUpAttack}
	s.Players[1].MZone[0] = &state.CardInstance{Attack: 1200, Position: protocol.PosFaceUpAttack}
	s.Players[1].SZone[0] = &state.CardInstance{Code: moonMirrorShield, Position: protocol.PosFaceUpAttack,
		EquipTarget: protocol.LocInfo{Controller: 1, Location: byte(protocol.LocationMZone)}}
	s.Players[1].LP = 1000
	if hasClearBoardLethal(s, 0, nil) {
		t.Fatal("shielded defender prevents lethal")
	}
	bp := &protocol.SelectBattleCmdPrompt{Attackables: []protocol.AttackableCard{{Location: byte(protocol.LocationMZone)}}, CanM2: true}
	expectTactic(t, s, bp, protocol.EncodeCmdResponse(2, 0))
}

func TestAttackAndMaterialSelectionsMakeProgress(t *testing.T) {
	s := state.NewBoardState()
	s.ActiveAttackerSeq = 0
	s.Players[0].MZone[0] = &state.CardInstance{Attack: 500, Position: protocol.PosFaceUpAttack}
	s.Players[1].MZone[0] = &state.CardInstance{Attack: 4000, Position: protocol.PosFaceUpAttack}
	s.LastSelectHint[0] = protocol.HintMsgAttackTarget
	item := protocol.SelectCardItem{Loc: protocol.LocInfo{Controller: 1, Location: byte(protocol.LocationMZone)}}
	q := &protocol.SelectCardPrompt{Min: 1, Max: 1, Cancelable: true, Cards: []protocol.SelectCardItem{item}}
	expectTactic(t, s, q, protocol.EncodeCardListResponse([]uint32{0}))
	s.LastSelectHint[0] = protocol.HintMsgSMaterial
	item.Loc.Controller = 0
	u := &protocol.SelectUnselectCardPrompt{Cancelable: true, Min: 2, Max: 2, SelectCards: []protocol.SelectCardItem{item}, UnselectCards: []protocol.SelectCardItem{{Code: 23}}}
	expectTactic(t, s, u, protocol.EncodeUnselectCardResponse(0))
	u.Finishable = true
	u.SelectCards = nil
	expectTactic(t, s, u, protocol.EncodeI32Response(-1))
}

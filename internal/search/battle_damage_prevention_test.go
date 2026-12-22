package search

import (
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestBattleSolverRespectsCardTextDamagePrevention(t *testing.T) {
	cards := map[uint32]*carddb.CardRecord{
		1001: {
			ID:   1001,
			Name: "Both Players Protected",
			Type: protocol.TypeMonster | protocol.TypeEffect,
			ATK:  3000,
			Desc: "Neither player takes battle damage from attacks involving this card.",
		},
		1002: {
			ID:   1002,
			Name: "Controller Protected",
			Type: protocol.TypeMonster | protocol.TypeEffect,
			ATK:  100,
			Desc: "You take no battle damage from battles involving this card.",
		},
		1003: {
			ID:   1003,
			Name: "Opponent Protected",
			Type: protocol.TypeMonster | protocol.TypeEffect,
			ATK:  3000,
			Desc: "Your opponent takes no battle damage from battles involving this card.",
		},
		1004: {ID: 1004, Name: "Opponent's 3000 ATK Monster", Type: protocol.TypeMonster | protocol.TypeNormal, ATK: 3000},
		1005: {
			ID:   1005,
			Name: "Conditional Damage Prevention",
			Type: protocol.TypeMonster | protocol.TypeEffect,
			ATK:  1000,
			Desc: "If this card is Special Summoned: Neither player takes battle damage from attacks involving this card.",
		},
		1006: {
			ID:   1006,
			Name: "Protected Defender",
			Type: protocol.TypeMonster | protocol.TypeEffect,
			ATK:  0,
			DEF:  100,
			Desc: "Neither player takes battle damage from attacks involving this card.",
		},
		1007: {
			ID:   1007,
			Name: "Piercing Attacker",
			Type: protocol.TypeMonster | protocol.TypeEffect,
			ATK:  3500,
			Desc: "If this card attacks a Defense Position monster, inflict piercing battle damage to your opponent.",
		},
	}
	lookup := &CardLookup{Cards: cards, Protections: map[uint32]ProtectionMask{}}
	for code, cd := range cards {
		lookup.Protections[code] = CardProtections(cd)
	}
	attackPrompt := func(direct bool) *protocol.SelectBattleCmdPrompt {
		return &protocol.SelectBattleCmdPrompt{PlayerID: 0, Attackables: []protocol.AttackableCard{{
			Code: 1001, Controller: 0, Location: uint8(protocol.LocationMZone), DirectAttackable: direct,
		}}}
	}

	t.Run("symmetric prevention blocks direct lethal", func(t *testing.T) {
		st := state.NewBoardState()
		st.Players[1].LP = 100
		st.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Attack: 3000, Position: protocol.PosFaceUpAttack}
		plan := SolveBattlePhase(st, 0, attackPrompt(true), lookup)
		if plan.Lethal || plan.Damage != 0 {
			t.Fatalf("no-damage monster counted a direct attack as damage: %+v", plan)
		}
	})

	t.Run("controller-only prevention blocks recoil", func(t *testing.T) {
		st := state.NewBoardState()
		st.Players[0].MZone[0] = &state.CardInstance{Code: 1002, Attack: 100, Position: protocol.PosFaceUpAttack}
		st.Players[1].MZone[0] = &state.CardInstance{Code: 1004, Attack: 3000, Position: protocol.PosFaceUpAttack}
		plan := SolveBattlePhase(st, 0, &protocol.SelectBattleCmdPrompt{PlayerID: 0, Attackables: []protocol.AttackableCard{{
			Code: 1002, Controller: 0, Location: uint8(protocol.LocationMZone),
		}}}, lookup)
		if plan.Damage != 0 {
			t.Fatalf("monster's controller took battle recoil despite its text: %+v", plan)
		}
		st.ActiveAttackerSeq = 0
		st.LastSelectHint[0] = protocol.HintMsgAttackTarget
		targetPrompt := &protocol.SelectCardPrompt{PlayerID: 0, Cards: []protocol.SelectCardItem{{
			Code: 1004, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 0},
		}}}
		targetScore := ScorePromptAction(targetPrompt, protocol.EncodeCardListResponse([]uint32{0}), st, lookup)
		if targetScore < 3 {
			t.Fatalf("battle target was scored as harmful despite the attacker's prevention text: %.2f", targetScore)
		}
	})

	t.Run("opponent-only prevention blocks attack damage", func(t *testing.T) {
		st := state.NewBoardState()
		st.Players[1].LP = 100
		st.Players[0].MZone[0] = &state.CardInstance{Code: 1003, Attack: 3000, Position: protocol.PosFaceUpAttack}
		plan := SolveBattlePhase(st, 0, attackPrompt(true), lookup)
		if plan.Lethal || plan.Damage != 0 {
			t.Fatalf("opponent's no-damage clause counted as lethal: %+v", plan)
		}
		battlePrompt := attackPrompt(true)
		battlePrompt.CanM2 = true
		attackScore := ScorePromptAction(battlePrompt, protocol.EncodeCmdResponse(1, 0), st, lookup)
		main2Score := ScorePromptAction(battlePrompt, protocol.EncodeCmdResponse(2, 0), st, lookup)
		if attackScore >= main2Score {
			t.Fatalf("battle command still prefers a damage-less direct attack: attack=%.2f main2=%.2f", attackScore, main2Score)
		}
	})

	t.Run("prevention does not make unrelated battles harmless", func(t *testing.T) {
		st := state.NewBoardState()
		st.Players[0].MZone[0] = &state.CardInstance{Code: 1004, Attack: 4000, Position: protocol.PosFaceUpAttack}
		st.Players[1].MZone[0] = &state.CardInstance{Code: 1004, Attack: 1000, Position: protocol.PosFaceUpAttack}
		st.Players[1].MZone[1] = &state.CardInstance{Code: 1002, Attack: 100, Position: protocol.PosFaceUpAttack}
		st.ActiveAttackerSeq = 0
		st.LastSelectHint[0] = protocol.HintMsgAttackTarget
		targetPrompt := &protocol.SelectCardPrompt{PlayerID: 0, Cards: []protocol.SelectCardItem{
			{Code: 1004, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 0}},
			{Code: 1002, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 1}},
		}}
		ordinaryTarget := ScorePromptAction(targetPrompt, protocol.EncodeCardListResponse([]uint32{0}), st, lookup)
		protectedTarget := ScorePromptAction(targetPrompt, protocol.EncodeCardListResponse([]uint32{1}), st, lookup)
		if ordinaryTarget <= protectedTarget {
			t.Fatalf("damage prevention from one monster affected a different target: ordinary=%.2f protected=%.2f", ordinaryTarget, protectedTarget)
		}
	})

	t.Run("conditional text is not treated as unconditional prevention", func(t *testing.T) {
		st := state.NewBoardState()
		st.Players[1].LP = 100
		st.Players[0].MZone[0] = &state.CardInstance{Code: 1004, Attack: 4000, Position: protocol.PosFaceUpAttack}
		st.Players[1].MZone[0] = &state.CardInstance{Code: 1005, Attack: 1000, Position: protocol.PosFaceUpAttack}
		plan := SolveBattlePhase(st, 0, &protocol.SelectBattleCmdPrompt{PlayerID: 0, Attackables: []protocol.AttackableCard{{
			Code: 1004, Controller: 0, Location: uint8(protocol.LocationMZone),
		}}}, lookup)
		if !plan.Lethal || plan.Damage != 3000 {
			t.Fatalf("inactive conditional text incorrectly prevented battle damage: %+v", plan)
		}
	})

	t.Run("prevention blocks piercing but not destruction", func(t *testing.T) {
		st := state.NewBoardState()
		st.Players[1].LP = 100
		st.Players[0].MZone[0] = &state.CardInstance{Code: 1007, Attack: 3500, Position: protocol.PosFaceUpAttack}
		st.Players[1].MZone[0] = &state.CardInstance{Code: 1006, Attack: 0, Defense: 100, Position: protocol.PosFaceUpDefense}
		plan := SolveBattlePhase(st, 0, &protocol.SelectBattleCmdPrompt{PlayerID: 0, Attackables: []protocol.AttackableCard{{
			Code: 1007, Controller: 0, Location: uint8(protocol.LocationMZone),
		}}}, lookup)
		if plan.Lethal || plan.Damage != 0 || len(plan.Attacks) != 1 || !plan.Attacks[0].DestroyedDefender {
			t.Fatalf("prevention should block piercing but preserve battle destruction: %+v", plan)
		}
	})
}

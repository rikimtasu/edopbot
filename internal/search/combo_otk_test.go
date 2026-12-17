package search

import (
	"encoding/binary"
	"math/rand"
	"testing"
	"time"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestOTKLethalLockInDoesNotLinkAwayLethal(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			1001: {ID: 1001, ATK: 2500, DEF: 2000, Type: protocol.TypeMonster | protocol.TypeEffect},
			1002: {ID: 1002, ATK: 3000, DEF: 2500, Type: protocol.TypeMonster | protocol.TypeLink, Scores: [carddb.NumRoles]float64{carddb.IdxBossPayoff: 1.0, carddb.IdxOmniNegate: 1.0, carddb.IdxExtender: 1.0}},
		},
	}
	st := state.NewBoardState()
	st.Turn = 2
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[1].LP = 4500
	st.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Attack: 2500, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].MZone[1] = &state.CardInstance{Code: 1001, Attack: 2500, Position: protocol.PosFaceUpAttack, Public: true}

	prompt := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		SpSummonable: []protocol.IdleCard{
			{Code: 1002, Controller: 0, Location: uint8(protocol.LocationExtra), Sequence: 0},
		},
		CanBP: true,
		CanEP: true,
	}

	scBP := ScorePromptAction(prompt, protocol.EncodeCmdResponse(6, 0), st, lookup)
	scSP := ScorePromptAction(prompt, protocol.EncodeCmdResponse(1, 0), st, lookup)
	if scBP != 18.0 || scBP-scSP < 3.0 {
		t.Fatalf("expected lethal BP (%.2f) to beat Extra Deck SpSummon (%.2f) by >= 3.0", scBP, scSP)
	}
}

func TestOTKRepositionDefenseToAttackUnlocksLethal(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			1001: {ID: 1001, ATK: 2500, DEF: 2000, Type: protocol.TypeMonster | protocol.TypeEffect},
			1003: {ID: 1003, ATK: 1200, DEF: 1800, Type: protocol.TypeMonster | protocol.TypeEffect},
		},
	}
	st := state.NewBoardState()
	st.Turn = 2
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[1].LP = 3500
	st.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Attack: 2500, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].MZone[1] = &state.CardInstance{Code: 1003, Attack: 1200, Defense: 1800, Position: protocol.PosFaceUpDefense, Public: true}

	prompt := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		Reposable: []protocol.IdleCard{
			{Code: 1003, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1},
		},
		CanBP: true,
		CanEP: true,
	}

	scRepo := ScorePromptAction(prompt, protocol.EncodeCmdResponse(2, 0), st, lookup)
	scBP := ScorePromptAction(prompt, protocol.EncodeCmdResponse(6, 0), st, lookup)
	if scRepo < 18.5 || scRepo <= scBP {
		t.Fatalf("expected lethal-unlocking Defense->Attack reposition (%.2f) to outscore To BP (%.2f)", scRepo, scBP)
	}
}

func TestPiercingOTKSolvedInBattlePhase(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			2001: {ID: 2001, ATK: 3500, DEF: 2500, Type: protocol.TypeMonster | protocol.TypeEffect, Desc: "If this card attacks a Defense Position monster, inflict piercing battle damage to your opponent."},
			2002: {ID: 2002, ATK: 1000, DEF: 1000, Type: protocol.TypeMonster | protocol.TypeEffect, Desc: "Cannot be destroyed by battle."},
		},
	}
	st := state.NewBoardState()
	st.Turn = 2
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseBattleStep
	st.Players[1].LP = 2500
	st.Players[0].MZone[0] = &state.CardInstance{Code: 2001, Attack: 3500, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[1].MZone[0] = &state.CardInstance{Code: 2002, Attack: 1000, Defense: 1000, Position: protocol.PosFaceUpDefense, Public: true}

	if !hasClearBoardLethal(st, 0, lookup) {
		t.Fatalf("expected piercing 3500 ATK vs 1000 DEF to detect lethal at 2500 LP")
	}
	bp := &protocol.SelectBattleCmdPrompt{
		PlayerID: 0,
		Attackables: []protocol.AttackableCard{
			{Code: 2001, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0},
		},
	}
	plan := SolveBattlePhase(st, 0, bp, lookup)
	if !plan.Lethal || plan.Damage != 2500 || len(plan.Attacks) != 1 {
		t.Fatalf("expected piercing lethal plan (2500 dmg), got %+v", plan)
	}
}

func TestHasClearBoardLethalRespectsAttackedThisTurnAndIndestructible(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			3001: {ID: 3001, ATK: 3000, DEF: 2000, Type: protocol.TypeMonster | protocol.TypeEffect},
			3002: {ID: 3002, ATK: 1000, DEF: 1000, Type: protocol.TypeMonster | protocol.TypeEffect, Desc: "Cannot be destroyed by battle."},
		},
	}
	st := state.NewBoardState()
	st.Turn = 2
	st.Players[1].LP = 2500
	st.Players[0].MZone[0] = &state.CardInstance{Code: 3001, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
	st.AttackedThisTurn[(uint32(0)<<8)|0] = true

	if hasClearBoardLethal(st, 0, lookup) {
		t.Fatalf("expected hasClearBoardLethal=false when the only attacker already attacked this turn")
	}

	stInd := state.NewBoardState()
	stInd.Turn = 2
	stInd.Players[1].LP = 2500
	stInd.Players[0].MZone[0] = &state.CardInstance{Code: 3001, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
	stInd.Players[0].MZone[1] = &state.CardInstance{Code: 3001, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
	stInd.Players[1].MZone[0] = &state.CardInstance{Code: 3002, Attack: 1000, Defense: 1000, Position: protocol.PosFaceUpDefense, Public: true}

	if hasClearBoardLethal(stInd, 0, lookup) {
		t.Fatalf("expected hasClearBoardLethal=false against battle-indestructible Defense monster without piercing")
	}
}

func TestComboSequencingSpellBeforeNSAndDeferBackrowSet(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			4001: {ID: 4001, Type: protocol.TypeSpell, RoleMask: carddb.RoleStarter, Scores: [carddb.NumRoles]float64{carddb.IdxStarter: 0.9}},
			4002: {ID: 4002, ATK: 1600, DEF: 1200, Type: protocol.TypeMonster | protocol.TypeEffect, RoleMask: carddb.RoleStarter, Scores: [carddb.NumRoles]float64{carddb.IdxStarter: 0.9}},
			4003: {ID: 4003, Type: protocol.TypeTrap, RoleMask: carddb.RoleNegate | carddb.RoleQuickDisruption, Scores: [carddb.NumRoles]float64{carddb.IdxNegate: 0.9, carddb.IdxQuickDisruption: 0.9}},
		},
	}
	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1

	prompt := &protocol.SelectIdleCmdPrompt{
		PlayerID:     0,
		Summonable:   []protocol.IdleCard{{Code: 4002, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
		Activatables: []protocol.ActivatableCard{{Code: 4001, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 1}},
		SSetable:     []protocol.IdleCard{{Code: 4003, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 2}},
		CanEP:        true,
	}

	scSpell := ScorePromptAction(prompt, protocol.EncodeCmdResponse(5, 0), st, lookup)
	scNS := ScorePromptAction(prompt, protocol.EncodeCmdResponse(0, 0), st, lookup)
	scSet := ScorePromptAction(prompt, protocol.EncodeCmdResponse(4, 0), st, lookup)

	if scSpell <= scNS {
		t.Fatalf("expected search Spell (%.2f) to outscore Normal Summon (%.2f)", scSpell, scNS)
	}
	if scNS <= scSet {
		t.Fatalf("expected Normal Summon combo (%.2f) to outscore setting Trap in MP1 (%.2f)", scNS, scSet)
	}
}

func TestSelectPositionTurn1DefenseVsTurn2LethalAttack(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			5001: {ID: 5001, ATK: 1400, DEF: 1800, Type: protocol.TypeMonster | protocol.TypeEffect},
		},
	}
	atkResp := make([]byte, 4)
	binary.LittleEndian.PutUint32(atkResp, protocol.PosFaceUpAttack)
	defResp := make([]byte, 4)
	binary.LittleEndian.PutUint32(defResp, protocol.PosFaceUpDefense)
	prompt := &protocol.SelectPositionPrompt{PlayerID: 0, Code: 5001}

	stT1 := state.NewBoardState()
	stT1.Turn = 1
	stT1.TurnPlayer = 0
	stT1.Phase = protocol.PhaseMain1
	if ScorePromptAction(prompt, defResp, stT1, lookup) <= ScorePromptAction(prompt, atkResp, stT1, lookup) {
		t.Fatalf("expected Face-Up Defense preferred on Turn 1 going first")
	}

	stT2 := state.NewBoardState()
	stT2.Turn = 2
	stT2.TurnPlayer = 0
	stT2.Phase = protocol.PhaseMain1
	stT2.Players[1].LP = 3400
	stT2.Players[0].MZone[0] = &state.CardInstance{Code: 5001, Attack: 2200, Position: protocol.PosFaceUpAttack, Public: true}
	if ScorePromptAction(prompt, atkResp, stT2, lookup) <= ScorePromptAction(prompt, defResp, stT2, lookup) {
		t.Fatalf("expected Face-Up Attack preferred on Turn 2 MP1 when it unlocks exact lethal")
	}
}

func TestMidComboBudgetAndDeterministicLethalRollout(t *testing.T) {
	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.SelfActionsThisTurn = 2

	prompt := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		SpSummonable: []protocol.IdleCard{
			{Code: 1001, Controller: 0, Location: uint8(protocol.LocationExtra), Sequence: 0},
			{Code: 1002, Controller: 0, Location: uint8(protocol.LocationExtra), Sequence: 1},
		},
	}
	edges := make([]legalEdge, 6)
	got := effectiveThinkBudgetWithLookup(200*time.Millisecond, st, prompt, edges, nil)
	if got != 300*time.Millisecond {
		t.Fatalf("expected 1.5x mid-combo Extra Deck budget (300ms), got %v", got)
	}

	// Verify sampleTopKRolloutResponse deterministically picks lethal BP (18.0).
	stLethal := state.NewBoardState()
	stLethal.Turn = 2
	stLethal.TurnPlayer = 0
	stLethal.Phase = protocol.PhaseMain1
	stLethal.Players[1].LP = 2000
	stLethal.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Attack: 2500, Position: protocol.PosFaceUpAttack, Public: true}
	idleLethal := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		CanBP:    true,
		CanEP:    true,
	}
	resps := [][]byte{protocol.EncodeCmdResponse(7, 0), protocol.EncodeCmdResponse(6, 0)}
	rng := rand.New(rand.NewSource(42))
	for i := 0; i < 20; i++ {
		pick := sampleTopKRolloutResponse(idleLethal, resps, stLethal, nil, rng)
		if binary.LittleEndian.Uint32(pick) != 6 {
			t.Fatalf("expected deterministic lethal To BP in rollout, got %v", pick)
		}
	}
}

func TestCenterMainMonsterZonePlacementForElfnote(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			5559570: {
				ID:   5559570,
				Name: "Elfnote June Pride",
				Type: protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
				Desc: "While this card is in the center Main Monster Zone, neither player can declare attacks, except with monsters in the center Main Monster Zones. During the Main Phase, if this card is in the center Main Monster Zone (Quick Effect): You can return it to the Extra Deck.",
			},
			12375297: {
				ID:   12375297,
				Name: "Elfnote Power Patron",
				Type: protocol.TypeMonster | protocol.TypeTuner | protocol.TypeEffect,
				Desc: "Increase the Level of the monster in your center Main Monster Zone by 3.",
			},
		},
	}
	place := &protocol.SelectPlacePrompt{Type: protocol.MsgSelectPlace, PlayerID: 0, Count: 1}
	respZone0 := []byte{0, uint8(protocol.LocationMZone), 0}
	respZone2 := []byte{0, uint8(protocol.LocationMZone), 2}

	// Case 1: Hint identifies the card being placed (Elfnote June Pride).
	st1 := state.NewBoardState()
	st1.LastHintCardCode = 5559570
	sc0 := scorePlaceSelection(place, respZone0, 0, st1, lookup)
	sc2 := scorePlaceSelection(place, respZone2, 0, st1, lookup)
	if sc2 <= sc0+3.0 {
		t.Fatalf("expected center MMZ (seq=2) to strongly beat seq=0 for center-MMZ monster: seq2=%.2f seq0=%.2f", sc2, sc0)
	}

	// Case 2: No hint code, but GY/field has Elfnote Power Patron (center-MMZ synergy).
	st2 := state.NewBoardState()
	st2.Players[0].Grave = []state.CardInstance{{Code: 12375297, Public: true}}
	sc0b := scorePlaceSelection(place, respZone0, 0, st2, lookup)
	sc2b := scorePlaceSelection(place, respZone2, 0, st2, lookup)
	if sc2b <= sc0b+1.5 {
		t.Fatalf("expected center MMZ (seq=2) to beat seq=0 when deck/GY has center-MMZ synergy: seq2=%.2f seq0=%.2f", sc2b, sc0b)
	}
}

func TestHasClearBoardLethalReturnsFalseAtZeroLP(t *testing.T) {
	st := state.NewBoardState()
	st.Turn = 6
	st.TurnPlayer = 0
	st.Players[1].LP = 0
	if hasClearBoardLethal(st, 0, nil) {
		t.Fatalf("expected hasClearBoardLethal=false when oppLP <= 0")
	}
}

func TestDoNotTributeSummonHighLevelHandTrapOverBoard(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			27204311: {
				ID:       27204311,
				Name:     "Nibiru, the Primal Being",
				Type:     protocol.TypeMonster | protocol.TypeEffect,
				Level:    11,
				ATK:      3000,
				RoleMask: carddb.RoleHandTrap,
				Scores:   [carddb.NumRoles]float64{carddb.IdxHandTrap: 0.95},
			},
		},
	}
	st := state.NewBoardState()
	st.Turn = 4
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[0].MZone[0] = &state.CardInstance{Code: 29301450, Attack: 1600, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].MZone[1] = &state.CardInstance{Code: 50486289, Attack: 1900, Position: protocol.PosFaceUpAttack, Public: true}

	prompt := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		Summonable: []protocol.IdleCard{
			{Code: 27204311, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0},
		},
		CanEP: true,
	}
	scNib := ScorePromptAction(prompt, protocol.EncodeCmdResponse(0, 0), st, lookup)
	scEP := ScorePromptAction(prompt, protocol.EncodeCmdResponse(7, 0), st, lookup)
	if scNib >= scEP {
		t.Fatalf("expected Tribute Summon Nibiru (%.2f) to score below End Phase (%.2f)", scNib, scEP)
	}
}

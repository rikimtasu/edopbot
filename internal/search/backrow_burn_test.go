package search

import (
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestDetectOpponentPlaystyleBurnAndBackrowHeavy(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			910001: {
				ID:   910001,
				Name: "Secret Barrel",
				Type: protocol.TypeTrap,
				Desc: "Inflict 200 damage to your opponent for each card in their hand and on their field.",
			},
			910002: {
				ID:   910002,
				Name: "Just Desserts",
				Type: protocol.TypeTrap,
				Desc: "Inflict 500 damage to your opponent for each monster they control.",
			},
			910003: {
				ID:   910003,
				Name: "Apophis Trap",
				Type: protocol.TypeTrap | protocol.TypeContinuous,
				Desc: "Special Summon this card as a Normal Monster.",
			},
			910004: {
				ID:   910004,
				Name: "Harpie's Feather Duster",
				Type: protocol.TypeSpell,
				Desc: "Destroy all Spells and Traps your opponent controls.",
			},
			910005: {
				ID:   910005,
				Name: "Generic Beater",
				Type: protocol.TypeMonster | protocol.TypeNormal,
				ATK:  1800,
			},
		},
	}

	// Standard empty board
	stStd := state.NewBoardState()
	if got := DetectOpponentPlaystyle(stStd, 0, lookup); got != PlaystyleStandard {
		t.Fatalf("expected PlaystyleStandard on empty board, got %v", got)
	}

	// Backrow-heavy board (3 set S/T, 0 monsters)
	stBackrow := state.NewBoardState()
	for i := 0; i < 3; i++ {
		stBackrow.Players[1].SZone[i] = &state.CardInstance{Code: 910003, Position: protocol.PosFaceDown}
	}
	if got := DetectOpponentPlaystyle(stBackrow, 0, lookup); got != PlaystyleBackrowHeavy {
		t.Fatalf("expected PlaystyleBackrowHeavy, got %v", got)
	}

	// Burn deck detected from 2 burn traps in GY
	stBurn := state.NewBoardState()
	stBurn.Players[1].Grave = []state.CardInstance{{Code: 910001}, {Code: 910002}}
	stBurn.Players[1].SZone[0] = &state.CardInstance{Code: 910001, Position: protocol.PosFaceDown}
	if got := DetectOpponentPlaystyle(stBurn, 0, lookup); got != PlaystyleBurn {
		t.Fatalf("expected PlaystyleBurn, got %v", got)
	}

	// Verify S/T removal gets boosted against BackrowHeavy/Burn vs Standard with 1 set S/T
	stOneBackrow := state.NewBoardState()
	stOneBackrow.Players[1].SZone[0] = &state.CardInstance{Code: 910003, Position: protocol.PosFaceDown}
	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		Activatables: []protocol.ActivatableCard{
			{Code: 910004, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0},
		},
	}
	actResp := protocol.EncodeI32Response(5) // cmdType 5 (Activate), idx 0
	scoreStd := ScorePromptAction(idle, actResp, stOneBackrow, lookup)
	scoreBurn := ScorePromptAction(idle, actResp, stBurn, lookup)
	if !(scoreBurn > scoreStd+2.0) {
		t.Fatalf("expected S/T removal score against Burn (%.2f) > Standard (%.2f) by >2.0", scoreBurn, scoreStd)
	}

	// Verify over-summoning a 3rd monster is penalized against Burn
	stTwoMon := state.NewBoardState()
	stTwoMon.Players[0].MZone[0] = &state.CardInstance{Code: 910005, Position: protocol.PosFaceUpAttack, Public: true}
	stTwoMon.Players[0].MZone[1] = &state.CardInstance{Code: 910005, Position: protocol.PosFaceUpAttack, Public: true}
	stTwoMonBurn := stTwoMon.Clone()
	stTwoMonBurn.Players[1].Grave = []state.CardInstance{{Code: 910001}, {Code: 910002}}
	idleSummon := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		Summonable: []protocol.IdleCard{
			{Code: 910005, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0},
		},
	}
	summonResp := protocol.EncodeI32Response(0)
	sumStd := ScorePromptAction(idleSummon, summonResp, stTwoMon, lookup)
	sumBurn := ScorePromptAction(idleSummon, summonResp, stTwoMonBurn, lookup)
	if !(sumBurn < sumStd-1.5) {
		t.Fatalf("expected 3rd monster summon vs Burn (%.2f) to be penalized vs Standard (%.2f)", sumBurn, sumStd)
	}
}

package search

import (
	"encoding/binary"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func encodeIdleCmd(cmdType uint32, idx uint32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, cmdType|(idx<<16))
	return b
}

func TestDoNotNormalSummonOrSetHandTrapOverEndPhase(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			84192580: {
				ID:       84192580,
				Name:     "Mulcharmy Purulia",
				Type:     protocol.TypeMonster | protocol.TypeEffect,
				ATK:      100,
				DEF:      600,
				RoleMask: carddb.RoleHandTrap,
				Scores:   [carddb.NumRoles]float64{carddb.IdxHandTrap: 0.90},
			},
		},
	}

	st := state.NewBoardState()
	st.Turn = 3
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain2

	pr := &protocol.SelectIdleCmdPrompt{
		PlayerID:   0,
		Summonable: []protocol.IdleCard{{Code: 84192580}},
		MSetable:   []protocol.IdleCard{{Code: 84192580}},
		CanEP:      true,
	}

	nsScore := ScorePromptAction(pr, encodeIdleCmd(0, 0), st, lookup)
	setScore := ScorePromptAction(pr, encodeIdleCmd(3, 0), st, lookup)
	epScore := ScorePromptAction(pr, encodeIdleCmd(7, 0), st, lookup)

	if nsScore >= epScore {
		t.Fatalf("expected End Phase (%.2f) > Normal Summon Purulia in MP2 (%.2f)", epScore, nsScore)
	}
	if setScore >= epScore {
		t.Fatalf("expected End Phase (%.2f) > Set Purulia in MP2 (%.2f)", epScore, setScore)
	}
}

func TestTurn1BeatstickClimbDiscountedVsDisruptionBoss(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			49105782: {
				ID:       49105782,
				Name:     "Hraesvelgr, the Desperate Doom Eagle",
				Type:     protocol.TypeMonster | protocol.TypeEffect | protocol.TypeLink,
				ATK:      2400,
				RoleMask: carddb.RoleBossPayoff,
				Scores:   [carddb.NumRoles]float64{carddb.IdxBossPayoff: 0.50},
			},
			4001: {
				ID:       4001,
				Name:     "Turn-1 Disruption Link",
				Type:     protocol.TypeMonster | protocol.TypeEffect | protocol.TypeLink,
				ATK:      2000,
				RoleMask: carddb.RoleNegate | carddb.RoleQuickDisruption | carddb.RoleBossPayoff,
				Scores: [carddb.NumRoles]float64{
					carddb.IdxNegate:          0.85,
					carddb.IdxQuickDisruption: 0.80,
					carddb.IdxBossPayoff:      0.50,
				},
			},
		},
	}

	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Position: protocol.PosFaceUpAttack}
	st.Players[0].MZone[1] = &state.CardInstance{Code: 1002, Position: protocol.PosFaceUpAttack}

	pr := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		SpSummonable: []protocol.IdleCard{
			{Code: 49105782},
			{Code: 4001},
		},
	}

	beatstickScore := ScorePromptAction(pr, encodeIdleCmd(1, 0), st, lookup)
	disruptScore := ScorePromptAction(pr, encodeIdleCmd(1, 1), st, lookup)
	if beatstickScore >= disruptScore {
		t.Fatalf("expected Turn-1 disruption boss (%.2f) > Going-2nd beatstick (%.2f)", disruptScore, beatstickScore)
	}
}

func TestExtraDeckPriorRewardsPlainInteraction(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			30342076: {
				ID:       30342076,
				Name:     "Link Decoder",
				Type:     protocol.TypeMonster | protocol.TypeLink,
				ATK:      300,
				RoleMask: carddb.RoleExtender,
				Scores:   [carddb.NumRoles]float64{carddb.IdxExtender: 0.85},
			},
			24842059: {
				ID:       24842059,
				Name:     "Linguriboh",
				Type:     protocol.TypeMonster | protocol.TypeLink,
				ATK:      300,
				RoleMask: carddb.RoleNegate | carddb.RoleQuickDisruption,
				Scores: [carddb.NumRoles]float64{
					carddb.IdxNegate:          0.85,
					carddb.IdxQuickDisruption: 0.80,
				},
			},
		},
	}
	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	pr := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		SpSummonable: []protocol.IdleCard{
			{Code: 30342076},
			{Code: 24842059},
		},
	}
	extender := ScorePromptAction(pr, encodeIdleCmd(1, 0), st, lookup)
	interaction := ScorePromptAction(pr, encodeIdleCmd(1, 1), st, lookup)
	if interaction <= extender {
		t.Fatalf("expected plain negate/quick disruption to outrank bare extender: interaction=%.2f extender=%.2f", interaction, extender)
	}
}

func TestTwoUninteractiveBodiesAreNotEstablishedEndBoard(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			70001: {ID: 70001, ATK: 1800, Type: protocol.TypeMonster | protocol.TypeEffect},
			70002: {ID: 70002, ATK: 1600, Type: protocol.TypeMonster | protocol.TypeEffect},
		},
	}
	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.Players[0].MZone[0] = &state.CardInstance{Code: 70001, Attack: 1800, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].MZone[1] = &state.CardInstance{Code: 70002, Attack: 1600, Position: protocol.PosFaceUpAttack, Public: true}
	if hasEstablishedEndBoard(st, 0, lookup) {
		t.Fatal("expected two ordinary bodies without disruption to remain an unfinished end board")
	}
}

func encodeChainChoice(choice int32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, uint32(choice))
	return b
}

func TestDoNotActivateOwnTurnHandTrap(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			42141493: {
				ID:       42141493,
				Name:     "Mulcharmy Fuwalos",
				Type:     protocol.TypeMonster | protocol.TypeEffect,
				ATK:      100,
				DEF:      600,
				RoleMask: carddb.RoleHandTrap | carddb.RoleDrawPower,
				Scores: [carddb.NumRoles]float64{
					carddb.IdxHandTrap:  0.90,
					carddb.IdxDrawPower: 0.75,
				},
			},
		},
	}

	st := state.NewBoardState()
	st.Turn = 4
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1

	pr := &protocol.SelectIdleCmdPrompt{
		PlayerID:     0,
		Activatables: []protocol.ActivatableCard{{Code: 42141493}},
		CanEP:        true,
	}

	actScore := ScorePromptAction(pr, encodeIdleCmd(5, 0), st, lookup)
	epScore := ScorePromptAction(pr, encodeIdleCmd(7, 0), st, lookup)
	if actScore >= epScore {
		t.Fatalf("expected End Phase (%.2f) > activating Fuwalos on own turn (%.2f)", epScore, actScore)
	}
}

func TestDoNotImpermTrapImmuneOrEmptyChainIdleMonster(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			10045474: {
				ID:       10045474,
				Name:     "Infinite Impermanence",
				Type:     protocol.TypeTrap,
				RoleMask: carddb.RoleHandTrap | carddb.RoleNegate,
				Scores: [carddb.NumRoles]float64{
					carddb.IdxHandTrap: 0.90,
					carddb.IdxNegate:   0.85,
				},
			},
			73639099: {
				ID:       73639099,
				Name:     "Traptrix Sera",
				Type:     protocol.TypeMonster | protocol.TypeEffect | protocol.TypeLink,
				ATK:      800,
				Desc:     "This Link Summoned card is unaffected by Trap effects. If a Normal Trap Card is activated: You can Special Summon 1 \"Traptrix\" monster from your Deck.",
				RoleMask: carddb.RoleStarter | carddb.RoleExtender,
				Scores: [carddb.NumRoles]float64{
					carddb.IdxStarter:  0.80,
					carddb.IdxExtender: 0.80,
				},
			},
			28868394: {
				ID:       28868394,
				Name:     "Traptrix Vesiculo",
				Type:     protocol.TypeMonster | protocol.TypeEffect,
				ATK:      1400,
				RoleMask: carddb.RoleExtender,
				Scores:   [carddb.NumRoles]float64{carddb.IdxExtender: 0.65},
			},
			82738277: {
				ID:       82738277,
				Name:     "Traptrix Mantis",
				Type:     protocol.TypeMonster | protocol.TypeEffect,
				ATK:      1500,
				Desc:     "When this card is Normal Summoned: You can add 1 \"Traptrix\" monster from your Deck to your hand.",
				RoleMask: carddb.RoleStarter,
				Scores:   [carddb.NumRoles]float64{carddb.IdxStarter: 0.85},
			},
		},
	}

	pr := &protocol.SelectChainPrompt{
		PlayerID: 1,
		Chains: []protocol.ChainItem{
			{
				Code: 10045474,
				Loc:  protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationHand)},
			},
		},
	}

	// Case 1: Traptrix Sera activates on chain — Imperm must pass (< 2.0).
	stSeraChain := state.NewBoardState()
	stSeraChain.Turn = 1
	stSeraChain.TurnPlayer = 0
	stSeraChain.Phase = protocol.PhaseMain1
	stSeraChain.Players[0].MZone[5] = &state.CardInstance{Code: 73639099, Position: protocol.PosFaceUpAttack}
	stSeraChain.CurrentChain = []state.ChainLink{{Controller: 0, Code: 73639099}}

	passScore := ScorePromptAction(pr, encodeChainChoice(-1), stSeraChain, lookup)
	impermSeraChain := ScorePromptAction(pr, encodeChainChoice(0), stSeraChain, lookup)
	if impermSeraChain >= passScore {
		t.Fatalf("expected Pass (%.2f) > Imperm on Trap-immune Sera chain (%.2f)", passScore, impermSeraChain)
	}

	// Case 2: Empty chain with only Trap-immune Sera on board — Imperm must pass (< 2.0).
	stSeraEmpty := state.NewBoardState()
	stSeraEmpty.Turn = 1
	stSeraEmpty.TurnPlayer = 0
	stSeraEmpty.Phase = protocol.PhaseMain1
	stSeraEmpty.Players[0].MZone[5] = &state.CardInstance{Code: 73639099, Position: protocol.PosFaceUpAttack}

	impermSeraEmpty := ScorePromptAction(pr, encodeChainChoice(0), stSeraEmpty, lookup)
	if impermSeraEmpty >= passScore {
		t.Fatalf("expected Pass (%.2f) > Imperm on empty chain vs Trap-immune Sera (%.2f)", passScore, impermSeraEmpty)
	}

	// Case 3: Empty chain against idle Traptrix Vesiculo — hold Imperm until an effect activates.
	stIdleEmpty := state.NewBoardState()
	stIdleEmpty.Turn = 1
	stIdleEmpty.TurnPlayer = 0
	stIdleEmpty.Phase = protocol.PhaseMain1
	stIdleEmpty.Players[0].MZone[0] = &state.CardInstance{Code: 28868394, Position: protocol.PosFaceUpAttack}

	impermIdleEmpty := ScorePromptAction(pr, encodeChainChoice(0), stIdleEmpty, lookup)
	if impermIdleEmpty >= passScore {
		t.Fatalf("expected Pass (%.2f) > Imperm on empty chain vs idle Vesiculo (%.2f)", passScore, impermIdleEmpty)
	}

	// Case 4: Traptrix Mantis activates on chain — Imperm should fire (> Pass).
	stMantisChain := state.NewBoardState()
	stMantisChain.Turn = 1
	stMantisChain.TurnPlayer = 0
	stMantisChain.Phase = protocol.PhaseMain1
	stMantisChain.Players[0].MZone[0] = &state.CardInstance{Code: 82738277, Position: protocol.PosFaceUpAttack}
	stMantisChain.CurrentChain = []state.ChainLink{{Controller: 0, Code: 82738277}}

	impermMantis := ScorePromptAction(pr, encodeChainChoice(0), stMantisChain, lookup)
	if impermMantis <= passScore {
		t.Fatalf("expected Imperm on Mantis chain (%.2f) > Pass (%.2f)", impermMantis, passScore)
	}
}

func TestEvaluateBoardPrefersHandTrapInHandOverEmptyFieldSummon(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			14558127: {
				ID:       14558127,
				Name:     "Ash Blossom & Joyous Spring",
				Type:     protocol.TypeMonster | protocol.TypeEffect | protocol.TypeTuner,
				ATK:      0,
				DEF:      1800,
				RoleMask: carddb.RoleHandTrap | carddb.RoleNegate,
				Scores: [carddb.NumRoles]float64{
					carddb.IdxHandTrap: 0.95,
					carddb.IdxNegate:   0.90,
				},
			},
		},
	}

	stInHand := state.NewBoardState()
	stInHand.Turn = 5
	stInHand.TurnPlayer = 0
	stInHand.Players[0].Hand = []state.CardInstance{{Code: 14558127}}

	stOnField := state.NewBoardState()
	stOnField.Turn = 5
	stOnField.TurnPlayer = 0
	stOnField.Players[0].MZone[0] = &state.CardInstance{Code: 14558127, Position: protocol.PosFaceUpAttack}

	handScore := ScoreBoard(stInHand, 0, lookup)
	fieldScore := ScoreBoard(stOnField, 0, lookup)
	if fieldScore >= handScore {
		t.Fatalf("expected Ash in hand (%.2f) > Ash Normal Summoned on empty field (%.2f)", handScore, fieldScore)
	}
}

func TestDoNotClogAllFiveSTZonesOrSetQuickPlayStarter(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			10045474: {
				ID:       10045474,
				Name:     "Infinite Impermanence",
				Type:     protocol.TypeTrap,
				RoleMask: carddb.RoleHandTrap | carddb.RoleNegate,
				Scores: [carddb.NumRoles]float64{
					carddb.IdxHandTrap: 0.90,
					carddb.IdxNegate:   0.85,
				},
			},
			10780049: {
				ID:       10780049,
				Name:     "Purrely Pretty Memory",
				Type:     protocol.TypeSpell | protocol.TypeQuickPlay,
				RoleMask: carddb.RoleStarter | carddb.RoleExtender,
				Scores: [carddb.NumRoles]float64{
					carddb.IdxStarter:  0.80,
					carddb.IdxExtender: 0.70,
				},
			},
		},
	}

	pr := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		SSetable: []protocol.IdleCard{
			{Code: 10045474},
			{Code: 10780049},
		},
		CanEP: true,
	}

	// Case 1: Quick-Play starter (Purrely Pretty Memory) should stay in hand over End Phase.
	stEmpty := state.NewBoardState()
	stEmpty.Turn = 1
	stEmpty.TurnPlayer = 0
	epScore := ScorePromptAction(pr, encodeIdleCmd(7, 0), stEmpty, lookup)
	setQPStarter := ScorePromptAction(pr, encodeIdleCmd(4, 1), stEmpty, lookup)
	if setQPStarter >= epScore {
		t.Fatalf("expected End Phase (%.2f) > setting Quick-Play starter (%.2f)", epScore, setQPStarter)
	}

	// Case 2: Already have 2 face-down Imperms — do not set a 3rd copy.
	stTwoDup := state.NewBoardState()
	stTwoDup.Turn = 1
	stTwoDup.TurnPlayer = 0
	stTwoDup.Players[0].SZone[0] = &state.CardInstance{Code: 10045474, Position: protocol.PosFaceDown}
	stTwoDup.Players[0].SZone[1] = &state.CardInstance{Code: 10045474, Position: protocol.PosFaceDown}
	setThirdImperm := ScorePromptAction(pr, encodeIdleCmd(4, 0), stTwoDup, lookup)
	if setThirdImperm >= epScore {
		t.Fatalf("expected End Phase (%.2f) > setting 3rd Imperm (%.2f)", epScore, setThirdImperm)
	}

	// Case 3: 4 S/T zones occupied — do not clog the 5th zone.
	stFourFull := state.NewBoardState()
	stFourFull.Turn = 1
	stFourFull.TurnPlayer = 0
	for z := 0; z < 4; z++ {
		stFourFull.Players[0].SZone[z] = &state.CardInstance{Code: uint32(9000 + z), Position: protocol.PosFaceDown}
	}
	setFifth := ScorePromptAction(pr, encodeIdleCmd(4, 0), stFourFull, lookup)
	if setFifth >= epScore {
		t.Fatalf("expected End Phase (%.2f) > clogging 5th S/T zone (%.2f)", epScore, setFifth)
	}
}

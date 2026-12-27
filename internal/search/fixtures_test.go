package search

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

const (
	fixMalissDormouse    uint32 = 32061192
	fixMalissWhiteRabbit uint32 = 69272449
	fixMalissMarchHare   uint32 = 20938824
	fixLinguriboh        uint32 = 24842059
	fixTraptrixSera      uint32 = 73639099
	fixUpstartGoblin     uint32 = 70368879
	fixBrandedFusion     uint32 = 44362883
	fixNibiru            uint32 = 27204311
	fixImperm            uint32 = 10045474
	fixAshBlossom        uint32 = 14558127
	fixMaxxC             uint32 = 23434538
	fixFuwalos           uint32 = 42141493
	fixEffectVeiler      uint32 = 97268402
	fixDroll             uint32 = 94145021
	fixGhostBelle        uint32 = 73642296
	fixDDCrow            uint32 = 24508238
	fixBaronne           uint32 = 84815190
)

// TestPhase0FixtureTraptrixTurn7BattleContinuation encodes the Traptrix turn 7 step 141 case
// from inkling-cpu-ai-test.md: after clearing Sera, Dormouse (600 ATK) and March Hare (600 ATK)
// can still attack directly against an empty field instead of passing to MP2.
func TestPhase0FixtureTraptrixTurn7BattleContinuation(t *testing.T) {
	lookup := loadTestLookup(t)

	st := state.NewBoardState()
	st.Turn = 7
	st.TurnPlayer = 0
	st.SelfPlayer = 0
	st.Phase = protocol.PhaseBattleStart
	st.Players[0].LP = 4800
	st.Players[1].LP = 1100 // Dormouse + March Hare = 1200 direct lethal!
	st.Players[0].MZone[0] = &state.CardInstance{Code: fixMalissDormouse, Attack: 600, Defense: 300, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].MZone[1] = &state.CardInstance{Code: fixMalissMarchHare, Attack: 600, Defense: 300, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[1].Hand = []state.CardInstance{{Code: 0}, {Code: 0}}

	battlePrompt := &protocol.SelectBattleCmdPrompt{
		PlayerID: 0,
		Attackables: []protocol.AttackableCard{
			{Code: fixMalissDormouse, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0, DirectAttackable: true},
			{Code: fixMalissMarchHare, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1, DirectAttackable: true},
		},
		CanM2: true,
		CanEP: true,
	}

	eng := NewEngine(nil, lookup, Config{ThinkBudget: 0})
	res, err := eng.ChooseAction(context.Background(), st, battlePrompt, nil, nil, nil)
	if err != nil {
		t.Fatalf("ChooseAction: %v", err)
	}
	key := CanonicalActionKey(battlePrompt, res.Response)
	if key == "battle:2" || key == "battle:3" {
		t.Fatalf("expected direct attack continuation over passing to MP2/EP, got %q", key)
	}
}

// TestPhase0FixtureEmptyBoardNoBattlePhaseFalsePositive encodes Traptrix game 2 turn 10 step 239:
// with zero monsters on our board, tactical/root selection must not enter Battle Phase over End Phase.
func TestPhase0FixtureEmptyBoardNoBattlePhaseFalsePositive(t *testing.T) {
	lookup := loadTestLookup(t)

	st := state.NewBoardState()
	st.Turn = 10
	st.TurnPlayer = 0
	st.SelfPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[0].LP = 3400
	st.Players[1].LP = 5200
	st.Players[1].MZone[0] = &state.CardInstance{Code: fixTraptrixSera, Attack: 800, Position: protocol.PosFaceUpAttack, Public: true}

	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		CanBP:    true,
		CanEP:    true,
	}

	scoreBP := ScorePromptAction(idle, protocol.EncodeCmdResponse(6, 0), st, lookup)
	scoreEP := ScorePromptAction(idle, protocol.EncodeCmdResponse(7, 0), st, lookup)
	if scoreBP > scoreEP {
		t.Fatalf("empty board must not prefer Battle Phase (%.2f) over End Phase (%.2f)", scoreBP, scoreEP)
	}
}

// TestPhase0FixtureHandTrapDiscipline verifies that Ash Blossom holds on Upstart Goblin cantrip bait,
// fires on high-priority chokepoints (Branded Fusion / Maliss Dormouse), and never negates own chain.
func TestPhase0FixtureHandTrapDiscipline(t *testing.T) {
	lookup := loadTestLookup(t)

	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 1
	st.SelfPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[0].Hand = []state.CardInstance{{Code: fixAshBlossom}}
	st.Players[1].Hand = []state.CardInstance{{Code: 0}, {Code: 0}, {Code: 0}, {Code: 0}}

	chainPrompt := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Forced:   false,
		Chains: []protocol.ChainItem{
			{Code: fixAshBlossom, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand)}},
		},
	}

	// 1. Upstart Goblin is cantrip bait -> pass > use
	st.CurrentChain = []state.ChainLink{{Code: fixUpstartGoblin, Controller: 1}}
	useUpstart := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(0), st, lookup)
	passUpstart := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(-1), st, lookup)
	if useUpstart > passUpstart {
		t.Fatalf("Ash Blossom should hold on Upstart Goblin bait: use=%.2f > pass=%.2f", useUpstart, passUpstart)
	}

	// 2. Branded Fusion is primary chokepoint -> use > pass
	st.CurrentChain = []state.ChainLink{{Code: fixBrandedFusion, Controller: 1}}
	useBF := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(0), st, lookup)
	passBF := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(-1), st, lookup)
	if useBF <= passBF {
		t.Fatalf("Ash Blossom must chain to opponent Branded Fusion: use=%.2f <= pass=%.2f", useBF, passBF)
	}

	// 3. Maliss Dormouse is primary chokepoint -> use > pass
	st.CurrentChain = []state.ChainLink{{Code: fixMalissDormouse, Controller: 1}}
	useDormouse := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(0), st, lookup)
	passDormouse := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(-1), st, lookup)
	if useDormouse <= passDormouse {
		t.Fatalf("Ash Blossom must chain to opponent Maliss Dormouse: use=%.2f <= pass=%.2f", useDormouse, passDormouse)
	}

	// 4. Own Branded Fusion -> must never Ash own chain
	st.CurrentChain = []state.ChainLink{{Code: fixBrandedFusion, Controller: 0}}
	useOwn := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(0), st, lookup)
	passOwn := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(-1), st, lookup)
	if useOwn >= passOwn {
		t.Fatalf("Ash Blossom must never negate own Branded Fusion: use=%.2f >= pass=%.2f", useOwn, passOwn)
	}
}

// TestPhase0FixtureMalissMirrorStep6DormouseVsLinguriboh encodes the Maliss mirror step 6
// sequencing comparison across multiple opponent-hand hypotheses (Imperm / Ash / blank).
func TestPhase0FixtureMalissMirrorStep6DormouseVsLinguriboh(t *testing.T) {
	lookup := loadTestLookup(t)
	cdb := filepath.Join("..", "..", "data", "cards.cdb")
	scripts := filepath.Join("..", "..", "third_party", "scripts")

	env, err := ocgcore.NewEnv(cdb, scripts)
	if err != nil {
		t.Skipf("ocgcore env unavailable: %v", err)
	}
	defer env.Close()

	pool, err := ocgcore.NewWorkerPool(env, 2)
	if err != nil {
		t.Fatalf("NewWorkerPool: %v", err)
	}
	defer pool.Close()

	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.SelfPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.SelfSummonsThisTurn = 1
	st.Players[0].LP = 8000
	st.Players[1].LP = 8000
	st.Players[0].MZone[0] = &state.CardInstance{Code: fixMalissDormouse, Attack: 600, Defense: 300, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].Hand = []state.CardInstance{
		{Code: fixImperm},
		{Code: fixAshBlossom},
		{Code: fixMalissWhiteRabbit},
		{Code: fixMalissMarchHare},
	}
	st.Players[1].Hand = []state.CardInstance{{Code: 0}, {Code: 0}, {Code: 0}, {Code: 0}, {Code: 0}}

	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		Activatables: []protocol.ActivatableCard{
			{Code: fixMalissDormouse, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0},
		},
		SpSummonable: []protocol.IdleCard{
			{Code: fixLinguriboh, Controller: 0, Location: uint8(protocol.LocationExtra), Sequence: 0},
		},
		SSetable: []protocol.IdleCard{
			{Code: fixImperm, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0},
		},
		CanEP: true,
	}

	liveCtx := &LiveContext{
		SelfMainDeck: []uint32{
			fixMalissWhiteRabbit, fixMalissWhiteRabbit, fixMalissMarchHare, fixMalissDormouse,
			fixImperm, fixImperm, fixAshBlossom, fixAshBlossom,
		},
		SelfExtraDeck: []uint32{fixLinguriboh},
		OppFallbackPool: []uint32{
			fixImperm, fixAshBlossom, fixMaxxC, fixMalissDormouse, fixMalissWhiteRabbit,
		},
	}

	eng := NewEngine(pool, lookup, Config{
		ThinkBudget:      150 * time.Millisecond,
		MaxWorkers:       2,
		GumbelNoiseScale: -1, // deterministic tie-breaking in fixture
		Seed:             20270106,
	})
	res, err := eng.ChooseAction(context.Background(), st, idle, nil, nil, liveCtx)
	if err != nil {
		t.Fatalf("ChooseAction: %v", err)
	}
	key := CanonicalActionKey(idle, res.Response)
	if key == "idle:7" {
		t.Fatalf("Maliss step 6 fixture must not pass to End Phase with Dormouse + Linguriboh live; got %q", key)
	}
	if len(res.Response) == 0 {
		t.Fatalf("expected non-empty response")
	}
}

// TestPhase0FixtureLethalOverPass verifies Battle Phase prefers lethal attacks over passing when
// opponent has a face-up blocker and we have overwhelming ATK.
func TestPhase0FixtureLethalOverPass(t *testing.T) {
	lookup := loadTestLookup(t)

	st := state.NewBoardState()
	st.Turn = 3
	st.TurnPlayer = 0
	st.SelfPlayer = 0
	st.Phase = protocol.PhaseBattleStart
	st.Players[0].LP = 8000
	st.Players[1].LP = 2200
	st.Players[0].MZone[0] = &state.CardInstance{Code: fixBaronne, Attack: 3000, Defense: 2400, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[1].MZone[0] = &state.CardInstance{Code: fixTraptrixSera, Attack: 800, Position: protocol.PosFaceUpAttack, Public: true}

	battlePrompt := &protocol.SelectBattleCmdPrompt{
		PlayerID: 0,
		Attackables: []protocol.AttackableCard{
			{Code: fixBaronne, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0},
		},
		CanM2: true,
		CanEP: true,
	}

	eng := NewEngine(nil, lookup, Config{ThinkBudget: 0})
	res, err := eng.ChooseAction(context.Background(), st, battlePrompt, nil, nil, nil)
	if err != nil {
		t.Fatalf("ChooseAction: %v", err)
	}
	key := CanonicalActionKey(battlePrompt, res.Response)
	if key == "battle:2" || key == "battle:3" {
		t.Fatalf("expected Baronne lethal attack over Sera (3000 - 800 = 2200 >= 2200 LP), got %q", key)
	}
}

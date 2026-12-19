package search

import (
	"encoding/binary"
	"strings"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestInferOpponentArchetypeBo3Carryover(t *testing.T) {
	// Game 2 Turn 1: opponent has revealed nothing yet in the current game,
	// but OppMatchSeenCards carries cards seen in Game 1.
	st := state.NewBoardState()
	st.SelfPlayer = 0

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			10001: {ID: 10001, Type: protocol.TypeMonster, Setcodes: [4]uint16{0x115}},
			10002: {ID: 10002, Type: protocol.TypeSpell, Setcodes: [4]uint16{0x115}},
			10003: {ID: 10003, Type: protocol.TypeLink, Setcodes: [4]uint16{0x115}},
		},
	}
	liveCtx := &LiveContext{
		OppDeckProfiles: map[string][]uint32{
			"Sky Striker": {10001, 10001, 10001, 10002, 10002, 10003},
		},
		OppMatchSeenCards: []uint32{10001, 10002},
	}

	arch, rem := InferOpponentArchetype(st, 1, liveCtx, lookup)
	if arch != "Sky Striker" {
		t.Fatalf("expected Bo3 carryover archetype Sky Striker, got %q", arch)
	}
	// None of the Game 1 cards have been revealed in Game 2 yet, so all 5 Main Deck copies should remain.
	if len(rem) != 5 {
		t.Fatalf("expected 5 remaining Main Deck copies (excluding Link 10003), got %d (%v)", len(rem), rem)
	}

	// Once 1 copy of 10001 is revealed in Game 2 GY, only that copy is subtracted.
	st.Players[1].Grave = append(st.Players[1].Grave, state.CardInstance{Code: 10001, Public: true})
	arch2, rem2 := InferOpponentArchetype(st, 1, liveCtx, lookup)
	if arch2 != "Sky Striker" || len(rem2) != 4 {
		t.Fatalf("expected Sky Striker with 4 remaining copies, got %q len=%d", arch2, len(rem2))
	}
}

func TestInferOpponentArchetypeDynamicRogueSynthesis(t *testing.T) {
	st := state.NewBoardState()
	st.SelfPlayer = 0
	st.Players[1].Grave = append(st.Players[1].Grave, state.CardInstance{Code: 20001, Public: true})

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			20001: {ID: 20001, Type: protocol.TypeMonster, Setcodes: [4]uint16{0x0abc}},
			20002: {ID: 20002, Type: protocol.TypeSpell, Setcodes: [4]uint16{0x0abc}},
			20003: {ID: 20003, Type: protocol.TypeTrap, Setcodes: [4]uint16{0x0abc}},
			20004: {ID: 20004, Type: protocol.TypeFusion, Setcodes: [4]uint16{0x0abc}},
		},
		BySetcode: map[uint16][]uint32{
			0x0abc: {20001, 20002, 20003},
		},
	}
	liveCtx := &LiveContext{
		OppDeckProfiles: nil, // Unlisted/rogue deck
	}

	arch, rem := InferOpponentArchetype(st, 1, liveCtx, lookup)
	if !strings.HasPrefix(arch, "Rogue(") {
		t.Fatalf("expected Rogue(...) dynamic archetype, got %q", arch)
	}
	has20001, has20002, has20003 := false, false, false
	for _, c := range rem {
		if c == 20001 {
			has20001 = true
		}
		if c == 20002 {
			has20002 = true
		}
		if c == 20003 {
			has20003 = true
		}
		if c == 20004 {
			t.Fatalf("Extra Deck monster 20004 should not appear in Main Deck pool")
		}
	}
	if !has20001 || !has20002 || !has20003 {
		t.Fatalf("expected synthesized rogue pool to contain observed card and setcode siblings, got %v", rem)
	}
}

func TestBeliefTrackerPositiveSeedAndCopyDepletion(t *testing.T) {
	bt := NewBeliefTracker()
	const ash uint32 = 14558127

	// Positive Bo3 seeding raises Ash weight and HandTrapInjectionProb above baseline.
	bt.SeedMatchSeenCards([]uint32{ash, ash}, nil)
	if w := bt.Weight(ash); w < 1.9 {
		t.Fatalf("expected seeded Ash weight >= 1.9, got %.3f", w)
	}
	if p := bt.HandTrapInjectionProb(0.50); p <= 0.50 {
		t.Fatalf("expected HandTrapInjectionProb to scale up with positive evidence, got %.3f", p)
	}

	// Copy-count depletion in opponent's GY should monotonically lower remaining unseen weight.
	st := state.NewBoardState()
	st.SelfPlayer = 0
	st.Turn = 1
	st.TurnPlayer = 0

	st.Players[1].Grave = append(st.Players[1].Grave, state.CardInstance{Code: ash, Public: true})
	bt.ObserveStateDelta(st, 0, nil)
	w1 := bt.Weight(ash)

	st.Players[1].Grave = append(st.Players[1].Grave, state.CardInstance{Code: ash, Public: true})
	bt.ObserveStateDelta(st, 0, nil)
	w2 := bt.Weight(ash)

	st.Players[1].Grave = append(st.Players[1].Grave, state.CardInstance{Code: ash, Public: true})
	bt.ObserveStateDelta(st, 0, nil)
	w3 := bt.Weight(ash)

	if !(w1 > w2 && w2 > w3) {
		t.Fatalf("expected monotonic copy-count depletion: w1=%.3f w2=%.3f w3=%.3f", w1, w2, w3)
	}
	if w3 > 0.15 {
		t.Fatalf("expected 3 seen copies of Ash to heavily deplete remaining weight, got %.3f", w3)
	}
}

func TestBeliefTrackerProtocolPassAndActivation(t *testing.T) {
	bt := NewBeliefTracker()
	const ash uint32 = 14558127
	const veiler uint32 = 97268402

	st := state.NewBoardState()
	st.SelfPlayer = 0
	st.Turn = 1
	st.TurnPlayer = 0
	st.Players[1].Hand = []state.CardInstance{{Code: 0}, {Code: 0}, {Code: 0}}

	// Build a classic EDOPro MsgMove (24B): self searches Deck -> Hand.
	moveBody := make([]byte, 24)
	binary.LittleEndian.PutUint32(moveBody[0:4], 12345)
	moveBody[4] = 0 // prevCon = self
	moveBody[5] = uint8(protocol.LocationDeck)
	moveBody[14] = 0 // currCon = self
	moveBody[15] = uint8(protocol.LocationHand)

	bt.ObserveProtocolMsg(protocol.RawMsg{Type: protocol.MsgMove, Body: moveBody}, protocol.DialectEDOPro, st, 0, nil)
	// Opponent does not chain; chain ends -> search pass window commits.
	bt.ObserveProtocolMsg(protocol.RawMsg{Type: protocol.MsgChainEnd}, protocol.DialectEDOPro, st, 0, nil)

	if w := bt.Weight(ash); w >= 0.99 {
		t.Fatalf("expected Ash weight to decay after uncontested search window, got %.3f", w)
	}

	// Now arm a summon window, but opponent chains Effect Veiler from Hand -> cancels pass decay & boosts Veiler prior.
	summonBody := make([]byte, 5)
	binary.LittleEndian.PutUint32(summonBody[0:4], 54321)
	summonBody[4] = 0 // self summons
	bt.ObserveProtocolMsg(protocol.RawMsg{Type: protocol.MsgSummoning, Body: summonBody}, protocol.DialectEDOPro, st, 0, nil)

	chainBody := make([]byte, 20)
	binary.LittleEndian.PutUint32(chainBody[0:4], veiler)
	chainBody[14] = 1 // opponent chains
	chainBody[15] = uint8(protocol.LocationHand)
	bt.ObserveProtocolMsg(protocol.RawMsg{Type: protocol.MsgChaining, Body: chainBody}, protocol.DialectEDOPro, st, 0, nil)
	bt.ObserveProtocolMsg(protocol.RawMsg{Type: protocol.MsgChainEnd}, protocol.DialectEDOPro, st, 0, nil)

	if w := bt.Weight(veiler); w <= 1.0 {
		t.Fatalf("expected Veiler weight to boost (>1.0) after live activation from hand, got %.3f", w)
	}
}

func TestLivePostureAdaptation(t *testing.T) {
	// Even board on Turn 2 -> Neutral.
	even := state.NewBoardState()
	even.Turn = 2
	even.TurnPlayer = 0
	even.Players[0].LP = 8000
	even.Players[1].LP = 8000
	even.Players[0].Hand = make([]state.CardInstance, 4)
	even.Players[1].Hand = make([]state.CardInstance, 4)
	if p := computeLivePosture(even, 0); p.Mode != PostureNeutral || p.ExplorationCMult != 1.0 {
		t.Fatalf("expected PostureNeutral on even board, got %+v", p)
	}

	// Ahead board (+3 cards) -> PostureAhead (tighter C, higher HT respect).
	ahead := state.NewBoardState()
	ahead.Turn = 3
	ahead.TurnPlayer = 0
	ahead.Players[0].LP = 8000
	ahead.Players[1].LP = 6000
	ahead.Players[0].Hand = make([]state.CardInstance, 5)
	ahead.Players[1].Hand = make([]state.CardInstance, 2)
	if p := computeLivePosture(ahead, 0); p.Mode != PostureAhead || p.ExplorationCMult >= 1.0 || p.HandTrapProbMult <= 1.0 {
		t.Fatalf("expected PostureAhead with tighter C and higher HT respect, got %+v", p)
	}

	// Behind board (-3 cards, low LP) -> PostureBehind (wider C, lower HT paranoia).
	behind := state.NewBoardState()
	behind.Turn = 4
	behind.TurnPlayer = 0
	behind.Players[0].LP = 2000
	behind.Players[1].LP = 7500
	behind.Players[0].Hand = make([]state.CardInstance, 2)
	behind.Players[1].Hand = make([]state.CardInstance, 5)
	if p := computeLivePosture(behind, 0); p.Mode != PostureBehind || p.ExplorationCMult <= 1.0 || p.HandTrapProbMult >= 1.0 {
		t.Fatalf("expected PostureBehind with wider C and lower HT paranoia, got %+v", p)
	}
}

func TestMOObserverTableWithinTurnPersistence(t *testing.T) {
	e := NewEngine(nil, nil, Config{})
	e.ensureTurnMemory(1)
	e.moTable.Record(1, 0xdeadbeef, protocol.MsgSelectChain, "chain:14558127", 0.75)

	// Same turn (next prompt): observer stats must persist.
	e.ensureTurnMemory(1)
	visits, mean := e.moTable.Lookup(1, 0xdeadbeef, protocol.MsgSelectChain, "chain:14558127")
	if visits != 1 || mean < 0.7 {
		t.Fatalf("expected moTable stats to persist within turn 1, got visits=%d mean=%.3f", visits, mean)
	}

	// Turn change: observer stats should reset cleanly.
	e.ensureTurnMemory(2)
	visits2, _ := e.moTable.Lookup(1, 0xdeadbeef, protocol.MsgSelectChain, "chain:14558127")
	if visits2 != 0 {
		t.Fatalf("expected moTable stats to reset on turn change, got visits=%d", visits2)
	}
}

func TestInferOpponentArchetypeCurrentGameOverridesStaleCarryover(t *testing.T) {
	// Rematch scenario: Game 1 carryover had 4 Sky Striker cards, but opponent switched
	// to Blue-Eyes and revealed 2 Blue-Eyes cards in the current game.
	st := state.NewBoardState()
	st.SelfPlayer = 0
	st.Players[1].Grave = []state.CardInstance{
		{Code: 30001, Public: true},
		{Code: 30002, Public: true},
	}

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			10001: {ID: 10001, Type: protocol.TypeMonster, Setcodes: [4]uint16{0x115}},
			10002: {ID: 10002, Type: protocol.TypeSpell, Setcodes: [4]uint16{0x115}},
			10004: {ID: 10004, Type: protocol.TypeSpell, Setcodes: [4]uint16{0x115}},
			10005: {ID: 10005, Type: protocol.TypeSpell, Setcodes: [4]uint16{0x115}},
			30001: {ID: 30001, Type: protocol.TypeMonster, Setcodes: [4]uint16{0xdd}},
			30002: {ID: 30002, Type: protocol.TypeSpell, Setcodes: [4]uint16{0xdd}},
		},
	}
	liveCtx := &LiveContext{
		OppDeckProfiles: map[string][]uint32{
			"Sky Striker": {10001, 10002, 10004, 10005},
			"Blue-Eyes":   {30001, 30001, 30002, 30002},
		},
		OppMatchSeenCards: []uint32{10001, 10002, 10004, 10005},
	}

	arch, _ := InferOpponentArchetype(st, 1, liveCtx, lookup)
	if arch != "Blue-Eyes" {
		t.Fatalf("expected current-game reveals to override stale carryover and infer Blue-Eyes, got %q", arch)
	}
}

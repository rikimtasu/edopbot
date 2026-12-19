package search

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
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

func TestEndBoardProtectionAndBoardWipeResilience(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			// Fragile 2500/2000 beatstick
			70001: {ID: 70001, ATK: 2500, DEF: 2000, Type: protocol.TypeMonster | protocol.TypeEffect},
			// Protected 2500/2000 boss (indestructible + untargetable)
			70002: {ID: 70002, ATK: 2500, DEF: 2000, Type: protocol.TypeMonster | protocol.TypeEffect},
			// Omni-negate boss
			70003: {ID: 70003, ATK: 3000, DEF: 2400, Type: protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
				Scores: [carddb.NumRoles]float64{carddb.IdxOmniNegate: 1.0}},
		},
		Protections: map[uint32]ProtectionMask{
			70002: ProtEffectIndestructible | ProtUntargetable,
		},
	}

	// 1. Protected boss outscores identical-stat fragile monster.
	stFragile := state.NewBoardState()
	stFragile.Turn = 1
	stFragile.TurnPlayer = 0
	stFragile.Players[0].MZone[0] = &state.CardInstance{Code: 70001, Attack: 2500, Defense: 2000, Position: protocol.PosFaceUpDefense, Public: true}

	stProtected := state.NewBoardState()
	stProtected.Turn = 1
	stProtected.TurnPlayer = 0
	stProtected.Players[0].MZone[0] = &state.CardInstance{Code: 70002, Attack: 2500, Defense: 2000, Position: protocol.PosFaceUpDefense, Public: true}

	if ScoreBoard(stProtected, 0, lookup) <= ScoreBoard(stFragile, 0, lookup)+1.0 {
		t.Fatalf("expected protected boss (%.2f) to strongly outscore fragile monster (%.2f)",
			ScoreBoard(stProtected, 0, lookup), ScoreBoard(stFragile, 0, lookup))
	}

	// 2. Turn-1 Lightning Storm guard: 3 non-Link monsters in Defense outscore 3 in Attack without S/T negate.
	stATK := state.NewBoardState()
	stATK.Turn = 1
	stATK.TurnPlayer = 0
	stDEF := state.NewBoardState()
	stDEF.Turn = 1
	stDEF.TurnPlayer = 0
	for i := 0; i < 3; i++ {
		stATK.Players[0].MZone[i] = &state.CardInstance{Code: 70001, Attack: 2500, Defense: 2000, Position: protocol.PosFaceUpAttack, Public: true}
		stDEF.Players[0].MZone[i] = &state.CardInstance{Code: 70001, Attack: 2500, Defense: 2000, Position: protocol.PosFaceUpDefense, Public: true}
	}
	if endBoardProtectionAndWipeBias(stDEF, 0, lookup) <= endBoardProtectionAndWipeBias(stATK, 0, lookup) {
		t.Fatalf("expected Defense board wipe bias (%.2f) > Attack board wipe bias (%.2f) on Turn 1",
			endBoardProtectionAndWipeBias(stDEF, 0, lookup), endBoardProtectionAndWipeBias(stATK, 0, lookup))
	}

	// 3. Adding an Omni-negate anchor removes board-wipe exposure penalty and adds anchor bonus.
	stAnchor := state.NewBoardState()
	stAnchor.Turn = 1
	stAnchor.TurnPlayer = 0
	stAnchor.Players[0].MZone[0] = &state.CardInstance{Code: 70003, Attack: 3000, Defense: 2400, Position: protocol.PosFaceUpDefense, Public: true}
	stAnchor.Players[0].MZone[1] = &state.CardInstance{Code: 70001, Attack: 2500, Defense: 2000, Position: protocol.PosFaceUpDefense, Public: true}
	if endBoardProtectionAndWipeBias(stAnchor, 0, lookup) <= 0.5 {
		t.Fatalf("expected positive anchor protection bias with omni-negate + 2 monsters, got %.2f",
			endBoardProtectionAndWipeBias(stAnchor, 0, lookup))
	}
}

func TestSelectPositionAvoidsLightningStormOnTurn1AndMP2(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			// Baronne-like 3000/2400 omni-negate
			80001: {ID: 80001, ATK: 3000, DEF: 2400, Type: protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
				Scores: [carddb.NumRoles]float64{carddb.IdxOmniNegate: 1.0}},
			// 3000/0 glass cannon
			80002: {ID: 80002, ATK: 3000, DEF: 0, Type: protocol.TypeMonster | protocol.TypeEffect},
		},
	}
	atkResp := make([]byte, 4)
	binary.LittleEndian.PutUint32(atkResp, protocol.PosFaceUpAttack)
	defResp := make([]byte, 4)
	binary.LittleEndian.PutUint32(defResp, protocol.PosFaceUpDefense)

	bossPrompt := &protocol.SelectPositionPrompt{PlayerID: 0, Code: 80001}
	glassPrompt := &protocol.SelectPositionPrompt{PlayerID: 0, Code: 80002}

	// Turn 1 going first: 3000/2400 boss prefers Defense to dodge Lightning Storm.
	stT1 := state.NewBoardState()
	stT1.Turn = 1
	stT1.TurnPlayer = 0
	stT1.Phase = protocol.PhaseMain1
	if ScorePromptAction(bossPrompt, defResp, stT1, lookup) <= ScorePromptAction(bossPrompt, atkResp, stT1, lookup) {
		t.Fatalf("expected 3000/2400 boss to prefer Face-Up Defense on Turn 1")
	}

	// Turn 2 MP2 (after Battle Phase): 3000/2400 boss also prefers Defense.
	stMP2 := state.NewBoardState()
	stMP2.Turn = 2
	stMP2.TurnPlayer = 0
	stMP2.Phase = protocol.PhaseMain2
	if ScorePromptAction(bossPrompt, defResp, stMP2, lookup) <= ScorePromptAction(bossPrompt, atkResp, stMP2, lookup) {
		t.Fatalf("expected 3000/2400 boss to prefer Face-Up Defense in Main Phase 2")
	}

	// Turn 2 MP1 (Battle Phase available): 3000/2400 boss prefers Attack.
	stMP1 := state.NewBoardState()
	stMP1.Turn = 2
	stMP1.TurnPlayer = 0
	stMP1.Phase = protocol.PhaseMain1
	if ScorePromptAction(bossPrompt, atkResp, stMP1, lookup) <= ScorePromptAction(bossPrompt, defResp, stMP1, lookup) {
		t.Fatalf("expected 3000/2400 boss to prefer Face-Up Attack in Turn 2 MP1")
	}

	// Turn 1 going first: 3000/0 glass cannon still prefers Attack.
	if ScorePromptAction(glassPrompt, atkResp, stT1, lookup) <= ScorePromptAction(glassPrompt, defResp, stT1, lookup) {
		t.Fatalf("expected 3000/0 glass cannon to prefer Face-Up Attack even on Turn 1")
	}
}

func TestDualThreatBossNegateBreakOTKBonus(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			// Single-role negate monster (2200 ATK, no board-break)
			90001: {ID: 90001, ATK: 2200, DEF: 2000, Type: protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
				Scores: [carddb.NumRoles]float64{carddb.IdxOmniNegate: 1.0}},
			// Triple-threat boss: omni-negate + board-break + 3000 ATK OTK body (Baronne/Varudras profile)
			90002: {ID: 90002, ATK: 3000, DEF: 2400, Type: protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
				Scores: [carddb.NumRoles]float64{carddb.IdxOmniNegate: 1.0, carddb.IdxBoardBreaker: 0.8, carddb.IdxBossPayoff: 0.8}},
		},
	}

	stSingle := state.NewBoardState()
	stSingle.Turn = 1
	stSingle.TurnPlayer = 0
	stSingle.Players[0].MZone[0] = &state.CardInstance{Code: 90001, Attack: 2200, Defense: 2000, Position: protocol.PosFaceUpDefense, Public: true}

	stTriple := state.NewBoardState()
	stTriple.Turn = 1
	stTriple.TurnPlayer = 0
	stTriple.Players[0].MZone[0] = &state.CardInstance{Code: 90002, Attack: 3000, Defense: 2400, Position: protocol.PosFaceUpDefense, Public: true}

	bSingle := endBoardProtectionAndWipeBias(stSingle, 0, lookup)
	bTriple := endBoardProtectionAndWipeBias(stTriple, 0, lookup)
	if bTriple-bSingle < 1.2 {
		t.Fatalf("expected triple-threat negate+break+OTK boss bias (%.2f) to beat single-role negate (%.2f) by >= 1.2", bTriple, bSingle)
	}
}

func TestActivationLockAndBoardDestroyShieldProtection(t *testing.T) {
	dweller := &carddb.CardRecord{
		ID:   21044178,
		Type: protocol.TypeMonster | protocol.TypeXyz | protocol.TypeEffect,
		Desc: "Once per turn (Quick Effect): You can detach 1 material from this card; your opponent cannot activate any card effects in their GY this turn.",
	}
	dingirsu := &carddb.CardRecord{
		ID:   93854893,
		Type: protocol.TypeMonster | protocol.TypeXyz | protocol.TypeEffect,
		Desc: "If a card(s) you control would be destroyed by battle or card effect, you can detach 1 material from this card instead.",
	}
	stardust := &carddb.CardRecord{
		ID:   44508094,
		Type: protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
		Desc: "When a card or effect is activated that would destroy a card(s) on the field (Quick Effect): You can Tribute this card; negate the activation, and if you do, destroy it.",
	}
	if !CardProtections(dweller).Has(ProtActivationLock) {
		t.Fatalf("expected Abyss Dweller to parse ProtActivationLock")
	}
	if !CardProtections(dingirsu).Has(ProtBoardDestroyShield) {
		t.Fatalf("expected Dingirsu to parse ProtBoardDestroyShield")
	}
	if !CardProtections(stardust).Has(ProtBoardDestroyShield) {
		t.Fatalf("expected Stardust Dragon to parse ProtBoardDestroyShield")
	}

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			21044178: dweller,
			93854893: dingirsu,
			70001:    {ID: 70001, ATK: 2500, DEF: 2000, Type: protocol.TypeMonster | protocol.TypeEffect},
		},
		Protections: map[uint32]ProtectionMask{
			21044178: CardProtections(dweller),
			93854893: CardProtections(dingirsu),
		},
	}

	stProtected := state.NewBoardState()
	stProtected.Turn = 1
	stProtected.TurnPlayer = 0
	stProtected.Players[0].MZone[0] = &state.CardInstance{Code: 93854893, Attack: 2600, Defense: 2100, OverlayCount: 2, Position: protocol.PosFaceUpDefense, Public: true}
	stProtected.Players[0].MZone[1] = &state.CardInstance{Code: 21044178, Attack: 1700, Defense: 1400, OverlayCount: 2, Position: protocol.PosFaceUpDefense, Public: true}

	if b := endBoardProtectionAndWipeBias(stProtected, 0, lookup); b < 3.0 {
		t.Fatalf("expected strong end-board protection bias (>= 3.0) for Dingirsu + Abyss Dweller, got %.2f", b)
	}

	// Verify modern untargetable phrasing (Avramax / Yazi / Borreload) parses ProtUntargetable.
	avramax := &carddb.CardRecord{
		ID:   21887175,
		Type: protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
		Desc: "While this Link Summoned card is on the field, your opponent cannot target this card with card effects, also their monsters cannot target monsters for attacks, except this one.",
	}
	if !CardProtections(avramax).Has(ProtUntargetable) {
		t.Fatalf("expected Avramax 'your opponent cannot target this card' phrasing to parse ProtUntargetable")
	}

	// Verify Turn-1 Extra Deck Special Summon calls protected end-board bosses (Avramax / Dingirsu)
	// without triggering the Going-2nd beatstick penalty.
	lookup.Cards[21887175] = avramax
	lookup.Protections[21887175] = CardProtections(avramax)
	lookup.Cards[85289965] = &carddb.CardRecord{
		ID: 85289965, ATK: 3000, Type: protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
		Desc: "Cannot be destroyed by battle.",
	}
	stT1 := state.NewBoardState()
	stT1.Turn = 1
	stT1.TurnPlayer = 0
	stT1.Phase = protocol.PhaseMain1
	stT1.Players[0].MZone[0] = &state.CardInstance{Code: 70001, Attack: 1500, Position: protocol.PosFaceUpAttack, Public: true}
	stT1.Players[0].MZone[1] = &state.CardInstance{Code: 70001, Attack: 1500, Position: protocol.PosFaceUpAttack, Public: true}
	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		SpSummonable: []protocol.IdleCard{
			{Code: 21887175, Location: uint8(protocol.LocationExtra), Sequence: 0}, // Avramax (untargetable end-board boss)
			{Code: 85289965, Location: uint8(protocol.LocationExtra), Sequence: 1}, // Pure Going-2nd beatstick
		},
	}
	scAvramax := ScorePromptAction(idle, protocol.EncodeCmdResponse(1, 0), stT1, lookup)
	scBeatstick := ScorePromptAction(idle, protocol.EncodeCmdResponse(1, 1), stT1, lookup)
	if scAvramax <= scBeatstick+5.0 {
		t.Fatalf("expected Turn-1 Avramax summon (%.2f) to strongly outscore Going-2nd beatstick (%.2f)", scAvramax, scBeatstick)
	}
}

func TestCardMonsterEffectsCoverage(t *testing.T) {
	cases := []struct {
		name string
		rec  *carddb.CardRecord
		want MonsterEffectMask
	}{
		{
			name: "S:P Little Knight (non-destruct banish + GY disrupt + quick self-dodge)",
			rec: &carddb.CardRecord{
				ID:   29301450,
				Type: protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
				Desc: "If this card is Link Summoned using a Fusion, Synchro, Xyz, or Link Monster as material: You can target 1 card on the field or in either GY; banish it. When your opponent activates a card or effect (Quick Effect): You can target 2 face-up monsters on the field, including a monster you control; banish both until the End Phase.",
			},
			want: EffNonDestructRemoval | EffGYDisruption | EffSelfDodgeTagOut,
		},
		{
			name: "Underworld Goddess (tribute/use opponent monster as Link material)",
			rec: &carddb.CardRecord{
				ID:   98127546,
				Type: protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
				Desc: "You can also use 1 monster your opponent controls as material to Link Summon this card. If this card is Link Summoned: You can negate the effects of all face-up monsters your opponent currently controls.",
			},
			want: EffTributeOppRemove,
		},
		{
			name: "Borreload Dragon (control steal + battle trick + chain lock)",
			rec: &carddb.CardRecord{
				ID:   31833038,
				Type: protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
				Desc: "Neither player can target this card with monster effects. Once per turn (Quick Effect): You can target 1 face-up monster on the field; it loses 500 ATK/DEF. Your opponent cannot activate cards or effects in response to this effect's activation. At the start of the Damage Step, if this card attacks an opponent's monster: You can place that opponent's monster in a zone this card points to and take control of it.",
			},
			want: EffControlSteal | EffChainLock,
		},
		{
			name: "El Shaddoll Winda (summon lock)",
			rec: &carddb.CardRecord{
				ID:   94977269,
				Type: protocol.TypeMonster | protocol.TypeFusion | protocol.TypeEffect,
				Desc: "Cannot be destroyed by an opponent's card effects. Each player can only Special Summon monster(s) once per turn while this card is face-up on the field.",
			},
			want: EffSummonLock,
		},
		{
			name: "Kashtira Arise-Heart (macro redirect + attach non-destruct)",
			rec: &carddb.CardRecord{
				ID:   48626373,
				Type: protocol.TypeMonster | protocol.TypeXyz | protocol.TypeEffect,
				Desc: "Any card sent to the GY is banished instead. Once per Chain, each time a card(s) is banished: Attach 1 banished card to this card as material.",
			},
			want: EffMacroRedirect | EffNonDestructRemoval,
		},
		{
			name: "Gustav Max (burn closer)",
			rec: &carddb.CardRecord{
				ID:   56910167,
				Type: protocol.TypeMonster | protocol.TypeXyz | protocol.TypeEffect,
				Desc: "Once per turn: You can detach 1 material from this card; inflict 2000 damage to your opponent.",
			},
			want: EffBurnOrTax,
		},
		{
			name: "Number 38 Hope Harbinger (Spell/Trap negate)",
			rec: &carddb.CardRecord{
				ID:   63767246,
				Type: protocol.TypeMonster | protocol.TypeXyz | protocol.TypeEffect,
				Desc: "Once per turn, when a Spell Card or effect is activated on the field (Quick Effect): You can negate that effect, and if you do, attach that card to this card as material.",
			},
			want: EffNegateSpellTrap | EffNonDestructRemoval,
		},
		{
			name: "Ultimate Conductor Tyranno (flip face-down + battle trick)",
			rec: &carddb.CardRecord{
				ID:   18940556,
				Type: protocol.TypeMonster | protocol.TypeEffect,
				Desc: "Once per turn, during the Main Phase (Quick Effect): You can destroy 1 monster in your hand or field, and if you do, change all face-up monsters your opponent controls to face-down Defense Position. At the start of the Damage Step, if this card attacks a Defense Position monster: You can inflict 1000 damage to your opponent, and if you do, send that Defense Position monster to the GY.",
			},
			want: EffFlipOrStatDebuff | EffBurnOrTax,
		},
		{
			name: "Avramax (damage-step combat trick)",
			rec: &carddb.CardRecord{
				ID:   21887175,
				Type: protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
				Desc: "Once per battle, during damage calculation, if this card battles a Special Summoned monster (Quick Effect): You can make this card gain ATK equal to that opponent's monster's ATK during that damage calculation only.",
			},
			want: EffBattleTrickOrLock,
		},
	}

	for _, tc := range cases {
		got := CardMonsterEffects(tc.rec)
		if (got & tc.want) != tc.want {
			t.Errorf("%s: got mask %#x, missing expected bits %#x", tc.name, uint32(got), uint32(tc.want&^got))
		}
	}
}

func TestMonsterEffectTacticalScoring(t *testing.T) {
	tower := &carddb.CardRecord{
		ID: 80001, ATK: 3500, Type: protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
		Desc: "Unaffected by your opponent's activated effects.",
	}
	goddess := &carddb.CardRecord{
		ID: 98127546, ATK: 3000, Type: protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
		Desc: "You can also use 1 monster your opponent controls as material to Link Summon this card.",
	}
	vanillaLink := &carddb.CardRecord{
		ID: 80002, ATK: 3000, Type: protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
		Desc: "A regular Link beatstick.",
	}
	gustav := &carddb.CardRecord{
		ID: 56910167, ATK: 3000, Type: protocol.TypeMonster | protocol.TypeXyz | protocol.TypeEffect,
		Desc: "Once per turn: You can detach 1 material from this card; inflict 2000 damage to your opponent.",
	}
	spKnight := &carddb.CardRecord{
		ID: 29301450, ATK: 1600, Type: protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
		Desc: "When your opponent activates a card or effect (Quick Effect): You can target 2 face-up monsters on the field, including a monster you control; banish both until the End Phase.",
	}
	raigeki := &carddb.CardRecord{
		ID: 12580477, Type: protocol.TypeSpell,
		Desc:     "Destroy all monsters your opponent controls.",
		RoleMask: carddb.RoleBoardBreaker,
		Scores:   [carddb.NumRoles]float64{carddb.IdxBoardBreaker: 0.9},
	}
	bystial := &carddb.CardRecord{
		ID: 33854624, ATK: 2500, Type: protocol.TypeMonster | protocol.TypeEffect,
		Desc: "You can target 1 LIGHT or DARK monster in either GY; banish it, and if you do, Special Summon this card from your hand.",
	}
	hopeHarbinger := &carddb.CardRecord{
		ID: 63767246, ATK: 3000, DEF: 2500, Type: protocol.TypeMonster | protocol.TypeXyz | protocol.TypeEffect,
		Desc: "Once per turn, when a Spell Card or effect is activated on the field (Quick Effect): You can negate that effect, and if you do, attach that card to this card as material.",
	}
	winda := &carddb.CardRecord{
		ID: 94977269, ATK: 2200, DEF: 800, Type: protocol.TypeMonster | protocol.TypeFusion | protocol.TypeEffect,
		Desc: "Cannot be destroyed by card effects. Each player can only Special Summon monster(s) once per turn.",
	}

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			80001:    tower,
			98127546: goddess,
			80002:    vanillaLink,
			56910167: gustav,
			29301450: spKnight,
			12580477: raigeki,
			33854624: bystial,
			63767246: hopeHarbinger,
			94977269: winda,
		},
		Protections: map[uint32]ProtectionMask{
			80001:    CardProtections(tower),
			94977269: CardProtections(winda),
		},
	}

	// 1. Against an Unaffected tower, Underworld Goddess outscores an equal-ATK vanilla Link.
	stTower := state.NewBoardState()
	stTower.Turn = 2
	stTower.TurnPlayer = 0
	stTower.Phase = protocol.PhaseMain1
	stTower.Players[1].MZone[0] = &state.CardInstance{Code: 80001, Attack: 3500, Position: protocol.PosFaceUpAttack, Public: true}
	idleTower := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		SpSummonable: []protocol.IdleCard{
			{Code: 98127546, Location: uint8(protocol.LocationExtra), Sequence: 0},
			{Code: 80002, Location: uint8(protocol.LocationExtra), Sequence: 1},
		},
	}
	scGoddess := ScorePromptAction(idleTower, protocol.EncodeCmdResponse(1, 0), stTower, lookup)
	scVanilla := ScorePromptAction(idleTower, protocol.EncodeCmdResponse(1, 1), stTower, lookup)
	if scGoddess <= scVanilla+3.5 {
		t.Fatalf("expected Underworld Goddess (%.2f) to strongly outscore vanilla Link (%.2f) vs Unaffected tower", scGoddess, scVanilla)
	}

	// 2. At oppLP <= 2000, Gustav Max burn activation is strongly prioritized over high-LP state.
	stLowLP := state.NewBoardState()
	stLowLP.Turn = 2
	stLowLP.TurnPlayer = 0
	stLowLP.Phase = protocol.PhaseMain1
	stLowLP.Players[1].LP = 1800
	stHighLP := state.NewBoardState()
	stHighLP.Turn = 2
	stHighLP.TurnPlayer = 0
	stHighLP.Phase = protocol.PhaseMain1
	stHighLP.Players[1].LP = 8000
	idleBurn := &protocol.SelectIdleCmdPrompt{
		PlayerID:     0,
		Activatables: []protocol.ActivatableCard{{Code: 56910167, Location: uint8(protocol.LocationMZone), Sequence: 0}},
	}
	scBurnLow := ScorePromptAction(idleBurn, protocol.EncodeCmdResponse(5, 0), stLowLP, lookup)
	scBurnHigh := ScorePromptAction(idleBurn, protocol.EncodeCmdResponse(5, 0), stHighLP, lookup)
	if scBurnLow <= scBurnHigh+3.5 {
		t.Fatalf("expected burn closer at 1800 LP (%.2f) to strongly outscore 8000 LP (%.2f)", scBurnLow, scBurnHigh)
	}

	// 3. Self-dodge (S:P Little Knight) chains against opponent Raigeki (> Pass=2.0) and holds on empty own chain (< Pass=2.0).
	stChainOpp := state.NewBoardState()
	stChainOpp.Turn = 2
	stChainOpp.TurnPlayer = 1
	stChainOpp.CurrentChain = []state.ChainLink{{Controller: 1, Code: 12580477}}
	chainSP := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains:   []protocol.ChainItem{{Code: 29301450, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}}},
	}
	buf0 := make([]byte, 4)
	binary.LittleEndian.PutUint32(buf0, 0)
	if scDodge := ScorePromptAction(chainSP, buf0, stChainOpp, lookup); scDodge <= 6.0 {
		t.Fatalf("expected S:P self-dodge against opponent Raigeki to score > 6.0, got %.2f", scDodge)
	}
	stChainOwnEmpty := state.NewBoardState()
	stChainOwnEmpty.Turn = 1
	stChainOwnEmpty.TurnPlayer = 0
	if scHold := ScorePromptAction(chainSP, buf0, stChainOwnEmpty, lookup); scHold >= 2.0 {
		t.Fatalf("expected S:P self-dodge on empty own turn to hold (< 2.0), got %.2f", scHold)
	}

	// 4. GY disruption (Bystial) scores higher when opponent GY is populated than when empty.
	stOppGY := state.NewBoardState()
	stOppGY.Turn = 2
	stOppGY.TurnPlayer = 0
	stOppGY.Players[1].Grave = []state.CardInstance{{Code: 80002, Public: true}}
	stEmptyGY := state.NewBoardState()
	stEmptyGY.Turn = 2
	stEmptyGY.TurnPlayer = 0
	idleGY := &protocol.SelectIdleCmdPrompt{
		PlayerID:     0,
		Activatables: []protocol.ActivatableCard{{Code: 33854624, Location: uint8(protocol.LocationHand), Sequence: 0}},
	}
	scWithGY := ScorePromptAction(idleGY, protocol.EncodeCmdResponse(5, 0), stOppGY, lookup)
	scNoGY := ScorePromptAction(idleGY, protocol.EncodeCmdResponse(5, 0), stEmptyGY, lookup)
	if scWithGY <= scNoGY+3.5 {
		t.Fatalf("expected GY disruptor with opp GY target (%.2f) to strongly outscore empty GY (%.2f)", scWithGY, scNoGY)
	}

	// 5. Hope Harbinger (Spell/Trap negate) + Winda (Summon Lock) produce strong end-board protection bias.
	stEnd := state.NewBoardState()
	stEnd.Turn = 1
	stEnd.TurnPlayer = 0
	stEnd.Players[0].MZone[0] = &state.CardInstance{Code: 63767246, Attack: 3000, Defense: 2500, OverlayCount: 2, Position: protocol.PosFaceUpAttack, Public: true}
	stEnd.Players[0].MZone[1] = &state.CardInstance{Code: 94977269, Attack: 2200, Defense: 800, Position: protocol.PosFaceUpDefense, Public: true}
	if b := endBoardProtectionAndWipeBias(stEnd, 0, lookup); b < 3.5 {
		t.Fatalf("expected strong end-board bias (>= 3.5) for Hope Harbinger + Winda, got %.2f", b)
	}
}

func TestCardSpellTrapEffectsCoverage(t *testing.T) {
	cases := []struct {
		name string
		rec  *carddb.CardRecord
		want CardEffectMask
	}{
		{
			name: "Cosmic Cyclone (backrow removal + non-destruct banish)",
			rec: &carddb.CardRecord{
				ID:   8267140,
				Type: protocol.TypeSpell | protocol.TypeQuickPlay,
				Desc: "Pay 1000 LP, then target 1 Spell/Trap on the field; banish it.",
			},
			want: EffBackrowRemoval | EffNonDestructRemoval,
		},
		{
			name: "Reinforcement of the Army (search tutor Spell)",
			rec: &carddb.CardRecord{
				ID:   32807846,
				Type: protocol.TypeSpell,
				Desc: "Add 1 Level 4 or lower Warrior monster from your Deck to your hand.",
			},
			want: EffSearchTutor,
		},
		{
			name: "Super Polymerization (summon spell + chain lock + tribute/use opp material)",
			rec: &carddb.CardRecord{
				ID:   48130397,
				Type: protocol.TypeSpell | protocol.TypeQuickPlay,
				Desc: "Discard 1 card; Fusion Summon 1 Fusion Monster from your Extra Deck, using monsters from either field as Fusion Material. Neither player can activate cards or effects in response to this card's activation.",
			},
			want: EffSummonSpell | EffChainLock | EffTributeOppRemove,
		},
		{
			name: "Solemn Judgment (Counter Trap negate)",
			rec: &carddb.CardRecord{
				ID:   41420027,
				Type: protocol.TypeTrap | protocol.TypeCounter,
				Desc: "When a monster(s) would be Summoned, OR a Spell/Trap Card is activated: Pay half your LP; negate the Summon or activation, and if you do, destroy that card.",
			},
			want: EffCounterNegate | EffNegateSpellTrap | EffNegateMonster,
		},
		{
			name: "Mirror Force (Battle Trap)",
			rec: &carddb.CardRecord{
				ID:   44095762,
				Type: protocol.TypeTrap,
				Desc: "When an opponent's monster declares an attack: Destroy all your opponent's Attack Position monsters.",
			},
			want: EffBattleST,
		},
		{
			name: "Starlight Road (Board-protection Trap)",
			rec: &carddb.CardRecord{
				ID:   58120309,
				Type: protocol.TypeTrap,
				Desc: "When a card or effect is activated that would destroy 2 or more cards you control: Negate the effect, and if you do, destroy that card, then you can Special Summon 1 Stardust Dragon from your Extra Deck.",
			},
			want: EffBoardProtectST,
		},
		{
			name: "Skill Drain (Continuous Trap floodgate)",
			rec: &carddb.CardRecord{
				ID:   82732705,
				Type: protocol.TypeTrap | protocol.TypeContinuous,
				Desc: "Activate this card by paying 1000 LP. Negate the effects of all face-up monsters while they are face-up on the field.",
			},
			want: EffFloodgateST,
		},
	}

	for _, tc := range cases {
		got := CardEffects(tc.rec)
		if (got & tc.want) != tc.want {
			t.Errorf("%s: got mask %#x, missing expected bits %#x", tc.name, uint32(got), uint32(tc.want&^got))
		}
	}
}

func TestSpellTrapTacticalScoring(t *testing.T) {
	cosmic := &carddb.CardRecord{
		ID: 8267140, Type: protocol.TypeSpell | protocol.TypeQuickPlay,
		Desc: "Pay 1000 LP, then target 1 Spell/Trap on the field; banish it.",
	}
	oppFieldSpell := &carddb.CardRecord{
		ID: 90001, Type: protocol.TypeSpell | protocol.TypeField,
		Desc: "When this card is activated: Add 1 monster from your Deck to your hand.",
	}
	solemn := &carddb.CardRecord{
		ID: 41420027, Type: protocol.TypeTrap | protocol.TypeCounter,
		Desc: "When a monster(s) would be Summoned, OR a Spell/Trap Card is activated: Pay half your LP; negate the Summon or activation, and if you do, destroy that card.",
	}
	starlight := &carddb.CardRecord{
		ID: 58120309, Type: protocol.TypeTrap,
		Desc: "When a card or effect is activated that would destroy 2 or more cards you control: Negate the effect, and if you do, destroy that card.",
	}
	raigeki := &carddb.CardRecord{
		ID: 12580477, Type: protocol.TypeSpell,
		Desc:     "Destroy all monsters your opponent controls.",
		RoleMask: carddb.RoleBoardBreaker,
		Scores:   [carddb.NumRoles]float64{carddb.IdxBoardBreaker: 0.9},
	}
	mirrorForce := &carddb.CardRecord{
		ID: 44095762, Type: protocol.TypeTrap,
		Desc: "When an opponent's monster declares an attack: Destroy all your opponent's Attack Position monsters.",
	}
	vanillaMon := &carddb.CardRecord{
		ID: 90002, ATK: 2500, DEF: 2000, Type: protocol.TypeMonster | protocol.TypeEffect,
	}

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			8267140:  cosmic,
			90001:    oppFieldSpell,
			41420027: solemn,
			58120309: starlight,
			12580477: raigeki,
			44095762: mirrorForce,
			90002:    vanillaMon,
		},
	}

	// 1. Cosmic Cyclone activates strongly when opponent has backrow and avoids firing when opp S/T is empty.
	stOppST := state.NewBoardState()
	stOppST.Turn = 2
	stOppST.TurnPlayer = 0
	stOppST.Players[1].SZone[0] = &state.CardInstance{Code: 90001, Position: protocol.PosFaceUpAttack, Public: true}
	stNoST := state.NewBoardState()
	stNoST.Turn = 2
	stNoST.TurnPlayer = 0
	idleCosmic := &protocol.SelectIdleCmdPrompt{
		PlayerID:     0,
		Activatables: []protocol.ActivatableCard{{Code: 8267140, Location: uint8(protocol.LocationHand), Sequence: 0}},
	}
	scWithST := ScorePromptAction(idleCosmic, protocol.EncodeCmdResponse(5, 0), stOppST, lookup)
	scWithoutST := ScorePromptAction(idleCosmic, protocol.EncodeCmdResponse(5, 0), stNoST, lookup)
	if scWithST <= scWithoutST+6.0 {
		t.Fatalf("expected Cosmic Cyclone with opp backrow (%.2f) to strongly outscore empty backrow (%.2f)", scWithST, scWithoutST)
	}

	// 2. Cosmic Cyclone chains strongly to opponent's Field Spell activation (> Pass=2.0).
	stChainField := state.NewBoardState()
	stChainField.Turn = 2
	stChainField.TurnPlayer = 1
	stChainField.Players[1].SZone[5] = &state.CardInstance{Code: 90001, Position: protocol.PosFaceUpAttack, Public: true}
	stChainField.CurrentChain = []state.ChainLink{{Controller: 1, Code: 90001}}
	chainCosmic := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains:   []protocol.ChainItem{{Code: 8267140, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationSZone), Sequence: 0}}},
	}
	buf0 := make([]byte, 4)
	binary.LittleEndian.PutUint32(buf0, 0)
	if sc := ScorePromptAction(chainCosmic, buf0, stChainField, lookup); sc <= 6.5 {
		t.Fatalf("expected Cosmic Cyclone chained to opponent Field Spell to score > 6.5, got %.2f", sc)
	}

	// 3. Starlight Road chains strongly against opponent Raigeki and holds on empty chain.
	stChainWipe := state.NewBoardState()
	stChainWipe.Turn = 2
	stChainWipe.TurnPlayer = 1
	stChainWipe.CurrentChain = []state.ChainLink{{Controller: 1, Code: 12580477}}
	chainShield := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains:   []protocol.ChainItem{{Code: 58120309, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationSZone), Sequence: 0}}},
	}
	if sc := ScorePromptAction(chainShield, buf0, stChainWipe, lookup); sc <= 7.0 {
		t.Fatalf("expected Starlight Road vs opponent Raigeki to score > 7.0, got %.2f", sc)
	}

	// 4. Mirror Force chains strongly during Battle Phase.
	stBP := state.NewBoardState()
	stBP.Turn = 2
	stBP.TurnPlayer = 1
	stBP.Phase = protocol.PhaseBattleStep
	chainMirror := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains:   []protocol.ChainItem{{Code: 44095762, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationSZone), Sequence: 0}}},
	}
	if sc := ScorePromptAction(chainMirror, buf0, stBP, lookup); sc <= 7.0 {
		t.Fatalf("expected Mirror Force in Battle Phase to score > 7.0, got %.2f", sc)
	}

	// 5. Set Solemn Judgment counts as a board-wipe protection anchor on Turn-1 end board.
	stWithSolemn := state.NewBoardState()
	stWithSolemn.Turn = 1
	stWithSolemn.TurnPlayer = 0
	stWithSolemn.Players[0].MZone[0] = &state.CardInstance{Code: 90002, Attack: 2500, Defense: 2000, Position: protocol.PosFaceUpAttack, Public: true}
	stWithSolemn.Players[0].MZone[1] = &state.CardInstance{Code: 90002, Attack: 2500, Defense: 2000, Position: protocol.PosFaceUpAttack, Public: true}
	stWithSolemn.Players[0].SZone[0] = &state.CardInstance{Code: 41420027, Position: protocol.PosFaceDownDefense, Public: false}
	stNoSolemn := state.NewBoardState()
	stNoSolemn.Turn = 1
	stNoSolemn.TurnPlayer = 0
	stNoSolemn.Players[0].MZone[0] = &state.CardInstance{Code: 90002, Attack: 2500, Defense: 2000, Position: protocol.PosFaceUpAttack, Public: true}
	stNoSolemn.Players[0].MZone[1] = &state.CardInstance{Code: 90002, Attack: 2500, Defense: 2000, Position: protocol.PosFaceUpAttack, Public: true}
	bWith := endBoardProtectionAndWipeBias(stWithSolemn, 0, lookup)
	bWithout := endBoardProtectionAndWipeBias(stNoSolemn, 0, lookup)
	if bWith <= bWithout+2.0 {
		t.Fatalf("expected set Solemn Judgment end-board bias (%.2f) to strongly exceed unprotected board (%.2f)", bWith, bWithout)
	}
}

func TestSpecialtyCardEffectsCoverage(t *testing.T) {
	cases := []struct {
		name string
		rec  *carddb.CardRecord
		want CardEffectMask
	}{
		{
			name: "Triple Tactics Talent (hand-rip)",
			rec: &carddb.CardRecord{
				ID:   25311006,
				Type: protocol.TypeSpell,
				Desc: "Look at your opponent's hand, and choose 1 card from it to shuffle into the Deck.",
			},
			want: EffHandRip,
		},
		{
			name: "Snake-Eyes Flamberge Dragon (place in S/T Zone + non-destruct)",
			rec: &carddb.CardRecord{
				ID:   6075533,
				Type: protocol.TypeMonster | protocol.TypeEffect,
				Desc: "You can target 1 face-up monster on the field or in either GY; place it face-up in its owner's Spell & Trap Zone as a Continuous Spell.",
			},
			want: EffSTZonePlaceOrEquip | EffNonDestructRemoval,
		},
		{
			name: "Kashtira Fenrir (face-down banish + non-destruct)",
			rec: &carddb.CardRecord{
				ID:   32909498,
				Type: protocol.TypeMonster | protocol.TypeEffect,
				Desc: "When this card declares an attack, or if your opponent activates a monster effect: You can target 1 face-up card your opponent controls; banish it face-down.",
			},
			want: EffFaceDownBanish | EffNonDestructRemoval,
		},
		{
			name: "Shaddoll Falco (Flip monster)",
			rec: &carddb.CardRecord{
				ID:   37445295,
				Type: protocol.TypeMonster | protocol.TypeFlip | protocol.TypeEffect,
				Desc: "FLIP: You can target 1 Shaddoll monster in your GY; Special Summon it in face-down Defense Position.",
			},
			want: EffFlipEffect,
		},
		{
			name: "Charge of the Light Brigade (deck mill)",
			rec: &carddb.CardRecord{
				ID:   94886282,
				Type: protocol.TypeSpell,
				Desc: "Send the top 3 cards of your Deck to the GY; add 1 Level 4 or lower Lightsworn monster from your Deck to your hand.",
			},
			want: EffDeckMill | EffSearchTutor,
		},
		{
			name: "Rite of Aramesir (token generator)",
			rec: &carddb.CardRecord{
				ID:   3285552,
				Type: protocol.TypeSpell,
				Desc: "Special Summon 1 Adventurer Token (Fairy/EARTH/Level 4/ATK 2000/DEF 2000).",
			},
			want: EffTokenOrCounter,
		},
		{
			name: "Astrograph Sorcerer (Pendulum Scale)",
			rec: &carddb.CardRecord{
				ID:   76794549,
				Type: protocol.TypeMonster | protocol.TypePendulum | protocol.TypeEffect,
				Desc: "During your Main Phase: You can destroy this card, and if you do, take 1 Stargazer Magician from your hand or Deck.",
			},
			want: EffPendulumScale,
		},
		{
			name: "Exodia / Alt-Win (LP gain or alt-win)",
			rec: &carddb.CardRecord{
				ID:   33396948,
				Type: protocol.TypeMonster | protocol.TypeEffect,
				Desc: "If you have Right Leg of the Forbidden One, Left Leg of the Forbidden One, Right Arm of the Forbidden One and Left Arm of the Forbidden One in addition to this card in your hand, you win the Duel.",
			},
			want: EffLPGainOrAltWin,
		},
	}

	for _, tc := range cases {
		got := CardEffects(tc.rec)
		if (got & tc.want) != tc.want {
			t.Errorf("%s: got mask %#x, missing expected bits %#x", tc.name, uint32(got), uint32(tc.want&^got))
		}
	}
}

func TestSpecialtyCardTacticalScoring(t *testing.T) {
	handRip := &carddb.CardRecord{
		ID: 25311006, Type: protocol.TypeSpell,
		Desc: "Look at your opponent's hand, and choose 1 card from it to shuffle into the Deck.",
	}
	flipMon := &carddb.CardRecord{
		ID: 37445295, ATK: 600, DEF: 1400, Type: protocol.TypeMonster | protocol.TypeFlip | protocol.TypeEffect,
		Desc: "FLIP: Draw 1 card.",
	}
	millSpell := &carddb.CardRecord{
		ID: 94886282, Type: protocol.TypeSpell,
		Desc: "Send the top 3 cards of your Deck to the GY.",
	}
	altWin := &carddb.CardRecord{
		ID: 99001, Type: protocol.TypeSpell,
		Desc: "When this effect resolves, you win the Duel.",
	}

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			25311006: handRip,
			37445295: flipMon,
			94886282: millSpell,
			99001:    altWin,
		},
	}

	// 1. Hand-rip strongly prefers firing when opponent has cards in hand vs empty hand.
	stOppHand := state.NewBoardState()
	stOppHand.Turn = 1
	stOppHand.TurnPlayer = 0
	stOppHand.Players[1].Hand = []state.CardInstance{{Code: 0}}
	stEmptyHand := state.NewBoardState()
	stEmptyHand.Turn = 1
	stEmptyHand.TurnPlayer = 0
	idleRip := &protocol.SelectIdleCmdPrompt{
		PlayerID:     0,
		Activatables: []protocol.ActivatableCard{{Code: 25311006, Location: uint8(protocol.LocationHand), Sequence: 0}},
	}
	scWithHand := ScorePromptAction(idleRip, protocol.EncodeCmdResponse(5, 0), stOppHand, lookup)
	scNoHand := ScorePromptAction(idleRip, protocol.EncodeCmdResponse(5, 0), stEmptyHand, lookup)
	if scWithHand <= scNoHand+5.0 {
		t.Fatalf("expected hand-rip vs non-empty opp hand (%.2f) to strongly outscore empty hand (%.2f)", scWithHand, scNoHand)
	}

	// 2. Low-ATK Flip monster prefers Monster Set over Normal Summon face-up, and Flip Summons in MP1.
	stFlip := state.NewBoardState()
	stFlip.Turn = 1
	stFlip.TurnPlayer = 0
	stFlip.Phase = protocol.PhaseMain1
	idleFlip := &protocol.SelectIdleCmdPrompt{
		PlayerID:   0,
		Summonable: []protocol.IdleCard{{Code: 37445295, Location: uint8(protocol.LocationHand), Sequence: 0}},
		MSetable:   []protocol.IdleCard{{Code: 37445295, Location: uint8(protocol.LocationHand), Sequence: 0}},
	}
	scSetFlip := ScorePromptAction(idleFlip, protocol.EncodeCmdResponse(3, 0), stFlip, lookup)
	scNSFlip := ScorePromptAction(idleFlip, protocol.EncodeCmdResponse(0, 0), stFlip, lookup)
	if scSetFlip <= scNSFlip+1.5 {
		t.Fatalf("expected Setting Flip monster (%.2f) to outscore face-up Normal Summon (%.2f)", scSetFlip, scNSFlip)
	}
	stFlipFaceDown := state.NewBoardState()
	stFlipFaceDown.Turn = 3
	stFlipFaceDown.TurnPlayer = 0
	stFlipFaceDown.Phase = protocol.PhaseMain1
	stFlipFaceDown.Players[0].MZone[0] = &state.CardInstance{Code: 37445295, Position: protocol.PosFaceDownDefense}
	idleRepo := &protocol.SelectIdleCmdPrompt{
		PlayerID:  0,
		Reposable: []protocol.IdleCard{{Code: 37445295, Location: uint8(protocol.LocationMZone), Sequence: 0}},
	}
	if scFlipUp := ScorePromptAction(idleRepo, protocol.EncodeCmdResponse(2, 0), stFlipFaceDown, lookup); scFlipUp < 6.0 {
		t.Fatalf("expected Flip Summoning face-down Flip monster in MP1 to score >= 6.0, got %.2f", scFlipUp)
	}

	// 3. Self-mill avoids decking out when DeckCount <= 6.
	stHealthyDeck := state.NewBoardState()
	stHealthyDeck.Turn = 1
	stHealthyDeck.TurnPlayer = 0
	stHealthyDeck.Players[0].DeckCount = 30
	stLowDeck := state.NewBoardState()
	stLowDeck.Turn = 10
	stLowDeck.TurnPlayer = 0
	stLowDeck.Players[0].DeckCount = 4
	idleMill := &protocol.SelectIdleCmdPrompt{
		PlayerID:     0,
		Activatables: []protocol.ActivatableCard{{Code: 94886282, Location: uint8(protocol.LocationHand), Sequence: 0}},
	}
	scHealthyMill := ScorePromptAction(idleMill, protocol.EncodeCmdResponse(5, 0), stHealthyDeck, lookup)
	scDangerMill := ScorePromptAction(idleMill, protocol.EncodeCmdResponse(5, 0), stLowDeck, lookup)
	if scHealthyMill <= scDangerMill+5.0 {
		t.Fatalf("expected self-mill with 30-card deck (%.2f) to strongly outscore 4-card deck-out danger (%.2f)", scHealthyMill, scDangerMill)
	}

	// 4. Alt-win activation scores maximally.
	idleWin := &protocol.SelectIdleCmdPrompt{
		PlayerID:     0,
		Activatables: []protocol.ActivatableCard{{Code: 99001, Location: uint8(protocol.LocationHand), Sequence: 0}},
	}
	if scWin := ScorePromptAction(idleWin, protocol.EncodeCmdResponse(5, 0), stHealthyDeck, lookup); scWin < 13.0 {
		t.Fatalf("expected alt-win activation to score >= 13.0, got %.2f", scWin)
	}
}

func TestMaterialCancelLoopPrevention(t *testing.T) {
	// High-retention boss/omni-negate monster whose ownSacrificeCost exceeds 10.0.
	boss := &carddb.CardRecord{
		ID:   99101,
		Name: "High-Value Boss",
		Type: protocol.TypeMonster | protocol.TypeEffect,
		ATK:  2800,
		DEF:  2800,
		Desc: "Quick Effect: You can negate the activation, and if you do, destroy that card.",
	}
	boss.Scores[carddb.IdxOmniNegate] = 1.0
	boss.Scores[carddb.IdxBossPayoff] = 1.0
	boss.RoleMask = carddb.RoleOmniNegate | carddb.RoleBossPayoff

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			99101: boss,
		},
	}

	st := state.NewBoardState()
	st.Turn = 6
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[0].MZone[0] = &state.CardInstance{Code: 99101, Position: protocol.PosFaceUpAttack, Attack: 2800}
	st.Players[0].MZone[1] = &state.CardInstance{Code: 99101, Position: protocol.PosFaceUpAttack, Attack: 2800}
	st.Players[0].MZone[2] = &state.CardInstance{Code: 99101, Position: protocol.PosFaceUpAttack, Attack: 2800}

	// 1. SelectUnselectCardPrompt with Finishable=false, Cancelable=true (Fusion.SummonEff / aux.SelectUnselectGroup):
	// selecting a high-value material MUST strictly outscore cancelling (-1) to prevent 509 <-> 511 infinite loops.
	st.LastSelectHint[0] = protocol.HintMsgFMaterial
	unselectFusion := &protocol.SelectUnselectCardPrompt{
		PlayerID:   0,
		Finishable: false,
		Cancelable: true,
		Min:        1,
		Max:        2,
		SelectCards: []protocol.SelectCardItem{
			{Code: 99101, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}},
		},
	}
	scPick := ScorePromptAction(unselectFusion, protocol.EncodeUnselectCardResponse(0), st, lookup)
	scCancel := ScorePromptAction(unselectFusion, protocol.EncodeI32Response(-1), st, lookup)
	if scPick <= scCancel {
		t.Fatalf("SelectUnselectCard non-finishable cancel (%.2f) must not beat selecting material (%.2f)", scCancel, scPick)
	}

	// 2. Once Finishable=true, finishing (-1) still outscores paying additional materials.
	unselectFusion.Finishable = true
	scFinish := ScorePromptAction(unselectFusion, protocol.EncodeI32Response(-1), st, lookup)
	if scFinish <= scPick {
		t.Fatalf("SelectUnselectCard finishable (-1: %.2f) should still outscore extra material (%.2f)", scFinish, scPick)
	}

	// 3. SelectTributePrompt with Cancelable=true: paying 3 tributes must strictly outscore cancelling (-1).
	tribPrompt := &protocol.SelectTributePrompt{
		PlayerID:   0,
		Cancelable: true,
		Min:        3,
		Max:        3,
		Cards: []protocol.TributeCardItem{
			{Code: 99101, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0, ReleaseParam: 1},
			{Code: 99101, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1, ReleaseParam: 1},
			{Code: 99101, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 2, ReleaseParam: 1},
		},
	}
	scTrib := ScorePromptAction(tribPrompt, protocol.EncodeCardListResponse([]uint32{0, 1, 2}), st, lookup)
	scTribCancel := ScorePromptAction(tribPrompt, protocol.EncodeI32Response(-1), st, lookup)
	if scTrib <= scTribCancel {
		t.Fatalf("SelectTributePrompt cancel (%.2f) must not beat tributing 3 monsters (%.2f)", scTribCancel, scTrib)
	}

	// 4. SelectCardPrompt with Cancelable=true on material hint: selecting materials must outscore cancelling (-1).
	selMat := &protocol.SelectCardPrompt{
		PlayerID:   0,
		Cancelable: true,
		Min:        2,
		Max:        2,
		Cards: []protocol.SelectCardItem{
			{Code: 99101, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}},
			{Code: 99101, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1}},
		},
	}
	scSelMat := ScorePromptAction(selMat, protocol.EncodeCardListResponse([]uint32{0, 1}), st, lookup)
	scSelCancel := ScorePromptAction(selMat, protocol.EncodeI32Response(-1), st, lookup)
	if scSelMat <= scSelCancel {
		t.Fatalf("SelectCardPrompt material cancel (%.2f) must not beat selecting materials (%.2f)", scSelCancel, scSelMat)
	}
}

func TestCardOverridesIntegration(t *testing.T) {
	// Verify the shipped data/card_overrides.json parses cleanly.
	loaded, err := LoadCardOverrides("../../data/card_overrides.json")
	if err != nil {
		t.Fatalf("LoadCardOverrides(data/card_overrides.json) failed: %v", err)
	}
	if len(loaded.Cards) == 0 {
		t.Fatalf("expected non-empty cards in data/card_overrides.json")
	}

	terra := &carddb.CardRecord{ID: 73628505, Name: "Terraforming", Type: protocol.TypeSpell}
	desires := &carddb.CardRecord{ID: 35261759, Name: "Pot of Desires", Type: protocol.TypeSpell}
	sphere := &carddb.CardRecord{ID: 10000080, Name: "Sphere Mode", Type: protocol.TypeMonster | protocol.TypeEffect}
	vanilla := &carddb.CardRecord{ID: 99201, Name: "Targetable Monster", Type: protocol.TypeMonster | protocol.TypeNormal, ATK: 2000}
	maxx := &carddb.CardRecord{ID: 23434538, Name: "Maxx C", Type: protocol.TypeMonster | protocol.TypeEffect}
	ash := &carddb.CardRecord{ID: 14558127, Name: "Ash Blossom", Type: protocol.TypeMonster | protocol.TypeEffect}
	ash.RoleMask = carddb.RoleHandTrap | carddb.RoleNegate
	ash.Scores[carddb.IdxHandTrap] = 1.0
	ash.Scores[carddb.IdxNegate] = 1.0

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			73628505: terra,
			35261759: desires,
			10000080: sphere,
			99201:    vanilla,
			23434538: maxx,
			14558127: ash,
		},
		CardOverrides: loaded,
	}

	// 1. PreferAfter: Pot of Desires waits for unactivated Terraforming in hand.
	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[0].Hand = []state.CardInstance{{Code: 73628505}, {Code: 35261759}}
	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		Activatables: []protocol.ActivatableCard{
			{Code: 73628505, Location: uint8(protocol.LocationHand), Sequence: 0},
			{Code: 35261759, Location: uint8(protocol.LocationHand), Sequence: 1},
		},
	}
	scTerra := ScorePromptAction(idle, protocol.EncodeCmdResponse(5, 0), st, lookup)
	scDesires := ScorePromptAction(idle, protocol.EncodeCmdResponse(5, 1), st, lookup)
	if scTerra <= scDesires {
		t.Fatalf("expected Terraforming (%.2f) to outscore Pot of Desires (%.2f) via prefer_after override", scTerra, scDesires)
	}

	// 2. AvoidTargeting: targeting Sphere Mode scores strictly lower than targeting a normal monster.
	st.LastSelectHint[0] = protocol.HintMsgDestroy
	selTarget := &protocol.SelectCardPrompt{
		PlayerID: 0,
		Min:      1,
		Max:      1,
		Cards: []protocol.SelectCardItem{
			{Code: 10000080, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 0}},
			{Code: 99201, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 1}},
		},
	}
	scSphere := ScorePromptAction(selTarget, protocol.EncodeCardListResponse([]uint32{0}), st, lookup)
	scVanilla := ScorePromptAction(selTarget, protocol.EncodeCardListResponse([]uint32{1}), st, lookup)
	if scSphere >= scVanilla {
		t.Fatalf("expected avoid_targeting Sphere Mode (%.2f) to score below normal target (%.2f)", scSphere, scVanilla)
	}

	// 3. MustNegateBeforeEffect: Ash Blossom strongly fires on opponent Maxx "C" chain link.
	st.CurrentChain = []state.ChainLink{{Code: 23434538, Controller: 1}}
	chainPrompt := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains: []protocol.ChainItem{
			{Code: 14558127, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
		},
	}
	scAsh := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(0), st, lookup)
	scPass := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(-1), st, lookup)
	if scAsh <= scPass+5.0 {
		t.Fatalf("expected Ash vs must_negate_before_effect Maxx C (%.2f) to strongly beat Pass (%.2f)", scAsh, scPass)
	}
}

func TestDecisionTraceWriter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "duel_001.trace.jsonl")
	w, err := NewTraceWriter(path)
	if err != nil {
		t.Fatalf("NewTraceWriter: %v", err)
	}

	st := state.NewBoardState()
	st.Turn = 2
	st.Phase = protocol.PhaseMain1
	st.Players[0].LP = 8000
	st.Players[1].LP = 6400

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			14558127: {ID: 14558127, Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 0, Level: 3},
		},
	}
	prompt := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains: []protocol.ChainItem{
			{Code: 14558127, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
		},
	}
	chosen := protocol.EncodeI32Response(0)
	entry := BuildDecisionTraceEntry(1, st, prompt, SearchResult{Score: 12.5, Simulations: 48, MaxDepth: 4}, chosen, lookup, "Snake-Eye", false)
	if err := w.Record(entry); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 JSONL line, got %d", len(lines))
	}
	var got DecisionTraceEntry
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Step != 1 || got.Turn != 2 || got.PromptName != "SelectChain" || got.InferredOppArch != "Snake-Eye" {
		t.Fatalf("unexpected trace entry: %+v", got)
	}
	if len(got.TopCandidates) < 2 {
		t.Fatalf("expected fallback TopCandidates (>=2), got %d", len(got.TopCandidates))
	}
	if got.ChosenKey == "" {
		t.Fatalf("expected non-empty ChosenKey")
	}
}

func TestSmartSelectCardSubsetsFindsLateHighValueTargets(t *testing.T) {
	st := state.NewBoardState()
	st.SelfPlayer = 0
	st.LastSelectHint[0] = protocol.HintMsgDestroy

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			1001: {ID: 1001, Name: "Vanilla Own", Type: protocol.TypeMonster, ATK: 500},
			2001: {ID: 2001, Name: "Opp Boss A", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 3500, RoleMask: carddb.RoleOmniNegate},
			2002: {ID: 2002, Name: "Opp Boss B", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 3200, RoleMask: carddb.RoleNegate},
		},
	}

	cards := make([]protocol.SelectCardItem, 12)
	for i := 0; i < 10; i++ {
		cards[i] = protocol.SelectCardItem{
			Code: 1001,
			Loc:  protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: uint32(i)},
		}
	}
	cards[10] = protocol.SelectCardItem{
		Code: 2001,
		Loc:  protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 0},
	}
	cards[11] = protocol.SelectCardItem{
		Code: 2002,
		Loc:  protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 1},
	}

	pr := &protocol.SelectCardPrompt{
		PlayerID: 0,
		Min:      2,
		Max:      2,
		Cards:    cards,
	}
	resps, err := LegalResponsesForSearch(pr, st, lookup)
	if err != nil {
		t.Fatalf("LegalResponsesForSearch: %v", err)
	}
	wantResp := protocol.EncodeCardListResponse([]uint32{10, 11})
	found := false
	bestScore := -1e9
	bestKey := ""
	for _, r := range resps {
		sc := ScorePromptAction(pr, r, st, lookup)
		if sc > bestScore {
			bestScore = sc
			bestKey = CanonicalActionKey(pr, r)
		}
		if string(r) == string(wantResp) {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected LegalResponsesForSearch to include optimal late-index subset {10, 11}")
	}
	wantKey := CanonicalActionKey(pr, wantResp)
	if bestKey != wantKey {
		t.Fatalf("expected best subset %s, got %s", wantKey, bestKey)
	}
}

func TestResolvingAndNegatedChainContext(t *testing.T) {
	// 1. Negated opponent chain link: do not waste Ash Blossom on an already-negated link.
	st := state.NewBoardState()
	st.SelfPlayer = 0
	st.CurrentChain = []state.ChainLink{
		{Code: 23434538, Controller: 1},
	}
	st.ApplyMsg(protocol.RawMsg{Type: protocol.MsgChainNegated, Body: []byte{1}})
	if !st.CurrentChain[0].Negated {
		t.Fatalf("expected CurrentChain[0].Negated to be true after MsgChainNegated")
	}

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			14558127: {ID: 14558127, Name: "Ash Blossom", Type: protocol.TypeMonster | protocol.TypeEffect, RoleMask: carddb.RoleHandTrap | carddb.RoleNegate},
			23434538: {ID: 23434538, Name: "Maxx C", Type: protocol.TypeMonster | protocol.TypeEffect, RoleMask: carddb.RoleHandTrap},
			3001:     {ID: 3001, Name: "Own NonDestruct Remover", Type: protocol.TypeMonster | protocol.TypeEffect, Desc: "Target 1 card on the field; banish it.", ATK: 2500},
			3002:     {ID: 3002, Name: "Own Boss", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 3000, RoleMask: carddb.RoleOmniNegate},
			3003:     {ID: 3003, Name: "Opp Threat", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 2800, RoleMask: carddb.RoleNegate},
		},
	}
	chainPrompt := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains: []protocol.ChainItem{
			{Code: 14558127, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
		},
	}
	scAsh := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(0), st, lookup)
	scPass := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(-1), st, lookup)
	if scAsh >= scPass {
		t.Fatalf("expected Ash vs already-negated chain link (%.2f) to lose to Pass (%.2f)", scAsh, scPass)
	}

	// 2. Resolving own removal link with hint == 0: avoid targeting own MZone monster, prefer opp threat.
	st2 := state.NewBoardState()
	st2.SelfPlayer = 0
	st2.CurrentChain = []state.ChainLink{
		{Code: 3001, Controller: 0},
	}
	st2.ApplyMsg(protocol.RawMsg{Type: protocol.MsgChainSolving, Body: []byte{1}})
	if rl := st2.ResolvingLink(); rl == nil || rl.Code != 3001 {
		t.Fatalf("expected ResolvingLink() to return link 3001, got %+v", rl)
	}
	ownItem := protocol.SelectCardItem{
		Code: 3002,
		Loc:  protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0},
	}
	oppItem := protocol.SelectCardItem{
		Code: 3003,
		Loc:  protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 0},
	}
	scOwn := scoreSelectItemDelta(ownItem, 0, 1, 0, st2, lookup)
	scOpp := scoreSelectItemDelta(oppItem, 0, 1, 0, st2, lookup)
	if scOwn >= 0 {
		t.Fatalf("expected resolving removal link with hint=0 to penalize targeting own MZone monster, got %.2f", scOwn)
	}
	if scOpp <= scOwn+10.0 {
		t.Fatalf("expected resolving removal link to strongly prefer opp monster (%.2f) over own (%.2f)", scOpp, scOwn)
	}
}

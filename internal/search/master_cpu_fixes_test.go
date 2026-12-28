package search

import (
	"testing"
	"time"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestMalissInUndergroundSelectYesNoEmptyBoard(t *testing.T) {
	underground := &carddb.CardRecord{
		ID:       68337209,
		Name:     "Maliss in Underground",
		Type:     protocol.TypeSpell | protocol.TypeField,
		Desc:     `When this card is activated: You can banish 1 "Maliss" card from your hand, Deck, or GY. You can only activate 1 "Maliss in Underground" per turn.`,
		RoleMask: carddb.RoleStarter,
	}
	underground.Scores[carddb.IdxStarter] = 0.9
	underground.Strings[3] = `Banish 1 "Maliss" card?`

	baronne := &carddb.CardRecord{
		ID:   84815190,
		Name: "Baronne de Fleur",
		Type: protocol.TypeMonster | protocol.TypeEffect | protocol.TypeSynchro,
		ATK:  3000,
		Desc: "Once per turn: You can target 1 card on the field; destroy it.",
	}
	baronne.Strings[0] = "Destroy 1 card?"

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			underground.ID: underground,
			baronne.ID:     baronne,
		},
	}

	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1

	// Maliss in Underground on empty Turn 1 board MUST say YES (banishes from Deck/Hand/GY, not field).
	ynUnderground := &protocol.SelectYesNoPrompt{
		PlayerID: 0,
		Desc:     (uint64(underground.ID) << 4) | 3,
	}
	yesScore := ScorePromptAction(ynUnderground, protocol.EncodeI32Response(1), st, lookup)
	noScore := ScorePromptAction(ynUnderground, protocol.EncodeI32Response(0), st, lookup)
	if yesScore <= noScore {
		t.Fatalf("expected Maliss in Underground SelectYesNo YES (%.2f) > NO (%.2f) on empty board", yesScore, noScore)
	}

	// Baronne field destroy on empty opponent board must still say NO.
	ynBaronne := &protocol.SelectYesNoPrompt{
		PlayerID: 0,
		Desc:     (uint64(baronne.ID) << 4) | 0,
	}
	bYes := ScorePromptAction(ynBaronne, protocol.EncodeI32Response(1), st, lookup)
	bNo := ScorePromptAction(ynBaronne, protocol.EncodeI32Response(0), st, lookup)
	if bYes >= bNo {
		t.Fatalf("expected Baronne empty-board destroy SelectYesNo NO (%.2f) > YES (%.2f)", bNo, bYes)
	}
}

func TestFieldSpellSelfOverwriteBlocked(t *testing.T) {
	mignon := &carddb.CardRecord{
		ID:       66975205,
		Name:     "Yummyusment☆Mignon",
		Type:     protocol.TypeSpell | protocol.TypeField,
		Desc:     `"Yummy" monsters you control gain 500 ATK for each LIGHT Beast monster on the field. You can only use each of the following effects of "Yummyusment☆Mignon" once per turn. If you control a Link-1 monster: You can target 1 Level 1 "Yummy" monster in your GY; Special Summon it.`,
		RoleMask: carddb.RoleStarter | carddb.RoleExtender,
	}
	mignon.Scores[carddb.IdxStarter] = 0.75
	mignon.Scores[carddb.IdxExtender] = 0.7

	acroquey := &carddb.CardRecord{
		ID:       93360904,
		Name:     "Yummyusment★Acroquey",
		Type:     protocol.TypeSpell | protocol.TypeField,
		Desc:     `If you Synchro Summon a LIGHT Beast Synchro Monster: You can target 1 card your opponent controls; destroy it. You can only use each effect of "Yummyusment★Acroquey" once per turn.`,
		RoleMask: carddb.RoleExtender,
	}
	acroquey.Scores[carddb.IdxExtender] = 0.6

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			mignon.ID:   mignon,
			acroquey.ID: acroquey,
		},
	}

	st := state.NewBoardState()
	st.Turn = 2
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[0].SZone[5] = &state.CardInstance{
		Code:     mignon.ID,
		Position: protocol.PosFaceUp,
		Public:   true,
	}
	st.ActivatedThisTurn[mignon.ID] = 1

	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		Activatables: []protocol.ActivatableCard{
			{Code: mignon.ID, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0},
			{Code: acroquey.ID, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 1},
		},
		CanEP: true,
	}

	// 1. ScorePromptAction must penalize overwriting identical Mignon below End Phase (1.2).
	mignonSc := ScorePromptAction(idle, protocol.EncodeCmdResponse(5, 0), st, lookup)
	endSc := ScorePromptAction(idle, protocol.EncodeCmdResponse(7, 0), st, lookup)
	if mignonSc >= endSc {
		t.Fatalf("expected identical Field Spell self-overwrite (%.2f) < End Phase (%.2f)", mignonSc, endSc)
	}

	// 2. Overwriting freshly placed same-turn Mignon with Acroquey (no on-activation effect) is also discouraged.
	acroSc := ScorePromptAction(idle, protocol.EncodeCmdResponse(5, 1), st, lookup)
	if acroSc >= endSc {
		t.Fatalf("expected overwriting freshly placed Mignon with Acroquey (%.2f) < End Phase (%.2f)", acroSc, endSc)
	}

	// 3. LegalResponsesForSearch must filter out the redundant identical Mignon overwrite.
	resps, err := LegalResponsesForSearch(idle, st, lookup)
	if err != nil {
		t.Fatalf("LegalResponsesForSearch: %v", err)
	}
	for _, r := range resps {
		if canonicalActionKey(idle, r) == canonicalActionKey(idle, protocol.EncodeCmdResponse(5, 0)) {
			t.Fatalf("expected LegalResponsesForSearch to filter identical Field Spell overwrite")
		}
	}
}

func TestNibiruTributeSummonBlockedInMP2AndWithExtraDeck(t *testing.T) {
	nibiru := &carddb.CardRecord{
		ID:       27204311,
		Name:     "Nibiru, the Primal Being",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		Level:    11,
		ATK:      3000,
		DEF:      600,
		Desc:     `During the Main Phase, if your opponent Normal or Special Summoned 5 or more monsters this turn (Quick Effect): You can Tribute as many face-up monsters on the field as possible, and if you do, Special Summon this card from your hand.`,
		RoleMask: carddb.RoleHandTrap | carddb.RoleBoardBreaker,
	}
	nibiru.Scores[carddb.IdxHandTrap] = 0.9

	rabbit := &carddb.CardRecord{
		ID:       69272449,
		Name:     "Maliss <P> White Rabbit",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		Level:    3,
		ATK:      1200,
		DEF:      300,
		RoleMask: carddb.RoleStarter,
	}
	cupsy := &carddb.CardRecord{
		ID:    31425736,
		Name:  "Cupsy☆Yummy",
		Type:  protocol.TypeMonster | protocol.TypeEffect,
		Level: 1,
		ATK:   0,
		DEF:   100,
	}
	spKnight := &carddb.CardRecord{
		ID:   29301450,
		Name: "S:P Little Knight",
		Type: protocol.TypeMonster | protocol.TypeEffect | protocol.TypeLink,
		ATK:  1600,
	}

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			nibiru.ID:   nibiru,
			rabbit.ID:   rabbit,
			cupsy.ID:    cupsy,
			spKnight.ID: spKnight,
		},
	}

	// Main Phase 2: opponent has a 0 ATK monster, we have 2 Maliss monsters. Must NEVER Tribute Summon Nibiru!
	st := state.NewBoardState()
	st.Turn = 3
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain2
	st.Players[0].MZone[0] = &state.CardInstance{Code: rabbit.ID, Attack: 1200, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].MZone[1] = &state.CardInstance{Code: rabbit.ID, Attack: 1200, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[1].MZone[0] = &state.CardInstance{Code: cupsy.ID, Attack: 0, Position: protocol.PosFaceUpAttack, Public: true}

	idleMP2 := &protocol.SelectIdleCmdPrompt{
		PlayerID:   0,
		Summonable: []protocol.IdleCard{{Code: nibiru.ID, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
		CanBP:      false,
		CanEP:      true,
	}

	nibSc := ScorePromptAction(idleMP2, protocol.EncodeCmdResponse(0, 0), st, lookup)
	endSc := ScorePromptAction(idleMP2, protocol.EncodeCmdResponse(7, 0), st, lookup)
	if nibSc >= endSc {
		t.Fatalf("expected Nibiru MP2 Tribute Summon (%.2f) < End Phase (%.2f)", nibSc, endSc)
	}
	resps, err := LegalResponsesForSearch(idleMP2, st, lookup)
	if err != nil {
		t.Fatalf("LegalResponsesForSearch: %v", err)
	}
	for _, r := range resps {
		if canonicalActionKey(idleMP2, r) == canonicalActionKey(idleMP2, protocol.EncodeCmdResponse(0, 0)) {
			t.Fatalf("expected LegalResponsesForSearch to filter Nibiru Tribute Summon in MP2")
		}
	}

	// Main Phase 1 with S:P Little Knight available: still must filter Nibiru Tribute Summon.
	st.Phase = protocol.PhaseMain1
	idleMP1 := &protocol.SelectIdleCmdPrompt{
		PlayerID:     0,
		Summonable:   []protocol.IdleCard{{Code: nibiru.ID, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
		SpSummonable: []protocol.IdleCard{{Code: spKnight.ID, Controller: 0, Location: uint8(protocol.LocationExtra), Sequence: 0}},
		CanBP:        true,
		CanEP:        true,
	}
	respsMP1, err := LegalResponsesForSearch(idleMP1, st, lookup)
	if err != nil {
		t.Fatalf("LegalResponsesForSearch MP1: %v", err)
	}
	for _, r := range respsMP1 {
		if canonicalActionKey(idleMP1, r) == canonicalActionKey(idleMP1, protocol.EncodeCmdResponse(0, 0)) {
			t.Fatalf("expected LegalResponsesForSearch to filter Nibiru Tribute Summon in MP1")
		}
	}
}

func TestMaxxCBlockedInOwnBattlePhase(t *testing.T) {
	maxxc := &carddb.CardRecord{
		ID:       23434538,
		Name:     `Maxx "C"`,
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		ATK:      500,
		Desc:     "During either player's turn: You can send this card from your hand to the GY; this turn, each time your opponent Special Summons a monster(s), immediately draw 1 card.",
		RoleMask: carddb.RoleHandTrap,
	}
	maxxc.Scores[carddb.IdxHandTrap] = 1.0

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{maxxc.ID: maxxc},
	}

	st := state.NewBoardState()
	st.Turn = 2
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseBattleStep

	bp := &protocol.SelectBattleCmdPrompt{
		PlayerID: 0,
		Activatables: []protocol.ActivatableCard{
			{Code: maxxc.ID, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0},
		},
		CanM2: true,
		CanEP: true,
	}

	actSc := ScorePromptAction(bp, protocol.EncodeCmdResponse(0, 0), st, lookup)
	m2Sc := ScorePromptAction(bp, protocol.EncodeCmdResponse(2, 0), st, lookup)
	if actSc >= m2Sc {
		t.Fatalf("expected Maxx C in own Battle Phase (%.2f) < To MP2 (%.2f)", actSc, m2Sc)
	}

	resps, err := LegalResponsesForSearch(bp, st, lookup)
	if err != nil {
		t.Fatalf("LegalResponsesForSearch: %v", err)
	}
	for _, r := range resps {
		if canonicalActionKey(bp, r) == canonicalActionKey(bp, protocol.EncodeCmdResponse(0, 0)) {
			t.Fatalf("expected LegalResponsesForSearch to filter Maxx C activation in own Battle Phase")
		}
	}
}

func TestToBattlePhaseRequiresAttackPositionMonster(t *testing.T) {
	rabbit := &carddb.CardRecord{
		ID:   69272449,
		Name: "Maliss <P> White Rabbit",
		Type: protocol.TypeMonster | protocol.TypeEffect,
		ATK:  1200,
		DEF:  300,
	}
	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{rabbit.ID: rabbit}}

	st := state.NewBoardState()
	st.Turn = 5
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[0].MZone[0] = &state.CardInstance{Code: rabbit.ID, Attack: 1200, Defense: 300, Position: protocol.PosFaceUpDefense, Public: true}

	idle := &protocol.SelectIdleCmdPrompt{PlayerID: 0, CanBP: true, CanEP: true}
	bpDef := ScorePromptAction(idle, protocol.EncodeCmdResponse(6, 0), st, lookup)
	epDef := ScorePromptAction(idle, protocol.EncodeCmdResponse(7, 0), st, lookup)
	if bpDef >= epDef {
		t.Fatalf("expected ToBP with Defense-only monster (%.2f) < End Phase (%.2f)", bpDef, epDef)
	}

	st.Players[0].MZone[0].Position = protocol.PosFaceUpAttack
	bpAtk := ScorePromptAction(idle, protocol.EncodeCmdResponse(6, 0), st, lookup)
	if bpAtk <= epDef {
		t.Fatalf("expected ToBP with Attack-position monster (%.2f) > End Phase (%.2f)", bpAtk, epDef)
	}
}

func TestEffectiveThinkBudgetMasterNotThrottled(t *testing.T) {
	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.SelfActionsThisTurn = 0

	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		SpSummonable: []protocol.IdleCard{
			{Code: 30581601},
			{Code: 31603289},
		},
		CanEP: true,
	}
	edges := make([]legalEdge, 5)

	masterBase := 2400 * time.Millisecond
	gotOpen := effectiveThinkBudgetWithLookup(masterBase, st, idle, edges, nil)
	if gotOpen < masterBase {
		t.Fatalf("Master opening budget throttled: got %v < base %v", gotOpen, masterBase)
	}

	st.SelfActionsThisTurn = 2
	gotCombo := effectiveThinkBudgetWithLookup(masterBase, st, idle, edges, nil)
	if gotCombo < masterBase {
		t.Fatalf("Master Extra Deck combo budget throttled: got %v < base %v", gotCombo, masterBase)
	}

	// Verify 400ms baseline scaling still preserves deep opening (1000ms) and combo (600ms) boosts.
	st.SelfActionsThisTurn = 0
	if got400Open := effectiveThinkBudgetWithLookup(400*time.Millisecond, st, idle, edges, nil); got400Open != 1000*time.Millisecond {
		t.Fatalf("400ms opening budget = %v, want 1000ms", got400Open)
	}
	st.SelfActionsThisTurn = 2
	if got400Combo := effectiveThinkBudgetWithLookup(400*time.Millisecond, st, idle, edges, nil); got400Combo != 600*time.Millisecond {
		t.Fatalf("400ms combo budget = %v, want 600ms", got400Combo)
	}
}

func TestDisabledOnFieldCardActivationBlocked(t *testing.T) {
	accesscode := &carddb.CardRecord{
		ID:       86066372,
		Name:     "Accesscode Talker",
		Type:     protocol.TypeMonster | protocol.TypeEffect | protocol.TypeLink,
		ATK:      2300,
		Desc:     "You can banish 1 Link Monster from your field or GY; destroy 1 card your opponent controls.",
		RoleMask: carddb.RoleBossPayoff | carddb.RoleBoardBreaker,
	}
	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{accesscode.ID: accesscode}}

	st := state.NewBoardState()
	st.Turn = 6
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[0].MZone[5] = &state.CardInstance{
		Code:     accesscode.ID,
		Attack:   2300,
		Position: protocol.PosFaceUpAttack,
		Status:   protocol.StatusDisabled,
		Public:   true,
	}

	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		Activatables: []protocol.ActivatableCard{
			{Code: accesscode.ID, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 5},
		},
		CanBP: true,
		CanEP: true,
	}

	actSc := ScorePromptAction(idle, protocol.EncodeCmdResponse(5, 0), st, lookup)
	epSc := ScorePromptAction(idle, protocol.EncodeCmdResponse(7, 0), st, lookup)
	if actSc >= epSc {
		t.Fatalf("expected disabled Accesscode Talker activation (%.2f) < End Phase (%.2f)", actSc, epSc)
	}
	resps, err := LegalResponsesForSearch(idle, st, lookup)
	if err != nil {
		t.Fatalf("LegalResponsesForSearch: %v", err)
	}
	for _, r := range resps {
		if canonicalActionKey(idle, r) == canonicalActionKey(idle, protocol.EncodeCmdResponse(5, 0)) {
			t.Fatalf("expected LegalResponsesForSearch to filter disabled on-field activation")
		}
	}
}

func TestFragileStarterNotSetFaceDownWhenNormalSummonable(t *testing.T) {
	rabbit := &carddb.CardRecord{
		ID:       69272449,
		Name:     "Maliss <P> White Rabbit",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		Level:    3,
		ATK:      1200,
		DEF:      300,
		Desc:     `If this card is Normal or Special Summoned: You can Set 1 "Maliss" Trap from your Deck.`,
		RoleMask: carddb.RoleStarter,
	}
	rabbit.Scores[carddb.IdxStarter] = 0.9

	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{rabbit.ID: rabbit}}
	st := state.NewBoardState()
	st.Turn = 2
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1

	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID:   0,
		Summonable: []protocol.IdleCard{{Code: rabbit.ID, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
		MSetable:   []protocol.IdleCard{{Code: rabbit.ID, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
		CanEP:      true,
	}

	setSc := ScorePromptAction(idle, protocol.EncodeCmdResponse(3, 0), st, lookup)
	sumSc := ScorePromptAction(idle, protocol.EncodeCmdResponse(0, 0), st, lookup)
	if setSc >= 0 || sumSc <= setSc {
		t.Fatalf("expected Setting fragile starter (%.2f) < 0 and < Normal Summon (%.2f)", setSc, sumSc)
	}
	resps, err := LegalResponsesForSearch(idle, st, lookup)
	if err != nil {
		t.Fatalf("LegalResponsesForSearch: %v", err)
	}
	for _, r := range resps {
		if canonicalActionKey(idle, r) == canonicalActionKey(idle, protocol.EncodeCmdResponse(3, 0)) {
			t.Fatalf("expected LegalResponsesForSearch to filter Setting fragile non-Flip starter face-down")
		}
	}
}

func TestSelectCardPrefersDistinctFieldSpellOverActiveCopy(t *testing.T) {
	mignon := &carddb.CardRecord{
		ID:       66975205,
		Name:     "Yummyusment☆Mignon",
		Type:     protocol.TypeSpell | protocol.TypeField,
		RoleMask: carddb.RoleExtender,
	}
	mignon.Scores[carddb.IdxExtender] = 0.6
	acroquey := &carddb.CardRecord{
		ID:       93360904,
		Name:     "Yummyusment★Acroquey",
		Type:     protocol.TypeSpell | protocol.TypeField,
		RoleMask: carddb.RoleExtender,
	}
	acroquey.Scores[carddb.IdxExtender] = 0.6

	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{mignon.ID: mignon, acroquey.ID: acroquey}}
	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.Players[0].SZone[5] = &state.CardInstance{Code: acroquey.ID, Position: protocol.PosFaceUp, Public: true}

	pr := &protocol.SelectCardPrompt{
		PlayerID: 0,
		Min:      1,
		Max:      1,
		Cards: []protocol.SelectCardItem{
			{Code: acroquey.ID, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationDeck), Sequence: 0}},
			{Code: mignon.ID, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationDeck), Sequence: 1}},
		},
	}

	pickAcro := ScorePromptAction(pr, protocol.EncodeCardListResponse([]uint32{0}), st, lookup)
	pickMignon := ScorePromptAction(pr, protocol.EncodeCardListResponse([]uint32{1}), st, lookup)
	if pickMignon <= pickAcro {
		t.Fatalf("expected choosing distinct Field Spell Mignon (%.2f) > already-active Acroquey (%.2f)", pickMignon, pickAcro)
	}
}

func TestOpenBoardBattlePhaseNotSkippedToEndPhase(t *testing.T) {
	lucina := &carddb.CardRecord{ID: 13597785, Name: "Elfnote Lucina", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 2500, DEF: 1800}
	medius := &carddb.CardRecord{ID: 97556336, Name: "Medius the Pure", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 1800, DEF: 1800}
	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{lucina.ID: lucina, medius.ID: medius}}

	st := state.NewBoardState()
	st.Turn = 4
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[0].MZone[0] = &state.CardInstance{Code: medius.ID, Attack: 1800, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].MZone[2] = &state.CardInstance{Code: lucina.ID, Attack: 2500, Position: protocol.PosFaceUpAttack, Public: true}

	idle := &protocol.SelectIdleCmdPrompt{PlayerID: 0, CanBP: true, CanEP: true}
	bpSc := ScorePromptAction(idle, protocol.EncodeCmdResponse(6, 0), st, lookup)
	epSc := ScorePromptAction(idle, protocol.EncodeCmdResponse(7, 0), st, lookup)
	if bpSc < 8.5 || bpSc <= epSc {
		t.Fatalf("expected strong open-board ToBP (%.2f) >= 8.5 and > End Phase (%.2f)", bpSc, epSc)
	}
	resps, err := LegalResponsesForSearch(idle, st, lookup)
	if err != nil {
		t.Fatalf("LegalResponsesForSearch: %v", err)
	}
	for _, r := range resps {
		if canonicalActionKey(idle, r) == "idle:7" {
			t.Fatalf("expected LegalResponsesForSearch to filter skipping open-board Battle Phase directly to End Phase")
		}
	}
}

func TestLiveNegateBossNotCasuallyLinkedAwayIntoSP(t *testing.T) {
	photonLord := &carddb.CardRecord{
		ID:       8165596,
		Name:     "Number 90: Galaxy-Eyes Photon Lord",
		Type:     protocol.TypeMonster | protocol.TypeEffect | protocol.TypeXyz,
		ATK:      2500,
		DEF:      3000,
		Desc:     "When an opponent's monster activates its effect (Quick Effect): You can detach 1 material from this card; negate that monster's effect.",
		RoleMask: carddb.RoleNegate | carddb.RoleBossPayoff,
	}
	photonLord.Scores[carddb.IdxNegate] = 0.9
	roland := &carddb.CardRecord{
		ID:   40251688,
		Name: "Infernoble Knight Captain Roland",
		Type: protocol.TypeMonster | protocol.TypeEffect | protocol.TypeSynchro,
		ATK:  2000,
	}
	spKnight := &carddb.CardRecord{
		ID:       29301450,
		Name:     "S:P Little Knight",
		Type:     protocol.TypeMonster | protocol.TypeEffect | protocol.TypeLink,
		Level:    2,
		ATK:      1600,
		RoleMask: carddb.RoleQuickDisruption,
	}
	spKnight.Scores[carddb.IdxQuickDisruption] = 0.85

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			photonLord.ID: photonLord,
			roland.ID:     roland,
			spKnight.ID:   spKnight,
		},
	}

	st := state.NewBoardState()
	st.Turn = 6
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[0].MZone[0] = &state.CardInstance{Code: roland.ID, Attack: 2000, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].MZone[2] = &state.CardInstance{Code: photonLord.ID, Attack: 2500, Position: protocol.PosFaceUpAttack, OverlayCount: 2, Public: true}

	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID:     0,
		SpSummonable: []protocol.IdleCard{{Code: spKnight.ID, Controller: 0, Location: uint8(protocol.LocationExtra), Sequence: 0}},
		CanBP:        true,
		CanEP:        true,
	}
	spWithNegate := ScorePromptAction(idle, protocol.EncodeCmdResponse(1, 0), st, lookup)

	// Compare against linking away 2 expendable non-negate monsters (no live negate boss sacrificed).
	st.Players[0].MZone[2].OverlayCount = 0
	spWithoutLiveNegate := ScorePromptAction(idle, protocol.EncodeCmdResponse(1, 0), st, lookup)
	if spWithNegate >= spWithoutLiveNegate-4.0 {
		t.Fatalf("expected linking away live Photon Lord (%.2f) to be strongly penalized vs spent Xyz (%.2f)", spWithNegate, spWithoutLiveNegate)
	}

	// Material sacrifice cost must also strongly protect live Photon Lord over Roland.
	st.Players[0].MZone[2].OverlayCount = 2
	costPhoton := ownSacrificeCost(photonLord.ID, 0, uint8(protocol.LocationMZone), 2, protocol.HintMsgLMaterial, st, lookup)
	costRoland := ownSacrificeCost(roland.ID, 0, uint8(protocol.LocationMZone), 0, protocol.HintMsgLMaterial, st, lookup)
	if costPhoton <= costRoland+4.0 {
		t.Fatalf("expected live Photon Lord sacrifice cost (%.2f) >> Roland (%.2f)", costPhoton, costRoland)
	}
}

func TestMulcharmyHeldInEmptyOpponentBattlePhase(t *testing.T) {
	fuwalos := &carddb.CardRecord{
		ID:       42141493,
		Name:     "Mulcharmy Fuwalos",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		ATK:      100,
		Desc:     "During either player's turn (Quick Effect): You can discard this card; apply these effects this turn. Each time your opponent Special Summons a monster(s) from the Deck and/or Extra Deck, immediately draw 1 card.",
		RoleMask: carddb.RoleHandTrap,
	}
	fuwalos.Scores[carddb.IdxHandTrap] = 1.0
	vidolium := &carddb.CardRecord{ID: 70488851, Name: "Vidolium", Type: protocol.TypeMonster | protocol.TypeEffect | protocol.TypeLink, ATK: 5000}

	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{fuwalos.ID: fuwalos, vidolium.ID: vidolium}}

	st := state.NewBoardState()
	st.Turn = 6
	st.TurnPlayer = 1
	st.Phase = protocol.PhaseBattleStep
	st.Players[1].MZone[5] = &state.CardInstance{Code: vidolium.ID, Attack: 5000, Position: protocol.PosFaceUpAttack, Public: true}

	chain := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains:   []protocol.ChainItem{{Code: fuwalos.ID, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}}},
	}

	useBP := ScorePromptAction(chain, protocol.EncodeI32Response(0), st, lookup)
	passBP := ScorePromptAction(chain, protocol.EncodeI32Response(-1), st, lookup)
	if useBP >= passBP {
		t.Fatalf("expected holding Mulcharmy Fuwalos in empty opponent Battle Phase (use=%.2f >= pass=%.2f)", useBP, passBP)
	}

	// Still fires proactively in opponent Standby Phase and Main Phase 1!
	st.Phase = protocol.PhaseStandby
	useSP := ScorePromptAction(chain, protocol.EncodeI32Response(0), st, lookup)
	if useSP <= passBP {
		t.Fatalf("expected Mulcharmy Fuwalos to still fire in opponent Standby Phase (use=%.2f <= pass=%.2f)", useSP, passBP)
	}
}

func TestAllFourDifficultyTiersMonotonicBudgets(t *testing.T) {
	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID:     0,
		SpSummonable: []protocol.IdleCard{{Code: 30581601}, {Code: 31603289}},
		CanEP:        true,
	}
	edges := make([]legalEdge, 5)
	tiers := []time.Duration{
		100 * time.Millisecond,  // Fast
		400 * time.Millisecond,  // Standard
		1200 * time.Millisecond, // Strong
		2400 * time.Millisecond, // Master
	}
	var prevOpen, prevCombo, prevFast time.Duration
	for _, base := range tiers {
		st.SelfActionsThisTurn = 0
		openB := effectiveThinkBudgetWithLookup(base, st, idle, edges, nil)
		st.SelfActionsThisTurn = 2
		comboB := effectiveThinkBudgetWithLookup(base, st, idle, edges, nil)
		st.Turn = 4
		fastB := effectiveThinkBudgetWithLookup(base, st, idle, edges[:3], nil)
		st.Turn = 1
		if openB < base || comboB < base {
			t.Fatalf("tier %v throttled below base: open=%v combo=%v", base, openB, comboB)
		}
		if openB <= prevOpen || comboB <= prevCombo || fastB <= prevFast {
			t.Fatalf("tier %v not strictly monotonic vs previous: open=%v/%v combo=%v/%v fast=%v/%v",
				base, openB, prevOpen, comboB, prevCombo, fastB, prevFast)
		}
		prevOpen, prevCombo, prevFast = openB, comboB, fastB
	}
}

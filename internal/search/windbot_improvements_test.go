package search

import (
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestMaxxCOwnTurnHoldAndOppTurnChain(t *testing.T) {
	maxx := &carddb.CardRecord{
		ID:       23434538,
		Name:     `Maxx "C"`,
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		ATK:      500,
		Desc:     "During either player's turn: You can send this card from your hand to the GY; this turn, each time your opponent Special Summons a monster(s), immediately draw 1 card.",
		RoleMask: carddb.RoleHandTrap | carddb.RoleDrawPower,
		Scores:   [carddb.NumRoles]float64{carddb.IdxHandTrap: 0.95, carddb.IdxDrawPower: 0.9},
	}
	ash := &carddb.CardRecord{
		ID:       14558127,
		Name:     "Ash Blossom & Joyous Spring",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		Desc:     "When a card or effect is activated that includes any of these effects (Quick Effect): You can discard this card; negate that effect.",
		RoleMask: carddb.RoleHandTrap | carddb.RoleNegate,
	}
	bystial := &carddb.CardRecord{
		ID:       60242223,
		Name:     "Bystial Saronir",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		Desc:     "You can target 1 LIGHT or DARK monster in either GY; banish it, and if you do, Special Summon this card from your hand.",
		RoleMask: carddb.RoleHandTrap | carddb.RoleExtender,
	}
	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{
		maxx.ID: maxx, ash.ID: ash, bystial.ID: bystial,
	}}
	pr := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains: []protocol.ChainItem{
			{Code: maxx.ID, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand)}},
		},
	}
	chainResp := protocol.EncodeI32Response(0)
	passResp := protocol.EncodeI32Response(-1)

	// 1. Own turn, empty chain: must NOT burn Maxx "C".
	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.SelfPlayer = 0
	if sc, pass := ScorePromptAction(pr, chainResp, st, lookup), ScorePromptAction(pr, passResp, st, lookup); sc >= pass {
		t.Fatalf("expected Maxx C held on own empty turn: maxx=%.2f pass=%.2f", sc, pass)
	}

	// 2. Own turn, opponent chains Ash Blossom (no Special Summon): must NOT chain Maxx "C".
	st.CurrentChain = []state.ChainLink{{Code: ash.ID, Controller: 1}}
	if sc, pass := ScorePromptAction(pr, chainResp, st, lookup), ScorePromptAction(pr, passResp, st, lookup); sc >= pass {
		t.Fatalf("expected Maxx C held vs Ash Blossom on own turn: maxx=%.2f pass=%.2f", sc, pass)
	}

	// 3. Own turn, opponent chains Bystial (Special Summons): should chain Maxx "C".
	st.CurrentChain = []state.ChainLink{{Code: bystial.ID, Controller: 1}}
	if sc, pass := ScorePromptAction(pr, chainResp, st, lookup), ScorePromptAction(pr, passResp, st, lookup); sc <= pass {
		t.Fatalf("expected Maxx C chained to Bystial SS on own turn: maxx=%.2f pass=%.2f", sc, pass)
	}

	// 4. Opponent turn, empty chain: should proactively fire Maxx "C".
	st.Turn = 2
	st.TurnPlayer = 1
	st.CurrentChain = nil
	if sc, pass := ScorePromptAction(pr, chainResp, st, lookup), ScorePromptAction(pr, passResp, st, lookup); sc <= pass {
		t.Fatalf("expected Maxx C fired on opponent turn: maxx=%.2f pass=%.2f", sc, pass)
	}
}

func TestBaronneStandbyReturnDeclineAndEmptyBoardDestroyGuard(t *testing.T) {
	baronne := &carddb.CardRecord{
		ID:       84815190,
		Name:     "Baronne de Fleur",
		Type:     protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
		ATK:      3000,
		DEF:      2400,
		Desc:     "Once per turn: You can target 1 card on the field; destroy it. Once while face-up on the field, when a card or effect is activated (Quick Effect): You can negate the activation, and if you do, destroy that card. Once per turn, during the Standby Phase: You can target 1 Level 9 or lower monster in your GY; return this card to the Extra Deck, and if you do, Special Summon that monster.",
		Strings:  [16]string{"Destroy", "Negate", "Return and Special Summon"},
		RoleMask: carddb.RoleOmniNegate | carddb.RoleBossPayoff,
		Scores:   [carddb.NumRoles]float64{carddb.IdxOmniNegate: 0.95, carddb.IdxBossPayoff: 0.95},
	}
	oppSpell := &carddb.CardRecord{
		ID:       44362883,
		Name:     "Branded Fusion",
		Type:     protocol.TypeSpell,
		RoleMask: carddb.RoleStarter,
		Scores:   [carddb.NumRoles]float64{carddb.IdxStarter: 0.9},
	}
	lookup := &CardLookup{
		Cards:            map[uint32]*carddb.CardRecord{baronne.ID: baronne, oppSpell.ID: oppSpell},
		MonsterEffectMap: map[uint32]MonsterEffectMask{baronne.ID: CardMonsterEffects(baronne)},
	}

	// 1. Standby Phase Turn 2: decline self-return to Extra Deck.
	st := state.NewBoardState()
	st.Turn = 2
	st.TurnPlayer = 1
	st.SelfPlayer = 0
	st.Phase = protocol.PhaseStandby
	st.Players[0].MZone[5] = &state.CardInstance{Code: baronne.ID, Position: protocol.PosFaceUpDefense}
	effYN := &protocol.SelectEffectYNPrompt{PlayerID: 0, Code: baronne.ID, Desc: (uint64(baronne.ID) << 20) | 2}
	yesSc := ScorePromptAction(effYN, protocol.EncodeI32Response(1), st, lookup)
	noSc := ScorePromptAction(effYN, protocol.EncodeI32Response(0), st, lookup)
	if yesSc >= noSc {
		t.Fatalf("expected Baronne Standby self-return declined: yes=%.2f no=%.2f", yesSc, noSc)
	}

	// 2. Turn 1 Main Phase, empty opponent board: refuse to pop own board with Destroy effect.
	st.Turn = 1
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	idlePr := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		Activatables: []protocol.ActivatableCard{
			{Code: baronne.ID, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 5, Desc: (uint64(baronne.ID) << 20) | 0},
		},
		CanEP: true,
	}
	destroySc := ScorePromptAction(idlePr, protocol.EncodeCmdResponse(5, 0), st, lookup)
	epSc := ScorePromptAction(idlePr, protocol.EncodeCmdResponse(7, 0), st, lookup)
	if destroySc >= epSc {
		t.Fatalf("expected Baronne Turn-1 empty-board destroy < EP: destroy=%.2f ep=%.2f", destroySc, epSc)
	}

	// 3. Opponent activates starter Spell from hand (still 0 opp field cards): Baronne MUST still omni-negate!
	st.Turn = 2
	st.TurnPlayer = 1
	st.CurrentChain = []state.ChainLink{{Code: oppSpell.ID, Controller: 1}}
	chainPr := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains: []protocol.ChainItem{
			{Code: baronne.ID, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 5}, Desc: (uint64(baronne.ID) << 20) | 1},
		},
	}
	negSc := ScorePromptAction(chainPr, protocol.EncodeI32Response(0), st, lookup)
	passSc := ScorePromptAction(chainPr, protocol.EncodeI32Response(-1), st, lookup)
	if negSc <= passSc {
		t.Fatalf("expected Baronne to negate opp hand starter even with 0 opp field cards: neg=%.2f pass=%.2f", negSc, passSc)
	}
}

func TestBattleReflectAttackerAndDefenseAttacker(t *testing.T) {
	yubel := &carddb.CardRecord{
		ID:   78371393,
		Name: "Yubel",
		Type: protocol.TypeMonster | protocol.TypeEffect,
		ATK:  0,
		DEF:  0,
		Desc: "Cannot be destroyed by battle. You take no battle damage from battles involving this card.",
	}
	nightmarePain := &carddb.CardRecord{
		ID:   65261141,
		Name: "Nightmare Pain",
		Type: protocol.TypeSpell | protocol.TypeContinuous,
		Desc: `Your opponent takes any battle damage you would have taken from battles involving your "Yubel" monsters.`,
	}
	scareclaw := &carddb.CardRecord{
		ID:   78534861,
		Name: "Scareclaw Kashtira",
		Type: protocol.TypeMonster | protocol.TypeEffect,
		ATK:  0,
		DEF:  2600,
		Desc: "This card can attack while in face-up Defense Position. If it does, apply its DEF for damage calculation.",
	}
	oppBoss := &carddb.CardRecord{
		ID:   89631139,
		Name: "Blue-Eyes White Dragon",
		Type: protocol.TypeMonster | protocol.TypeNormal,
		ATK:  3000,
		DEF:  2500,
	}
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			yubel.ID: yubel, nightmarePain.ID: nightmarePain, scareclaw.ID: scareclaw, oppBoss.ID: oppBoss,
		},
		Protections: map[uint32]ProtectionMask{
			yubel.ID:         CardProtections(yubel),
			nightmarePain.ID: CardProtections(nightmarePain),
		},
	}

	// 1. 0-ATK Yubel + Nightmare Pain vs 3000 ATK monster with 3000 opp LP -> exact reflected lethal!
	st := state.NewBoardState()
	st.Turn = 3
	st.TurnPlayer = 0
	st.Players[1].LP = 3000
	st.Players[0].MZone[0] = &state.CardInstance{Code: yubel.ID, Position: protocol.PosFaceUpAttack, Attack: 0}
	st.Players[0].SZone[0] = &state.CardInstance{Code: nightmarePain.ID, Position: protocol.PosFaceUp}
	st.Players[1].MZone[0] = &state.CardInstance{Code: oppBoss.ID, Position: protocol.PosFaceUpAttack, Attack: 3000}
	bp := &protocol.SelectBattleCmdPrompt{
		PlayerID:    0,
		Attackables: []protocol.AttackableCard{{Code: yubel.ID, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}},
		CanM2:       true,
	}
	plan := SolveBattlePhase(st, 0, bp, lookup)
	if !plan.Lethal || plan.Damage != 3000 || len(plan.Attacks) != 1 {
		t.Fatalf("expected Yubel + Nightmare Pain reflected lethal 3000, got %+v", plan)
	}

	// 2. Face-up Defense Position Scareclaw Kashtira (0 ATK / 2600 DEF) attacks directly for 2600.
	st2 := state.NewBoardState()
	st2.Turn = 3
	st2.TurnPlayer = 0
	st2.Players[1].LP = 2500
	st2.Players[0].MZone[0] = &state.CardInstance{Code: scareclaw.ID, Position: protocol.PosFaceUpDefense, Attack: 0, Defense: 2600}
	bp2 := &protocol.SelectBattleCmdPrompt{
		PlayerID:    0,
		Attackables: []protocol.AttackableCard{{Code: scareclaw.ID, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0, DirectAttackable: true}},
		CanM2:       true,
	}
	plan2 := SolveBattlePhase(st2, 0, bp2, lookup)
	if !plan2.Lethal || plan2.Damage != 2600 {
		t.Fatalf("expected Defense-Position Scareclaw Kashtira lethal 2600, got %+v", plan2)
	}
}

func TestShadowTurnLocksHOPTAndOncePerTurnSS(t *testing.T) {
	theosis := &carddb.CardRecord{
		ID:   34447918,
		Name: "Kashtiratheosis",
		Type: protocol.TypeSpell,
		Desc: `Target 1 "Kashtira" monster you control; Special Summon 1 "Kashtira" monster with a different Attribute from your Deck in Defense Position, also for the rest of this turn after this card resolves, you cannot Special Summon monsters from the Extra Deck, except Xyz Monsters.`,
	}
	auroradon := &carddb.CardRecord{
		ID:   44097050,
		Name: "Mecha Phantom Beast Auroradon",
		Type: protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
	}
	shangri := &carddb.CardRecord{
		ID:   73542331,
		Name: "Kashtira Shangri-Ira",
		Type: protocol.TypeMonster | protocol.TypeXyz | protocol.TypeEffect,
	}
	shizuku := &carddb.CardRecord{
		ID:   90673288,
		Name: "Sky Striker Ace - Shizuku",
		Type: protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
		Desc: `You can only Special Summon "Sky Striker Ace - Shizuku(s)" once per turn.`,
	}
	unicorn := &carddb.CardRecord{
		ID:   68304193,
		Name: "Kashtira Unicorn",
		Type: protocol.TypeMonster | protocol.TypeEffect,
		Desc: `During your Main Phase: You can add 1 "Kashtira" Spell from your Deck to your hand. You can only use each effect of "Kashtira Unicorn" once per turn.`,
	}
	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{
		theosis.ID: theosis, auroradon.ID: auroradon, shangri.ID: shangri, shizuku.ID: shizuku, unicorn.ID: unicorn,
	}}

	st := state.NewBoardState()
	st.SelfPlayer = 0
	st.ActivatedThisTurn[theosis.ID] = 1
	st.ActivatedEffectsThisTurn[(uint64(unicorn.ID)<<32)|100] = 1
	st.SpecialSummonedThisTurn[shizuku.ID] = 1

	pr := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		SpSummonable: []protocol.IdleCard{
			{Code: auroradon.ID}, // blocked by Xyz-only lock
			{Code: shangri.ID},   // allowed Xyz
			{Code: shizuku.ID},   // blocked by SS-OPT (and Xyz lock)
		},
		Activatables: []protocol.ActivatableCard{
			{Code: unicorn.ID, Desc: 100}, // blocked by already-used HOPT effect
		},
		CanEP: true,
	}
	raw, err := protocol.LegalResponses(pr, nil)
	if err != nil {
		t.Fatalf("LegalResponses: %v", err)
	}
	filtered := filterShadowSummonLockResponses(pr, raw, st, lookup)
	keys := make(map[string]bool, len(filtered))
	for _, r := range filtered {
		keys[canonicalActionKey(pr, r)] = true
	}
	if keys["idle:1:44097050:0:0:0"] {
		t.Fatalf("expected Auroradon filtered under Kashtiratheosis Xyz lock")
	}
	if keys["idle:1:90673288:0:0:0"] {
		t.Fatalf("expected already-summoned Shizuku filtered")
	}
	if keys["idle:5:68304193:0:0:100"] {
		t.Fatalf("expected already-activated Unicorn HOPT effect filtered")
	}
	if !keys["idle:1:73542331:0:0:0"] || !keys["idle:7"] {
		t.Fatalf("expected Shangri-Ira and End Phase preserved, got %v", keys)
	}
}

func TestEvalWeightsTokenDiscountCounterGateAndBossWithHandEffect(t *testing.T) {
	token := &carddb.CardRecord{
		ID:   10389143,
		Name: "Battle Eagle Token",
		Type: protocol.TypeMonster | protocol.TypeNormal | protocol.TypeToken,
		ATK:  2000,
	}
	jizukiru := &carddb.CardRecord{
		ID:       63941210,
		Name:     "Jizukiru, the Star Destroying Kaiju",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		ATK:      3300,
		Desc:     "During either player's turn, when a card or effect is activated that targets exactly 1 card (and no other cards): You can remove 3 Kaiju Counters from anywhere on the field; negate that effect, and if you do, you can destroy 1 card on the field.",
		RoleMask: carddb.RoleOmniNegate | carddb.RoleNegate | carddb.RoleBossPayoff,
		Scores:   [carddb.NumRoles]float64{carddb.IdxOmniNegate: 0.9, carddb.IdxNegate: 0.95, carddb.IdxBossPayoff: 0.85},
	}
	infinity := &carddb.CardRecord{
		ID:       10443957,
		Name:     "Cyber Dragon Infinity",
		Type:     protocol.TypeMonster | protocol.TypeXyz | protocol.TypeEffect,
		ATK:      2700,
		Desc:     "Once per turn, when a card or effect is activated (Quick Effect): You can detach 1 material from this card; negate the activation, and if you do, destroy it.",
		RoleMask: carddb.RoleOmniNegate | carddb.RoleBossPayoff,
		Scores:   [carddb.NumRoles]float64{carddb.IdxOmniNegate: 0.95, carddb.IdxBossPayoff: 0.85},
	}
	lady := &carddb.CardRecord{
		ID:       81497285,
		Name:     "Lady Labrynth of the Silver Castle",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		ATK:      3000,
		DEF:      2900,
		RoleMask: carddb.RoleHandTrap | carddb.RoleExtender | carddb.RoleQuickDisruption | carddb.RoleBossPayoff,
		Scores:   [carddb.NumRoles]float64{carddb.IdxHandTrap: 0.9, carddb.IdxExtender: 0.85, carddb.IdxQuickDisruption: 0.75, carddb.IdxBossPayoff: 1.0},
	}
	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{
		token.ID: token, jizukiru.ID: jizukiru, infinity.ID: infinity, lady.ID: lady,
	}}

	// 1. Cyber Dragon Infinity (real omni-negate with overlays) must outscore counter-less Jizukiru.
	stInf := state.NewBoardState()
	stInf.Players[0].MZone[5] = &state.CardInstance{Code: infinity.ID, Position: protocol.PosFaceUpAttack, Attack: 2700, OverlayCount: 3}
	stJiz := state.NewBoardState()
	stJiz.Players[0].MZone[0] = &state.CardInstance{Code: jizukiru.ID, Position: protocol.PosFaceUpAttack, Attack: 3300}
	if scInf, scJiz := ScoreBoard(stInf, 0, lookup), ScoreBoard(stJiz, 0, lookup); scInf <= scJiz {
		t.Fatalf("expected Cyber Dragon Infinity (%.2f) > counter-less Jizukiru (%.2f)", scInf, scJiz)
	}

	// 2. Five bare Tokens should be heavily discounted compared to a real omni-negate boss.
	stTok := state.NewBoardState()
	for i := 0; i < 5; i++ {
		stTok.Players[0].MZone[i] = &state.CardInstance{Code: token.ID, Type: token.Type, Position: protocol.PosFaceUpAttack, Attack: 2000}
	}
	if scInf, scTok := ScoreBoard(stInf, 0, lookup), ScoreBoard(stTok, 0, lookup); scInf <= scTok {
		t.Fatalf("expected Cyber Dragon Infinity (%.2f) > 5 bare tokens (%.2f)", scInf, scTok)
	}

	// 3. Field boss with hand-SS effect (Lady Labrynth) must retain full BossPayoff/QuickDisrupt features.
	stLady := state.NewBoardState()
	stLady.Players[0].MZone[0] = &state.CardInstance{Code: lady.ID, Position: protocol.PosFaceUpDefense, Attack: 3000, Defense: 2900}
	feats, _, _ := ExtractBoardFeatures(stLady, 0, lookup)
	if feats[FeatMonsterBossPayoff] < 0.9 || feats[FeatMonsterQuickDisrupt] < 0.7 {
		t.Fatalf("expected Lady Labrynth to retain boss/disrupt features, got boss=%.2f quick=%.2f",
			feats[FeatMonsterBossPayoff], feats[FeatMonsterQuickDisrupt])
	}
}

func TestSelectOptionDeckDumpAndDuplicateHOPTGuard(t *testing.T) {
	albion := &carddb.CardRecord{
		ID:      87746184,
		Name:    "Albion the Branded Dragon",
		Strings: [16]string{"Fusion", "Search/Set", "Select", "Set it"},
	}
	areaZero := &carddb.CardRecord{
		ID:   50005218,
		Name: "Sky Striker Airspace - Area Zero",
		Type: protocol.TypeSpell | protocol.TypeField,
		Desc: "If this card in the Field Zone is sent from the field to the GY by a card effect: You can Special Summon 1 Sky Striker Ace monster from your Deck.",
	}
	engage := &carddb.CardRecord{
		ID:       63166095,
		Name:     "Sky Striker Mobilize - Engage!",
		Type:     protocol.TypeSpell,
		Desc:     "Add 1 Sky Striker card from your Deck to your hand, then if you have 3 or more Spells in your GY, you can draw 1 card.",
		RoleMask: carddb.RoleStarter | carddb.RoleDrawPower,
		Scores:   [carddb.NumRoles]float64{carddb.IdxStarter: 0.95, carddb.IdxDrawPower: 0.85},
	}
	aluber := &carddb.CardRecord{
		ID:       62962630,
		Name:     "Aluber the Jester of Despia",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		Desc:     "If this card is Normal or Special Summoned: You can add 1 Branded Spell/Trap from your Deck to your hand. You can only use 1 Aluber effect per turn.",
		RoleMask: carddb.RoleStarter,
		Scores:   [carddb.NumRoles]float64{carddb.IdxStarter: 0.9},
	}
	quem := &carddb.CardRecord{
		ID:       45883110,
		Name:     "Guiding Quem, the Virtuous",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		Desc:     "If this card is Normal or Special Summoned: You can send 1 Fallen of Albaz from your Deck to the GY.",
		RoleMask: carddb.RoleStarter,
		Scores:   [carddb.NumRoles]float64{carddb.IdxStarter: 0.85},
	}
	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{
		albion.ID: albion, areaZero.ID: areaZero, engage.ID: engage, aluber.ID: aluber, quem.ID: quem,
	}}

	// 1. End Phase SelectOption: "Set it" beats "Add to hand" (573).
	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseEnd
	optPr := &protocol.SelectOptionPrompt{
		PlayerID: 0,
		Options:  []uint64{573, (uint64(albion.ID) << 20) | 3},
	}
	addSc := ScorePromptAction(optPr, protocol.EncodeI32Response(0), st, lookup)
	setSc := ScorePromptAction(optPr, protocol.EncodeI32Response(1), st, lookup)
	if setSc <= addSc {
		t.Fatalf("expected End Phase Set (%.2f) > Add to hand (%.2f)", setSc, addSc)
	}

	// 2. Deck-to-GY dump (Hayate): Engage! beats Area Zero ("from the field to the GY").
	st.Phase = protocol.PhaseBattle
	azSc := scoreSelectItemDelta(protocol.SelectCardItem{
		Code: areaZero.ID, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationDeck)},
	}, 0, 1, protocol.HintMsgToGrave, st, lookup)
	engSc := scoreSelectItemDelta(protocol.SelectCardItem{
		Code: engage.ID, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationDeck)},
	}, 0, 1, protocol.HintMsgToGrave, st, lookup)
	if engSc <= azSc {
		t.Fatalf("expected Deck-to-GY Engage! (%.2f) > field-only Area Zero (%.2f)", engSc, azSc)
	}

	// 3. Searching an already-activated HOPT starter (Aluber) is penalized below a fresh starter (Quem).
	st.ActivatedThisTurn[aluber.ID] = 1
	aluberSc := scoreSelectItemDelta(protocol.SelectCardItem{
		Code: aluber.ID, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationDeck)},
	}, 0, 1, protocol.HintMsgAToHand, st, lookup)
	quemSc := scoreSelectItemDelta(protocol.SelectCardItem{
		Code: quem.ID, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationDeck)},
	}, 0, 1, protocol.HintMsgAToHand, st, lookup)
	if quemSc <= aluberSc {
		t.Fatalf("expected fresh Quem (%.2f) > already-used HOPT Aluber (%.2f)", quemSc, aluberSc)
	}
}

func TestLegalResponsesFiltersDominatedMovesAndPreservesExits(t *testing.T) {
	cyberDragon := &carddb.CardRecord{
		ID:    70095154,
		Name:  "Cyber Dragon",
		Type:  protocol.TypeMonster | protocol.TypeEffect,
		Level: 5,
		ATK:   2100,
	}
	normalSpell := &carddb.CardRecord{
		ID:   34447918,
		Name: "Kashtiratheosis",
		Type: protocol.TypeSpell,
	}
	kagari := &carddb.CardRecord{
		ID:    63288573,
		Name:  "Sky Striker Ace - Kagari",
		Type:  protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
		Level: 1,
		Desc:  `If this card is Special Summoned: You can target 1 "Sky Striker" Spell in your GY; add it to your hand.`,
	}
	shizuku := &carddb.CardRecord{
		ID:    90673288,
		Name:  "Sky Striker Ace - Shizuku",
		Type:  protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
		Level: 1,
		Desc:  "Once per turn, during the End Phase, if this card was Special Summoned this turn: You can add 1 Sky Striker Spell from your Deck to your hand.",
	}
	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{
		cyberDragon.ID: cyberDragon, normalSpell.ID: normalSpell, kagari.ID: kagari, shizuku.ID: shizuku,
	}}

	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[0].MZone[0] = &state.CardInstance{Code: shizuku.ID, Position: protocol.PosFaceUpAttack, Attack: 1500}

	idlePr := &protocol.SelectIdleCmdPrompt{
		PlayerID:     0,
		Summonable:   []protocol.IdleCard{{Code: cyberDragon.ID}},
		SpSummonable: []protocol.IdleCard{{Code: kagari.ID}, {Code: shizuku.ID}},
		SSetable:     []protocol.IdleCard{{Code: normalSpell.ID}},
		CanEP:        true,
		CanShuffle:   true,
	}
	resps, err := LegalResponsesForSearch(idlePr, st, lookup)
	if err != nil {
		t.Fatalf("LegalResponsesForSearch: %v", err)
	}
	keys := make(map[string]bool, len(resps))
	for _, r := range resps {
		keys[canonicalActionKey(idlePr, r)] = true
	}
	if keys["idle:8"] {
		t.Fatalf("expected Shuffle Hand (idle:8) filtered")
	}
	if keys["idle:0:70095154:0:0:0"] {
		t.Fatalf("expected non-payoff Level 5 Tribute Summon filtered over existing monster")
	}
	if keys["idle:4:34447918:0:0:0"] {
		t.Fatalf("expected face-down Normal Spell Set filtered")
	}
	if keys["idle:1:63288573:0:0:0"] {
		t.Fatalf("expected 0-GY-spell Kagari filtered on Turn 1")
	}
	if !keys["idle:7"] {
		t.Fatalf("expected idle:7 preserved")
	}

	// Battle prompt: battle:3 (End Phase) filtered when battle:2 (Main Phase 2) is legal.
	bp := &protocol.SelectBattleCmdPrompt{PlayerID: 0, CanM2: true, CanEP: true}
	bpResps, err := LegalResponsesForSearch(bp, st, lookup)
	if err != nil {
		t.Fatalf("LegalResponsesForSearch battle: %v", err)
	}
	if len(bpResps) != 1 || canonicalActionKey(bp, bpResps[0]) != "battle:2" {
		t.Fatalf("expected only battle:2 when CanM2 && CanEP, got %d responses", len(bpResps))
	}

	// Structural exit preservation: idle:7 must survive MaxCandidates truncation.
	manySp := make([]protocol.IdleCard, 0, 15)
	for i := 0; i < 15; i++ {
		code := uint32(900000 + i)
		lookup.Cards[code] = &carddb.CardRecord{
			ID: code, Type: protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect, Level: 2, ATK: 2500,
			RoleMask: carddb.RoleBossPayoff, Scores: [carddb.NumRoles]float64{carddb.IdxBossPayoff: 0.9},
		}
		manySp = append(manySp, protocol.IdleCard{Code: code})
	}
	bigIdle := &protocol.SelectIdleCmdPrompt{PlayerID: 0, SpSummonable: manySp, CanEP: true}
	allResps, _ := protocol.LegalResponses(bigIdle, nil)
	eng := NewEngine(nil, lookup, Config{MaxCandidates: 8})
	edges := eng.buildPromptEdgesFromResps(bigIdle, allResps, st, 8)
	hasEP := false
	for _, e := range edges {
		if e.key == "idle:7" {
			hasEP = true
			break
		}
	}
	if !hasEP {
		t.Fatalf("expected idle:7 preserved in buildPromptEdgesFromResps under limit=8")
	}
}

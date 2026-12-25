package search

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestConditionalGYTriggerAndStarterBeforeDiscardExtender(t *testing.T) {
	const (
		codeMoYe     = 20001443
		codeLongyuan = 93490856
		codeTaia     = 23431858
		codeFodder   = 99000901
	)

	moYe := &carddb.CardRecord{
		ID:       codeMoYe,
		Name:     "Swordsoul of Mo Ye",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		Level:    4,
		ATK:      1700,
		DEF:      1800,
		RoleMask: carddb.RoleStarter | carddb.RoleGYResource,
		Desc:     "If this card is Normal or Special Summoned: You can reveal 1 \"Swordsoul\" card or 1 Wyrm monster in your hand; Special Summon 1 \"Swordsoul Token\". If this card is sent to the GY as Synchro Material: You can draw 1 card.",
	}
	moYe.Scores[carddb.IdxStarter] = 0.90
	moYe.Scores[carddb.IdxGYResource] = 0.65

	longyuan := &carddb.CardRecord{
		ID:       codeLongyuan,
		Name:     "Swordsoul Strategist Longyuan",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		Level:    6,
		ATK:      1200,
		DEF:      2300,
		RoleMask: carddb.RoleExtender,
		Desc:     "You can discard 1 other \"Swordsoul\" card or 1 other Wyrm monster; Special Summon this card from your hand, then you can Special Summon 1 \"Swordsoul Token\".",
	}
	longyuan.Scores[carddb.IdxExtender] = 0.88

	taia := &carddb.CardRecord{
		ID:       codeTaia,
		Name:     "Swordsoul of Taia",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		Level:    4,
		ATK:      1800,
		DEF:      1500,
		RoleMask: carddb.RoleExtender,
		Desc:     "You can banish 1 \"Swordsoul\" card or 1 Wyrm monster from your GY; Special Summon 1 \"Swordsoul Token\". If this card is sent to the GY as Synchro Material: You can send 1 \"Swordsoul\" card or 1 Wyrm monster from your Deck to the GY.",
	}
	taia.Scores[carddb.IdxExtender] = 0.75
	taia.Scores[carddb.IdxGYResource] = 0.60

	fodder := &carddb.CardRecord{
		ID:       codeFodder,
		Name:     "True Discard Wyrm",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		Level:    4,
		ATK:      1000,
		DEF:      1000,
		RoleMask: carddb.RoleGYResource,
		Desc:     "If this card is discarded to the GY: You can draw 1 card.",
	}
	fodder.Scores[carddb.IdxGYResource] = 0.85

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			codeMoYe:     moYe,
			codeLongyuan: longyuan,
			codeTaia:     taia,
			codeFodder:   fodder,
		},
	}

	// 1. Synchro-material-only GY text must NOT count as a live hand-discard GY trigger.
	if isLocationValidGYTrigger(moYe, uint8(protocol.LocationHand), protocol.HintMsgDiscard) {
		t.Fatalf("Mo Ye's Synchro-Material-only GY trigger must not be treated as a hand-discard trigger")
	}
	if !isLocationValidGYTrigger(fodder, uint8(protocol.LocationHand), protocol.HintMsgDiscard) {
		t.Fatalf("explicit discard trigger card should be treated as a valid hand-discard trigger")
	}

	// 2. Uncontested Turn 1 Main Phase 1 with [Mo Ye, Longyuan, Taia]: Normal Summon Mo Ye MUST outscore Activate Longyuan.
	st := state.NewBoardState()
	st.Turn = 1
	st.LiveTurn = 1
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[0].Hand = []state.CardInstance{
		{Code: codeMoYe, Public: true},
		{Code: codeLongyuan, Public: true},
		{Code: codeTaia, Public: true},
	}
	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID:   0,
		Summonable: []protocol.IdleCard{{Code: codeMoYe, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
		Activatables: []protocol.ActivatableCard{
			{Code: codeLongyuan, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 1},
		},
		CanEP: true,
	}
	scNSMoYe := ScorePromptAction(idle, protocol.EncodeCmdResponse(0, 0), st, lookup)
	scActLongyuan := ScorePromptAction(idle, protocol.EncodeCmdResponse(5, 0), st, lookup)
	if scNSMoYe <= scActLongyuan {
		t.Fatalf("expected Normal Summon Mo Ye (%.2f) to outscore premature Longyuan discard activation (%.2f)", scNSMoYe, scActLongyuan)
	}

	// 3. When forced to discard 1 card from hand [Mo Ye, Taia] before Normal Summon, discard Taia over Mo Ye.
	st.LastSelectHint[0] = protocol.HintMsgDiscard
	discardPr := &protocol.SelectCardPrompt{
		PlayerID: 0,
		Min:      1,
		Max:      1,
		Cards: []protocol.SelectCardItem{
			{Code: codeMoYe, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
			{Code: codeTaia, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 2}},
		},
	}
	scDiscardMoYe := ScorePromptAction(discardPr, protocol.EncodeCardListResponse([]uint32{0}), st, lookup)
	scDiscardTaia := ScorePromptAction(discardPr, protocol.EncodeCardListResponse([]uint32{1}), st, lookup)
	if scDiscardTaia <= scDiscardMoYe {
		t.Fatalf("expected discarding Taia (%.2f) to outscore discarding unactivated starter Mo Ye (%.2f)", scDiscardTaia, scDiscardMoYe)
	}
}

func TestSEGOCSortChainOrdering(t *testing.T) {
	const (
		codeMoYe    = 20001443
		codeChixiao = 69248256
	)
	moYe := &carddb.CardRecord{
		ID:   codeMoYe,
		Name: "Swordsoul of Mo Ye",
		Type: protocol.TypeMonster | protocol.TypeEffect,
		Desc: "If this card is sent to the GY as Synchro Material: You can draw 1 card.",
	}
	chixiao := &carddb.CardRecord{
		ID:       codeChixiao,
		Name:     "Swordsoul Grandmaster - Chixiao",
		Type:     protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
		RoleMask: carddb.RoleStarter | carddb.RoleNegate,
		Desc:     "If this card is Synchro Summoned: You can add 1 \"Swordsoul\" card from your Deck to your hand, or banish it.",
	}
	chixiao.Scores[carddb.IdxStarter] = 0.85

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			codeMoYe:    moYe,
			codeChixiao: chixiao,
		},
	}

	// Cards[0] = Mo Ye (draw 1), Cards[1] = Chixiao (Ashable deck search).
	// Optimal SEGOC chain-block puts Chixiao at CL1 (rank 0 -> resp[1]=0) and Mo Ye at CL2 (rank 1 -> resp[0]=1).
	pr := &protocol.SortCardPrompt{
		Type:     protocol.MsgSortChain,
		PlayerID: 0,
		Cards: []protocol.SortCardItem{
			{Code: codeMoYe, Controller: 0, Location: protocol.LocationGrave},
			{Code: codeChixiao, Controller: 0, Location: protocol.LocationMZone},
		},
	}
	st := state.NewBoardState()
	resps, err := LegalResponsesForSearch(pr, st, lookup)
	if err != nil || len(resps) == 0 {
		t.Fatalf("LegalResponsesForSearch(SortChain): %v", err)
	}
	bestResp := resps[0]
	bestSc := ScorePromptAction(pr, bestResp, st, lookup)
	for _, r := range resps[1:] {
		if sc := ScorePromptAction(pr, r, st, lookup); sc > bestSc {
			bestSc = sc
			bestResp = r
		}
	}
	if len(bestResp) != 2 || bestResp[1] != 0 || bestResp[0] != 1 {
		t.Fatalf("expected SEGOC chain-block resp [1, 0] (Chixiao=CL1, MoYe=CL2), got %v", bestResp)
	}
}

func TestMaxxCCompromiseStopAndStateTracking(t *testing.T) {
	const (
		codeMaxxC    = 23434538
		codeChixiao  = 69248256
		codeImperm   = 10045474
		codeExtender = 99000910
	)
	chixiao := &carddb.CardRecord{
		ID:       codeChixiao,
		Name:     "Swordsoul Grandmaster - Chixiao",
		Type:     protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
		ATK:      2800,
		RoleMask: carddb.RoleNegate,
	}
	chixiao.Scores[carddb.IdxNegate] = 0.85

	imperm := &carddb.CardRecord{
		ID:       codeImperm,
		Name:     "Infinite Impermanence",
		Type:     protocol.TypeTrap,
		RoleMask: carddb.RoleNegate | carddb.RoleQuickDisruption,
	}
	imperm.Scores[carddb.IdxNegate] = 0.90
	imperm.Scores[carddb.IdxQuickDisruption] = 0.80

	ext := &carddb.CardRecord{
		ID:       codeExtender,
		Name:     "Vanilla Link Extender",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		ATK:      1400,
		RoleMask: carddb.RoleExtender,
		Desc:     "You can Special Summon this card from your hand.",
	}
	ext.Scores[carddb.IdxExtender] = 0.80

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			codeChixiao:  chixiao,
			codeImperm:   imperm,
			codeExtender: ext,
		},
	}

	// Verify BoardState tracks unnegated Maxx "C" resolution via MsgChaining -> MsgChainSolved.
	st := state.NewBoardState()
	st.SelfPlayer = 0
	st.ApplyMsg(protocol.RawMsg{Type: protocol.MsgNewTurn, Body: []byte{0}})
	st.ApplyMsg(protocol.RawMsg{Type: protocol.MsgNewPhase, Body: []byte{byte(protocol.PhaseMain1), 0}})

	chainBody := make([]byte, 32)
	binary.LittleEndian.PutUint32(chainBody[0:4], codeMaxxC)
	chainBody[14] = 1 // opponent activated Maxx "C"
	st.ApplyMsg(protocol.RawMsg{Type: protocol.MsgChaining, Body: chainBody})
	st.ApplyMsg(protocol.RawMsg{Type: protocol.MsgChainSolved, Body: []byte{1}})

	if st.LingeringDrawActive[1] != 1 {
		t.Fatalf("expected LingeringDrawActive[1]==1 after opponent Maxx \"C\" resolved, got %d", st.LingeringDrawActive[1])
	}

	// Established board (Chixiao on field) under opponent's Maxx "C":
	// 1. With Imperm still in hand, Set Imperm (0 draws) outscores To End Phase.
	st.Players[0].MZone[0] = &state.CardInstance{Code: codeChixiao, Attack: 2800, Position: protocol.PosFaceUpAttack, Public: true}
	idleWithTrap := &protocol.SelectIdleCmdPrompt{
		PlayerID:     0,
		SSetable:     []protocol.IdleCard{{Code: codeImperm, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
		Activatables: []protocol.ActivatableCard{{Code: codeExtender, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 1}},
		CanEP:        true,
	}
	scSetTrap := ScorePromptAction(idleWithTrap, protocol.EncodeCmdResponse(4, 0), st, lookup)
	scEPBeforeSet := ScorePromptAction(idleWithTrap, protocol.EncodeCmdResponse(7, 0), st, lookup)
	if scSetTrap <= scEPBeforeSet {
		t.Fatalf("under Maxx \"C\", expected setting Imperm (%.2f) before End Phase (%.2f)", scSetTrap, scEPBeforeSet)
	}

	// 2. Once Imperm is set, To End Phase outscores feeding another Special Summon draw to opponent.
	st.Players[0].SZone[0] = &state.CardInstance{Code: codeImperm, Position: protocol.PosFaceDown}
	idleAfterSet := &protocol.SelectIdleCmdPrompt{
		PlayerID:     0,
		Activatables: []protocol.ActivatableCard{{Code: codeExtender, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
		CanEP:        true,
	}
	scEPAfterSet := ScorePromptAction(idleAfterSet, protocol.EncodeCmdResponse(7, 0), st, lookup)
	scOverExtend := ScorePromptAction(idleAfterSet, protocol.EncodeCmdResponse(5, 0), st, lookup)
	if scEPAfterSet <= scOverExtend {
		t.Fatalf("under Maxx \"C\" compromise board, expected To End Phase (%.2f) to beat non-boss extender SS (%.2f)", scEPAfterSet, scOverExtend)
	}
}

func TestMP2BackrowSetDisciplineAndZeusConsolidation(t *testing.T) {
	const (
		codeAttacker = 99000920
		codeImperm   = 10045474
		codeZeus     = 90448279
		codeGeneric  = 99000921
	)
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			codeAttacker: {ID: codeAttacker, Name: "Turn 2 Attacker", Type: protocol.TypeMonster | protocol.TypeXyz | protocol.TypeEffect, ATK: 2000, DEF: 1500},
			codeImperm: {
				ID:       codeImperm,
				Name:     "Infinite Impermanence",
				Type:     protocol.TypeTrap,
				RoleMask: carddb.RoleNegate | carddb.RoleQuickDisruption,
				Scores:   [carddb.NumRoles]float64{carddb.IdxNegate: 0.9, carddb.IdxQuickDisruption: 0.8},
			},
			codeZeus: {
				ID:       codeZeus,
				Name:     "Divine Arsenal AA-ZEUS - Sky Thunder",
				Type:     protocol.TypeMonster | protocol.TypeXyz | protocol.TypeEffect,
				ATK:      3000,
				DEF:      3000,
				RoleMask: carddb.RoleBoardBreaker | carddb.RoleQuickDisruption | carddb.RoleBossPayoff,
				Scores:   [carddb.NumRoles]float64{carddb.IdxBossPayoff: 0.9, carddb.IdxQuickDisruption: 0.9},
			},
			codeGeneric: {
				ID:     codeGeneric,
				Name:   "Vanilla Rank 4",
				Type:   protocol.TypeMonster | protocol.TypeXyz,
				ATK:    3000,
				DEF:    2500,
				Scores: [carddb.NumRoles]float64{carddb.IdxBossPayoff: 0.9},
			},
		},
	}

	st := state.NewBoardState()
	st.Turn = 2
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[0].LP = 8000
	st.Players[1].LP = 8000
	st.Players[0].MZone[0] = &state.CardInstance{Code: codeAttacker, Attack: 2000, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].Hand = []state.CardInstance{{Code: codeImperm, Public: true}}

	mp1Idle := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		SSetable: []protocol.IdleCard{{Code: codeImperm, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
		CanBP:    true,
		CanEP:    true,
	}
	scToBP := ScorePromptAction(mp1Idle, protocol.EncodeCmdResponse(6, 0), st, lookup)
	scSetMP1 := ScorePromptAction(mp1Idle, protocol.EncodeCmdResponse(4, 0), st, lookup)
	if scToBP <= scSetMP1 {
		t.Fatalf("expected Turn 2 MP1 To Battle Phase (%.2f) to outscore premature Trap Set (%.2f)", scToBP, scSetMP1)
	}

	// In Main Phase 2, setting the Trap and overlaying AA-ZEUS are both strongly rewarded.
	st.Phase = protocol.PhaseMain2
	mp2Idle := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		SpSummonable: []protocol.IdleCard{
			{Code: codeZeus, Controller: 0, Location: uint8(protocol.LocationExtra), Sequence: 0},
			{Code: codeGeneric, Controller: 0, Location: uint8(protocol.LocationExtra), Sequence: 1},
		},
		SSetable: []protocol.IdleCard{{Code: codeImperm, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
		CanEP:    true,
	}
	scZeus := ScorePromptAction(mp2Idle, protocol.EncodeCmdResponse(1, 0), st, lookup)
	scGen := ScorePromptAction(mp2Idle, protocol.EncodeCmdResponse(1, 1), st, lookup)
	if scZeus <= scGen+4.0 {
		t.Fatalf("expected MP2 AA-ZEUS (%.2f) to receive consolidation bonus over vanilla Xyz (%.2f)", scZeus, scGen)
	}
}

func TestCooclockDrawPhaseGuardAndCalledByExactChainSnipe(t *testing.T) {
	const (
		codeCooclock = 2511
		codeCalledBy = 24224830
		codeMaxxC    = 23434538
		codeBlueEyes = 89631139
	)
	cooclock := &carddb.CardRecord{
		ID:       codeCooclock,
		Name:     "Labrynth Cooclock",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		RoleMask: carddb.RoleExtender,
		Desc:     "(Quick Effect): You can discard this card; this turn, you can activate 1 Normal Trap the turn it is Set, if you control a \"Labrynth\" monster.",
	}
	cooclock.Scores[carddb.IdxExtender] = 0.65

	calledBy := &carddb.CardRecord{
		ID:       codeCalledBy,
		Name:     "Called by the Grave",
		Type:     protocol.TypeSpell | protocol.TypeQuickPlay,
		RoleMask: carddb.RoleNegate | carddb.RoleQuickDisruption,
		Desc:     "Target 1 monster in your opponent's GY; banish it, and if you do, until the end of the next turn, its effects are negated.",
	}
	calledBy.Scores[carddb.IdxNegate] = 0.85

	maxxC := &carddb.CardRecord{
		ID:       codeMaxxC,
		Name:     "Maxx \"C\"",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		ATK:      500,
		DEF:      200,
		RoleMask: carddb.RoleHandTrap | carddb.RoleDrawPower,
		Desc:     "During either player's turn: You can send this card from your hand to the Graveyard; this turn, each time your opponent Special Summons a monster(s), immediately draw 1 card.",
	}
	maxxC.Scores[carddb.IdxHandTrap] = 0.98
	maxxC.Scores[carddb.IdxDrawPower] = 0.95

	blueEyes := &carddb.CardRecord{
		ID:       codeBlueEyes,
		Name:     "Blue-Eyes White Dragon",
		Type:     protocol.TypeMonster | protocol.TypeNormal,
		ATK:      3000,
		DEF:      2500,
		RoleMask: carddb.RoleBossPayoff,
	}
	blueEyes.Scores[carddb.IdxBossPayoff] = 0.70

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			codeCooclock: cooclock,
			codeCalledBy: calledBy,
			codeMaxxC:    maxxC,
			codeBlueEyes: blueEyes,
		},
		MonsterEffectMap: map[uint32]MonsterEffectMask{
			codeCalledBy: EffGYDisruption | EffNegateMonster,
		},
	}

	// 1. Opponent Turn 1 Draw Phase with 0 monsters/traps: Cooclock must NOT be shotgunned.
	stDP := state.NewBoardState()
	stDP.Turn = 1
	stDP.TurnPlayer = 0 // opponent
	stDP.Phase = protocol.PhaseDraw
	prCooclock := &protocol.SelectChainPrompt{
		PlayerID: 1,
		Chains: []protocol.ChainItem{
			{Code: codeCooclock, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationHand)}},
		},
	}
	scCooclock := ScorePromptAction(prCooclock, encodeInt32Resp(0), stDP, lookup)
	scPass := ScorePromptAction(prCooclock, encodeInt32Resp(-1), stDP, lookup)
	if scCooclock >= scPass {
		t.Fatalf("expected Cooclock (%.2f) to be held below Pass (%.2f) in empty Turn 1 Draw Phase", scCooclock, scPass)
	}

	// 2. Opponent chains Maxx "C" (now in opp GY alongside a 3000-ATK Blue-Eyes):
	// Called by the Grave MUST chain (>15) AND target Maxx "C" over Blue-Eyes!
	stChain := state.NewBoardState()
	stChain.Turn = 1
	stChain.TurnPlayer = 0
	stChain.Phase = protocol.PhaseMain1
	stChain.Players[1].Grave = []state.CardInstance{
		{Code: codeBlueEyes, Type: protocol.TypeMonster | protocol.TypeNormal, Attack: 3000},
		{Code: codeMaxxC, Type: protocol.TypeMonster | protocol.TypeEffect, Attack: 500},
	}
	stChain.CurrentChain = []state.ChainLink{
		{Code: codeMaxxC, Controller: 1, Location: uint8(protocol.LocationHand)},
	}
	prCalledBy := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains: []protocol.ChainItem{
			{Code: codeCalledBy, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand)}},
		},
	}
	scChainCB := ScorePromptAction(prCalledBy, encodeInt32Resp(0), stChain, lookup)
	if scChainCB < 15.0 {
		t.Fatalf("expected Called by the Grave to urgently chain to Maxx \"C\" (>=15.0), got %.2f", scChainCB)
	}

	// Now Called by the Grave resolves at Chain Link 2: SelectCard in opponent's GY.
	stChain.CurrentChain = append(stChain.CurrentChain, state.ChainLink{
		Code: codeCalledBy, Controller: 0, Location: uint8(protocol.LocationSZone),
	})
	stChain.ResolvingChainIndex = 2
	stChain.LastSelectHint[0] = protocol.HintMsgRemove
	selGY := &protocol.SelectCardPrompt{
		PlayerID: 0,
		Min:      1,
		Max:      1,
		Cards: []protocol.SelectCardItem{
			{Code: codeBlueEyes, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationGrave), Sequence: 0}},
			{Code: codeMaxxC, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationGrave), Sequence: 1}},
		},
	}
	scTargetBE := ScorePromptAction(selGY, protocol.EncodeCardListResponse([]uint32{0}), stChain, lookup)
	scTargetMaxx := ScorePromptAction(selGY, protocol.EncodeCardListResponse([]uint32{1}), stChain, lookup)
	if scTargetMaxx <= scTargetBE+15.0 {
		t.Fatalf("expected Called by the Grave to snipe active chain link Maxx \"C\" (%.2f) far ahead of inactive Blue-Eyes (%.2f)", scTargetMaxx, scTargetBE)
	}
}

func TestLoadCardLookupWithZeroByteSiblingCDBAndTurn1ShadowSetFilter(t *testing.T) {
	realIndex := filepath.Join("..", "..", "data", "card_index.db")
	realCDB := filepath.Join("..", "..", "data", "cards.cdb")
	if _, err := os.Stat(realIndex); err != nil {
		t.Skipf("skipping CDB fallback test (no local card_index.db): %v", err)
	}
	if _, err := os.Stat(realCDB); err != nil {
		t.Skipf("skipping CDB fallback test (no local cards.cdb): %v", err)
	}

	tmpDir := t.TempDir()
	// Copy card_index.db into tmpDir alongside a 0-byte placeholder cards.cdb (reproducing EDOProMod config/).
	rawIdx, err := os.ReadFile(realIndex)
	if err != nil {
		t.Fatalf("read card_index.db: %v", err)
	}
	tmpIdx := filepath.Join(tmpDir, "card_index.db")
	if err := os.WriteFile(tmpIdx, rawIdx, 0o644); err != nil {
		t.Fatalf("write temp card_index.db: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "cards.cdb"), nil, 0o644); err != nil {
		t.Fatalf("write 0-byte cards.cdb: %v", err)
	}

	lookup, err := LoadCardLookupWithCDB(tmpIdx, realCDB)
	if err != nil {
		t.Fatalf("LoadCardLookupWithCDB: %v", err)
	}
	// Verify card strings loaded from fallbackCDBPath despite the 0-byte sibling cards.cdb.
	nonEmptyStrings := 0
	for _, cd := range lookup.Cards {
		if cd != nil && (cd.Strings[0] != "" || cd.Strings[1] != "") {
			nonEmptyStrings++
			if nonEmptyStrings >= 10 {
				break
			}
		}
	}
	if nonEmptyStrings < 10 {
		t.Fatalf("expected LoadCardLookupWithCDB to populate card Strings despite 0-byte sibling cards.cdb, got %d cards with strings", nonEmptyStrings)
	}

	// Verify filterShadowSummonLockResponses blocks phantom Turn-1 activations of freshly set normal Traps
	// while preserving traps that explicitly say they can be activated the turn they were set (Holeutea 74577599).
	st := state.NewBoardState()
	st.SelfPlayer = 0
	st.Turn = 1
	st.LiveTurn = 1
	st.Players[0].SZone[0] = &state.CardInstance{Code: 10045474, Position: protocol.PosFaceDown}
	st.Players[0].SZone[1] = &state.CardInstance{Code: 74577599, Position: protocol.PosFaceDown}

	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		Activatables: []protocol.ActivatableCard{
			{Code: 10045474, Controller: 0, Location: uint8(protocol.LocationSZone), Sequence: 0},
			{Code: 74577599, Controller: 0, Location: uint8(protocol.LocationSZone), Sequence: 1},
		},
		CanEP: true,
	}
	resps := [][]byte{
		protocol.EncodeCmdResponse(5, 0),
		protocol.EncodeCmdResponse(5, 1),
		protocol.EncodeCmdResponse(7, 0),
	}
	filtered := filterShadowSummonLockResponses(idle, resps, st, lookup)
	if len(filtered) != 2 {
		t.Fatalf("expected freshly set Imperm blocked and Holeutea + EP kept (2 resps), got %d", len(filtered))
	}
}

func TestScoreBoardPrefersSetEngineTrapOverStrandedTrapInHand(t *testing.T) {
	const codeWelcomeLabrynth = 5380979
	welcome := &carddb.CardRecord{
		ID:       codeWelcomeLabrynth,
		Name:     "Welcome Labrynth",
		Type:     protocol.TypeTrap,
		RoleMask: carddb.RoleStarter | carddb.RoleExtender,
		Desc:     "Special Summon 1 \"Labrynth\" monster from your Deck.",
	}
	welcome.Scores[carddb.IdxStarter] = 0.90
	welcome.Scores[carddb.IdxExtender] = 0.75

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			codeWelcomeLabrynth: welcome,
		},
	}

	stInHand := state.NewBoardState()
	stInHand.Turn = 1
	stInHand.Players[0].LP = 8000
	stInHand.Players[1].LP = 8000
	stInHand.Players[0].Hand = []state.CardInstance{{Code: codeWelcomeLabrynth, Public: true}}

	stSetField := stInHand.Clone()
	stSetField.Players[0].Hand = nil
	stSetField.Players[0].SZone[0] = &state.CardInstance{Code: codeWelcomeLabrynth, Position: protocol.PosFaceDown}

	scHand := ScoreBoard(stInHand, 0, lookup)
	scSet := ScoreBoard(stSetField, 0, lookup)
	if scSet <= scHand+1.0 {
		t.Fatalf("expected Welcome Labrynth Set on field (%.2f) to evaluate higher than stranded in hand (%.2f)", scSet, scHand)
	}
}

func TestNeverNormalSummonAshOnEmptyBoardAndSearchMoYeOverIris(t *testing.T) {
	const (
		codeAsh  = 14558127
		codeMoYe = 20001443
		codeIris = 62849088
	)
	ash := &carddb.CardRecord{
		ID:       codeAsh,
		Name:     "Ash Blossom & Joyous Spring",
		Type:     protocol.TypeMonster | protocol.TypeTuner | protocol.TypeEffect,
		Level:    3,
		ATK:      0,
		DEF:      1800,
		RoleMask: carddb.RoleHandTrap | carddb.RoleNegate,
	}
	ash.Scores[carddb.IdxHandTrap] = 0.95
	ash.Scores[carddb.IdxNegate] = 0.95

	moYe := &carddb.CardRecord{
		ID:       codeMoYe,
		Name:     "Swordsoul of Mo Ye",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		Level:    4,
		ATK:      1700,
		DEF:      1800,
		RoleMask: carddb.RoleStarter,
	}
	moYe.Scores[carddb.IdxStarter] = 0.90

	iris := &carddb.CardRecord{
		ID:       codeIris,
		Name:     "The Iris Swordsoul",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		Level:    8,
		ATK:      2500,
		DEF:      2500,
		RoleMask: carddb.RoleBossPayoff | carddb.RoleDrawPower | carddb.RoleQuickDisruption,
		Desc:     "During the Main Phase, if a monster, whose effects are negated, is on the field (Quick Effect): You can Special Summon this card from your hand.",
	}
	iris.Scores[carddb.IdxBossPayoff] = 0.90
	iris.Scores[carddb.IdxDrawPower] = 0.90
	iris.Scores[carddb.IdxQuickDisruption] = 0.85

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			codeAsh:  ash,
			codeMoYe: moYe,
			codeIris: iris,
		},
	}

	// 1. ScoreBoard must strongly prefer keeping Ash Blossom in hand over stranding it face-up on MZone.
	stHand := state.NewBoardState()
	stHand.Turn = 1
	stHand.Players[0].LP = 8000
	stHand.Players[1].LP = 8000
	stHand.Players[0].Hand = []state.CardInstance{{Code: codeAsh, Public: true}}

	stField := stHand.Clone()
	stField.Players[0].Hand = nil
	stField.Players[0].MZone[0] = &state.CardInstance{Code: codeAsh, Attack: 0, Defense: 1800, Position: protocol.PosFaceUpAttack, Public: true}
	if ScoreBoard(stHand, 0, lookup) <= ScoreBoard(stField, 0, lookup)+3.0 {
		t.Fatalf("expected Ash Blossom in hand (%.2f) to far outscore Ash Blossom stranded on MZone (%.2f)",
			ScoreBoard(stHand, 0, lookup), ScoreBoard(stField, 0, lookup))
	}

	// 2. LegalResponsesForSearch must prune Normal Summoning Ash Blossom onto an empty Turn-1 board.
	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID:   0,
		Summonable: []protocol.IdleCard{{Code: codeAsh, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
		CanEP:      true,
	}
	resps, err := LegalResponsesForSearch(idle, stHand, lookup)
	if err != nil || len(resps) != 1 {
		t.Fatalf("expected LegalResponsesForSearch to prune empty-board Turn-1 Ash Normal Summon leaving only End Phase, got %d resps", len(resps))
	}

	// 3. Swordsoul Emergence (HintMsgAToHand) with Normal Summon still available must search Mo Ye over The Iris Swordsoul.
	stSearch := state.NewBoardState()
	stSearch.Turn = 1
	stSearch.LastSelectHint[0] = protocol.HintMsgAToHand
	searchPr := &protocol.SelectCardPrompt{
		PlayerID: 0,
		Min:      1,
		Max:      1,
		Cards: []protocol.SelectCardItem{
			{Code: codeIris, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationDeck), Sequence: 0}},
			{Code: codeMoYe, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationDeck), Sequence: 1}},
		},
	}
	scIris := ScorePromptAction(searchPr, protocol.EncodeCardListResponse([]uint32{0}), stSearch, lookup)
	scMoYe := ScorePromptAction(searchPr, protocol.EncodeCardListResponse([]uint32{1}), stSearch, lookup)
	if scMoYe <= scIris+4.0 {
		t.Fatalf("expected Emergence search to pick playable starter Mo Ye (%.2f) far ahead of situational Level-8 Iris (%.2f)", scMoYe, scIris)
	}
}

func TestSelectOptionPrefersAddToHandOverEffectNegatedSpecialSummon(t *testing.T) {
	const (
		codeCircle = 51684157
		codeMoYe   = 20001443
		codeIris   = 62849088
	)
	circle := &carddb.CardRecord{
		ID:       codeCircle,
		Name:     "Heavenly Dragon Circle",
		Type:     protocol.TypeSpell | protocol.TypeQuickPlay,
		RoleMask: carddb.RoleStarter | carddb.RoleExtender,
		Desc:     "Tribute 1 Wyrm monster; add 1 Wyrm monster from your Deck to your hand, or if you Tributed a non-Effect Monster to activate this card, you can Special Summon it instead, but negate its effects.",
		Strings: [16]string{
			0: "Add to your hand, or Special Summon, 1 Wyrm monster from your Deck",
			2: "Select the card to add to your hand or Special Summon",
			3: "Special Summon it",
		},
	}
	moYe := &carddb.CardRecord{
		ID:       codeMoYe,
		Name:     "Swordsoul of Mo Ye",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		Level:    4,
		ATK:      1700,
		DEF:      1800,
		RoleMask: carddb.RoleStarter,
	}
	moYe.Scores[carddb.IdxStarter] = 0.90

	iris := &carddb.CardRecord{
		ID:       codeIris,
		Name:     "The Iris Swordsoul",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		Level:    8,
		ATK:      2500,
		DEF:      2500,
		RoleMask: carddb.RoleBossPayoff | carddb.RoleDrawPower,
		Desc:     "During the Main Phase, if a monster, whose effects are negated, is on the field (Quick Effect): You can Special Summon this card from your hand.",
	}
	iris.Scores[carddb.IdxBossPayoff] = 0.90
	iris.Scores[carddb.IdxDrawPower] = 0.90

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			codeCircle: circle,
			codeMoYe:   moYe,
			codeIris:   iris,
		},
		MonsterEffectMap: map[uint32]MonsterEffectMask{
			codeCircle: EffSearchTutor,
		},
	}

	st := state.NewBoardState()
	st.Turn = 1
	st.LiveTurn = 1
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.CurrentChain = []state.ChainLink{{Code: codeCircle, Controller: 0, Location: uint8(protocol.LocationSZone)}}
	st.ResolvingChainIndex = 1

	// 1. Custom hint aux.Stringid(51684157, 2) ("Select the card to add to your hand or Special Summon")
	// must still apply searchHandPlayabilityDelta and pick Mo Ye over Iris.
	customHint := (uint64(codeCircle) << 20) | 2
	st.LastSelectHint[0] = customHint
	selDeck := &protocol.SelectCardPrompt{
		PlayerID: 0,
		Min:      1,
		Max:      1,
		Cards: []protocol.SelectCardItem{
			{Code: codeIris, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationDeck), Sequence: 0}},
			{Code: codeMoYe, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationDeck), Sequence: 1}},
		},
	}
	if ScorePromptAction(selDeck, protocol.EncodeCardListResponse([]uint32{1}), st, lookup) <=
		ScorePromptAction(selDeck, protocol.EncodeCardListResponse([]uint32{0}), st, lookup)+4.0 {
		t.Fatalf("expected Heavenly Dragon Circle custom-hint deck search to prefer Mo Ye over Iris")
	}

	// 2. When Normal Summon has NOT been used yet, SelectOption must prefer "Add to hand" (573)
	// over "Special Summon it" ((51684157<<20)|3) because Special Summoning negates Mo Ye's effects!
	optSS := (uint64(codeCircle) << 20) | 3
	optPr := &protocol.SelectOptionPrompt{
		PlayerID: 0,
		Options:  []uint64{573, optSS},
	}
	scAdd := ScorePromptAction(optPr, encodeInt32Resp(0), st, lookup)
	scNegSS := ScorePromptAction(optPr, encodeInt32Resp(1), st, lookup)
	if scAdd <= scNegSS+2.0 {
		t.Fatalf("before Normal Summon, expected Add to hand (%.2f) to beat effect-negated Special Summon (%.2f)", scAdd, scNegSS)
	}

	// 3. Once Normal Summon HAS already been used this turn, Special Summoning a body onto the field is preferred again.
	st.NormalSummonedThisTurn[0] = true
	scAddAfterNS := ScorePromptAction(optPr, encodeInt32Resp(0), st, lookup)
	scSSAfterNS := ScorePromptAction(optPr, encodeInt32Resp(1), st, lookup)
	if scSSAfterNS <= scAddAfterNS {
		t.Fatalf("after Normal Summon used, expected Special Summon (%.2f) to beat Add to hand (%.2f)", scSSAfterNS, scAddAfterNS)
	}
}

func TestChixiaoOutscoresDragiteAndPreservesEMZAndAttackPosition(t *testing.T) {
	const (
		codeDragite    = 9464441
		codeChixiao    = 69248256
		codeBlackout   = 14821890
		codeMoYe       = 20001443
		codeFinalSigma = 42632209
	)
	dragite := &carddb.CardRecord{
		ID:        codeDragite,
		Name:      "Adamancipator Risen - Dragite",
		Type:      protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
		ATK:       3000,
		DEF:       2200,
		Attribute: protocol.AttributeWater,
		Desc:      "During your Main Phase: You can excavate the top 5 cards of your Deck, and if you do, you can return cards your opponent controls to the hand, up to the number of excavated Rock monsters. When your opponent activates a Spell/Trap Card or effect, while a WATER monster is in your GY (Quick Effect): You can negate the activation, and if you do, destroy it.",
		Strings:   [16]string{0: "Excate", 1: "Negate the activation"},
		Scores:    [carddb.NumRoles]float64{carddb.IdxNegate: 1.0, carddb.IdxOmniNegate: 0.9, carddb.IdxQuickDisruption: 0.8, carddb.IdxBossPayoff: 0.85},
	}
	chixiao := &carddb.CardRecord{
		ID:        codeChixiao,
		Name:      "Swordsoul Grandmaster - Chixiao",
		Type:      protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
		ATK:       2800,
		DEF:       1000,
		Attribute: protocol.AttributeLight,
		Desc:      "If this card is Synchro Summoned: You can add to your hand or banish 1 \"Swordsoul\" card from your Deck. (Quick Effect): You can banish 1 \"Swordsoul\" card or 1 Wyrm monster from your hand or GY, then target 1 other Effect Monster on the field; negate its effects until the end of this turn.",
		Strings:   [16]string{0: "Add to your hand or banish 1 \"Swordsoul\" card from your Deck", 1: "Negate the effects of 1 other Effect Monster"},
		Scores:    [carddb.NumRoles]float64{carddb.IdxStarter: 0.65, carddb.IdxNegate: 0.85, carddb.IdxQuickDisruption: 0.8, carddb.IdxBossPayoff: 0.85},
	}
	blackout := &carddb.CardRecord{
		ID:       codeBlackout,
		Name:     "Swordsoul Blackout",
		Type:     protocol.TypeTrap,
		RoleMask: carddb.RoleQuickDisruption,
		Desc:     "Target 1 Wyrm monster you control and 2 cards your opponent controls; destroy them.",
		Scores:   [carddb.NumRoles]float64{carddb.IdxQuickDisruption: 0.8},
	}
	moYe := &carddb.CardRecord{
		ID:        codeMoYe,
		Name:      "Swordsoul of Mo Ye",
		Type:      protocol.TypeMonster | protocol.TypeEffect,
		Attribute: protocol.AttributeWater,
	}
	finalSigma := &carddb.CardRecord{
		ID:   codeFinalSigma,
		Name: "Geomathmech Final Sigma",
		Type: protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
		ATK:  3000,
		DEF:  0,
		Desc: "Unaffected by card effects, except \"Mathmech\" cards, while in the Extra Monster Zone.",
	}
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			codeDragite:    dragite,
			codeChixiao:    chixiao,
			codeBlackout:   blackout,
			codeMoYe:       moYe,
			codeFinalSigma: finalSigma,
		},
		MonsterEffectMap: map[uint32]MonsterEffectMask{
			codeChixiao: EffSearchTutor | EffNegateMonster,
			codeDragite: EffNegateSpellTrap,
		},
	}

	// 0. SelectIdleCmd Special Summon prior on Turn 1 must rank unactivated Chixiao above Dragite.
	stIdle := state.NewBoardState()
	stIdle.Turn = 1
	stIdle.TurnPlayer = 0
	stIdle.Phase = protocol.PhaseMain1
	idleSynchro := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		SpSummonable: []protocol.IdleCard{
			{Code: codeDragite, Controller: 0, Location: uint8(protocol.LocationExtra), Sequence: 0},
			{Code: codeChixiao, Controller: 0, Location: uint8(protocol.LocationExtra), Sequence: 1},
		},
		CanEP: true,
	}
	if ScorePromptAction(idleSynchro, protocol.EncodeCmdResponse(1, 1), stIdle, lookup) <=
		ScorePromptAction(idleSynchro, protocol.EncodeCmdResponse(1, 0), stIdle, lookup) {
		t.Fatalf("expected unactivated Chixiao Special Summon prior to beat Dragite")
	}

	// 1. Even with WATER (Mo Ye) in GY, Chixiao + Set Swordsoul Blackout must evaluate strictly higher than Dragite alone.
	stDragite := state.NewBoardState()
	stDragite.Turn = 1
	stDragite.Players[0].LP = 8000
	stDragite.Players[1].LP = 8000
	stDragite.Players[0].Grave = []state.CardInstance{{Code: codeMoYe, Attribute: protocol.AttributeWater, Public: true}}
	stDragite.Players[0].MZone[0] = &state.CardInstance{Code: codeDragite, Attack: 3000, Defense: 2200, Position: protocol.PosFaceUpDefense, Public: true}

	stChixiao := state.NewBoardState()
	stChixiao.Turn = 1
	stChixiao.Players[0].LP = 8000
	stChixiao.Players[1].LP = 8000
	stChixiao.Players[0].Grave = []state.CardInstance{{Code: codeMoYe, Attribute: protocol.AttributeWater, Public: true}}
	stChixiao.Players[0].MZone[0] = &state.CardInstance{Code: codeChixiao, Attack: 2800, Defense: 1000, Position: protocol.PosFaceUpAttack, Public: true}
	stChixiao.Players[0].SZone[0] = &state.CardInstance{Code: codeBlackout, Position: protocol.PosFaceDown}

	if ScoreBoard(stChixiao, 0, lookup) <= ScoreBoard(stDragite, 0, lookup)+1.5 {
		t.Fatalf("expected Chixiao + Set Blackout (%.2f) to evaluate higher than Dragite alone (%.2f)",
			ScoreBoard(stChixiao, 0, lookup), ScoreBoard(stDragite, 0, lookup))
	}

	// 2. Chixiao (2800 ATK / 1000 DEF) must prefer Face-Up Attack on Turn 1 instead of vulnerable 1000 DEF.
	posPr := &protocol.SelectPositionPrompt{PlayerID: 0, Code: codeChixiao}
	atkResp := encodeInt32Resp(int32(protocol.PosFaceUpAttack))
	defResp := encodeInt32Resp(int32(protocol.PosFaceUpDefense))
	if ScorePromptAction(posPr, atkResp, stChixiao, lookup) <= ScorePromptAction(posPr, defResp, stChixiao, lookup) {
		t.Fatalf("expected 2800/1000 Chixiao to prefer Attack Position over vulnerable 1000 DEF on Turn 1")
	}

	// 3. Chixiao's monster negate must not be activated in Main Phase when opponent controls 0 monsters (even if opp has Set backrow).
	stOppBackrowOnly := stChixiao.Clone()
	stOppBackrowOnly.Players[1].SZone[0] = &state.CardInstance{Position: protocol.PosFaceDown}
	idleSelfNeg := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		Activatables: []protocol.ActivatableCard{
			{Code: codeChixiao, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0, Desc: (uint64(codeChixiao) << 20) | 1},
		},
		CanEP: true,
	}
	if ScorePromptAction(idleSelfNeg, protocol.EncodeCmdResponse(5, 0), stOppBackrowOnly, lookup) >=
		ScorePromptAction(idleSelfNeg, protocol.EncodeCmdResponse(7, 0), stOppBackrowOnly, lookup) {
		t.Fatalf("expected Chixiao monster negate into 0 opponent monsters to score below End Phase")
	}

	// 4. SelectPlace keeps EMZ open when placing Chixiao, while placing Geomathmech Final Sigma into EMZ!
	placePr := &protocol.SelectPlacePrompt{Type: protocol.MsgSelectPlace, PlayerID: 0, Count: 1}
	stPlace := state.NewBoardState()
	stPlace.LastHintCardCode = codeChixiao
	mmz0 := protocol.EncodePlaceResponse([]protocol.ZoneSelection{{Player: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}})
	emz5 := protocol.EncodePlaceResponse([]protocol.ZoneSelection{{Player: 0, Location: uint8(protocol.LocationMZone), Sequence: 5}})
	if ScorePromptAction(placePr, mmz0, stPlace, lookup) <= ScorePromptAction(placePr, emz5, stPlace, lookup) {
		t.Fatalf("expected Chixiao to prefer clean MMZ over cluttering EMZ")
	}
	stPlace.LastHintCardCode = codeFinalSigma
	if ScorePromptAction(placePr, emz5, stPlace, lookup) <= ScorePromptAction(placePr, mmz0, stPlace, lookup)+4.0 {
		t.Fatalf("expected Geomathmech Final Sigma to strongly prefer EMZ")
	}
}

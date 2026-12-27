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

func TestTurnTreeCacheHitDecayAndInvalidation(t *testing.T) {
	cache := NewTurnTreeCache()

	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.SelfPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[0].Hand = []state.CardInstance{{Code: fixMalissDormouse}, {Code: fixImperm}}
	st.Players[1].Hand = []state.CardInstance{{Code: 0}, {Code: 0}}

	idle := &protocol.SelectIdleCmdPrompt{PlayerID: 0, CanEP: true}

	// Build a fake root -> chosen ("idle:0:a") -> grandchild ("idle:5:b", "idle:9:stale").
	grandValid := &mctsNode{
		key:         "idle:5:b",
		visits:      12,
		availVisits: 12,
		sumVal:      60.0,
		normVisits:  12,
		sumNormVal:  6.0,
	}
	grandStale := &mctsNode{
		key:         "idle:9:stale",
		visits:      10,
		availVisits: 10,
		sumVal:      99.0,
		normVisits:  10,
		sumNormVal:  9.0,
	}
	chosenChild := &mctsNode{
		key:               "idle:0:a",
		visits:            22,
		expectedStateHash: st.StateHash(),
		promptType:        protocol.MsgSelectIdleCmd,
		children: map[string]*mctsNode{
			"idle:5:b":     grandValid,
			"idle:9:stale": grandStale,
		},
	}
	prevRoot := &mctsNode{
		key:      "root",
		children: map[string]*mctsNode{"idle:0:a": chosenChild},
	}

	cache.Store(prevRoot, "idle:0:a", st, idle, 0)

	// 1. Valid same-turn hit: only legal edge "idle:5:b" is promoted (never stale "idle:9:stale"),
	// with 0.75 decay (12 * 0.75 = 9) because opponent has unknown hand cards.
	newRoot := &mctsNode{key: "root", children: make(map[string]*mctsNode)}
	legalEdges := []legalEdge{
		{key: "idle:5:b", rootResp: protocol.EncodeCmdResponse(5, 0), rawPrior: 4.0},
	}
	if ok := cache.LookupAndPromote(newRoot, st, idle, legalEdges, 0); !ok {
		t.Fatalf("expected TurnTreeCache hit on matching state")
	}
	if _, leaked := newRoot.children["idle:9:stale"]; leaked {
		t.Fatalf("illegal/stale child key must NEVER be promoted into newRoot")
	}
	prom := newRoot.children["idle:5:b"]
	if prom == nil || prom.visits != 9 {
		t.Fatalf("expected decayed visits=9 (12*0.75), got %+v", prom)
	}

	// 2. Opponent chain link immediately invalidates cache.
	stChain := st.Clone()
	stChain.CurrentChain = []state.ChainLink{{Code: fixAshBlossom, Controller: 1}}
	root2 := &mctsNode{key: "root", children: make(map[string]*mctsNode)}
	if ok := cache.LookupAndPromote(root2, stChain, idle, legalEdges, 0); ok {
		t.Fatalf("expected TurnTreeCache invalidation on opponent chain link")
	}
	if len(root2.children) != 0 {
		t.Fatalf("expected zero promoted children after opponent chain invalidation")
	}

	// 3. New turn immediately invalidates cache.
	cache.Store(prevRoot, "idle:0:a", st, idle, 0)
	stNextTurn := st.Clone()
	stNextTurn.Turn = 2
	root3 := &mctsNode{key: "root", children: make(map[string]*mctsNode)}
	if ok := cache.LookupAndPromote(root3, stNextTurn, idle, legalEdges, 0); ok {
		t.Fatalf("expected TurnTreeCache invalidation on new turn")
	}

	hits, misses, inv := cache.Stats()
	if hits != 1 || misses != 2 || inv != 2 {
		t.Fatalf("unexpected cache stats: hits=%d misses=%d invalidations=%d", hits, misses, inv)
	}
}

func TestRolloutMacroCollapseSafetyAndSpeed(t *testing.T) {
	lookup := loadTestLookup(t)

	// 1. Forced SelectCard (len == Min, !Cancelable) collapses immediately.
	sc := &protocol.SelectCardPrompt{
		PlayerID:   0,
		Cancelable: false,
		Min:        2,
		Max:        2,
		Cards:      []protocol.SelectCardItem{{Code: fixMalissDormouse}, {Code: fixMalissWhiteRabbit}},
	}
	resp, ok := tryMacroCollapsePrompt(sc, nil, lookup)
	if !ok || len(resp) == 0 {
		t.Fatalf("expected forced SelectCard to collapse")
	}

	// 2. Cancelable SelectCard does NOT collapse.
	scCancel := &protocol.SelectCardPrompt{
		PlayerID:   0,
		Cancelable: true,
		Min:        1,
		Max:        1,
		Cards:      []protocol.SelectCardItem{{Code: fixMalissDormouse}},
	}
	if _, ok := tryMacroCollapsePrompt(scCancel, nil, lookup); ok {
		t.Fatalf("cancelable SelectCard must not macro-collapse")
	}

	// 3. SelectPosition with Baronne (3000 ATK / 2400 DEF) chooses FaceUpAttack deterministically.
	sp := &protocol.SelectPositionPrompt{
		PlayerID:  0,
		Code:      fixBaronne,
		Positions: uint8(protocol.PosFaceUpAttack | protocol.PosFaceUpDefense),
	}
	posResp, ok := tryMacroCollapsePrompt(sp, nil, lookup)
	if !ok || len(posResp) != 4 || posResp[0] != byte(protocol.PosFaceUpAttack) {
		t.Fatalf("expected Baronne SelectPosition to collapse to FaceUpAttack, got ok=%v resp=%v", ok, posResp)
	}

	// 4. SelectPlace with Link monster on board must NOT collapse (Link arrow geometry matters).
	stLink := state.NewBoardState()
	stLink.Players[0].MZone[5] = &state.CardInstance{Code: fixLinguriboh, Position: protocol.PosFaceUpAttack, Public: true}
	place := &protocol.SelectPlacePrompt{
		Type:     protocol.MsgSelectPlace,
		PlayerID: 0,
		Count:    1,
		Flag:     ^uint32(0x1f), // Main MZone 0..4 open
	}
	if _, ok := tryMacroCollapsePrompt(place, stLink, lookup); ok {
		t.Fatalf("SelectPlace must not collapse when a Link monster is on field")
	}

	// 5. SelectPlace with no Link monsters on field collapses to a valid Main MZone.
	stPlain := state.NewBoardState()
	pResp, ok := tryMacroCollapsePrompt(place, stPlain, lookup)
	if !ok || len(pResp) != 3 || pResp[1] != uint8(protocol.LocationMZone) {
		t.Fatalf("expected plain Main MZone SelectPlace to collapse, got ok=%v resp=%v", ok, pResp)
	}
}

func TestPhase3MacroCollapseSimThroughput(t *testing.T) {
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
	st.Players[0].Hand = []state.CardInstance{{Code: fixImperm}, {Code: fixMalissWhiteRabbit}, {Code: fixMalissMarchHare}}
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
		SelfMainDeck:  []uint32{fixMalissWhiteRabbit, fixMalissMarchHare, fixMalissDormouse, fixImperm, fixAshBlossom},
		SelfExtraDeck: []uint32{fixLinguriboh},
	}

	eng := NewEngine(pool, lookup, Config{
		ThinkBudget: 200 * time.Millisecond,
		MaxWorkers:  2,
		Seed:        777,
	})
	res, err := eng.ChooseAction(context.Background(), st, idle, nil, nil, liveCtx)
	if err != nil {
		t.Fatalf("ChooseAction: %v", err)
	}
	if res.Simulations <= 0 {
		t.Fatalf("expected >0 simulations with macro-collapse enabled, got %d", res.Simulations)
	}
	t.Logf("Phase 3 macro-collapse enabled: sims=%d depth=%d elapsed=%s", res.Simulations, res.MaxDepth, res.Elapsed.Round(time.Millisecond))
}

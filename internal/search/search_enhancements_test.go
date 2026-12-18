package search

import (
	"math/rand"
	"sync"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestProgressiveWideningCapsExpansionThenWidens(t *testing.T) {
	treeMu := &sync.Mutex{}
	root := &mctsNode{
		key:      "root",
		children: make(map[string]*mctsNode),
		player:   0,
	}
	edges := []legalEdge{
		{key: "a", execResp: protocol.EncodeCmdResponse(5, 0), rawPrior: 10, prob: 0.40},
		{key: "b", execResp: protocol.EncodeCmdResponse(5, 1), rawPrior: 8, prob: 0.25},
		{key: "c", execResp: protocol.EncodeCmdResponse(5, 2), rawPrior: 6, prob: 0.20},
		{key: "d", execResp: protocol.EncodeCmdResponse(5, 3), rawPrior: 2, prob: 0.10},
		{key: "e", execResp: protocol.EncodeCmdResponse(5, 4), rawPrior: 1, prob: 0.05},
	}

	selCtx := childSelectionContext{
		promptType: protocol.MsgSelectIdleCmd,
		stateHash:  0x1234,
		pwConst:    2.5,
		pwExp:      0.5,
	}

	// First 3 selections at root (visits=0..2) should expand top-3 prior edges (min root cap = 3).
	for i, want := range []string{"a", "b", "c"} {
		ch, chosen, expanded, ok := selectOrExpandChild(treeMu, root, 0, edges, 0, 1.414, selCtx)
		if !ok || !expanded || chosen.key != want {
			t.Fatalf("step %d: expected expand %q, got key=%q expanded=%v ok=%v", i, want, chosen.key, expanded, ok)
		}
		ch.inFlight--
		ch.visits++
		ch.sumVal += 10
		root.visits++
	}

	// At root.visits=3, floor(2.5 * sqrt(4)) = 5 -> should now widen and expand "d".
	ch, chosen, expanded, ok := selectOrExpandChild(treeMu, root, 0, edges, 0, 1.414, selCtx)
	if !ok || !expanded || chosen.key != "d" {
		t.Fatalf("expected widening to expand 'd' at root.visits=3, got key=%q expanded=%v ok=%v", chosen.key, expanded, ok)
	}
	ch.inFlight--

	// Internal node with low visits (0) should cap at min internal cap = 2 before selecting.
	internal := &mctsNode{
		parent:   root,
		key:      "internal",
		children: make(map[string]*mctsNode),
		player:   0,
	}
	for i, want := range []string{"a", "b"} {
		cNode, cEdge, exp, ok := selectOrExpandChild(treeMu, internal, 0, edges, 0, 1.414, selCtx)
		if !ok || !exp || cEdge.key != want {
			t.Fatalf("internal step %d: expected expand %q, got key=%q expanded=%v ok=%v", i, want, cEdge.key, exp, ok)
		}
		cNode.inFlight--
		cNode.visits++
		cNode.sumVal += 5
		internal.visits++
	}
	// At internal.visits=2, floor(2.5 * sqrt(3)) = 4, wait—use tighter pwConst=1.0 to verify capping.
	tightNode := &mctsNode{
		parent:   root,
		key:      "tight",
		children: make(map[string]*mctsNode),
		player:   0,
	}
	tightCtx := selCtx
	tightCtx.pwConst = 1.0
	tightCtx.pwExp = 0.5
	for _, want := range []string{"a", "b"} {
		cNode, cEdge, exp, ok := selectOrExpandChild(treeMu, tightNode, 0, edges, 0, 1.414, tightCtx)
		if !ok || !exp || cEdge.key != want {
			t.Fatalf("tight expand %q failed: key=%q expanded=%v ok=%v", want, cEdge.key, exp, ok)
		}
		cNode.inFlight--
		cNode.visits++
		cNode.sumVal += 5
		tightNode.visits++
	}
	// At visits=2, floor(1.0 * sqrt(3)) = 1 -> clamped to 2, so 3rd call must NOT expand "c".
	cNode, _, exp, ok := selectOrExpandChild(treeMu, tightNode, 0, edges, 0, 1.414, tightCtx)
	if !ok || exp {
		t.Fatalf("expected progressive widening to select existing child instead of expanding, got expanded=%v ok=%v", exp, ok)
	}
	cNode.inFlight--
}

func TestNSTSequenceBoostsComboContinuation(t *testing.T) {
	eng := NewEngine(nil, nil, Config{})
	eng.ensureTurnMemory(1)

	// Record winning 3-card combo line A -> B -> C and losing line A -> B -> D.
	for i := 0; i < 4; i++ {
		eng.recordNSTSequenceForTurn(1, []string{"moveA", "moveB", "moveC"}, 40.0)
		eng.recordNSTSequenceForTurn(1, []string{"moveA", "moveB", "moveD"}, -40.0)
	}

	scoreC := eng.nstMean("moveA", "moveB", "moveC")
	scoreD := eng.nstMean("moveA", "moveB", "moveD")
	if scoreC <= 0.5 || scoreD >= -0.5 || scoreC <= scoreD {
		t.Fatalf("expected NST to strongly favor winning 3-gram moveC (%.3f) over moveD (%.3f)", scoreC, scoreD)
	}

	// Verify rollout sampling picks the NST-favored continuation when raw priors tie.
	prompt := &protocol.SelectOptionPrompt{PlayerID: 0, Options: []uint64{100, 200}}
	resps := [][]byte{protocol.EncodeI32Response(0), protocol.EncodeI32Response(1)}
	key0 := canonicalActionKey(prompt, resps[0])
	key1 := canonicalActionKey(prompt, resps[1])
	for i := 0; i < 5; i++ {
		eng.recordNSTSequenceForTurn(1, []string{"setup", key1}, 60.0)
		eng.recordNSTSequenceForTurn(1, []string{"setup", key0}, -60.0)
	}

	wins1 := 0
	rng := rand.New(rand.NewSource(42))
	for i := 0; i < 50; i++ {
		pick := sampleTopKRolloutResponseWithNST(prompt, resps, state.NewBoardState(), nil, rng, func(k string) float64 {
			return eng.nstMean("", "setup", k)
		})
		if canonicalActionKey(prompt, pick) == key1 {
			wins1++
		}
	}
	if wins1 < 35 {
		t.Fatalf("expected NST-boosted rollout to pick %q most of the time, got %d/50", key1, wins1)
	}
}

func TestTranspositionTableSharesValueAcrossActionOrders(t *testing.T) {
	treeMu := &sync.Mutex{}
	tt := newSearchTT()

	// Suppose another branch (Spell B -> Spell A) reached stateHash=0xCAFE and found
	// action "follow_good" scored +60 across 8 visits while "follow_bad" scored -60.
	const sharedHash uint64 = 0xCAFE
	for i := 0; i < 8; i++ {
		tt.record(sharedHash, 0, protocol.MsgSelectIdleCmd, "follow_good", 60.0)
		tt.record(sharedHash, 0, protocol.MsgSelectIdleCmd, "follow_bad", -60.0)
	}

	// Now a different branch (Spell A -> Spell B) reaches the same stateHash with 1 visit each.
	node := &mctsNode{
		key:    "branch2",
		player: 0,
		children: map[string]*mctsNode{
			"follow_bad":  {key: "follow_bad", player: 0, visits: 1, availVisits: 2, sumVal: 0, prior: 0.5},
			"follow_good": {key: "follow_good", player: 0, visits: 1, availVisits: 2, sumVal: 0, prior: 0.5},
		},
	}
	edges := []legalEdge{
		{key: "follow_bad", execResp: protocol.EncodeCmdResponse(5, 0), rawPrior: 5, prob: 0.5},
		{key: "follow_good", execResp: protocol.EncodeCmdResponse(5, 1), rawPrior: 5, prob: 0.5},
	}

	ch, chosen, expanded, ok := selectOrExpandChild(treeMu, node, 0, edges, 0, 0.1, childSelectionContext{
		promptType: protocol.MsgSelectIdleCmd,
		stateHash:  sharedHash,
		ttLookup:   tt.lookup,
	})
	if !ok || expanded || chosen.key != "follow_good" {
		t.Fatalf("expected transposition table to guide selection to 'follow_good', got key=%q expanded=%v ok=%v", chosen.key, expanded, ok)
	}
	ch.inFlight--
}

func TestBeamSearchSeedingAndPhaseFilter(t *testing.T) {
	if !isIdlePhaseTransition(protocol.EncodeCmdResponse(6, 0)) {
		t.Fatalf("expected cmdType 6 (ToBP) to be detected as phase transition")
	}
	if !isIdlePhaseTransition(protocol.EncodeCmdResponse(7, 0)) {
		t.Fatalf("expected cmdType 7 (ToEP) to be detected as phase transition")
	}
	if isIdlePhaseTransition(protocol.EncodeCmdResponse(5, 0)) {
		t.Fatalf("expected cmdType 5 (Activate) NOT to be detected as phase transition")
	}

	eng := NewEngine(nil, nil, Config{})
	eng.ensureTurnMemory(1)
	root := &mctsNode{
		key:      "root",
		children: make(map[string]*mctsNode),
		player:   0,
	}
	tt := newSearchTT()
	rootEdges := []legalEdge{
		{key: "starterA", rootResp: protocol.EncodeCmdResponse(5, 0), rawPrior: 8, prob: 0.5},
		{key: "starterB", rootResp: protocol.EncodeCmdResponse(5, 1), rawPrior: 6, prob: 0.5},
	}
	lines := []beamLine{
		{
			rootKey:    "starterA",
			actionKeys: []string{"starterA", "extendB", "bossC"},
			steps: []beamStepRecord{
				{stateHash: 0x1111, promptType: protocol.MsgSelectIdleCmd, actionKey: "starterA"},
				{stateHash: 0x2222, promptType: protocol.MsgSelectIdleCmd, actionKey: "extendB"},
			},
			score: 75.0,
		},
		{
			rootKey:    "starterB",
			actionKeys: []string{"starterB", "passD"},
			steps: []beamStepRecord{
				{stateHash: 0x1111, promptType: protocol.MsgSelectIdleCmd, actionKey: "starterB"},
			},
			score: 15.0,
		},
	}

	eng.seedISMCTSFromBeamLines(root, rootEdges, 0, 1, tt, lines)

	chA := root.children["starterA"]
	if chA == nil || chA.visits != 2 || chA.sumVal != 150.0 {
		t.Fatalf("expected starterA seeded with 2 visits and sumVal=150, got %+v", chA)
	}
	chB := root.children["starterB"]
	if chB == nil || chB.visits != 1 || chB.sumVal != 15.0 {
		t.Fatalf("expected starterB seeded with 1 visit and sumVal=15, got %+v", chB)
	}
	if tv, tsum := tt.lookup(0x2222, 0, protocol.MsgSelectIdleCmd, "extendB"); tv != 1 || tsum != 75.0 {
		t.Fatalf("expected TT seeded for extendB, got visits=%d sum=%.1f", tv, tsum)
	}
	if nst := eng.nstMean("starterA", "extendB", "bossC"); nst <= 0 {
		t.Fatalf("expected NST seeded positively for combo continuation, got %.3f", nst)
	}
}

func TestMidChainDoubleNegatePreventionAndDisruptionEconomy(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			1001: {ID: 1001, Name: "OppStarter", Type: protocol.TypeMonster | protocol.TypeEffect, RoleMask: carddb.RoleStarter, Scores: [carddb.NumRoles]float64{carddb.IdxStarter: 0.9}},
			2001: {ID: 2001, Name: "FieldOPTNegate", Type: protocol.TypeMonster | protocol.TypeEffect, RoleMask: carddb.RoleNegate, Scores: [carddb.NumRoles]float64{carddb.IdxNegate: 0.9}},
			2002: {ID: 2002, Name: "HandOmniNegate", Type: protocol.TypeMonster | protocol.TypeEffect, RoleMask: carddb.RoleOmniNegate | carddb.RoleHandTrap, Scores: [carddb.NumRoles]float64{carddb.IdxOmniNegate: 0.9, carddb.IdxHandTrap: 0.9}},
		},
	}

	// 1. Disruption economy: prefer on-field non-omni negate over single-use hand omni-negate.
	st := state.NewBoardState()
	st.Turn = 2
	st.TurnPlayer = 1
	st.SelfPlayer = 0
	st.CurrentChain = []state.ChainLink{{Code: 1001, Controller: 1}}
	pr := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains: []protocol.ChainItem{
			{Code: 2001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}},
			{Code: 2002, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
		},
	}
	fieldScore := ScorePromptAction(pr, protocol.EncodeI32Response(0), st, lookup)
	handScore := ScorePromptAction(pr, protocol.EncodeI32Response(1), st, lookup)
	if fieldScore <= handScore {
		t.Fatalf("expected on-field narrow negate (%.2f) to beat hand omni-negate (%.2f)", fieldScore, handScore)
	}

	// 2. Double-negate prevention: if our negate is already in CurrentChain and opponent chains a non-negate,
	// do not waste a second negate (score should be below Pass = 2.0).
	st2 := state.NewBoardState()
	st2.Turn = 2
	st2.TurnPlayer = 1
	st2.SelfPlayer = 0
	st2.CurrentChain = []state.ChainLink{
		{Code: 1001, Controller: 1},
		{Code: 2001, Controller: 0},
		{Code: 1001, Controller: 1},
	}
	secondNegate := ScorePromptAction(pr, protocol.EncodeI32Response(1), st2, lookup)
	passScore := ScorePromptAction(pr, protocol.EncodeI32Response(-1), st2, lookup)
	if secondNegate >= passScore {
		t.Fatalf("expected second negate (%.2f) to be penalized below Pass (%.2f) when our negate is already in chain", secondNegate, passScore)
	}
}

func TestISMCTSEarlyStopDominantVsClose(t *testing.T) {
	edges := []legalEdge{
		{key: "best", rawPrior: 8},
		{key: "alt", rawPrior: 5},
	}
	dominantRoot := &mctsNode{
		children: map[string]*mctsNode{
			"best": {key: "best", visits: 22, sumVal: 22 * 40.0},
			"alt":  {key: "alt", visits: 6, sumVal: 6 * 15.0},
		},
	}
	if !canEarlyStopSearchLocked(dominantRoot, edges, 28) {
		t.Fatalf("expected early stop when top move has 78.6%% visits and +25 mean margin")
	}

	closeRoot := &mctsNode{
		children: map[string]*mctsNode{
			"best": {key: "best", visits: 15, sumVal: 15 * 22.0},
			"alt":  {key: "alt", visits: 13, sumVal: 13 * 20.0},
		},
	}
	if canEarlyStopSearchLocked(closeRoot, edges, 28) {
		t.Fatalf("expected NO early stop on close decision")
	}
}

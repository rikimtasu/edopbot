package search

import (
	"encoding/binary"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestPVCarriesSubPromptDecisionsAndAbortsOnOpponentInterrupt(t *testing.T) {
	st := state.NewBoardState()
	st.Turn = 1
	st.SelfPlayer = 0
	st.Phase = protocol.PhaseMain1

	// Build a mock ISMCTS tree:
	// root (IdleCmd) -> idleChild (IdleCmd: activate starter) -> subChild (SelectCard: pick target 2002) -> nextIdle (IdleCmd: summon 2002)
	root := &mctsNode{player: 0, visits: 10, children: make(map[string]*mctsNode)}
	idleChild := &mctsNode{
		parent:            root,
		player:            0,
		key:               "idle:5:1001:2:0:0",
		actionPromptType:  protocol.MsgSelectIdleCmd,
		expectedStateHash: st.StateHash(),
		visits:            8,
		sumVal:            40,
		children:          make(map[string]*mctsNode),
	}
	subChild := &mctsNode{
		parent:           idleChild,
		player:           0,
		key:              "card:2002@0:1:0",
		actionPromptType: protocol.MsgSelectCard,
		visits:           6,
		sumVal:           32,
		children:         make(map[string]*mctsNode),
	}
	nextIdle := &mctsNode{
		parent:            subChild,
		player:            0,
		key:               "idle:0:2002:2:0:0",
		actionPromptType:  protocol.MsgSelectIdleCmd,
		expectedStateHash: st.StateHash(),
		visits:            4,
		sumVal:            24,
		children:          make(map[string]*mctsNode),
	}
	subChild.children[nextIdle.key] = nextIdle
	idleChild.children[subChild.key] = subChild
	root.children[idleChild.key] = idleChild

	plan := extractPrincipalVariation(root, 0, 10)
	if len(plan) != 3 {
		t.Fatalf("expected 3 PV steps (idle -> selectCard -> idle), got %d: %+v", len(plan), plan)
	}
	if plan[1].promptType != protocol.MsgSelectCard || plan[1].actionKey != "card:2002@0:1:0" {
		t.Fatalf("expected step 1 to be SelectCard PV step, got %+v", plan[1])
	}

	eng := NewEngine(nil, nil, Config{})
	eng.setActivePlan(plan[1:], 1, 0)

	// Immediately following SelectCardPrompt with our own link on chain should consume the PV sub-prompt!
	st.CurrentChain = []state.ChainLink{{Code: 1001, Controller: 0}}
	selPrompt := &protocol.SelectCardPrompt{
		PlayerID: 0,
		Min:      1,
		Max:      1,
		Cards: []protocol.SelectCardItem{
			{Code: 2001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationDeck)}},
			{Code: 2002, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationDeck)}},
		},
	}
	edges := []legalEdge{
		{key: "card:2001@0:1:0", rootResp: []byte{1, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0}},
		{key: "card:2002@0:1:0", rootResp: []byte{1, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0}},
	}
	chosen, step, ok := eng.plannedAction(st, selPrompt, edges)
	if !ok || chosen.key != "card:2002@0:1:0" || step.promptType != protocol.MsgSelectCard {
		t.Fatalf("expected planned SelectCard target 2002, got ok=%v edge=%+v step=%+v", ok, chosen, step)
	}

	// If opponent chains an interruption, the remaining plan must be cleared immediately!
	eng.setActivePlan(plan[1:], 1, 0)
	st.CurrentChain = []state.ChainLink{
		{Code: 1001, Controller: 0},
		{Code: 14558127, Controller: 1},
	}
	if _, _, ok := eng.plannedAction(st, selPrompt, edges); ok {
		t.Fatal("expected opponent chain link to invalidate active PV plan")
	}
}

func TestComboBookMinimalStarterSubsetMatching(t *testing.T) {
	// Legacy 5-card entry where only 25661743 and 97556336 are actually played from hand (loc=2).
	book := &ComboBook{
		Version: 1,
		Lines: []ComboLine{
			{
				RequiredCards: []uint32{25661743, 42141493, 84192580, 85976588, 97556336},
				Actions: []string{
					"idle:5:25661743:2:0:26908287827968",
					"idle:0:97556336:2:0:0",
					"idle:1:44508094:64:0:0",
				},
				EndboardScore: 40.5,
				Hits:          1,
			},
		},
	}

	// Real hand has the 2 starters (25661743, 97556336) plus 3 completely different handtraps!
	st := state.NewBoardState()
	st.Turn = 1
	st.Phase = protocol.PhaseMain1
	st.Players[0].Hand = []state.CardInstance{
		{Code: 25661743},
		{Code: 97556336},
		{Code: 14558127},
		{Code: 10045474},
		{Code: 24224830},
	}
	bonus := book.LookupActionBonus(st, 0, 1, nil, "idle:5:25661743:2:0:26908287827968")
	if bonus <= 0 {
		t.Fatalf("expected positive combo book bonus when holding the 2 played starters, got %.2f", bonus)
	}

	// Missing one of the 2 played starters should return 0.
	stMiss := state.NewBoardState()
	stMiss.Turn = 1
	stMiss.Phase = protocol.PhaseMain1
	stMiss.Players[0].Hand = []state.CardInstance{{Code: 25661743}, {Code: 14558127}}
	if b := book.LookupActionBonus(stMiss, 0, 1, nil, "idle:5:25661743:2:0:26908287827968"); b != 0 {
		t.Fatalf("expected 0 bonus when a played starter is missing, got %.2f", b)
	}
}

func TestFilterShadowBlocksDuplicateNormalSummonAndSpentHOPTChain(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			1001: {ID: 1001, Name: "Starter A", Desc: "You can only use this effect of \"Starter A\" once per turn."},
			1002: {ID: 1002, Name: "Starter B", Desc: "Effect monster."},
		},
	}
	st := state.NewBoardState()
	st.SelfPlayer = 0
	st.Turn = 1
	st.NormalSummonedThisTurn[0] = true
	effKey := (uint64(1001) << 32) | uint64(16016)
	st.ActivatedEffectsThisTurn[effKey] = 1

	// 1. Duplicate Normal Summon (cmdType 0) & Monster Set (cmdType 3) are filtered out in shadow IdleCmd.
	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID:   0,
		Summonable: []protocol.IdleCard{{Code: 1002}},
		MSetable:   []protocol.IdleCard{{Code: 1002}},
		CanEP:      true,
	}
	rSum := make([]byte, 4)
	binary.LittleEndian.PutUint32(rSum, 0)
	rMSet := make([]byte, 4)
	binary.LittleEndian.PutUint32(rMSet, 3)
	rEP := make([]byte, 4)
	binary.LittleEndian.PutUint32(rEP, 7)

	gotIdle := filterShadowSummonLockResponses(idle, [][]byte{rSum, rMSet, rEP}, st, lookup)
	if len(gotIdle) != 1 || binary.LittleEndian.Uint32(gotIdle[0]) != 7 {
		t.Fatalf("expected duplicate Normal Summon & MSet blocked when NormalSummonedThisTurn=true, got %d responses", len(gotIdle))
	}

	// With Time-Tearing Morganite (99890852) active, second Normal Summon IS allowed!
	st.ActivatedThisTurn[99890852] = 1
	gotMorganite := filterShadowSummonLockResponses(idle, [][]byte{rSum, rEP}, st, lookup)
	if len(gotMorganite) != 2 {
		t.Fatalf("expected extra Normal Summon allowed with Morganite active, got %d responses", len(gotMorganite))
	}

	// 2. Spent HOPT effect on SelectChainPrompt is filtered out in shadow rollouts!
	chainPrompt := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains:   []protocol.ChainItem{{Code: 1001, Desc: 16016}},
	}
	rAct := protocol.EncodeI32Response(0)
	rPass := protocol.EncodeI32Response(-1)
	gotChain := filterShadowSummonLockResponses(chainPrompt, [][]byte{rAct, rPass}, st, lookup)
	if len(gotChain) != 1 || int32(binary.LittleEndian.Uint32(gotChain[0])) != -1 {
		t.Fatalf("expected spent HOPT chain activation filtered to pass (-1), got %v", gotChain)
	}

	// 3. Spent HOPT effect on SelectEffectYNPrompt is forced to decline (0)!
	eyn := &protocol.SelectEffectYNPrompt{
		PlayerID: 0,
		Code:     1001,
		Desc:     16016,
	}
	gotEYN := filterShadowSummonLockResponses(eyn, [][]byte{protocol.EncodeI32Response(1), protocol.EncodeI32Response(0)}, st, lookup)
	if len(gotEYN) != 1 || binary.LittleEndian.Uint32(gotEYN[0]) != 0 {
		t.Fatalf("expected spent HOPT SelectEffectYN filtered to decline (0), got %v", gotEYN)
	}
}

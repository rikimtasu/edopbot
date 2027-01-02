package search

import (
	"bytes"
	"testing"

	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestResolutionSecondSample(t *testing.T) {
	edges := []legalEdge{{rootResp: []byte{1}}, {rootResp: []byte{2}}, {rootResp: []byte{3}}}
	for _, tc := range []struct {
		second [2]float64
		want   byte
	}{{[2]float64{10, 2}, 1}, {[2]float64{4, 8}, 3}, {[2]float64{8, 5}, 1}} {
		result, ok := chooseResolution(edges, []float64{4, 6, 8}, func(i int) ([2]float64, bool) {
			if i != 2 {
				t.Fatal("wrong finalist")
			}
			return tc.second, true
		})
		if !ok || result.Response[0] != tc.want || result.Simulations != 5 || result.Candidates[0].Visits != 2 || result.Candidates[1].Visits != 1 || result.Candidates[2].Visits != 2 {
			t.Fatalf("%+v", result)
		}
	}
	if _, ok := chooseResolution(edges, []float64{4, 6, 8}, func(int) ([2]float64, bool) { return [2]float64{1, 0}, false }); ok {
		t.Fatal("scored incomplete pair")
	}
	if result, ok := chooseResolution(edges, []float64{4, 4.5, 3}, nil); !ok || result.Simulations != 3 || result.Response[0] != 1 {
		t.Fatal("ignored close-call prior")
	}
}

func TestPayoffTargetsOnlyResolvingOffers(t *testing.T) {
	first := protocol.EncodeCardListResponse([]uint32{0})
	second := protocol.EncodeCardListResponse([]uint32{1})
	for _, me := range []uint8{0, 1} {
		st := state.NewBoardState()
		st.SelfPlayer = me
		st.CurrentChain = []state.ChainLink{{Code: 26236560, Controller: me}, {Code: 42, Controller: 1 - me}}
		st.ResolvingChainIndex = 1
		st.LastSelectHint[me] = protocol.HintMsgSpSummon
		p := &protocol.SelectCardPrompt{PlayerID: me, Min: 1, Max: 1, Cards: []protocol.SelectCardItem{
			{Code: 31588572, Loc: protocol.LocInfo{Controller: me, Location: uint8(protocol.LocationHand)}},
			{Code: sharvara, Loc: protocol.LocInfo{Controller: me, Location: uint8(protocol.LocationDeck)}},
		}}
		if got := payoffResponse(st, p, first); !bytes.Equal(got, second) {
			t.Fatalf("seat %d did not preserve hand", me)
		}
		st.CurrentChain[0].Code = 42
		p.Cards[1].Code = p.Cards[0].Code
		if got := payoffResponse(st, p, first); !bytes.Equal(got, second) {
			t.Fatal("missed identical deck copy")
		}
		for _, r := range [][]byte{nil, protocol.EncodeI32Response(-1), protocol.EncodeCardListResponse([]uint32{0, 1}), protocol.EncodeCardListResponse([]uint32{3})} {
			if got := payoffResponse(st, p, r); !bytes.Equal(got, r) {
				t.Fatal("invalid response changed")
			}
		}
		st.LastSelectHint[me] = protocol.HintMsgDiscard
		if got := payoffResponse(st, p, first); !bytes.Equal(got, first) {
			t.Fatal("redirected a cost")
		}
		st.CurrentChain[0].Code = 60394026
		st.LastSelectHint[me] = 0
		p.Cards[0].Code, p.Cards[1].Code = 7511613, detonator
		for i := range p.Cards {
			p.Cards[i].Loc.Location = uint8(protocol.LocationMZone)
		}
		if got := payoffResponse(st, p, first); !bytes.Equal(got, second) {
			t.Fatal("missed Detonator material")
		}
		st.CurrentChain[0].Negated = true
		if got := payoffResponse(st, p, first); !bytes.Equal(got, first) {
			t.Fatal("used negated effect")
		}
		st.CurrentChain[0].Negated = false
		p.Cards[1].Loc.Controller = 1 - me
		if got := payoffResponse(st, p, first); !bytes.Equal(got, first) {
			t.Fatal("used opposing target")
		}
	}
}

func TestPayoffPriorAndSummonLock(t *testing.T) {
	st := state.NewBoardState()
	st.Phase = protocol.PhaseMain1
	p := &protocol.SelectIdleCmdPrompt{SpSummonable: []protocol.IdleCard{{Code: 71607202, Location: uint8(protocol.LocationExtra)}, {Code: typhon, Location: uint8(protocol.LocationExtra)}}}
	first, second := protocol.EncodeCmdResponse(1, 0), protocol.EncodeCmdResponse(1, 1)
	check := func(want []byte) {
		t.Helper()
		if got := payoffResponse(st, p, first); !bytes.Equal(got, want) {
			t.Fatalf("got %v, expected %v", got, want)
		}
	}
	check(first)
	st.Players[1].MZone[0] = &state.CardInstance{Position: protocol.PosFaceUpDefense}
	check(second)
	st.LingeringDrawActive[1] = 1
	check(first)
	st.LingeringDrawActive[1] = 0
	p.Summonable = []protocol.IdleCard{{Code: 1}}
	check(first)
	p.Summonable = nil
	p.Activatables = []protocol.ActivatableCard{{Code: infinityDragon, Location: uint8(protocol.LocationMZone)}}
	check(first)
	st.Players[1].MZone[0].Position = protocol.PosFaceUpAttack
	activate := protocol.EncodeCmdResponse(5, 0)
	check(activate)
	// A live offer filtered out by search is never reintroduced.
	e := NewEngine(nil, nil, Config{})
	for _, edge := range e.buildPromptEdgesFromResps(p, [][]byte{first, second}, st, 2) {
		if bytes.Equal(edge.execResp, activate) {
			t.Fatal("fabricated an edge")
		}
	}
	if got := payoffResponse(st, p, protocol.EncodeCmdResponse(7, 0)); !bytes.Equal(got, protocol.EncodeCmdResponse(7, 0)) {
		t.Fatal("overrode end phase")
	}
}

func TestPayoffRyzealOffers(t *testing.T) {
	for _, me := range []uint8{0, 1} {
		st := state.NewBoardState()
		st.Turn = 1
		st.TurnPlayer = me
		st.SelfPlayer = me
		st.Phase = protocol.PhaseMain1
		ice := protocol.IdleCard{Controller: me, Code: iceRyzeal, Location: uint8(protocol.LocationHand)}
		pr := &protocol.SelectIdleCmdPrompt{PlayerID: me, Summonable: []protocol.IdleCard{{}, ice}, SpSummonable: []protocol.IdleCard{ice}}
		sp := protocol.EncodeCmdResponse(1, 0)
		if got := payoffResponse(st, pr, sp); !bytes.Equal(got, protocol.EncodeCmdResponse(0, 1)) {
			t.Fatal("missed Ice normal summon")
		}
		st.LingeringDrawActive[1-me] = 1
		if got := payoffResponse(st, pr, sp); !bytes.Equal(got, sp) {
			t.Fatal("extended through draw lock")
		}
		st.LingeringDrawActive[1-me] = 0
		pr.Summonable = nil
		if got := payoffResponse(st, pr, sp); !bytes.Equal(got, sp) {
			t.Fatal("invented summon")
		}
		pr.SpSummonable = []protocol.IdleCard{{Controller: me, Location: uint8(protocol.LocationExtra), Code: alembertian}, {Controller: me, Location: uint8(protocol.LocationExtra), Code: detonator}}
		if got := payoffResponse(st, pr, sp); !bytes.Equal(got, protocol.EncodeCmdResponse(1, 1)) {
			t.Fatal("missed Detonator")
		}
		st.LastSelectHint[me] = protocol.HintMsgSpSummon
		st.CurrentChain = []state.ChainLink{{Code: iceRyzeal, Controller: me}}
		st.ResolvingChainIndex = 1
		loc := protocol.LocInfo{Controller: me, Location: uint8(protocol.LocationDeck)}
		p := &protocol.SelectCardPrompt{PlayerID: me, Min: 1, Max: 1, Cards: []protocol.SelectCardItem{{Code: 84433129, Loc: loc}, {Code: swordRyzeal, Loc: loc}}}
		old := protocol.EncodeCardListResponse([]uint32{0})
		if got := payoffResponse(st, p, old); !bytes.Equal(got, protocol.EncodeCardListResponse([]uint32{1})) {
			t.Fatal("missed Sword target")
		}
		st.ActivatedThisTurn[swordRyzeal] = 1
		if got := payoffResponse(st, p, old); !bytes.Equal(got, old) {
			t.Fatal("Sword already used")
		}
	}
}

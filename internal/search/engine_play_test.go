package search

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func testMainPhase(seat uint8) *state.BoardState {
	st := state.NewBoardState()
	st.SelfPlayer, st.TurnPlayer, st.Turn, st.Phase = seat, seat, 1, protocol.PhaseMain1
	st.Players[0].LP, st.Players[1].LP = 8000, 8000
	return st
}

func TestExosisterProtectsReturniaAndUsesStella(t *testing.T) {
	lookup := loadTestLookup(t)
	for _, me := range []uint8{0, 1} {
		st := testMainPhase(me)
		ps := &st.Players[me]
		ps.MZone[0] = &state.CardInstance{Code: mikailis, Position: protocol.PosFaceUpAttack}
		ps.Hand = []state.CardInstance{{Code: stella}, {Code: irene}, {Code: returnia}}
		if !sisterOnly(ps) {
			t.Fatal("expected live Returnia")
		}
		pr := &protocol.SelectIdleCmdPrompt{PlayerID: me, CanEP: true}
		for _, code := range []uint32{irene, stella} {
			c := protocol.IdleCard{Code: code, Controller: me, Location: uint8(protocol.LocationHand)}
			pr.Summonable = append(pr.Summonable, c)
			pr.MSetable = append(pr.MSetable, c)
		}
		legal, err := LegalResponsesForSearch(pr, st, lookup)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range legal {
			if r[0] == 3 {
				t.Fatal("a monster set would disable Returnia")
			}
		}
		if got := enginePlay(pr, st, legal, lookup); !bytes.Equal(got, protocol.EncodeCmdResponse(0, 1)) {
			t.Fatalf("didn't preserve Stella + Irene: %v", got)
		}
		st.LingeringDrawActive[1-me] = 1
		if enginePlay(pr, st, legal, lookup) != nil {
			t.Fatal("forced a combo through a draw penalty")
		}
		ps.MZone[1] = &state.CardInstance{Code: irene, Position: protocol.PosFaceDownDefense}
		if sisterOnly(ps) {
			t.Fatal("face-down monster left Returnia live")
		}
	}
}

func TestResponseFollowsTheActivatingMonster(t *testing.T) {
	lookup := loadTestLookup(t)
	st := testMainPhase(1)
	st.CurrentChain = []state.ChainLink{{Code: stella, Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 2}}
	st.SelfPlayer = 0
	st.Players[1].MZone[0] = &state.CardInstance{Code: magnifica, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[1].MZone[2] = &state.CardInstance{Code: stella, Position: protocol.PosFaceUpAttack, Public: true}
	pr := &protocol.SelectChainPrompt{Chains: []protocol.ChainItem{{Code: imperm}}}
	st.RecordPromptAction(pr, protocol.EncodeI32Response(0))
	if st.Clone().PendingEffect != imperm {
		t.Fatal("lost activation before target prompt")
	}
	target := func(seq uint32) float64 {
		return scoreSelectItemDelta(protocol.SelectCardItem{Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: seq}}, 0, 1, protocol.HintMsgTarget, st, lookup)
	}
	if target(2) <= target(0) {
		t.Fatal("ignored the activating monster")
	}
	st.PendingEffect = 0
	st.CurrentChain = append(st.CurrentChain, state.ChainLink{Code: imperm, Controller: 0})
	if target(2) <= target(0) {
		t.Fatal("our own announced activation obscured the monster being negated")
	}
	st.CurrentChain[0].Negated = true
	if target(2) >= 55 {
		t.Fatal("tried to negate a spent link")
	}
	st.ApplyMsg(protocol.RawMsg{Type: protocol.MsgChainEnd})
	if st.PendingEffect != 0 {
		t.Fatal("leaked previous effect")
	}
}

func TestCrossoutRequiresAnAvailableMatchingCard(t *testing.T) {
	lookup := loadTestLookup(t)
	st := testMainPhase(0)
	st.CurrentChain = []state.ChainLink{{Code: ashBlossom, Controller: 1}}
	pr := &protocol.SelectChainPrompt{Chains: []protocol.ChainItem{{Code: crossout}}}
	st.Players[0].Hand = []state.CardInstance{{Code: ashBlossom}}
	live := &LiveContext{SelfMainDeck: []uint32{ashBlossom, imperm}}
	choices := func() [][]byte {
		legal, _ := LegalResponsesForSearch(pr, st, lookup)
		return crossoutResponse(st, pr, live, lookup, legal)
	}
	if got := choices(); len(got) != 1 || !bytes.Equal(got[0], protocol.EncodeI32Response(-1)) {
		t.Fatalf("spent Crossout without a deck copy: %v", got)
	}
	live.SelfMainDeck = append(live.SelfMainDeck, ashBlossom)
	if len(choices()) != 2 {
		t.Fatal("blocked live Crossout")
	}
	st.RecordPromptAction(pr, protocol.EncodeI32Response(0))
	announce := &protocol.AnnounceCardPrompt{Opcodes: []uint64{uint64(protocol.TypeMonster), protocol.OpcodeIsType}}
	legal, err := LegalResponsesForSearch(announce, st, lookup)
	if err != nil || len(legal) != 1 || !bytes.Equal(legal[0], protocol.EncodeI32Response(ashBlossom)) {
		t.Fatalf("announcement %v %v", legal, err)
	}
	st.PendingEffect = 0
	st.CurrentChain = append(st.CurrentChain, state.ChainLink{Code: crossout, Controller: 0})
	legal, err = LegalResponsesForSearch(announce, st, lookup)
	if err != nil || len(legal) != 1 || !bytes.Equal(legal[0], protocol.EncodeI32Response(ashBlossom)) {
		t.Fatal("lost declaration after the core announced Crossout")
	}
	announce.Opcodes = []uint64{uint64(imperm), protocol.OpcodeIsCode}
	legal, err = LegalResponsesForSearch(announce, st, lookup)
	if err != nil || len(legal) != 1 || !bytes.Equal(legal[0], protocol.EncodeI32Response(imperm)) {
		t.Fatalf("ignored legality: %v %v", legal, err)
	}
}

func TestResponseTimingPreservesRemoval(t *testing.T) {
	st := testMainPhase(1)
	st.SelfPlayer = 0
	st.Players[1].MZone[0] = &state.CardInstance{Code: stella, Position: protocol.PosFaceUpAttack}
	check := func(code uint32, active bool) {
		t.Helper()
		v, ok := responseTiming(st, 0, protocol.ChainItem{Code: code}, nil)
		if !ok || (v > 3) != active {
			t.Fatalf("code %d expected play=%t got %v", code, active, v)
		}
	}
	check(magnifica, true)
	st.CurrentChain = []state.ChainLink{{Controller: 0, Code: magnifica}}
	check(returnia, false)
	check(24068492, false)
	st.Players[1].LP = 500
	check(24068492, true)
	st.CurrentChain = []state.ChainLink{{Controller: 0, Code: 24068492}}
	check(29843091, true)
}

func TestMaterialKeysAndReplayInvalidation(t *testing.T) {
	st := testMainPhase(1)
	e := NewEngine(nil, nil, Config{})
	idle := &protocol.SelectIdleCmdPrompt{PlayerID: 1, SpSummonable: []protocol.IdleCard{{Code: mikailis, Controller: 1, Location: uint8(protocol.LocationExtra)}}}
	e.noteResolution(st, idle, protocol.EncodeCmdResponse(1, 0))
	if !e.resolution.valid(st, 1) {
		t.Fatal("lost material window")
	}
	st.OpponentInterruptionCount++
	if e.resolution.valid(st, 1) {
		t.Fatal("continued through an interruption")
	}
	pr := &protocol.SelectUnselectCardPrompt{PlayerID: 1}
	for _, seq := range []uint32{1, 2} {
		pr.SelectCards = append(pr.SelectCards, protocol.SelectCardItem{Code: elis, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: seq}})
	}
	a, b := protocol.EncodeUnselectCardResponse(0), protocol.EncodeUnselectCardResponse(1)
	if resolutionKey(pr, a) == resolutionKey(pr, b) {
		t.Fatal("merged two distinct monsters on the field")
	}
	key := resolutionKey(pr, a)
	pr.PlayerID, pr.SelectCards[0].Loc.Controller = 0, 0
	if resolutionKey(pr, a) != key {
		t.Fatal("choice changed when the acting seat was remapped")
	}
	pr.SelectCards[1].Loc.Controller = 0
	for i := range pr.SelectCards {
		pr.SelectCards[i].Loc.Location = uint8(protocol.LocationDeck)
	}
	if resolutionKey(pr, a) != resolutionKey(pr, b) {
		t.Fatal("separate branches for equivalent deck copies")
	}
}

func TestLiveSearchResolvesOfferedTargets(t *testing.T) {
	lookup := loadTestLookup(t)
	env, err := ocgcore.NewEnv(filepath.Join("..", "..", "data", "cards.cdb"), filepath.Join("..", "..", "third_party", "scripts"))
	if err != nil {
		t.Skip(err)
	}
	defer env.Close()
	pool, err := ocgcore.NewWorkerPool(env, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	for _, me := range []uint8{0, 1} {
		st := testMainPhase(me)
		const rota = 32807846
		st.Players[me].Hand = []state.CardInstance{{Code: rota}}
		st.Players[me].DeckCount = 39
		st.Players[1-me].DeckCount = 40
		live := &LiveContext{SelfMainDeck: []uint32{rota, 91152256, 52077741}}
		for len(live.SelfMainDeck) < 40 {
			live.SelfMainDeck = append(live.SelfMainDeck, 89631139)
		}
		e := NewEngine(pool, lookup, Config{ThinkBudget: 400 * time.Millisecond})
		idle := &protocol.SelectIdleCmdPrompt{PlayerID: me, Activatables: []protocol.ActivatableCard{{Code: rota, Controller: me, Location: uint8(protocol.LocationHand)}}}
		e.noteResolution(st, idle, protocol.EncodeCmdResponse(5, 0))
		e.noteResolution(st, &protocol.SelectPlacePrompt{Type: protocol.MsgSelectPlace, PlayerID: me, Count: 1}, []byte{me, 8, 0})
		pr := &protocol.SelectCardPrompt{PlayerID: me, Min: 1, Max: 1}
		for i, id := range []uint32{91152256, 52077741} {
			pr.Cards = append(pr.Cards, protocol.SelectCardItem{Code: id, Loc: protocol.LocInfo{Controller: me, Location: uint8(protocol.LocationDeck), Sequence: uint32(i)}})
		}
		st.LastSelectHint[me] = protocol.HintMsgAToHand
		res, err := e.ChooseAction(context.Background(), st, pr, nil, nil, live)
		if err != nil || res.Simulations != 2 || len(res.Candidates) != 2 {
			t.Fatalf("no paired target search for seat %d: %+v %v", me, res, err)
		}
		e.noteResolution(st, idle, protocol.EncodeCmdResponse(5, 0))
		e.noteResolution(st, &protocol.SelectPlacePrompt{Type: protocol.MsgSelectPlace, PlayerID: me, Count: 1}, []byte{me, 8, 0})
		planned := protocol.EncodeCardListResponse([]uint32{1})
		e.setActivePlan([]pvStep{{actionKey: canonicalActionKey(pr, planned), promptType: protocol.MsgSelectCard}}, st.Turn, st.OpponentInterruptionCount)
		res, err = e.ChooseAction(t.Context(), st, pr, nil, nil, live)
		if err != nil || res.Simulations != 0 || !bytes.Equal(res.Response, planned) {
			t.Fatalf("seat %d: replaced a valid multi-step plan with a short replay: %+v %v", me, res, err)
		}
	}
}

func TestShadowUsesActingSeatsSummonAndDrawLocks(t *testing.T) {
	live := testMainPhase(1)
	live.NormalSummonedThisTurn[1] = true
	live.LingeringDrawActive[0] = 1
	shadow := testMainPhase(0)
	copyActivatedThisTurn(live, shadow)
	if !shadow.NormalSummonedThisTurn[0] || shadow.NormalSummonedThisTurn[1] || shadow.LingeringDrawActive != [2]uint8{0, 1} {
		t.Fatalf("locks did not follow the acting player: normal=%v draw=%v", shadow.NormalSummonedThisTurn, shadow.LingeringDrawActive)
	}
}

func TestEngineDefersToLiveBoardBreaker(t *testing.T) {
	st := testMainPhase(0)
	st.Turn = 2
	st.Players[1].MZone[0] = &state.CardInstance{Attack: 2200, Position: protocol.PosFaceUpAttack}
	for i := range 2 {
		st.Players[1].SZone[i] = &state.CardInstance{Position: protocol.PosFaceDownDefense}
	}
	pr := &protocol.SelectIdleCmdPrompt{CanEP: true, CanBP: true, Activatables: []protocol.ActivatableCard{
		{Code: lightningStorm, Location: 2}, {Code: featherDuster, Location: 2},
	}}
	lookup := &CardLookup{}
	bot := NewEngine(nil, lookup, Config{})
	for _, tc := range []struct {
		hand     uint32
		cmd, idx uint16
	}{{evenlyMatched, 6, 0}, {raigeki, 5, 1}} {
		st.Players[0].Hand = []state.CardInstance{{Code: tc.hand}, {Code: lightningStorm}, {Code: featherDuster}}
		result, err := bot.ChooseAction(t.Context(), st, pr, nil, nil, &LiveContext{})
		if err != nil || !bytes.Equal(result.Response, protocol.EncodeCmdResponse(tc.cmd, tc.idx)) {
			t.Fatalf("hand %d: %x %v", tc.hand, result.Response, err)
		}
	}
}

func TestEngineTargetsCompleteThePendingPlay(t *testing.T) {
	st := testMainPhase(0)
	st.Players[0].Hand = []state.CardInstance{{Code: stella}}
	for _, tc := range []struct {
		source, wanted, other uint32
		hint                  uint64
	}{
		{pax, martha, elis, protocol.HintMsgAToHand},
		{mikailis, returnia, vadis, protocol.HintMsgAToHand},
		{arianna, bigWelcome, welcomeLab, protocol.HintMsgAToHand},
		{engage, raye, widow, protocol.HintMsgAToHand},
	} {
		st.CurrentChain = []state.ChainLink{{Code: tc.source, Controller: 0}}
		st.ResolvingChainIndex = 1
		value := func(id uint32) float64 {
			score, _ := engineTarget(protocol.SelectCardItem{Code: id, Loc: protocol.LocInfo{Location: uint8(protocol.LocationDeck)}}, tc.hint, st, 0)
			return score
		}
		if value(tc.wanted) <= value(tc.other) {
			t.Errorf("source %d did not prefer %d", tc.source, tc.wanted)
		}
		st.CurrentChain[0].Controller = 1
		if value(tc.wanted) != 0 {
			t.Errorf("opponent effect influenced own deck search for %d", tc.source)
		}
	}
}

func TestResolutionDoesNotReuseUnrelatedWindows(t *testing.T) {
	st := testMainPhase(0)
	e := NewEngine(nil, nil, Config{})
	idle := &protocol.SelectIdleCmdPrompt{Activatables: []protocol.ActivatableCard{{Code: pax, Location: 2}}}
	e.noteResolution(st, idle, protocol.EncodeCmdResponse(5, 0))
	st.CurrentChain = []state.ChainLink{{Code: pax, Negated: true}}
	if e.resolution.valid(st, 0) {
		t.Fatal("replayed a negated starter")
	}
	st.CurrentChain = nil
	st.Phase = protocol.PhaseMain2
	if e.resolution.valid(st, 0) {
		t.Fatal("carried a window across phases")
	}
	e.ResetSearchMemory()
	if e.resolution != nil {
		t.Fatal("stale window after reset")
	}
	pass := protocol.EncodeI32Response(-1)
	a := &protocol.SelectChainPrompt{Chains: []protocol.ChainItem{{Code: stella}}}
	b := &protocol.SelectChainPrompt{Chains: []protocol.ChainItem{{Code: elis}}}
	if resolutionKey(a, pass) == resolutionKey(b, pass) {
		t.Fatal("reused a pass from another trigger")
	}
}

func TestTraceOnlyCollapsesEquivalentCopies(t *testing.T) {
	st := testMainPhase(0)
	pr := &protocol.SelectCardPrompt{Min: 1, Max: 1}
	for _, loc := range []uint8{1, 1, 1, 4, 4} {
		pr.Cards = append(pr.Cards, protocol.SelectCardItem{Code: elis, Loc: protocol.LocInfo{Location: loc, Sequence: uint32(len(pr.Cards))}})
	}
	entry := BuildDecisionTraceEntry(1, st, pr, SearchResult{}, protocol.EncodeCardListResponse([]uint32{2}), loadTestLookup(t), "", false)
	chosen := 0
	for _, option := range entry.TopCandidates {
		if option.Chosen {
			chosen++
		}
	}
	if len(entry.TopCandidates) != 3 || chosen != 1 {
		t.Fatalf("unexpected trace: %+v", entry.TopCandidates)
	}
}

func TestCalledByResolvesMaskedGraveTargets(t *testing.T) {
	lookup := loadTestLookup(t)
	for me := range uint8(2) {
		opp := 1 - me
		st := testMainPhase(me)
		st.Players[opp].Grave = []state.CardInstance{{Code: magnifica}, {Code: veiler}}
		st.CurrentChain = []state.ChainLink{{Code: veiler, Controller: opp, Location: uint8(protocol.LocationHand)}}
		st.PendingEffect = 24224830
		pr := &protocol.SelectCardPrompt{PlayerID: me, Min: 1, Max: 1}
		for i, card := range st.Players[opp].Grave {
			pr.Cards = append(pr.Cards, protocol.SelectCardItem{Code: card.Code, Loc: protocol.LocInfo{Controller: opp, Location: uint8(protocol.LocationGrave), Sequence: uint32(i)}})
		}
		protocol.MaskSelection(pr)
		bot := NewEngine(nil, lookup, Config{})
		result, err := bot.ChooseAction(t.Context(), st, pr, nil, nil, &LiveContext{})
		if err != nil || !bytes.Equal(result.Response, protocol.EncodeCardListResponse([]uint32{1})) {
			t.Fatalf("seat %d: wanted Veiler, got %x: %v", me, result.Response, err)
		}
		entry := BuildDecisionTraceEntry(1, st, pr, result, result.Response, lookup, "", false)
		if len(entry.TopCandidates) != 2 || entry.ChosenKey != "card:"+materialKey(veiler, pr.Cards[1].Loc) || pr.Cards[1].Code != 0 {
			t.Fatalf("seat %d: lost public target identity or mutated prompt: %+v", me, entry.TopCandidates)
		}
	}
}

func TestPublicSelectionLeavesConcealedCardsAnonymous(t *testing.T) {
	st := testMainPhase(0)
	ps := &st.Players[1]
	private := state.CardInstance{Code: mikailis, Position: protocol.PosFaceDownDefense}
	ps.Hand, ps.Extra = []state.CardInstance{private}, []state.CardInstance{private}
	ps.Removed = []state.CardInstance{private, {Code: stella, Position: protocol.PosFaceUpAttack}}
	ps.MZone[0], ps.SZone[0] = &private, &private
	p := &protocol.SelectUnselectCardPrompt{}
	for _, zone := range []uint8{1, 2, 4, 8, 16, 32, 64} {
		p.SelectCards = append(p.SelectCards, protocol.SelectCardItem{Loc: protocol.LocInfo{Controller: 1, Location: zone}})
	}
	p.UnselectCards = []protocol.SelectCardItem{{Loc: protocol.LocInfo{Controller: 1, Location: 32, Sequence: 1}}}
	q := publicSelection(p, st).(*protocol.SelectUnselectCardPrompt)
	for _, card := range q.SelectCards {
		if card.Code != 0 {
			t.Fatalf("identified hidden or missing target: %+v", card)
		}
	}
	if q.UnselectCards[0].Code != stella || p.UnselectCards[0].Code != 0 {
		t.Fatal("face-up banished slot not resolved independently")
	}
}

func TestCalledByWaitsForDeclaredRevivalTarget(t *testing.T) {
	lookup := loadTestLookup(t)
	for _, dialect := range []protocol.ProtocolDialect{protocol.DialectYGOPro, protocol.DialectEDOPro} {
		st := testMainPhase(1)
		st.SelfPlayer = 0
		st.Players[1].Grave = []state.CardInstance{{Code: magnifica}, {Code: stella}}
		st.CurrentChain = []state.ChainLink{{Code: 83764718, Controller: 1}} // Monster Reborn
		called := protocol.ChainItem{Code: 24224830}
		if v, ok := responseTiming(st, 0, called, lookup); !ok || v > 2 {
			t.Fatal("spent Called by on a mention of the graveyard without a matching target")
		}
		body := []byte{1, 1, 16, 1, 1}
		if dialect == protocol.DialectEDOPro {
			body = []byte{1, 0, 0, 0, 1, 16, 1, 0, 0, 0, 1, 0, 0, 0}
		}
		before := st.StateHash()
		st.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgBecomeTarget, Body: body[:len(body)-1]}, dialect)
		if before != st.StateHash() {
			t.Fatal("accepted a partial target frame")
		}
		st.ApplyMsgWithDialect(protocol.RawMsg{Type: protocol.MsgBecomeTarget, Body: body}, dialect)
		if v, ok := responseTiming(st, 0, called, lookup); !ok || v <= 2 || before == st.StateHash() {
			t.Fatalf("%s: ignored declared revival target", dialect)
		}
		clone := st.Clone()
		clone.CurrentChain[0].GraveTargets[0].Code = 0
		if clone.StateHash() == st.StateHash() {
			t.Fatal("shared chain targets across simulation branches")
		}
		st.CurrentChain = append(st.CurrentChain, state.ChainLink{Code: called.Code, Controller: 0})
		pr := &protocol.SelectCardPrompt{Min: 1, Max: 1, Cards: []protocol.SelectCardItem{
			{Loc: protocol.LocInfo{Controller: 1, Location: 16}}, {Loc: protocol.LocInfo{Controller: 1, Location: 16, Sequence: 1}},
		}}
		bot := NewEngine(nil, lookup, Config{})
		result, err := bot.ChooseAction(t.Context(), st, pr, nil, nil, &LiveContext{})
		if err != nil || !bytes.Equal(result.Response, protocol.EncodeCardListResponse([]uint32{1})) {
			t.Fatalf("%s: picked an unrelated monster: %x, %v", dialect, result.Response, err)
		}
		st.CurrentChain = st.CurrentChain[:1]
		st.Players[1].Grave[1].Code = elis
		if v, _ := responseTiming(st, 0, called, lookup); v > 2 {
			t.Fatal("spent Called by on a replaced target")
		}
	}
}

func TestPreserveBattleAndEndPhasePayoffs(t *testing.T) {
	lookup := loadTestLookup(t)
	st := testMainPhase(0)
	st.Turn = 2
	st.Players[0].MZone[5] = &state.CardInstance{Code: hayate, Position: protocol.PosFaceUpAttack, Attack: 1500}
	pr := &protocol.SelectIdleCmdPrompt{CanBP: true, CanEP: true, SpSummonable: []protocol.IdleCard{{Code: kagari, Location: 64}}}
	legal, _ := LegalResponsesForSearch(pr, st, lookup)
	if got := enginePlay(pr, st, legal, lookup); !bytes.Equal(got, protocol.EncodeCmdResponse(6, 0)) {
		t.Fatalf("spent Hayate before battle: %x", got)
	}
	st.Phase, pr.CanBP = protocol.PhaseMain2, false
	st.Players[0].MZone[5].Code = shizuku
	st.SpecialSummonedThisTurn[shizuku] = 1
	st.Players[0].Grave = []state.CardInstance{{Code: drones}}
	if !protectEngineBoard(st, 0, pr.SpSummonable[0], pr, lookup) {
		t.Fatal("lost Shizuku's End Phase search for a token")
	}
	st.Players[0].Grave[0].Code = engage
	if protectEngineBoard(st, 0, pr.SpSummonable[0], pr, lookup) {
		t.Fatal("blocked a live Engage recovery")
	}
	pr.SSetable = []protocol.IdleCard{{Code: widow, Location: 2}}
	set := protocol.EncodeCmdResponse(4, 0)
	if !defensiveSet(pr, st, lookup, set) {
		t.Fatal("left Widow Anchor in hand with clear main zones")
	}
	st.Players[0].SZone[0] = &state.CardInstance{Code: widow}
	if defensiveSet(pr, st, lookup, set) {
		t.Fatal("forced a duplicate set")
	}
	pr.SSetable[0].Code = evenlyMatched
	if defensiveSet(pr, st, lookup, set) {
		t.Fatal("forced an Evenly Matched set")
	}
}

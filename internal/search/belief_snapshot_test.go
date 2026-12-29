package search

import (
	"encoding/binary"
	"math/rand"
	"reflect"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestBeliefTrackerPublicSnapshotAndShadow(t *testing.T) {
	const ash, belle = 14558127, 73642296
	l := &CardLookup{Cards: map[uint32]*carddb.CardRecord{
		1: {ID: 1, Name: "Labrynth", Type: protocol.TypeMonster},
		2: {ID: 2, Type: protocol.TypeTrap},
	}}
	st := state.NewBoardState()
	st.Turn = 1
	p := &st.Players[1]
	p.DeckCount = 32
	p.Hand = []state.CardInstance{{Code: ash, Public: true}, {Code: codeNibiru}, {Code: codeNibiru}, {Code: 94145021}}
	st.OppKnownHand[1] = []uint32{ash, belle}
	p.MZone[0] = &state.CardInstance{Code: 1, Position: protocol.PosFaceUpAttack}
	p.MZone[1] = &state.CardInstance{Code: codeNibiru, Position: protocol.PosFaceDownDefense}
	p.SZone[0] = &state.CardInstance{Code: 10045474, Position: protocol.PosFaceDown}
	p.Grave = []state.CardInstance{{Code: 2}, {Code: 2}}
	p.Removed = []state.CardInstance{{Code: codeNibiru, Position: protocol.PosFaceDown}}
	p.Extra = []state.CardInstance{{Code: 50001, Position: protocol.PosFaceDown}}
	other := st.Clone()
	q := &other.Players[1]
	for i := 1; i < len(q.Hand); i++ {
		q.Hand[i].Code = 87001
	}
	q.MZone[1].Code, q.SZone[0].Code = 87002, 87003
	q.Removed[0].Code, q.Extra[0].Code = 87004, 87005

	e := NewEngine(nil, l, Config{})
	bt := e.BeliefTracker()
	bt.ObserveStateDelta(st, 0, l)
	s := bt.Snapshot(l)
	if s.Deck != 32 || s.Facedown != 2 || s.UnknownHand != 2 || len(s.Revealed) != 4 || s.Revealed[2] != 2 || s.Revealed[ash] != 1 || s.Revealed[belle] != 1 || s.Profile.HeavyTrapThreat < .5 {
		t.Fatalf("incorrect public ledger: %+v", s)
	}
	if len(s.Handtraps) != 7 || bt.Prob(BeliefTagAsh) != 1 || bt.Prob(BeliefTagGhostBelle) != 1 || bt.Weight(codeNibiru) != 1 {
		t.Fatalf("wrong known-hand evidence: %+v", s.Handtraps)
	}
	for i := 1; i < len(s.Handtraps); i++ {
		if s.Handtraps[i-1].Probability < s.Handtraps[i].Probability {
			t.Fatal("unsorted snapshot")
		}
	}
	bt2 := NewBeliefTracker()
	bt2.ObserveStateDelta(other, 0, l)
	if !reflect.DeepEqual(s, bt2.Snapshot(l)) || ExtractVisibleGBDTFeatures(st, 0, l, bt) != ExtractVisibleGBDTFeatures(other, 0, l, bt2) {
		t.Fatal("private card identities affected belief or visible features")
	}
	pool := []uint32{1, 2, 3, 4, 5, 6, 7, ash, belle, codeNibiru}
	a := e.buildShadowStateConfig(st, 0, 0, false, nil, pool, rand.New(rand.NewSource(88)))
	b := e.buildShadowStateConfig(other, 0, 0, false, nil, pool, rand.New(rand.NewSource(88)))
	if !reflect.DeepEqual(a, b) {
		t.Fatal("private card identities affected a determinization with identical seed")
	}
	s.Revealed[2] = 42
	p.Grave = nil
	bt.ObserveStateDelta(st, 0, l)
	if n := bt.Snapshot(l).Revealed[2]; n != 2 || bt.Weight(2) != 1 {
		t.Fatal("history should survive a card leaving public zones without depleting the live inventory")
	}
	bt.Reset()
	if len(bt.Snapshot(l).Revealed) != 0 || bt.Prob(BeliefTagAsh) == 1 {
		t.Fatal("reset leaked information from an earlier duel")
	}
}

func TestBeliefTrackerDeckPriorAndTiming(t *testing.T) {
	const searcher, revive, other = 91211, 91212, 91213
	l := &CardLookup{Cards: map[uint32]*carddb.CardRecord{
		searcher: scriptCard(searcher, protocol.TypeSpell, `
function s.initial_effect(c)
  local e1=Effect.CreateEffect(c)
  e1:SetType(EFFECT_TYPE_ACTIVATE)
  e1:SetCategory(CATEGORY_SEARCH+CATEGORY_TOHAND)
end`),
		revive: scriptCard(revive, protocol.TypeMonster, `
function s.initial_effect(c)
  local e1=Effect.CreateEffect(c)
  e1:SetType(EFFECT_TYPE_IGNITION)
  e1:SetRange(LOCATION_MZONE)
  e1:SetCategory(CATEGORY_SPECIAL_SUMMON)
  e1:SetTarget(s.tg)
end
function s.tg(e,tp)
  Duel.SetOperationInfo(0,CATEGORY_SPECIAL_SUMMON,nil,1,tp,LOCATION_GRAVE)
end`),
		other: {ID: other, Type: protocol.TypeSpell},
	}}
	for _, dialect := range []protocol.ProtocolDialect{protocol.DialectEDOPro, protocol.DialectYGOPro} {
		t.Run(string(dialect), func(t *testing.T) {
			st := state.NewBoardState()
			st.Turn, st.TurnPlayer, st.SelfPlayer, st.Phase = 1, 1, 1, protocol.PhaseMain1
			st.Players[0].Hand = make([]state.CardInstance, 5)
			bt := NewBeliefTracker()
			deck := make([]uint32, 40)
			deck[0], deck[1], deck[2] = 14558127, 14558127, 14558127
			bt.LoadOpponentPriorDeck(deck, l)
			if p := bt.Prob(BeliefTagAsh); p < .33 || p > .34 || bt.Prob(BeliefTagNibiru) != 0 {
				t.Fatalf("wrong deck prior: %+v", bt.Snapshot(l))
			}
			bt.Reset()
			observe := func(kind uint8, body []byte) {
				m := protocol.RawMsg{Type: kind, Body: body}
				st.ApplyMsgWithDialect(m, dialect)
				bt.ObserveProtocolMsg(m, dialect, st, 1, l)
			}
			chain := func(code uint32, player uint8, loc uint32) {
				n, offset := 32, 14
				if dialect == protocol.DialectYGOPro {
					n, offset = 16, 8
				}
				body := make([]byte, n)
				binary.LittleEndian.PutUint32(body, code)
				body[offset], body[offset+1] = player, uint8(loc)
				observe(protocol.MsgChaining, body)
			}
			move := func(to uint32, reason uint8) {
				n, offset := 28, 14
				if dialect == protocol.DialectYGOPro {
					n, offset = 16, 8
				}
				body := make([]byte, n)
				body[4], body[5], body[offset], body[offset+1], body[n-4] = 1, uint8(protocol.LocationDeck), 1, uint8(to), reason
				observe(protocol.MsgMove, body)
			}
			ash, droll := bt.Prob(BeliefTagAsh), bt.Prob(BeliefTagDroll)
			move(protocol.LocationGrave, 0x80) // cost
			chain(other, 1, protocol.LocationSZone)
			observe(protocol.MsgChainEnd, nil)
			chain(revive, 1, protocol.LocationMZone)
			observe(protocol.MsgChainEnd, nil)
			if bt.Prob(BeliefTagAsh) != ash || bt.Prob(BeliefTagDroll) != droll {
				t.Fatal("cost, unrelated spell or revival invented a search window")
			}
			for _, tag := range []HandtrapTag{BeliefTagGhostOgre, BeliefTagGhostBelle, BeliefTagImpermVeiler, BeliefTagMaxxC} {
				if bt.Prob(tag) >= handtrapGroups[tag].opening {
					t.Fatalf("missing uncontested monster revival window: %+v", bt.Snapshot(l))
				}
			}
			chain(searcher, 1, protocol.LocationSZone)
			move(protocol.LocationHand, 0x40) // resolution
			observe(protocol.MsgChainSolved, []byte{1})
			observe(protocol.MsgChainEnd, nil)
			if bt.Prob(BeliefTagAsh) >= ash || bt.Prob(BeliefTagDroll) != droll {
				t.Fatal("Ash belongs to the search link, Droll belongs after its resolution")
			}
			bt.ObserveStateDelta(st, 1, l)
			if bt.Prob(BeliefTagDroll) >= droll || bt.ledger.unanswered[BeliefTagAsh] != 1 {
				t.Fatal("search was counted twice or post-search pass was lost")
			}
			weak := bt.Prob(BeliefTagAsh)
			observe(protocol.MsgNewTurn, []byte{0})
			if bt.Prob(BeliefTagAsh) != weak {
				t.Fatal("turn transition invented a draw")
			}
			draw := make([]byte, 13)
			if dialect == protocol.DialectYGOPro {
				draw = draw[:6]
			}
			draw[1] = 1
			observe(protocol.MsgDraw, draw)
			if bt.Prob(BeliefTagAsh) <= weak {
				t.Fatal("unknown draw did not replenish the estimate")
			}
			observe(protocol.MsgNewTurn, []byte{1})
			chain(searcher, 1, protocol.LocationSZone)
			before := bt.Prob(BeliefTagAsh)
			chain(14558127, 0, protocol.LocationHand)
			observe(protocol.MsgChainEnd, nil)
			if bt.ledger.unanswered[BeliefTagAsh] != 1 || bt.Prob(BeliefTagAsh) >= before || bt.Snapshot(l).Revealed[14558127] != 1 {
				t.Fatal("responding with Ash should consume one copy without also recording a pass")
			}
		})
	}
}

func TestBeliefTrackerFifthSummonWindow(t *testing.T) {
	st := state.NewBoardState()
	st.Turn, st.Phase = 1, protocol.PhaseMain1
	st.Players[1].Hand = make([]state.CardInstance, 5)
	bt := NewBeliefTracker()
	start := bt.Prob(BeliefTagNibiru)
	for count := 1; count <= 6; count++ {
		for _, kind := range []uint8{protocol.MsgSpSummoning, protocol.MsgSpSummoned} {
			msg := protocol.RawMsg{Type: kind, Body: make([]byte, 14)}
			st.ApplyMsg(msg)
			bt.ObserveProtocolMsg(msg, protocol.DialectEDOPro, st, 0, nil)
		}
		if count <= 5 && bt.Prob(BeliefTagNibiru) != start {
			t.Fatalf("premature Nibiru decay before the opponent could answer summon %d", count)
		}
		bt.ObserveStateDelta(st, 0, nil)
	}
	if bt.Prob(BeliefTagNibiru) >= start || bt.ledger.passes[BeliefTagNibiru] != 1 {
		t.Fatalf("expected one passed Nibiru window: %+v", bt.Snapshot(nil))
	}
}

func TestBeliefTrackerRepeatedAndPrivateReveals(t *testing.T) {
	st := state.NewBoardState()
	st.Players[1].Hand = make([]state.CardInstance, 4)
	bt := NewBeliefTracker()
	reveal := func(kind uint8, header []byte, loc uint32, count int) {
		body := header
		for i := 0; i < count; i++ {
			body = binary.LittleEndian.AppendUint32(body, codeNibiru)
			body = append(body, 1, byte(loc), byte(i))
		}
		msg := protocol.RawMsg{Type: kind, Body: body}
		st.ApplyMsgWithDialect(msg, protocol.DialectYGOPro)
		bt.ObserveProtocolMsg(msg, protocol.DialectYGOPro, st, 0, nil)
	}
	reveal(protocol.MsgConfirmCards, []byte{1, 0, 1}, protocol.LocationHand, 1)
	if s := bt.Snapshot(nil); s.UnknownHand != 4 || len(s.Revealed) > 0 {
		t.Fatal("received another player's private confirmation")
	}
	reveal(protocol.MsgConfirmDeckTop, []byte{1, 2}, protocol.LocationDeck, 2)
	if s := bt.Snapshot(nil); s.UnknownHand != 4 || s.Revealed[codeNibiru] != 2 || bt.Prob(BeliefTagNibiru) == 1 {
		t.Fatal("deck reveal did not stay separate from the opponent's hand")
	}
	reveal(protocol.MsgConfirmCards, []byte{0, 0, 1}, protocol.LocationHand, 1)
	reveal(protocol.MsgConfirmCards, []byte{0, 1}, protocol.LocationHand, 1)
	if s := bt.Snapshot(nil); s.UnknownHand != 3 || s.Revealed[codeNibiru] != 2 || bt.Prob(BeliefTagNibiru) != 1 {
		t.Fatalf("counted repeated confirmation as an extra card: %+v", s)
	}
}

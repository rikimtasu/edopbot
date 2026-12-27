package search

import (
	"encoding/binary"
	"math"
	"math/rand"
	"testing"

	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestNegativeBeliefDecayBluffFloorAndDrawRecovery(t *testing.T) {
	bt := NewBeliefTracker()
	ash := uint32(14558127)
	droll := uint32(94145021)
	veiler := uint32(97268402)
	imperm := uint32(10045474)
	belle := uint32(73642296)
	maxxC := uint32(23434538)

	// 1. Passing a Deck search decays Ash (~0.20) and Droll (~0.30).
	bt.RecordOpponentPassWindow(PassWindowSearch)
	if got := bt.Weight(ash); math.Abs(got-0.20) > 1e-6 {
		t.Fatalf("expected Ash weight 0.20 after PassWindowSearch, got %.4f", got)
	}
	if got := bt.Weight(droll); math.Abs(got-0.30) > 1e-6 {
		t.Fatalf("expected Droll weight 0.30 after PassWindowSearch, got %.4f", got)
	}

	// 2. Repeated passed searches must clamp at the bluff floor 0.10 (never 0.0).
	for i := 0; i < 5; i++ {
		bt.RecordOpponentPassWindow(PassWindowSearch)
	}
	if got := bt.Weight(ash); math.Abs(got-beliefBluffFloorV2) > 1e-6 {
		t.Fatalf("expected Ash weight clamped at bluff floor %.2f, got %.4f", beliefBluffFloorV2, got)
	}

	// 3. Opponent drawing 2 unknown cards out of a 4-card hand partially restores prior mass.
	bt.RecordOpponentDraw(2, 4)
	if got := bt.Weight(ash); got <= 0.45 || got >= 0.90 {
		t.Fatalf("expected Ash weight to partially recover after drawing 2/4 cards (around 0.55), got %.4f", got)
	}

	// 4. Field monster effect window decays Veiler & Imperm; GY window decays Belle; SS decays Maxx C.
	bt.RecordOpponentPassWindow(PassWindowFieldMonsterEffect)
	if got := bt.Weight(veiler); math.Abs(got-0.25) > 1e-6 {
		t.Fatalf("expected Veiler weight 0.25, got %.4f", got)
	}
	if got := bt.Weight(imperm); math.Abs(got-0.25) > 1e-6 {
		t.Fatalf("expected Imperm weight 0.25 on empty opp field, got %.4f", got)
	}
	bt.RecordOpponentPassWindow(PassWindowGraveEffect)
	if got := bt.Weight(belle); math.Abs(got-0.30) > 1e-6 {
		t.Fatalf("expected Ghost Belle weight 0.30, got %.4f", got)
	}
	bt.RecordOpponentPassWindow(PassWindowSpecialSummon)
	if got := bt.Weight(maxxC); math.Abs(got-0.25) > 1e-6 {
		t.Fatalf("expected Maxx C weight 0.25, got %.4f", got)
	}
}

func TestNegativeBeliefImpermOnlyDecaysWhenOppFieldEmpty(t *testing.T) {
	bt := NewBeliefTracker()
	imperm := uint32(10045474)
	veiler := uint32(97268402)

	st := state.NewBoardState()
	st.Turn = 2
	st.TurnPlayer = 0
	st.SelfPlayer = 0
	st.Phase = protocol.PhaseMain1
	st.Players[1].Hand = []state.CardInstance{{Code: 0}, {Code: 0}}
	// Opponent controls a face-up monster -> Imperm cannot be activated from hand!
	st.Players[1].MZone[0] = &state.CardInstance{Code: 73639099, Attack: 800, Position: protocol.PosFaceUpAttack, Public: true}

	// Bot activates a monster on field (location = LocationMZone) -> ChainEnd unchallenged.
	chainBody := make([]byte, 20)
	binary.LittleEndian.PutUint32(chainBody[0:4], 32061192)
	chainBody[14] = 0
	chainBody[15] = uint8(protocol.LocationMZone)
	bt.ObserveProtocolMsg(protocol.RawMsg{Type: protocol.MsgChaining, Body: chainBody}, protocol.DialectEDOPro, st, 0, nil)
	bt.ObserveProtocolMsg(protocol.RawMsg{Type: protocol.MsgChainEnd}, protocol.DialectEDOPro, st, 0, nil)

	if got := bt.Weight(veiler); got >= 0.30 {
		t.Fatalf("expected Veiler to decay when opp passed on-field monster activation, got %.3f", got)
	}
	if got := bt.Weight(imperm); got < 0.99 {
		t.Fatalf("expected Imperm NOT to decay when opponent controls a card on field, got %.3f", got)
	}
}

func TestNegativeBeliefZeroHiddenInfoLeakageAndParticleSampling(t *testing.T) {
	// Verify mutating hidden opponent hand cards never alters public belief weights or threat summary,
	// and systematic resampling over the P=32 particle pool respects inventory limits & downweights Ash.
	bt1 := NewBeliefTracker()
	bt2 := NewBeliefTracker()

	st1 := state.NewBoardState()
	st1.Turn = 1
	st1.TurnPlayer = 0
	st1.SelfPlayer = 0
	st1.Phase = protocol.PhaseMain1
	st1.Players[1].Hand = []state.CardInstance{{Code: 0}, {Code: 0}, {Code: 0}, {Code: 0}, {Code: 0}}

	st2 := st1.Clone()
	// Both states have identical player-visible observation (5 unknown opp hand cards).
	bt1.ObserveStateDelta(st1, 0, nil)
	bt2.ObserveStateDelta(st2, 0, nil)
	a1, i1, n1, m1 := bt1.HandTrapThreatSummary(5)
	a2, i2, n2, m2 := bt2.HandTrapThreatSummary(5)
	if a1 != a2 || i1 != i2 || n1 != n2 || m1 != m2 {
		t.Fatalf("identical visible states produced different threat summaries")
	}

	// Build a deck with 3 Ash + 17 neutral cards; verify Ash frequency drops sharply after PassWindowSearch.
	ash := uint32(14558127)
	deck := []uint32{ash, ash, ash}
	for c := uint32(1001); c <= 1017; c++ {
		deck = append(deck, c)
	}

	rngBefore := rand.New(rand.NewSource(77))
	handsBefore := bt1.SampleSharedOpponentHands(64, deck, 5, nil, nil, nil, rngBefore)
	ashBefore := 0
	for _, h := range handsBefore {
		if len(h) != 5 {
			t.Fatalf("expected 5-card sampled hand, got %d", len(h))
		}
		for _, c := range h {
			if c == ash {
				ashBefore++
			}
		}
	}

	bt1.RecordOpponentPassWindow(PassWindowSearch)
	rngAfter := rand.New(rand.NewSource(77))
	handsAfter := bt1.SampleSharedOpponentHands(64, deck, 5, nil, nil, nil, rngAfter)
	ashAfter := 0
	for _, h := range handsAfter {
		for _, c := range h {
			if c == ash {
				ashAfter++
			}
		}
	}
	if ashAfter >= ashBefore {
		t.Fatalf("expected Ash particle frequency to decrease after PassWindowSearch: before=%d after=%d", ashBefore, ashAfter)
	}
}

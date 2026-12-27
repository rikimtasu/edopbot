package search

import (
	"math/rand"
	"testing"

	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestSampleHiddenOpponentHandRemovesKnownCardsAndRespectsCopies(t *testing.T) {
	const (
		ash     uint32 = 14558127
		imperm  uint32 = 10045474
		nib     uint32 = 27204311
		vanilla uint32 = 423705
	)
	deck := []uint32{ash, ash, imperm, nib, vanilla}
	hand, remaining := sampleHiddenOpponentHand(
		deck,
		3,
		[]uint32{ash},
		[]uint32{imperm},
		NewBeliefTracker(),
		nil,
		rand.New(rand.NewSource(19)),
	)
	if len(hand) != 3 {
		t.Fatalf("sampled %d cards for 3 hidden slots: %v", len(hand), hand)
	}
	if hand[0] != imperm {
		t.Fatalf("known pinned hand card moved or changed: got %d, want %d", hand[0], imperm)
	}
	counts := make(map[uint32]int)
	for _, code := range hand {
		counts[code]++
	}
	if counts[imperm] != 1 {
		t.Fatalf("revealed pinned card was duplicated in hidden hand: %v", hand)
	}
	if counts[ash] > 1 {
		t.Fatalf("sample exceeded remaining Ash copies after one was publicly seen: %v", hand)
	}
	if len(remaining) != 1 {
		t.Fatalf("remaining inventory has %d cards, want 1: %v", len(remaining), remaining)
	}
	for _, code := range hand[1:] {
		if code == imperm {
			t.Fatalf("pinned copy was sampled a second time: %v", hand)
		}
	}
}

func TestSampleHiddenOpponentHandUsesActionConditionedWeights(t *testing.T) {
	const (
		ash     uint32 = 14558127
		vanilla uint32 = 423705
	)
	belief := NewBeliefTracker()
	belief.SeedMatchSeenCards([]uint32{ash, ash}, nil)
	rng := rand.New(rand.NewSource(811))
	ashSamples := 0
	const trials = 3000
	for range trials {
		hand, _ := sampleHiddenOpponentHand([]uint32{ash, vanilla}, 1, nil, nil, belief, nil, rng)
		if hand[0] == ash {
			ashSamples++
		}
	}
	if got := float64(ashSamples) / trials; got < 0.62 {
		t.Fatalf("positive observed-card evidence did not affect hidden-hand samples: Ash share %.3f", got)
	}
}

func TestSampleHiddenOpponentHandDoesNotDoubleApplyPublicCopyDepletion(t *testing.T) {
	const (
		ash     uint32 = 14558127
		vanilla uint32 = 423705
	)
	belief := NewBeliefTracker()
	st := state.NewBoardState()
	st.Turn = 1
	st.Players[1].Grave = []state.CardInstance{{Code: ash}}
	belief.ObserveStateDelta(st, 0, nil)

	rng := rand.New(rand.NewSource(277))
	ashSamples := 0
	const trials = 3000
	for range trials {
		hand, _ := sampleHiddenOpponentHand([]uint32{ash, vanilla}, 1, nil, nil, belief, nil, rng)
		if hand[0] == ash {
			ashSamples++
		}
	}
	if got := float64(ashSamples) / trials; got < 0.46 || got > 0.54 {
		t.Fatalf("public copy depletion was applied twice to an already filtered inventory: Ash share %.3f", got)
	}
}

func TestBeliefTrackerPassWindowWithSingleUnknownCard(t *testing.T) {
	const ash uint32 = 14558127
	tracker := NewBeliefTracker()
	st := state.NewBoardState()
	st.SelfPlayer = 0
	st.Turn = 1
	st.TurnPlayer = 0
	st.Players[1].Hand = []state.CardInstance{{Code: 0}}
	tracker.ObserveStateDelta(st, 0, nil)

	st.SelfActionsThisTurn++
	tracker.ObserveStateDelta(st, 0, nil)
	if got := tracker.Weight(ash); got >= 1 {
		t.Fatalf("one hidden card passing a search window should lower Ash likelihood, got %.3f", got)
	}
}

func TestProtocolObserverDisablesCoarsePassInference(t *testing.T) {
	const ash uint32 = 14558127
	tracker := NewBeliefTracker()
	st := state.NewBoardState()
	st.SelfPlayer = 0
	st.Turn = 1
	st.TurnPlayer = 0
	st.Players[1].Hand = []state.CardInstance{{Code: 0}}
	tracker.ObserveProtocolMsg(protocol.RawMsg{Type: protocol.MsgDraw}, protocol.DialectEDOPro, st, 0, nil)
	tracker.ObserveStateDelta(st, 0, nil)

	// The protocol stream did not contain a tracked search/summon window. A generic action delta
	// must not invent one after exact protocol observation is active.
	st.SelfActionsThisTurn++
	tracker.ObserveStateDelta(st, 0, nil)
	if got := tracker.Weight(ash); got != 1 {
		t.Fatalf("unrelated state delta changed Ash likelihood despite protocol observation: %.3f", got)
	}
}

func TestSelectChainHintTimingDoesNotEnterActionFeatures(t *testing.T) {
	base := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains: []protocol.ChainItem{{
			Code: 14558127,
			Loc:  protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand)},
		}},
	}
	withOneTiming := *base
	withOneTiming.HintSelf = 0x01020304
	withOneTiming.HintOppo = 0x10203040
	withOtherTiming := *base
	withOtherTiming.HintSelf = 0xa0b0c0d0
	withOtherTiming.HintOppo = 0x0a0b0c0d
	response := protocol.EncodeI32Response(0)
	if a, b := CanonicalActionKey(&withOneTiming, response), CanonicalActionKey(&withOtherTiming, response); a != b {
		t.Fatalf("timing hints changed the semantic action key: %q vs %q", a, b)
	}
	st := state.NewBoardState()
	if a, b := ScorePromptAction(&withOneTiming, response, st, nil), ScorePromptAction(&withOtherTiming, response, st, nil); a != b {
		t.Fatalf("timing hints changed the action score: %.3f vs %.3f", a, b)
	}
}

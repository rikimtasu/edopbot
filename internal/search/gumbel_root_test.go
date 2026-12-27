package search

import (
	"context"
	"math"
	"math/rand"
	"path/filepath"
	"testing"
	"time"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestGumbelSequentialHalvingBudgetAndTop1Accuracy(t *testing.T) {
	// 8 actions where action #3 has a weak prior (rank 6) but genuinely highest true EV (+0.55),
	// while noisy shared-world opponent hands add large common variance (+/- 0.40) across worlds.
	trueEV := []float64{0.10, 0.20, 0.05, 0.55, 0.15, -0.10, 0.25, 0.00}
	priors := []float64{6.0, 5.0, 4.0, 1.5, 3.5, 3.0, 2.5, 2.0}
	edges := make([]legalEdge, len(trueEV))
	for i := range trueEV {
		edges[i] = legalEdge{
			key:      "idle:5:" + string(rune('a'+i)),
			rawPrior: priors[i],
		}
	}
	recomputeEdgeProbs(edges)

	// Shared world offsets simulate opponent hands (e.g. Imperm/Ash/blank): huge common variance!
	worldBias := []float64{-0.40, +0.35, -0.30, +0.25, -0.20, +0.40, -0.15, +0.10}

	trials := 40
	gumbelHits := 0
	for trial := 0; trial < trials; trial++ {
		rng := rand.New(rand.NewSource(int64(1000 + trial)))
		noiseRng := rand.New(rand.NewSource(int64(9000 + trial)))
		// Pre-sample per-(arm, world) small idiosyncratic noise so evaluation is reproducible.
		var eps [8][8]float64
		for a := 0; a < 8; a++ {
			for w := 0; w < 8; w++ {
				eps[a][w] = (noiseRng.Float64()*2 - 1) * 0.05
			}
		}

		budget := 24
		winner, selected, used := runGumbelSequentialHalvingAbstract(
			edges, budget, 8, len(worldBias), 50.0, 0.25, 0.10, rng,
			func(edgeIdx, worldIdx, _ int) float64 {
				v := trueEV[edgeIdx] + worldBias[worldIdx] + eps[edgeIdx][worldIdx]
				if v > 1 {
					v = 1
				}
				if v < -1 {
					v = -1
				}
				return v
			},
		)
		if used > budget {
			t.Fatalf("budget exceeded: used=%d > budget=%d", used, budget)
		}
		if len(selected) != 8 {
			t.Fatalf("expected 8 selected candidates, got %d", len(selected))
		}
		if winner != nil && winner.edgeIdx == 3 {
			gumbelHits++
		}
	}
	if gumbelHits < 36 {
		t.Fatalf("expected paired-world Gumbel Sequential Halving to recover best arm >=36/40 times, got %d/40", gumbelHits)
	}
}

func TestGumbelSharedWorldPairingEqualWorlds(t *testing.T) {
	edges := make([]legalEdge, 4)
	for i := range edges {
		edges[i] = legalEdge{key: "idle:5:" + string(rune('a'+i)), rawPrior: float64(4 - i)}
	}
	recomputeEdgeProbs(edges)

	worldHits := make([][]int, 4)
	for i := range worldHits {
		worldHits[i] = make([]int, 4)
	}

	winner, selected, used := runGumbelSequentialHalvingAbstract(
		edges, 16, 4, 4, 50.0, 0.25, 0.0, rand.New(rand.NewSource(42)),
		func(edgeIdx, worldIdx, _ int) float64 {
			worldHits[edgeIdx][worldIdx]++
			if edgeIdx == 2 {
				return 0.6
			}
			return 0.1
		},
	)
	if used != 16 {
		t.Fatalf("expected exact budget usage 16, got %d", used)
	}
	if winner == nil || winner.edgeIdx != 2 {
		t.Fatalf("expected deterministic winner arm 2, got %+v", winner)
	}
	// In round 1 (4 arms, budget 8 -> 2 sims each), all 4 arms must see worlds 0 and 1 equally.
	for _, c := range selected {
		if worldHits[c.edgeIdx][0] < 1 || worldHits[c.edgeIdx][1] < 1 {
			t.Fatalf("arm %d missed shared worlds 0/1: %v", c.edgeIdx, worldHits[c.edgeIdx])
		}
	}
}

func TestGumbelWorstCaseTieBreaker(t *testing.T) {
	// Two candidates with identical prior and mean Q, but arm 1 has a safer worst-case world.
	a := &gumbelCandidate{
		edgeIdx: 0, edge: legalEdge{key: "a", rawPrior: 5.0}, logPrior: -0.7,
		visits: 2, sumNormQ: 0.4, worstNormQ: -0.3,
	}
	b := &gumbelCandidate{
		edgeIdx: 1, edge: legalEdge{key: "b", rawPrior: 5.0}, logPrior: -0.7,
		visits: 2, sumNormQ: 0.4, worstNormQ: 0.15,
	}
	kept := halveGumbelCandidates([]*gumbelCandidate{a, b}, 50.0, 0.25)
	if len(kept) != 1 || kept[0].edgeIdx != 1 {
		t.Fatalf("expected safer worst-case candidate b to win tie-break, got %+v", kept)
	}
	if math.IsNaN(gumbelSigma(0.5, 10, 50.0, 0.25)) {
		t.Fatalf("gumbelSigma produced NaN")
	}
}

func TestGumbelRootOnRealShadowDuel(t *testing.T) {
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
	st.Players[0].Hand = []state.CardInstance{
		{Code: fixImperm},
		{Code: fixAshBlossom},
		{Code: fixMalissWhiteRabbit},
		{Code: fixMalissMarchHare},
	}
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
		SelfMainDeck: []uint32{
			fixMalissWhiteRabbit, fixMalissWhiteRabbit, fixMalissMarchHare, fixMalissDormouse,
			fixImperm, fixImperm, fixAshBlossom, fixAshBlossom,
		},
		SelfExtraDeck: []uint32{fixLinguriboh},
		OppFallbackPool: []uint32{
			fixImperm, fixAshBlossom, fixMaxxC, fixMalissDormouse, fixMalissWhiteRabbit,
		},
	}

	eng := NewEngine(pool, lookup, Config{
		ThinkBudget:          200 * time.Millisecond,
		MaxWorkers:           2,
		UseGumbelRoot:        true,
		GumbelTopK:           4,
		SharedWorldParticles: 4,
		GumbelNoiseScale:     -1,
		Seed:                 42,
	})
	res, err := eng.ChooseAction(context.Background(), st, idle, nil, nil, liveCtx)
	if err != nil {
		t.Fatalf("ChooseAction (Gumbel): %v", err)
	}
	if len(res.Response) == 0 {
		t.Fatalf("expected non-empty response from Gumbel root search")
	}
	if res.Simulations <= 0 {
		t.Fatalf("expected >0 simulations from Gumbel root search, got %d", res.Simulations)
	}
	if key := CanonicalActionKey(idle, res.Response); key == "idle:7" {
		t.Fatalf("Gumbel root search must not pass to End Phase with Dormouse/Linguriboh live; got %q", key)
	}
	t.Logf("Gumbel real shadow duel: key=%s sims=%d depth=%d elapsed=%s cands=%s",
		CanonicalActionKey(idle, res.Response), res.Simulations, res.MaxDepth, res.Elapsed.Round(time.Millisecond), res.FormatCandidates(3))
}

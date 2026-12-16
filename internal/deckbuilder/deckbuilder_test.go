package deckbuilder

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"edopbot/internal/ocgcore"
	"edopbot/internal/search"
)

func TestYDKRoundTripAndHypergeomExact(t *testing.T) {
	sample := "#created by test\n#main\n32807846\n14558127\n#extra\n84815190\n!side\n12580477\n"
	d, err := ParseYDK(strings.NewReader(sample))
	if err != nil {
		t.Fatalf("ParseYDK: %v", err)
	}
	if len(d.Main) != 2 || len(d.Extra) != 1 || len(d.Side) != 1 {
		t.Fatalf("unexpected counts: %+v", d)
	}
	d2, err := ParseYDK(strings.NewReader(FormatYDK(d)))
	if err != nil || len(d2.Main) != 2 || d2.Main[0] != 32807846 {
		t.Fatalf("FormatYDK round-trip failed: %+v err=%v", d2, err)
	}

	// Exact textbook value: N=40, K=12, n=5 -> P(X>=1) = 1 - C(28,5)/C(40,5) = 1 - 98280/658008 = 0.8506401138
	got := HypergeomAtLeast(40, 12, 5, 1)
	want := 1.0 - 98280.0/658008.0
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("HypergeomAtLeast(40,12,5,1) = %.10f, want %.10f", got, want)
	}

	// Disjoint A=10, B=10 in N=40, n=5: 1 - 2*C(30,5)/C(40,5) + C(20,5)/C(40,5)
	gotBoth := HypergeomAtLeastBothExact(40, 10, 10, 0, 5)
	wantBoth := 1.0 - 2.0*(142506.0/658008.0) + 15504.0/658008.0
	if math.Abs(gotBoth-wantBoth) > 1e-9 {
		t.Fatalf("HypergeomAtLeastBothExact = %.10f, want %.10f", gotBoth, wantBoth)
	}
}

func TestTurn1SimAndGAOptimizer(t *testing.T) {
	idxPath := filepath.Join("..", "..", "data", "card_index.db")
	cdbPath := filepath.Join("..", "..", "data", "cards.cdb")
	scriptsDir := filepath.Join("..", "..", "third_party", "scripts")

	lookup, err := search.LoadCardLookup(idxPath)
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}
	env, err := ocgcore.NewEnv(cdbPath, scriptsDir)
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	defer env.Close()
	pool, err := ocgcore.NewWorkerPool(env, 4)
	if err != nil {
		t.Fatalf("NewWorkerPool: %v", err)
	}
	defer pool.Close()

	// Deliberately suboptimal, brick-heavy 44-card deck (3x Blue-Eyes bricks, only 1x ROTA, 1x Ash, etc.)
	suboptimal := &Deck{
		Name: "brick_warrior",
		Main: []uint32{
			89631139, 89631139, 89631139, // 3x Blue-Eyes (bricks)
			74677422, 74677422, 74677422, // 3x Red-Eyes (bricks)
			46986414, 46986414, 46986414, // 3x Dark Magician (bricks)
			32807846,                     // 1x ROTA (Starter)
			73628505,                     // 1x Terraforming (Starter)
			55144522,                     // 1x Pot of Greed (Draw)
			70368879,                     // 1x Upstart Goblin (Draw)
			35261759,                     // 1x Pot of Desires (Draw)
			83764718,                     // 1x Monster Reborn (Extender)
			70095154,                     // 1x Cyber Dragon (Extender)
			14558127,                     // 1x Ash Blossom (HandTrap)
			10045474,                     // 1x Infinite Impermanence (HandTrap)
			97268402,                     // 1x Effect Veiler (HandTrap)
			12580477,                     // 1x Raigeki (Breaker)
			18144506,                     // 1x Feather Duster (Breaker)
			82732705, 82732705,           // 2x Skill Drain
			41420027, 41420027,           // 2x Solemn Judgment
			1362589, 1362589, 1362589,    // 3x Photon Crusher
			423705, 423705, 423705,       // 3x Gearfried
			1557341, 1557341, 1557341,    // 3x Rose, Warrior of Revenge
			63977008, 63977008, 63977008, // 3x Junk Synchron
			59438930,                     // 1x Ghost Ogre
			81439173,                     // 1x Foolish Burial
			8267140, 8267140,             // 2x Cosmic Cyclone
			53582587, 94192409, 44095762, // 3 traps
		},
		Extra: []uint32{84013237, 44508094, 84815190, 65741786, 38342335},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	optRes, err := OptimizeRatios(ctx, suboptimal, pool, lookup, OptConfig{
		TargetMainSize: 40,
		PopulationSize: 32,
		Generations:    25,
		SimHands:       24,
		Seed:           42,
	})
	if err != nil {
		t.Fatalf("OptimizeRatios: %v", err)
	}
	if optRes.AfterFitness <= optRes.BeforeFitness {
		t.Fatalf("expected GA optimizer to improve fitness: before=%.2f after=%.2f", optRes.BeforeFitness, optRes.AfterFitness)
	}
	if len(optRes.AfterDeck.Main) != 40 {
		t.Fatalf("expected 40-card optimized main deck, got %d", len(optRes.AfterDeck.Main))
	}
	if optRes.AfterSim == nil || optRes.AfterSim.HandsSimulated != 24 {
		t.Fatalf("expected 24 Turn-1 simulated hands, got %+v", optRes.AfterSim)
	}
	t.Logf("GA Optimization: fitness %.2f -> %.2f | P(>=1 Starter) %.1f%% -> %.1f%% | P(Brick) %.1f%% -> %.1f%% | Turn-1 playable %.1f%% -> %.1f%%",
		optRes.BeforeFitness, optRes.AfterFitness,
		optRes.BeforeReport.GoingFirst5.AtLeast1Starter*100, optRes.AfterReport.GoingFirst5.AtLeast1Starter*100,
		optRes.BeforeReport.GoingFirst5.BrickHand*100, optRes.AfterReport.GoingFirst5.BrickHand*100,
		optRes.BeforeSim.PlayableRate*100, optRes.AfterSim.PlayableRate*100,
	)
}

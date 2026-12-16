package deckbuilder

import (
	"context"
	"math"
	"os"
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

func TestSimulateTurn1DeadCardTelemetry(t *testing.T) {
	idxPath := filepath.Join("..", "..", "data", "card_index.db")
	cdbPath := filepath.Join("..", "..", "data", "cards.cdb")
	scriptsDir := filepath.Join("..", "..", "third_party", "scripts")
	if _, err := os.Stat(cdbPath); err != nil {
		t.Skipf("cards.cdb unavailable: %v", err)
	}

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

	// Deck with 3x Ash Blossom (hand trap), 3x Imperm (hand trap/quick disruption),
	// 9x unplayable high-level vanillas (bricks), and playable Lv4 monsters + draw spells.
	deck := &Deck{
		Name: "dead_card_telemetry_test",
		Main: []uint32{
			14558127, 14558127, 14558127, // 3x Ash Blossom (must NOT be flagged dead)
			10045474, 10045474, 10045474, // 3x Infinite Impermanence (must NOT be flagged dead)
			89631139, 89631139, 89631139, // 3x Blue-Eyes White Dragon (Lv8 vanilla brick)
			74677422, 74677422, 74677422, // 3x Red-Eyes Black Dragon (Lv7 vanilla brick)
			46986414, 46986414, 46986414, // 3x Dark Magician (Lv7 vanilla brick)
			32807846, 32807846, 32807846, // 3x ROTA
			55144522, 70368879, 70368879, // Pot of Greed, 2x Upstart Goblin
			1362589, 1362589, 1362589, // 3x Photon Crusher
			423705, 423705, 423705, // 3x Gearfried
			1557341, 1557341, 1557341, // 3x Rose
			63977008, 63977008, 63977008, // 3x Junk Synchron
			82732705, 82732705, 82732705, // 3x Skill Drain
			41420027, 41420027, 41420027, // 3x Solemn Judgment
			83764718, // Monster Reborn
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	rep, err := SimulateTurn1(ctx, deck, pool, lookup, Turn1Config{Hands: 32, Seed: 99})
	if err != nil {
		t.Fatalf("SimulateTurn1: %v", err)
	}
	if rep.HandsSimulated != 32 {
		t.Fatalf("expected 32 simulated hands, got %d", rep.HandsSimulated)
	}
	if rep.AvgDeadCards <= 0 || len(rep.TopDeadCards) == 0 {
		t.Fatalf("expected positive AvgDeadCards and non-empty TopDeadCards, got avg=%.2f top=%+v", rep.AvgDeadCards, rep.TopDeadCards)
	}
	if len(rep.TopDeadCards) > 10 {
		t.Fatalf("expected TopDeadCards capped at 10, got %d", len(rep.TopDeadCards))
	}

	bricks := map[uint32]bool{89631139: true, 74677422: true, 46986414: true}
	foundBrick := false
	for i, dc := range rep.TopDeadCards {
		if i > 0 && dc.DeadRate > rep.TopDeadCards[i-1].DeadRate {
			t.Fatalf("TopDeadCards not sorted descending: %+v", rep.TopDeadCards)
		}
		if dc.Code == 14558127 || dc.Code == 10045474 {
			t.Fatalf("hand trap %s (%d) must NOT be flagged as dead card in TopDeadCards", dc.Name, dc.Code)
		}
		if bricks[dc.Code] && dc.IsBrick && dc.DeadRate > 0 {
			foundBrick = true
		}
	}
	if !foundBrick {
		t.Fatalf("expected at least one high-level vanilla brick in TopDeadCards, got %+v", rep.TopDeadCards)
	}
	for _, s := range rep.SampleHands {
		for _, code := range s.DeadHandCodes {
			if code == 14558127 || code == 10045474 {
				t.Fatalf("hand trap %d must NOT appear in SampleHands.DeadHandCodes", code)
			}
		}
	}
}

func TestOptimizeRatiosSynergySwapsAndBanlist(t *testing.T) {
	idxPath := filepath.Join("..", "..", "data", "card_index.db")
	lookup, err := search.LoadCardLookup(idxPath)
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}
	banlists, err := LoadBanlistCatalog("")
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}
	tcg := banlists.Get(FormatTCG)

	// Incomplete Branded/Albaz + brick-heavy base deck (missing key synergy starters/handtraps in Main)
	base := &Deck{
		Name: "incomplete_branded",
		Main: []uint32{
			68468459, 68468459, 68468459, // 3x Fallen of Albaz
			89631139, 89631139, 89631139, // 3x Blue-Eyes (bricks)
			74677422, 74677422, 74677422, // 3x Red-Eyes (bricks)
			46986414, 46986414, 46986414, // 3x Dark Magician (bricks)
			1362589, 1362589, 1362589, // 3x Photon Crusher
			423705, 423705, 423705, // 3x Gearfried
			1557341, 1557341, 1557341, // 3x Rose
			63977008, 63977008, 63977008, // 3x Junk Synchron
			82732705, 82732705, 82732705, // 3x Skill Drain (banlist-capped in TCG -> must be repaired)
			41420027, 41420027, 41420027, // 3x Solemn Judgment
			8267140, 8267140, 8267140, // 3x Cosmic Cyclone
			53582587, 53582587, 53582587, // 3x Torrential Tribute
			94192409, 94192409, 94192409, // 3x Compulsory Evacuation Device
			44095762, // 1x Mirror Force
		},
		Extra: []uint32{
			44146295, // Mirrorjade the Iceblade Dragon
			25451383, // Albion the Branded Dragon
			70534340, // Lubellion the Searing Dragon
		},
	}

	res, err := OptimizeRatios(context.Background(), base, nil, lookup, OptConfig{
		TargetMainSize:       40,
		PopulationSize:       30,
		Generations:          25,
		AllowSynergySwaps:    true,
		MaxSynergyCandidates: 12,
		Seed:                 77,
		Banlist:              tcg,
	})
	if err != nil {
		t.Fatalf("OptimizeRatios: %v", err)
	}
	if issues := ValidateWithBanlist(res.AfterDeck, lookup, tcg); len(issues) > 0 {
		t.Fatalf("synergy-swap optimized deck violated TCG banlist: %v", issues)
	}
	if res.AfterFitness <= res.BeforeFitness {
		t.Fatalf("expected fitness improvement: before=%.2f after=%.2f", res.BeforeFitness, res.AfterFitness)
	}
	addedNew := 0
	for _, d := range res.Diffs {
		if d.Before == 0 && d.After > 0 {
			addedNew++
		}
	}
	if addedNew == 0 {
		t.Fatalf("expected at least one 0 -> N synergy swap addition in Diffs, got %+v", res.Diffs)
	}
	t.Logf("Synergy-swap optimization: fitness %.2f -> %.2f | %d newly added synergy cards | total diffs=%d",
		res.BeforeFitness, res.AfterFitness, addedNew, len(res.Diffs))
}

func TestOptimizeRatiosTwoStageSimDeterministic(t *testing.T) {
	idxPath := filepath.Join("..", "..", "data", "card_index.db")
	cdbPath := filepath.Join("..", "..", "data", "cards.cdb")
	scriptsDir := filepath.Join("..", "..", "third_party", "scripts")
	if _, err := os.Stat(cdbPath); err != nil {
		t.Skipf("cards.cdb unavailable: %v", err)
	}
	if _, err := os.Stat(scriptsDir); err != nil {
		t.Skipf("scripts dir unavailable: %v", err)
	}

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

	base := &Deck{
		Name: "two_stage_test",
		Main: []uint32{
			89631139, 89631139, 89631139, // 3x Blue-Eyes (bricks)
			74677422, 74677422, 74677422, // 3x Red-Eyes (bricks)
			46986414, 46986414, 46986414, // 3x Dark Magician (bricks)
			32807846,                     // 1x ROTA
			55144522,                     // 1x Pot of Greed
			70368879,                     // 1x Upstart Goblin
			83764718,                     // 1x Monster Reborn
			14558127,                     // 1x Ash Blossom
			10045474,                     // 1x Infinite Impermanence
			97268402,                     // 1x Effect Veiler
			12580477,                     // 1x Raigeki
			18144506,                     // 1x Feather Duster
			82732705, 82732705,           // 2x Skill Drain
			41420027, 41420027,           // 2x Solemn Judgment
			1362589, 1362589, 1362589,    // 3x Photon Crusher
			423705, 423705, 423705,       // 3x Gearfried
			1557341, 1557341, 1557341,    // 3x Rose
			63977008, 63977008, 63977008, // 3x Junk Synchron
			59438930,                     // 1x Ghost Ogre
			81439173,                     // 1x Foolish Burial
			8267140, 8267140,             // 2x Cosmic Cyclone
			53582587, 94192409,           // 2 traps
		},
		Extra: []uint32{84013237, 44508094, 84815190, 65741786},
	}

	optCfg := OptConfig{
		TargetMainSize:       40,
		PopulationSize:       20,
		Generations:          15,
		SimHands:             16,
		SimFinalists:         4,
		AllowSynergySwaps:    true,
		MaxSynergyCandidates: 8,
		Seed:                 123,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	res1, err := OptimizeRatios(ctx, base, pool, lookup, optCfg)
	if err != nil {
		t.Fatalf("OptimizeRatios run 1: %v", err)
	}
	res2, err := OptimizeRatios(ctx, base, pool, lookup, optCfg)
	if err != nil {
		t.Fatalf("OptimizeRatios run 2: %v", err)
	}

	if res1.BeforeSim == nil || res1.AfterSim == nil {
		t.Fatalf("expected non-nil BeforeSim and AfterSim")
	}
	if res1.BeforeSim.HandsSimulated != 16 || res1.AfterSim.HandsSimulated != 16 {
		t.Fatalf("unexpected simulated hands: before=%d after=%d", res1.BeforeSim.HandsSimulated, res1.AfterSim.HandsSimulated)
	}
	if res1.AfterFitness < res1.BeforeFitness {
		t.Fatalf("expected two-stage fitness non-regression: before=%.2f after=%.2f", res1.BeforeFitness, res1.AfterFitness)
	}
	if res1.BeforeFitness != res2.BeforeFitness || res1.AfterFitness != res2.AfterFitness {
		t.Fatalf("two-stage fitness not deterministic: run1=(%.2f->%.2f) run2=(%.2f->%.2f)",
			res1.BeforeFitness, res1.AfterFitness, res2.BeforeFitness, res2.AfterFitness)
	}
	if res1.BeforeSim.AvgDeadCards != res2.BeforeSim.AvgDeadCards || res1.AfterSim.PlayableRate != res2.AfterSim.PlayableRate {
		t.Fatalf("BeforeSim/AfterSim not deterministic across identical seeds")
	}
	if !sameCardMultiset(res1.AfterDeck.Main, res2.AfterDeck.Main) {
		t.Fatalf("AfterDeck.Main differed across identical seeded runs")
	}
	t.Logf("Two-Stage GA+Sim: trueFit %.2f -> %.2f | playable %.1f%% -> %.1f%% | avgDead %.2f -> %.2f",
		res1.BeforeFitness, res1.AfterFitness,
		res1.BeforeSim.PlayableRate*100, res1.AfterSim.PlayableRate*100,
		res1.BeforeSim.AvgDeadCards, res1.AfterSim.AvgDeadCards)
}

package deckbuilder

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"edopbot/internal/carddb"
	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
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

func TestExtraDeckAuditAndLockConflicts(t *testing.T) {
	idxPath := filepath.Join("..", "..", "data", "card_index.db")
	lookup, err := search.LoadCardLookup(idxPath)
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}

	// Main Deck: only Lv4 LIGHT/EARTH non-Tuners + 3x Branded Fusion (RoleLocksExtraDeck).
	// No Tuners, no FIRE monsters, no other Xyz in Extra.
	deck := &Deck{
		Name: "extra_audit_test",
		Main: []uint32{
			1362589, 1362589, 1362589, // Photon Crusher (Lv4 LIGHT non-Tuner)
			423705, 423705, 423705, // Gearfried (Lv4 EARTH non-Tuner)
			44362883, 44362883, 44362883, // 3x Branded Fusion (RoleLocksExtraDeck)
		},
		Extra: []uint32{
			90448279, // AA-ZEUS (needs another Xyz or 2x Lv12)
			44508094, // Stardust Dragon (Lv8 Synchro -> needs Tuner)
			48815792, // Hiita the Fire Charmer (needs FIRE monster)
			29301450, // S:P Little Knight (off-archetype staple vs 3x Extra-Deck lock)
		},
	}

	audit := AuditExtraDeck(deck, lookup)
	byCode := make(map[uint32]ExtraDeckAuditEntry, len(audit.Entries))
	for _, e := range audit.Entries {
		byCode[e.Code] = e
	}
	for _, wantUnsummonable := range []uint32{90448279, 44508094, 48815792} {
		e, ok := byCode[wantUnsummonable]
		if !ok {
			t.Fatalf("missing audit entry for %d", wantUnsummonable)
		}
		if e.Summonable {
			t.Errorf("expected %s (%d) to be flagged unsummonable", e.Name, e.Code)
		}
	}
	foundLockWarn := false
	for _, w := range audit.Warnings {
		if strings.Contains(w, "Extra-Deck lock") {
			foundLockWarn = true
			break
		}
	}
	if !foundLockWarn {
		t.Fatalf("expected Extra-Deck lock conflict warning in %+v", audit.Warnings)
	}

	// Now add Number 39: Utopia (Rank 4 Xyz) and Rose, Warrior of Revenge (Lv4 FIRE Tuner):
	// AA-ZEUS, Stardust Dragon, and Hiita must all become summonable!
	deck.Main = append(deck.Main, 1557341)  // Rose, Warrior of Revenge (Lv4 FIRE Tuner)
	deck.Extra = append(deck.Extra, 84013237) // Number 39: Utopia (Rank 4 Xyz)
	audit2 := AuditExtraDeck(deck, lookup)
	byCode2 := make(map[uint32]ExtraDeckAuditEntry, len(audit2.Entries))
	for _, e := range audit2.Entries {
		byCode2[e.Code] = e
	}
	for _, wantSummonable := range []uint32{90448279, 44508094, 48815792, 84013237} {
		e := byCode2[wantSummonable]
		if !e.Summonable {
			t.Errorf("expected %s (%d) to be summonable after adding Utopia & FIRE Tuner, got reason=%q", e.Name, e.Code, e.Reason)
		}
	}
}

func TestDuplicateHOPTRateGarnetsAndSidePlan(t *testing.T) {
	idxPath := filepath.Join("..", "..", "data", "card_index.db")
	lookup, err := search.LoadCardLookup(idxPath)
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}

	// 40-card deck with 3x HOPT spells (Branded Fusion, Pot of Desires) + 2x Dark Magician (Garnet for Dragoon)
	main := []uint32{
		44362883, 44362883, 44362883, // 3x Branded Fusion (HOPT Spell)
		35261759, 35261759, 35261759, // 3x Pot of Desires (HOPT Spell)
		46986414, 46986414, // 2x Dark Magician (Garnet referenced by Red-Eyes Dark Dragoon)
		12580477, 12580477, // 2x Raigeki (Board Breaker -> Going 1st Out)
		82732705, 82732705, // 2x Skill Drain (Floodgate -> Going 2nd Out)
		41420027, 41420027, // 2x Solemn Judgment (Trap -> Going 2nd Out)
	}
	for len(main) < 40 {
		main = append(main, 1362589) // Photon Crusher filler
	}
	deck := &Deck{
		Name:  "hopt_garnet_side_test",
		Main:  main,
		Extra: []uint32{37818794}, // Red-Eyes Dark Dragoon (lists Dark Magician)
		Side: []uint32{
			41420027,           // Solemn Judgment (Going 1st In)
			18144506, 14532163, // Feather Duster, Lightning Storm (Going 2nd In)
			14558127, 14558127, // Ash Blossom (Going 2nd In)
		},
	}

	rep := AnalyzeDeck(deck, lookup)
	if rep.GoingFirst5.DuplicateHOPTRate <= 0.05 {
		t.Fatalf("expected DuplicateHOPTRate > 0.05 with 2x 3-of HOPT spells, got %.4f", rep.GoingFirst5.DuplicateHOPTRate)
	}
	if rep.GoingSecond6.DuplicateHOPTRate <= rep.GoingFirst5.DuplicateHOPTRate {
		t.Fatalf("expected 6-card DuplicateHOPTRate (%.4f) > 5-card (%.4f)",
			rep.GoingSecond6.DuplicateHOPTRate, rep.GoingFirst5.DuplicateHOPTRate)
	}

	foundDMGarnet := false
	for _, g := range rep.Garnets {
		if g.Code == 46986414 && g.Copies == 2 && len(g.ReferencedBy) > 0 {
			foundDMGarnet = true
			break
		}
	}
	if !foundDMGarnet {
		t.Fatalf("expected Dark Magician (46986414) detected as 2x Garnet referenced by Dragoon, got %+v", rep.Garnets)
	}

	if rep.SidePlan == nil || len(rep.SidePlan.GoingFirstIn) == 0 || len(rep.SidePlan.GoingSecondIn) == 0 {
		t.Fatalf("expected populated Going 1st and Going 2nd SidePlan, got %+v", rep.SidePlan)
	}
}

func TestSimulateTurn1HandTrapResilience(t *testing.T) {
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

	// Deck with Ashable spells (ROTA, Pot of Greed, Upstart) + resilient Lv4 Normal Summons + Traps
	deck := &Deck{
		Name: "ht_resilience_test",
		Main: []uint32{
			32807846, 32807846, 32807846, // 3x ROTA (Ashable)
			55144522, 55144522, 55144522, // 3x Pot of Greed (Ashable)
			70368879, 70368879, 70368879, // 3x Upstart Goblin (Ashable)
			81439173, 81439173, 81439173, // 3x Foolish Burial (Ashable)
			1362589, 1362589, 1362589, // 3x Photon Crusher
			423705, 423705, 423705, // 3x Gearfried
			1557341, 1557341, 1557341, // 3x Rose
			63977008, 63977008, 63977008, // 3x Junk Synchron
			82732705, 82732705, 82732705, // 3x Skill Drain
			41420027, 41420027, 41420027, // 3x Solemn Judgment
			14558127, 14558127, 14558127, // 3x Ash Blossom
			10045474, 10045474, 10045474, // 3x Infinite Impermanence
			94192409, 94192409, 53582587, 53582587, // 4 Traps
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cfg := Turn1Config{Hands: 16, Seed: 2026, OppHandTrapRate: 1.0}
	rep1, err := SimulateTurn1(ctx, deck, pool, lookup, cfg)
	if err != nil {
		t.Fatalf("SimulateTurn1 run 1: %v", err)
	}
	rep2, err := SimulateTurn1(ctx, deck, pool, lookup, cfg)
	if err != nil {
		t.Fatalf("SimulateTurn1 run 2: %v", err)
	}
	if rep1.HandsDisrupted == 0 {
		t.Fatalf("expected opponent hand traps to disrupt at least 1 hand with OppHandTrapRate=1.0, got 0/%d", rep1.HandsSimulated)
	}
	if rep1.PlayThroughHTRate <= 0 {
		t.Fatalf("expected positive PlayThroughHTRate on resilient deck, got %.2f (disrupted=%d)", rep1.PlayThroughHTRate, rep1.HandsDisrupted)
	}
	if rep1.HandsDisrupted != rep2.HandsDisrupted || rep1.PlayThroughHTRate != rep2.PlayThroughHTRate || rep1.AvgBoardScore != rep2.AvgBoardScore {
		t.Fatalf("hand-trap resilience sim not deterministic: run1=%+v run2=%+v", rep1, rep2)
	}
	t.Logf("Hand-trap resilience (16 hands, rate=1.0): disrupted=%d playThrough=%.1f%% playable=%.1f%%",
		rep1.HandsDisrupted, rep1.PlayThroughHTRate*100, rep1.PlayableRate*100)
}

func TestApplySidePlanBo3Swaps(t *testing.T) {
	lookup := &search.CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			// Core Main monsters
			1001: {ID: 1001, Name: "Core Starter", Type: protocol.TypeMonster | protocol.TypeEffect, RoleMask: carddb.RoleStarter},
			1002: {ID: 1002, Name: "Core Extender", Type: protocol.TypeMonster | protocol.TypeEffect, RoleMask: carddb.RoleExtender},
			// Going-2nd Board Breakers in Main (to side out Going 1st)
			12580477: {ID: 12580477, Name: "Raigeki", Type: protocol.TypeSpell, RoleMask: carddb.RoleBoardBreaker},
			24299458: {ID: 24299458, Name: "Forbidden Droplet", Type: protocol.TypeSpell | protocol.TypeQuickPlay, RoleMask: carddb.RoleBoardBreaker},
			// Slow Going-1st Floodgate / Trap in Main (to side out Going 2nd)
			82732705: {ID: 82732705, Name: "Skill Drain", Type: protocol.TypeTrap | protocol.TypeContinuous, RoleMask: carddb.RoleFloodgate},
			41420027: {ID: 41420027, Name: "Solemn Judgment", Type: protocol.TypeTrap | protocol.TypeCounter, RoleMask: carddb.RoleOmniNegate},
			// Side Deck Going-1st Traps
			40605147: {ID: 40605147, Name: "Solemn Strike", Type: protocol.TypeTrap | protocol.TypeCounter, RoleMask: carddb.RoleNegate},
			53334471: {ID: 53334471, Name: "Gozen Match", Type: protocol.TypeTrap | protocol.TypeContinuous, RoleMask: carddb.RoleFloodgate},
			// Side Deck Going-2nd Breakers / Backrow hate / Hand Traps
			18144506: {ID: 18144506, Name: "Harpie's Feather Duster", Desc: "Destroy all Spells and Traps your opponent controls.", Type: protocol.TypeSpell, RoleMask: carddb.RoleBoardBreaker},
			14532163: {ID: 14532163, Name: "Lightning Storm", Desc: "Destroy all Spell/Trap cards your opponent controls.", Type: protocol.TypeSpell, RoleMask: carddb.RoleBoardBreaker},
			27204311: {ID: 27204311, Name: "Nibiru, the Primal Being", Type: protocol.TypeMonster | protocol.TypeEffect, RoleMask: carddb.RoleHandTrap},
			// Opponent revealed backrow cards
			9001: {ID: 9001, Name: "Labrynth Trap 1", Type: protocol.TypeTrap},
			9002: {ID: 9002, Name: "Labrynth Trap 2", Type: protocol.TypeTrap},
		},
	}

	main := make([]uint32, 0, 40)
	for i := 0; i < 16; i++ {
		main = append(main, 1001)
	}
	for i := 0; i < 14; i++ {
		main = append(main, 1002)
	}
	// 2x Raigeki, 2x Droplet (going-2nd breakers), 3x Skill Drain, 3x Solemn Judgment (going-1st traps) = 40 total
	main = append(main, 12580477, 12580477, 24299458, 24299458, 82732705, 82732705, 82732705, 41420027, 41420027, 41420027)
	extra := []uint32{29301450, 65741786}
	side := []uint32{
		40605147, 40605147, 40605147, // 3x Solemn Strike
		53334471, 53334471, // 2x Gozen Match
		27204311, 27204311, 27204311, // 3x Nibiru
		14532163, 14532163, // 2x Lightning Storm
		18144506, // 1x Feather Duster
	}
	base := &Deck{Name: "bo3_test", Main: main, Extra: extra, Side: side}
	plan := BuildSidePlan(base, lookup)
	if plan == nil {
		t.Fatalf("expected non-nil SidePlan")
	}

	countOf := func(list []uint32, code uint32) int {
		n := 0
		for _, c := range list {
			if c == code {
				n++
			}
		}
		return n
	}

	// 1. Going 1st swap: sides in Going-1st traps/floodgates, sides out Board Breakers; exact sizes preserved.
	g1 := ApplySidePlan(base, plan, true, nil, lookup)
	if len(g1.Main) != len(base.Main) || len(g1.Extra) != len(base.Extra) || len(g1.Side) != len(base.Side) {
		t.Fatalf("Going 1st ApplySidePlan changed deck counts: got %d/%d/%d want %d/%d/%d",
			len(g1.Main), len(g1.Extra), len(g1.Side), len(base.Main), len(base.Extra), len(base.Side))
	}
	if countOf(g1.Main, 12580477) != 0 || countOf(g1.Main, 24299458) != 0 {
		t.Fatalf("expected Board Breakers sided out Going 1st, still in Main: raigeki=%d droplet=%d",
			countOf(g1.Main, 12580477), countOf(g1.Main, 24299458))
	}
	if countOf(g1.Main, 40605147)+countOf(g1.Main, 53334471) != 4 {
		t.Fatalf("expected 4 Going-1st traps/floodgates sided in, got strike=%d gozen=%d",
			countOf(g1.Main, 40605147), countOf(g1.Main, 53334471))
	}

	// 2. Going 2nd swap against backrow-heavy opponent: prioritizes Feather Duster & Lightning Storm,
	//    sides out slow traps/floodgates, and preserves exact Main/Extra/Side counts.
	g2 := ApplySidePlan(base, plan, false, []uint32{9001, 9002}, lookup)
	if len(g2.Main) != len(base.Main) || len(g2.Extra) != len(base.Extra) || len(g2.Side) != len(base.Side) {
		t.Fatalf("Going 2nd ApplySidePlan changed deck counts: got %d/%d/%d want %d/%d/%d",
			len(g2.Main), len(g2.Extra), len(g2.Side), len(base.Main), len(base.Extra), len(base.Side))
	}
	if countOf(g2.Main, 18144506) != 1 || countOf(g2.Main, 14532163) != 2 {
		t.Fatalf("expected backrow-heavy oppSeen to prioritize Duster & Lightning Storm Going 2nd, got duster=%d storm=%d",
			countOf(g2.Main, 18144506), countOf(g2.Main, 14532163))
	}
	if countOf(g2.Main, 82732705) != 0 {
		t.Fatalf("expected slow floodgate Skill Drain sided out Going 2nd, got %d remaining", countOf(g2.Main, 82732705))
	}
}

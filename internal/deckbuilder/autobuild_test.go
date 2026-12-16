package deckbuilder

import (
	"context"
	"testing"
	"time"

	"edopbot/internal/carddb"
	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

func TestBanlistCatalogTCGAndOCG(t *testing.T) {
	lookup, err := search.LoadCardLookup("../../data/card_index.db")
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}
	banlists, err := LoadBanlistCatalog("../../data/lflists")
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}

	tcg := banlists.Get(FormatTCG)
	ocg := banlists.Get(FormatOCG)
	if tcg == nil || tcg.Format != FormatTCG || tcg.Summary().Forbidden < 50 {
		t.Fatalf("expected populated TCG banlist, got %+v", tcg.Summary())
	}
	if ocg == nil || ocg.Format != FormatOCG || ocg.Summary().Forbidden < 50 {
		t.Fatalf("expected populated OCG banlist, got %+v", ocg.Summary())
	}
	if tcg.Hash == 0 || ocg.Hash == 0 || tcg.Hash == ocg.Hash {
		t.Fatalf("expected distinct non-zero EDOPro lfhashes, got tcg=%#x ocg=%#x", tcg.Hash, ocg.Hash)
	}

	// Maxx "C" (23434538): Forbidden in TCG, legal (>0) in OCG
	maxxC := lookup.Get(23434538)
	if maxxC == nil {
		t.Fatalf("Maxx C missing from card_index.db")
	}
	if got := tcg.MaxCopies(maxxC); got != 0 {
		t.Fatalf("Maxx C TCG limit = %d, want 0 (Forbidden)", got)
	}
	if got := ocg.MaxCopies(maxxC); got == 0 {
		t.Fatalf("Maxx C OCG limit = %d, want >0", got)
	}

	// Baronne de Fleur (84815190): Forbidden in TCG, legal in OCG
	baronne := lookup.Get(84815190)
	if baronne == nil {
		t.Fatalf("Baronne de Fleur missing from card_index.db")
	}
	if got := tcg.MaxCopies(baronne); got != 0 {
		t.Fatalf("Baronne TCG limit = %d, want 0", got)
	}
	if got := ocg.MaxCopies(baronne); got != 3 {
		t.Fatalf("Baronne OCG limit = %d, want 3", got)
	}

	// Angelechy Problem (17782288, ot=2 TCG-only): legal in TCG, rejected in OCG
	if ang := lookup.Get(17782288); ang != nil && ang.OT == 2 {
		if got := tcg.MaxCopies(ang); got != 3 {
			t.Fatalf("TCG-only card %s TCG limit = %d, want 3", ang.Name, got)
		}
		if got := ocg.MaxCopies(ang); got != 0 {
			t.Fatalf("TCG-only card %s OCG limit = %d, want 0", ang.Name, got)
		}
	}

	// RepairDeckForBanlist strips Forbidden & over-limit cards and pads back to 40
	badDeck := &Deck{
		Name:  "illegal_test",
		Main:  []uint32{23434538, 23434538, 23434538, 41420027, 41420027, 41420027},
		Extra: []uint32{84815190, 29301450},
	}
	repaired, notes := RepairDeckForBanlist(badDeck, lookup, tcg)
	if len(notes) == 0 {
		t.Fatalf("expected repair notes for illegal deck")
	}
	if issues := ValidateWithBanlist(repaired, lookup, tcg); len(issues) != 0 {
		t.Fatalf("repaired deck still has TCG issues: %v", issues)
	}
	if len(repaired.Main) != 40 {
		t.Fatalf("repaired Main size = %d, want 40", len(repaired.Main))
	}
}

func TestAutoBuildDeckMetaCatalogTCGAndOCG(t *testing.T) {
	lookup, err := search.LoadCardLookup("../../data/card_index.db")
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}
	banlists, err := LoadBanlistCatalog("../../data/lflists")
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}
	catalog, err := LoadDeckTypeCatalog("../../data/deck_types.json")
	if err != nil {
		t.Fatalf("LoadDeckTypeCatalog: %v", err)
	}
	if len(catalog.DeckTypes) < 50 {
		t.Fatalf("expected >=50 offline meta deck types, got %d", len(catalog.DeckTypes))
	}

	cases := []struct {
		deckType string
		format   string
		optimize bool
	}{
		{"Elfnote", FormatTCG, true},
		{"Elfnote", FormatOCG, true},
		{"Angelechy", FormatTCG, false},
		{"Angelechy", FormatOCG, false}, // TCG-exclusive adapted to OCG: must still pass OCG validation!
		{"Sky Striker", FormatTCG, true},
		{"Branded", FormatOCG, true},
		{"Traptrix", FormatTCG, false},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for _, tc := range cases {
		res, err := AutoBuildDeck(ctx, lookup, catalog, banlists, nil, AutoBuildConfig{
			DeckType:       tc.deckType,
			Format:         tc.format,
			TargetMainSize: 40,
			TargetSideSize: 15,
			Optimize:       tc.optimize,
			Generations:    12,
			Seed:           77,
		})
		if err != nil {
			t.Fatalf("AutoBuildDeck(%s, %s): %v", tc.deckType, tc.format, err)
		}
		if res.SourceMode != "meta_catalog" {
			t.Errorf("AutoBuildDeck(%s, %s) SourceMode = %q, want meta_catalog", tc.deckType, tc.format, res.SourceMode)
		}
		if len(res.ValidationIssues) != 0 {
			t.Errorf("AutoBuildDeck(%s, %s) has banlist issues: %v", tc.deckType, tc.format, res.ValidationIssues)
		}
		if len(res.Deck.Main) != 40 {
			t.Errorf("AutoBuildDeck(%s, %s) Main=%d, want 40", tc.deckType, tc.format, len(res.Deck.Main))
		}
		if len(res.Deck.Extra) == 0 || len(res.Deck.Extra) > 15 {
			t.Errorf("AutoBuildDeck(%s, %s) Extra=%d, want 1..15", tc.deckType, tc.format, len(res.Deck.Extra))
		}
		if len(res.Deck.Side) > 15 {
			t.Errorf("AutoBuildDeck(%s, %s) Side=%d, want <=15", tc.deckType, tc.format, len(res.Deck.Side))
		}
		t.Logf("%-12s [%s] Main=%d Extra=%d Side=%d | >=1Starter=%.1f%% >=1HT=%.1f%% Syn=%.1f%% | adj=%d",
			res.DeckTypeName, res.Banlist.Name,
			res.Report.MainSize, res.Report.ExtraSize, res.Report.SideSize,
			res.Report.GoingFirst5.AtLeast1Starter*100,
			res.Report.GoingFirst5.AtLeast1HandTrap*100,
			res.Report.SynergyDensity*100,
			len(res.BanlistAdjustments))
	}
}

func TestAutoBuildDeckDynamicCustomArchetype(t *testing.T) {
	lookup, err := search.LoadCardLookup("../../data/card_index.db")
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}
	banlists, err := LoadBanlistCatalog("../../data/lflists")
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}
	catalog, err := LoadDeckTypeCatalog("../../data/deck_types.json")
	if err != nil {
		t.Fatalf("LoadDeckTypeCatalog: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Use an archetype guaranteed not to match the top-160 meta catalog by exact/contains name
	res, err := AutoBuildDeck(ctx, lookup, catalog, banlists, nil, AutoBuildConfig{
		DeckType:       "Gladiator Beast",
		Format:         FormatTCG,
		TargetMainSize: 40,
		TargetSideSize: 15,
		Optimize:       true,
		Generations:    10,
		Seed:           99,
	})
	if err != nil {
		t.Fatalf("AutoBuildDeck dynamic: %v", err)
	}
	if len(res.ValidationIssues) != 0 {
		t.Fatalf("dynamic deck has TCG banlist issues: %v", res.ValidationIssues)
	}
	if len(res.Deck.Main) != 40 {
		t.Fatalf("dynamic deck Main=%d, want 40", len(res.Deck.Main))
	}
	t.Logf("Dynamic %s (%s): Main=%d Extra=%d Side=%d | >=1Starter=%.1f%% Syn=%.1f%%",
		res.DeckTypeName, res.SourceMode, res.Report.MainSize, res.Report.ExtraSize, res.Report.SideSize,
		res.Report.GoingFirst5.AtLeast1Starter*100, res.Report.SynergyDensity*100)
}

func TestOptimizeRatiosRespectsBanlist(t *testing.T) {
	lookup, err := search.LoadCardLookup("../../data/card_index.db")
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}
	banlists, err := LoadBanlistCatalog("../../data/lflists")
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}
	tcg := banlists.Get(FormatTCG)

	base, err := LoadYDK("../../decks/starter_warrior.ydk")
	if err != nil {
		t.Fatalf("LoadYDK: %v", err)
	}
	// Inject illegal TCG cards into base deck: 3x Maxx "C", 2x extra Solemn Judgment, 1x Baronne de Fleur
	base.Main = append(base.Main, 23434538, 23434538, 23434538, 41420027, 41420027)
	base.Extra = append(base.Extra, 84815190)

	if len(ValidateWithBanlist(base, lookup, tcg)) == 0 {
		t.Fatalf("expected injected base deck to be illegal on TCG")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	res, err := OptimizeRatios(ctx, base, nil, lookup, OptConfig{
		TargetMainSize: 40,
		PopulationSize: 24,
		Generations:    15,
		Seed:           123,
		Banlist:        tcg,
	})
	if err != nil {
		t.Fatalf("OptimizeRatios: %v", err)
	}
	if issues := ValidateWithBanlist(res.AfterDeck, lookup, tcg); len(issues) != 0 {
		t.Fatalf("banlist-aware OptimizeRatios produced illegal deck: %v", issues)
	}
}

func TestAutoBuildHeadlessTurn1Simulation(t *testing.T) {
	lookup, err := search.LoadCardLookup("../../data/card_index.db")
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}
	banlists, err := LoadBanlistCatalog("../../data/lflists")
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}
	catalog, err := LoadDeckTypeCatalog("../../data/deck_types.json")
	if err != nil {
		t.Fatalf("LoadDeckTypeCatalog: %v", err)
	}
	env, err := ocgcore.NewEnv("../../data/cards.cdb", "../../third_party/scripts")
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	defer env.Close()
	pool, err := ocgcore.NewWorkerPool(env, 4)
	if err != nil {
		t.Fatalf("NewWorkerPool: %v", err)
	}
	defer pool.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	res, err := AutoBuildDeck(ctx, lookup, catalog, banlists, pool, AutoBuildConfig{
		DeckType:       "Elfnote",
		Format:         FormatTCG,
		TargetMainSize: 40,
		Optimize:       false,
		SimHands:       8,
		Seed:           2026,
	})
	if err != nil {
		t.Fatalf("AutoBuildDeck + Sim: %v", err)
	}
	if len(res.ValidationIssues) != 0 {
		t.Fatalf("unexpected validation issues: %v", res.ValidationIssues)
	}
	if res.Sim == nil || res.Sim.HandsSimulated != 8 {
		t.Fatalf("expected 8 simulated Turn-1 hands, got %+v", res.Sim)
	}
	t.Logf("Elfnote TCG Turn-1 Sim (8 hands): Playable=%.1f%% AvgScore=%.2f AvgMon=%.2f AvgBack=%.2f",
		res.Sim.PlayableRate*100, res.Sim.AvgBoardScore, res.Sim.AvgMonsters, res.Sim.AvgBackrow)

	// Verify AutoBuildDeck with Optimize=true + SimHands>0 wires pool into OptimizeRatios and reuses AfterSim.
	resOpt, err := AutoBuildDeck(ctx, lookup, catalog, banlists, pool, AutoBuildConfig{
		DeckType:       "Elfnote",
		Format:         FormatTCG,
		TargetMainSize: 40,
		Optimize:       true,
		Generations:    10,
		SimHands:       8,
		Seed:           2026,
	})
	if err != nil {
		t.Fatalf("AutoBuildDeck + Optimize + Sim: %v", err)
	}
	if len(resOpt.ValidationIssues) != 0 {
		t.Fatalf("unexpected validation issues: %v", resOpt.ValidationIssues)
	}
	if resOpt.OptResult == nil || resOpt.OptResult.AfterSim == nil || resOpt.Sim != resOpt.OptResult.AfterSim {
		t.Fatalf("expected AutoBuildDeck to wire pool into OptimizeRatios and reuse OptResult.AfterSim")
	}
}

func TestMasterDuelBanlistReleasedPoolAndAutoBuild(t *testing.T) {
	lookup, err := search.LoadCardLookup("../../data/card_index.db")
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}
	banlists, err := LoadBanlistCatalog("../../data/lflists")
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}
	catalog, err := LoadDeckTypeCatalog("../../data/deck_types.json")
	if err != nil {
		t.Fatalf("LoadDeckTypeCatalog: %v", err)
	}

	md := banlists.Get(FormatMD)
	if md == nil || md.Format != FormatMD {
		t.Fatalf("expected Master Duel banlist, got %+v", md)
	}
	sum := md.Summary()
	if sum.Forbidden < 50 || sum.ReleasedCount < 10000 {
		t.Fatalf("expected populated MD banlist & released pool, got %+v", sum)
	}

	// Maxx "C" (23434538): Limited to 1 on Dec 2026 Master Duel banlist
	if got := md.MaxCopies(lookup.Get(23434538)); got != 1 {
		t.Fatalf("Maxx C MD limit = %d, want 1", got)
	}
	// Called by the Grave (24224830): Forbidden on Dec 2026 Master Duel banlist
	if got := md.MaxCopies(lookup.Get(24224830)); got != 0 {
		t.Fatalf("Called by the Grave MD limit = %d, want 0", got)
	}
	// Baronne de Fleur (84815190): Released & Unlimited in Master Duel
	if got := md.MaxCopies(lookup.Get(84815190)); got != 3 {
		t.Fatalf("Baronne de Fleur MD limit = %d, want 3", got)
	}
	// Angelechy Problem (17782288): Not yet released in Master Duel
	if ang := lookup.Get(17782288); ang != nil {
		if md.IsFormatLegal(ang) || md.MaxCopies(ang) != 0 {
			t.Fatalf("unreleased card %s should be rejected in Master Duel", ang.Name)
		}
	}

	// Verify Master Duel top-tier rankings sort MD power decks first
	mdSums := catalog.Summaries(FormatMD)
	if len(mdSums) < 50 || mdSums[0].MDPower <= 0 {
		t.Fatalf("expected Master Duel power-ranked deck types, top=%+v", mdSums[0])
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for _, dt := range []string{"Sacred Beast", "Branded Chaos Ritual", "Yummy", "Elfnote", "Rikka", "Angelechy", "Gladiator Beast"} {
		res, err := AutoBuildDeck(ctx, lookup, catalog, banlists, nil, AutoBuildConfig{
			DeckType:       dt,
			Format:         FormatMD,
			TargetMainSize: 40,
			Optimize:       true,
			Generations:    10,
			Seed:           2026,
		})
		if err != nil {
			t.Fatalf("AutoBuildDeck(%s, md): %v", dt, err)
		}
		if len(res.ValidationIssues) != 0 {
			t.Errorf("AutoBuildDeck(%s, md) has MD issues: %v", dt, res.ValidationIssues)
		}
		if len(res.Deck.Main) != 40 {
			t.Errorf("AutoBuildDeck(%s, md) Main=%d, want 40", dt, len(res.Deck.Main))
		}
		if len(res.Deck.Side) != 0 {
			t.Errorf("AutoBuildDeck(%s, md) Side=%d, want 0 (Master Duel Bo1)", dt, len(res.Deck.Side))
		}
		for _, code := range append(append([]uint32(nil), res.Deck.Main...), res.Deck.Extra...) {
			cd := lookup.Get(code)
			if !md.IsFormatLegal(cd) {
				t.Errorf("AutoBuildDeck(%s, md) included unreleased MD card %s (%d)", dt, cd.Name, code)
			}
		}
		t.Logf("MD %-22s (%s) Main=%d Extra=%d Side=%d | >=1Starter=%.1f%% Syn=%.1f%% | adj=%d",
			res.DeckTypeName, res.SourceMode,
			res.Report.MainSize, res.Report.ExtraSize, res.Report.SideSize,
			res.Report.GoingFirst5.AtLeast1Starter*100,
			res.Report.SynergyDensity*100,
			len(res.BanlistAdjustments))
	}
}

func TestFilterCompatibleStaplesAttributeAndFusionLocks(t *testing.T) {
	lookup := &search.CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			// Blue-Eyes core (LIGHT)
			89631139: {ID: 89631139, Name: "Blue-Eyes White Dragon", Type: protocol.TypeMonster | protocol.TypeNormal, Attribute: protocol.AttributeLight, Race: 0x2000},
			8240199:  {ID: 8240199, Name: "Sage with Eyes of Blue", Type: protocol.TypeMonster | protocol.TypeEffect | protocol.TypeTuner, Attribute: protocol.AttributeLight, Race: 0x2},
			59822133: {ID: 59822133, Name: "Blue-Eyes Spirit Dragon", Type: protocol.TypeMonster | protocol.TypeEffect | protocol.TypeSynchro, Attribute: protocol.AttributeLight, Race: 0x2000},
			// Snake-Eye / Tearlaments core (FIRE / DARK / WATER)
			99188141: {ID: 99188141, Name: "Snake-Eye Ash", Type: protocol.TypeMonster | protocol.TypeEffect, Attribute: protocol.AttributeFire, Race: 0x80},
			572850:   {ID: 572850, Name: "Tearlaments Scheiren", Type: protocol.TypeMonster | protocol.TypeEffect, Attribute: protocol.AttributeDark, Race: 0x40},
			73956664: {ID: 73956664, Name: "Tearlaments Reinoheart", Type: protocol.TypeMonster | protocol.TypeEffect, Attribute: protocol.AttributeWater, Race: 0x1},
			// Generic Spell
			10045474: {ID: 10045474, Name: "Infinite Impermanence", Type: protocol.TypeTrap},
			24299458: {ID: 24299458, Name: "Forbidden Droplet", Type: protocol.TypeSpell | protocol.TypeQuickPlay},
			// Fusion target
			11765832: {ID: 11765832, Name: "Garura, Wings of Resonant Life", Type: protocol.TypeMonster | protocol.TypeEffect | protocol.TypeFusion, Attribute: protocol.AttributeDark, Race: 0x200},
			// Staples under test
			codeDominusImpulse: {ID: codeDominusImpulse, Name: "Dominus Impulse", Type: protocol.TypeTrap},
			codeDominusPurge:   {ID: codeDominusPurge, Name: "Dominus Purge", Type: protocol.TypeTrap},
			codeSuperPoly:      {ID: codeSuperPoly, Name: "Super Polymerization", Type: protocol.TypeSpell | protocol.TypeQuickPlay},
		},
	}

	cands := []uint32{10045474, codeDominusImpulse, codeDominusPurge, codeSuperPoly}
	contains := func(list []uint32, target uint32) bool {
		for _, c := range list {
			if c == target {
				return true
			}
		}
		return false
	}

	// 1. Blue-Eyes (LIGHT effect monsters, Synchro Extra Deck, no Fusion) ->
	//    excludes Dominus Impulse and Super Poly, keeps Dominus Purge & Imperm.
	blueEyes := &Deck{
		Main:  []uint32{89631139, 8240199},
		Extra: []uint32{59822133},
	}
	gotBE := FilterCompatibleStaples(cands, blueEyes, lookup)
	if contains(gotBE, codeDominusImpulse) {
		t.Fatalf("expected Dominus Impulse to be excluded for LIGHT Blue-Eyes deck, got %v", gotBE)
	}
	if !contains(gotBE, codeDominusPurge) {
		t.Fatalf("expected Dominus Purge to remain allowed for pure LIGHT Blue-Eyes deck, got %v", gotBE)
	}
	if contains(gotBE, codeSuperPoly) {
		t.Fatalf("expected Super Polymerization to be excluded when Extra Deck has no Fusion targets, got %v", gotBE)
	}

	// 2. Snake-Eye / Tearlaments (FIRE/DARK/WATER effect monsters + Garura Fusion in Extra) ->
	//    excludes Dominus Purge, keeps Dominus Impulse & Super Poly.
	snakeTear := &Deck{
		Main:  []uint32{99188141, 572850, 73956664},
		Extra: []uint32{11765832},
	}
	gotST := FilterCompatibleStaples(cands, snakeTear, lookup)
	if contains(gotST, codeDominusPurge) {
		t.Fatalf("expected Dominus Purge to be excluded for DARK/FIRE/WATER deck, got %v", gotST)
	}
	if !contains(gotST, codeDominusImpulse) {
		t.Fatalf("expected Dominus Impulse to remain allowed for DARK/FIRE/WATER deck, got %v", gotST)
	}
	if !contains(gotST, codeSuperPoly) {
		t.Fatalf("expected Super Polymerization to be allowed when Extra Deck has Fusion target Garura, got %v", gotST)
	}

	// 3. Spell/Trap deck with no conflicting monster attributes -> keeps both Dominus Impulse and Dominus Purge.
	spellOnly := &Deck{
		Main: []uint32{10045474, 24299458},
	}
	gotSpell := FilterCompatibleStaples(cands, spellOnly, lookup)
	if !contains(gotSpell, codeDominusImpulse) || !contains(gotSpell, codeDominusPurge) {
		t.Fatalf("expected both Dominus traps available when no conflicting attributes exist, got %v", gotSpell)
	}

	// 4. Explicitly user-seeded Dominus Impulse in a LIGHT deck is preserved.
	seededBE := &Deck{
		Main: []uint32{8240199, codeDominusImpulse},
	}
	if !StapleCompatibleWithDeck(codeDominusImpulse, seededBE, lookup) {
		t.Fatalf("expected explicitly seeded Dominus Impulse to remain compatible")
	}
}

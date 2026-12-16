package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"edopbot/internal/deckbuilder"
	"edopbot/internal/deckoptui"
	"edopbot/internal/ocgcore"
	"edopbot/internal/search"
)

func main() {
	deckPath := flag.String("deck", "./decks/starter_warrior.ydk", "Path to input .ydk deck")
	indexPath := flag.String("index", "./data/card_index.db", "Path to card_index.db")
	cdbPath := flag.String("cdb", "./data/cards.cdb", "Path to cards.cdb")
	jaCDBPath := flag.String("cdb-ja", "./data/cards_ja.cdb", "Optional offline Japanese cards.cdb for local Japanese name/text search")
	stringsENPath := flag.String("strings-en", "", "Optional override path to English strings.conf (defaults to embedded setcodes)")
	stringsJAPath := flag.String("strings-ja", "", "Optional override path to Japanese strings.conf (defaults to embedded setcodes)")
	picsDir := flag.String("pics", "./pics", "Optional local EDOPro pics/ directory for offline card artwork")
	artDBPath := flag.String("art-db", "./data/card_art.db", "Path to local SQLite offline card artwork database")
	scriptsDir := flag.String("scripts", "./third_party/scripts", "Path to CardScripts directory")
	lflistsDir := flag.String("lflists", "./data/lflists", "Optional directory of EDOPro .lflist.conf banlists")
	deckTypesPath := flag.String("deck-types", "./data/deck_types.json", "Optional offline deck_types.json catalog override")
	format := flag.String("format", "tcg", "Banlist format: tcg, ocg, md (Master Duel), or none")
	autoBuild := flag.String("autobuild", "", "Auto-build a banlist-legal deck for the given archetype or 'A + B' combo")
	autoBuildFromDeck := flag.Bool("autobuild-from-deck", false, "Auto-build a full legal deck around the manually added seed cards in -deck")
	listDeckTypes := flag.Bool("list-deck-types", false, "List offline Yu-Gi-Oh Meta deck-types for the selected -format and exit")
	updateMeta := flag.Bool("update-meta", false, "Download latest TCG/OCG/Master Duel banlists, meta deck-types, and offline Japanese DB into ./data")
	guiMode := flag.Bool("gui", false, "Launch native desktop GUI window (powered by github.com/egoist/mygo)")
	serveAddr := flag.String("serve", "", "Serve local offline Web UI on addr (e.g. 127.0.0.1:8080)")
	optimize := flag.Bool("optimize", false, "Run seeded GA + hill-climbing ratio optimizer in CLI mode")
	targetSize := flag.Int("target-size", 40, "Target Main Deck size for optimizer/auto-build (40..60, or 0 for meta avg)")
	sideSize := flag.Int("side-size", 15, "Target Side Deck size for auto-build (0..15)")
	gens := flag.Int("gens", 35, "GA generations")
	simHands := flag.Int("sim-hands", 64, "Number of headless Turn-1 test hands to simulate (0 to skip)")
	oppHTRate := flag.Float64("opp-ht-rate", 0.0, "Opponent hand-trap stress-test rate [0.0..1.0] during Turn-1 sim")
	synergySwaps := flag.Bool("synergy-swaps", true, "Allow synergy-backed card swap mutations during GA optimization")
	seed := flag.Uint64("seed", 42, "Deterministic RNG seed")
	outPath := flag.String("out", "", "Optional output path to save built/optimized .ydk")
	flag.Parse()

	if *updateMeta {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		log.Printf("Updating offline TCG/OCG/Master Duel banlists, meta deck-types, and Japanese card DB...")
		res, err := deckbuilder.UpdateMetaData(ctx, deckbuilder.UpdateMetaConfig{
			CDBPath:       *cdbPath,
			JACDBPath:     *jaCDBPath,
			LFListsDir:    *lflistsDir,
			DeckTypesPath: *deckTypesPath,
		})
		if err != nil {
			log.Fatalf("UpdateMetaData: %v", err)
		}
		fmt.Printf("Updated offline data (%s) in %s:\n", res.UpdatedAt, res.Elapsed)
		fmt.Printf("  TCG Banlist : %s\n", res.TCGBanlist)
		fmt.Printf("  OCG Banlist : %s\n", res.OCGBanlist)
		fmt.Printf("  MD Banlist  : %s (%dF / %dL / %dS, %d released cards)\n",
			res.MDBanlist, res.MDForbidden, res.MDLimited, res.MDSemiLimited, res.MDReleased)
		fmt.Printf("  Deck-Types  : %d unified TCG/OCG/MD archetypes\n", res.DeckTypesCount)
		if !*listDeckTypes && !*guiMode && *serveAddr == "" && strings.TrimSpace(*autoBuild) == "" && !*autoBuildFromDeck && !*optimize {
			return
		}
	}

	banlists, err := deckbuilder.LoadBanlistCatalog(*lflistsDir)
	if err != nil {
		log.Fatalf("LoadBanlistCatalog(%s): %v", *lflistsDir, err)
	}
	catalog, err := deckbuilder.LoadDeckTypeCatalog(*deckTypesPath)
	if err != nil {
		log.Fatalf("LoadDeckTypeCatalog(%s): %v", *deckTypesPath, err)
	}

	if *listDeckTypes {
		bl := banlists.Get(*format)
		fmt.Printf("=== Offline Deck-Types (Reference: %s | Format: %s) ===\n", catalog.Source, bl.Name)
		sums := catalog.Summaries(*format)
		for i, dt := range sums {
			if i >= 60 {
				fmt.Printf("... (%d total deck-types in offline catalog; any custom archetype name also supported)\n", len(sums))
				break
			}
			if bl.Format == deckbuilder.FormatMD {
				fmt.Printf("  %2d. %-28s  MDPwr=%4.1f  MDTops=%3d  AvgMain=%d  id=%s\n",
					i+1, dt.Name, dt.MDPower, dt.MDTops, dt.AvgMainMD, dt.ID)
			} else {
				fmt.Printf("  %2d. %-28s  TCG=%3d  OCG=%3d  MD=%3d  AvgMain(T/O/M)=%d/%d/%d  id=%s\n",
					i+1, dt.Name, dt.TCGTops, dt.OCGTops, dt.MDTops, dt.AvgMainTCG, dt.AvgMainOCG, dt.AvgMainMD, dt.ID)
			}
		}
		return
	}

	lookup, err := search.LoadCardLookup(*indexPath)
	if err != nil {
		log.Fatalf("LoadCardLookup(%s): %v", *indexPath, err)
	}

	dataDir := filepath.Dir(*deckTypesPath)
	strEN := *stringsENPath
	if strEN == "" {
		strEN = filepath.Join(dataDir, "strings_en.conf")
	}
	strJA := *stringsJAPath
	if strJA == "" {
		strJA = filepath.Join(dataDir, "strings_ja.conf")
	}
	locale := deckbuilder.LoadOfflineLocaleData(
		*jaCDBPath,
		strEN,
		strJA,
	)

	var pool *ocgcore.WorkerPool
	if *simHands > 0 || *serveAddr != "" || *guiMode {
		env, err := ocgcore.NewEnv(*cdbPath, *scriptsDir)
		if err != nil {
			log.Printf("Warning: ocgcore unavailable (%v); Turn-1 simulation disabled", err)
		} else {
			defer env.Close()
			if p, perr := ocgcore.NewWorkerPool(env, 0); perr == nil {
				pool = p
				defer pool.Close()
			}
		}
	}

	uiCfg := deckoptui.Config{
		DefaultDeckPath: *deckPath,
		DefaultFormat:   *format,
		CDBPath:         *cdbPath,
		JACDBPath:       *jaCDBPath,
		StringsENPath:   strEN,
		StringsJAPath:   strJA,
		PicsDir:         *picsDir,
		ArtDBPath:       *artDBPath,
		LFListsDir:      *lflistsDir,
		DeckTypesPath:   *deckTypesPath,
		Lookup:          lookup,
		Catalog:         catalog,
		Banlists:        banlists,
		Locale:          locale,
		Pool:            pool,
	}

	if *guiMode {
		log.Printf("Launching MyGo Desktop GUI (offline JP cards: %d)...", locale.JACount())
		if err := deckoptui.RunDesktopApp(uiCfg); err != nil {
			log.Fatalf("RunDesktopApp: %v", err)
		}
		return
	}

	if *serveAddr != "" {
		handler := deckoptui.NewHandler(uiCfg)
		log.Printf("Serving 100%% Offline Deck Builder & Optimizer UI at http://%s (offline JP cards: %d)", *serveAddr, locale.JACount())
		if err := http.ListenAndServe(*serveAddr, handler); err != nil {
			log.Fatalf("http server: %v", err)
		}
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	bl := banlists.Get(*format)

	if *autoBuildFromDeck {
		seedDeck, err := deckbuilder.LoadYDK(*deckPath)
		if err != nil {
			log.Fatalf("LoadYDK(%s): %v", *deckPath, err)
		}
		res, err := deckbuilder.AutoBuildFromSeedDeck(ctx, seedDeck, lookup, catalog, banlists, pool, deckbuilder.AutoBuildConfig{
			Format:          *format,
			Banlist:         bl,
			TargetMainSize:  *targetSize,
			TargetSideSize:  *sideSize,
			PreserveSeeds:   true,
			Optimize:        *optimize,
			Generations:     *gens,
			SimHands:        *simHands,
			OppHandTrapRate: *oppHTRate,
			Seed:            *seed,
		})
		if err != nil {
			log.Fatalf("AutoBuildFromSeedDeck: %v", err)
		}
		fmt.Printf("=== Seed-Based Auto-Build: %s (%s | mode=%s) ===\n",
			res.DeckTypeName, res.Banlist.Name, res.SourceMode)
		for _, adj := range res.BanlistAdjustments {
			fmt.Printf("  * %s\n", adj)
		}
		printReport(res.Deck.Name, res.Report, res.Sim)
		if *outPath != "" {
			if err := deckbuilder.SaveYDK(*outPath, res.Deck); err != nil {
				log.Fatalf("SaveYDK(%s): %v", *outPath, err)
			}
			fmt.Printf("\nSaved auto-built deck to %s\n", *outPath)
		}
		return
	}

	if strings.TrimSpace(*autoBuild) != "" {
		res, err := deckbuilder.AutoBuildDeck(ctx, lookup, catalog, banlists, pool, deckbuilder.AutoBuildConfig{
			DeckType:        *autoBuild,
			Format:          *format,
			Banlist:         bl,
			TargetMainSize:  *targetSize,
			TargetSideSize:  *sideSize,
			Optimize:        *optimize,
			Generations:     *gens,
			SimHands:        *simHands,
			OppHandTrapRate: *oppHTRate,
			Seed:            *seed,
		})
		if err != nil {
			log.Fatalf("AutoBuildDeck: %v", err)
		}
		fmt.Printf("=== Auto-Deck Build: %s (%s | mode=%s) ===\n",
			res.DeckTypeName, res.Banlist.Name, res.SourceMode)
		if len(res.ValidationIssues) == 0 {
			fmt.Printf("Banlist Check: LEGAL (%s)\n", res.Banlist.Name)
		} else {
			fmt.Printf("Banlist Check: %d issue(s):\n", len(res.ValidationIssues))
			for _, iss := range res.ValidationIssues {
				fmt.Printf("  - %s\n", iss)
			}
		}
		if len(res.BanlistAdjustments) > 0 {
			fmt.Println("Banlist Adjustments:")
			for _, adj := range res.BanlistAdjustments {
				fmt.Printf("  * %s\n", adj)
			}
		}
		if res.OptResult != nil {
			fmt.Printf("GA Ratio Polish Fitness: %.2f -> %.2f\n", res.OptResult.BeforeFitness, res.OptResult.AfterFitness)
		}
		printReport(res.Deck.Name, res.Report, res.Sim)
		if *outPath != "" {
			if err := deckbuilder.SaveYDK(*outPath, res.Deck); err != nil {
				log.Fatalf("SaveYDK(%s): %v", *outPath, err)
			}
			fmt.Printf("\nSaved auto-built deck to %s\n", *outPath)
		}
		return
	}

	deck, err := deckbuilder.LoadYDK(*deckPath)
	if err != nil {
		log.Fatalf("LoadYDK(%s): %v", *deckPath, err)
	}

	if *optimize {
		res, err := deckbuilder.OptimizeRatios(ctx, deck, pool, lookup, deckbuilder.OptConfig{
			TargetMainSize:    *targetSize,
			Generations:       *gens,
			SimHands:          *simHands,
			OppHandTrapRate:   *oppHTRate,
			AllowSynergySwaps: *synergySwaps,
			Seed:              *seed,
			Banlist:           bl,
		})
		if err != nil {
			log.Fatalf("OptimizeRatios: %v", err)
		}
		fmt.Printf("=== GA Ratio Optimization (%s | Banlist: %s) ===\n", deck.Name, bl.Name)
		fmt.Printf("Fitness: %.2f -> %.2f\n", res.BeforeFitness, res.AfterFitness)
		printReport("Before", res.BeforeReport, res.BeforeSim)
		printReport("After", res.AfterReport, res.AfterSim)
		if issues := deckbuilder.ValidateWithBanlist(res.AfterDeck, lookup, bl); len(issues) == 0 {
			fmt.Printf("\nBanlist Check: LEGAL (%s)\n", bl.Name)
		} else {
			fmt.Printf("\nBanlist Issues (%s):\n", bl.Name)
			for _, iss := range issues {
				fmt.Printf("  - %s\n", iss)
			}
		}
		if len(res.Diffs) > 0 {
			fmt.Println("\nRatio Changes:")
			for _, d := range res.Diffs {
				tag := ""
				if d.Before == 0 && d.After > 0 {
					tag = " [NEW SYNERGY]"
				}
				fmt.Printf("  %-36s %d -> %d%s\n", d.Name, d.Before, d.After, tag)
			}
		}
		if *outPath != "" {
			if err := deckbuilder.SaveYDK(*outPath, res.AfterDeck); err != nil {
				log.Fatalf("SaveYDK(%s): %v", *outPath, err)
			}
			fmt.Printf("\nSaved optimized deck to %s\n", *outPath)
		}
		return
	}

	rep := deckbuilder.AnalyzeDeck(deck, lookup)
	var simRep *deckbuilder.Turn1Report
	if *simHands > 0 && pool != nil {
		s, err := deckbuilder.SimulateTurn1(ctx, deck, pool, lookup, deckbuilder.Turn1Config{
			Hands:           *simHands,
			Seed:            *seed,
			OppHandTrapRate: *oppHTRate,
		})
		if err != nil {
			log.Fatalf("SimulateTurn1: %v", err)
		}
		simRep = &s
	}
	printReport(deck.Name, rep, simRep)
	if issues := deckbuilder.ValidateWithBanlist(deck, lookup, bl); len(issues) == 0 {
		fmt.Printf("  Banlist (%s): LEGAL\n", bl.Name)
	} else {
		fmt.Printf("  Banlist (%s): %d issue(s):\n", bl.Name, len(issues))
		for _, iss := range issues {
			fmt.Printf("    - %s\n", iss)
		}
	}
}

func printReport(label string, rep deckbuilder.DeckReport, sim *deckbuilder.Turn1Report) {
	fmt.Printf("\n[%s] Main=%d Extra=%d Side=%d | Synergy=%.1f%%\n",
		label, rep.MainSize, rep.ExtraSize, rep.SideSize, rep.SynergyDensity*100)
	fmt.Printf("  Going 1st (5c): >=1 Starter=%.1f%% | Starter+Ext=%.1f%% | >=1 HT=%.1f%% | Brick=%.1f%% | DupHOPT=%.1f%%\n",
		rep.GoingFirst5.AtLeast1Starter*100,
		rep.GoingFirst5.StarterAndExtend*100,
		rep.GoingFirst5.AtLeast1HandTrap*100,
		rep.GoingFirst5.BrickHand*100,
		rep.GoingFirst5.DuplicateHOPTRate*100)
	fmt.Printf("  Going 2nd (6c): >=1 Starter=%.1f%% | >=1 Breaker=%.1f%% | >=1 HT=%.1f%%\n",
		rep.GoingSecond6.AtLeast1Starter*100,
		rep.GoingSecond6.AtLeast1Breaker*100,
		rep.GoingSecond6.AtLeast1HandTrap*100)
	if len(rep.ExtraAudit.Warnings) > 0 {
		fmt.Printf("  Extra Deck Audit Warnings (%d):\n", len(rep.ExtraAudit.Warnings))
		for _, w := range rep.ExtraAudit.Warnings {
			fmt.Printf("    ! %s\n", w)
		}
	}
	if len(rep.Garnets) > 0 {
		fmt.Printf("  Detected Garnets (%d):\n", len(rep.Garnets))
		for _, g := range rep.Garnets {
			fmt.Printf("    * %dx %s (referenced by %s)\n", g.Copies, g.Name, strings.Join(g.ReferencedBy, ", "))
		}
	}
	if sim != nil {
		htStr := ""
		if sim.HandsDisrupted > 0 {
			htStr = fmt.Sprintf(" | PlayThroughHT=%.1f%% (%d disrupted)", sim.PlayThroughHTRate*100, sim.HandsDisrupted)
		}
		fmt.Printf("  Turn-1 Sim (%d hands): Playable=%.1f%% | AvgScore=%.2f | AvgMon=%.2f | AvgBackrow=%.2f | AvgDisrupt=%.2f | AvgDead=%.2f%s\n",
			sim.HandsSimulated, sim.PlayableRate*100, sim.AvgBoardScore, sim.AvgMonsters, sim.AvgBackrow, sim.AvgDisruptions, sim.AvgDeadCards, htStr)
		if len(sim.TopDeadCards) > 0 {
			fmt.Println("  Top Dead Cards:")
			limit := len(sim.TopDeadCards)
			if limit > 5 {
				limit = 5
			}
			for i := 0; i < limit; i++ {
				dc := sim.TopDeadCards[i]
				brickTag := ""
				if dc.IsBrick {
					brickTag = " [BRICK]"
				}
				fmt.Printf("    - %-32s dead in %.1f%% (%d/%d hands)%s\n",
					dc.Name, dc.DeadRate*100, dc.DeadHands, sim.HandsSimulated, brickTag)
			}
		}
	}
}

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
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
	batchDecks := flag.String("batch", "", "Batch auto-build comma-separated archetypes/hybrids (e.g. 'Sky Striker,Blue-Eyes,Maliss')")
	batchTop := flag.Int("batch-top", 0, "Batch auto-build the top N meta archetypes for -format from deck_types.json")
	batchOut := flag.String("batch-out", "./decks/batch", "Output directory for batch-built .ydk files and batch_manifest.json")
	batchWorkers := flag.Int("batch-workers", 0, "Parallel workers for batch deck building (0 = auto)")
	batchSkipExisting := flag.Bool("batch-skip-existing", false, "Skip archetypes whose .ydk already exists in -batch-out")
	brewMode := flag.Bool("brew", false, "Discover novel off-meta hybrid decks (or build around -brew-seed-card) via CardInteractionGraph")
	brewSeedCard := flag.String("brew-seed-card", "", "Optional card name or ID for -brew build-around-one-card mode")
	brewCount := flag.Int("brew-count", 5, "Number of off-meta decks to brew in -brew mode")
	brewOut := flag.String("brew-out", "./decks/brewed", "Output directory for brewed .ydk files and brew_manifest.json")
	brewExcludeMeta := flag.Bool("brew-exclude-meta", true, "Exclude top catalog meta archetypes in -brew novel hybrid mode")
	listDeckTypes := flag.Bool("list-deck-types", false, "List offline Yu-Gi-Oh Meta deck-types for the selected -format and exit")
	updateMeta := flag.Bool("update-meta", false, "Download latest TCG/OCG/Master Duel banlists, meta deck-types, and offline Japanese DB into ./data")
	rotkURL := flag.String("rotk-url", "", "Optional comma-separated Road of the King report URL(s) or local saved .html file(s) for -update-meta")
	guiMode := flag.Bool("gui", false, "Launch native desktop GUI window (powered by github.com/egoist/mygo)")
	serveAddr := flag.String("serve", "", "Serve local offline Web UI on addr (e.g. 127.0.0.1:8080)")
	optimize := flag.Bool("optimize", false, "Run seeded GA + hill-climbing ratio optimizer in CLI mode")
	targetSize := flag.Int("target-size", 40, "Target Main Deck size for optimizer/auto-build (40..60, or 0 for meta avg)")
	sideSize := flag.Int("side-size", 15, "Target Side Deck size for auto-build (0..15)")
	gens := flag.Int("gens", 35, "GA generations")
	simHands := flag.Int("sim-hands", 64, "Number of headless Turn-1 test hands to simulate (0 to skip)")
	oppHTRate := flag.Float64("opp-ht-rate", 0.0, "Opponent hand-trap stress-test rate [0.0..1.0] during Turn-1 sim")
	synergySwaps := flag.Bool("synergy-swaps", true, "Allow synergy-backed card swap mutations during GA optimization")
	compileCombos := flag.String("compile-combos", "", "Compile an offline Turn-1 ComboBook JSON for -deck and write it to this path")
	comboHands := flag.Int("combo-hands", 24, "Number of sampled opening hands for -compile-combos")
	comboDepth := flag.Int("combo-depth", 8, "Max Main Phase beam depth for -compile-combos")
	seed := flag.Uint64("seed", 42, "Deterministic RNG seed")
	outPath := flag.String("out", "", "Optional output path to save built/optimized .ydk")
	flag.Parse()

	if *updateMeta {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		log.Printf("Updating offline TCG/OCG/Master Duel banlists, meta deck-types, and Japanese card DB...")
		var rotkURLs []string
		for _, part := range strings.Split(*rotkURL, ",") {
			if p := strings.TrimSpace(part); p != "" {
				rotkURLs = append(rotkURLs, p)
			}
		}
		res, err := deckbuilder.UpdateMetaData(ctx, deckbuilder.UpdateMetaConfig{
			CDBPath:        *cdbPath,
			JACDBPath:      *jaCDBPath,
			LFListsDir:     *lflistsDir,
			DeckTypesPath:  *deckTypesPath,
			ROTKReportURLs: rotkURLs,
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
		if res.YGOPRODeckTCGDecks > 0 || res.YGOPRODeckOCGDecks > 0 {
			fmt.Printf("  YGOPRODeck  : %d TCG + %d OCG tournament decks merged\n", res.YGOPRODeckTCGDecks, res.YGOPRODeckOCGDecks)
		}
		if res.MyCardCards > 0 || res.MyCardArchetypes > 0 {
			fmt.Printf("  MyCard OCG  : %d ranked card stats, %d archetypes (%d enriched)\n", res.MyCardCards, res.MyCardArchetypes, res.MyCardMatched)
		}
		if res.ROTKReports > 0 {
			fmt.Printf("  RoadOfKing  : %d OCG report(s), %d decks tabulated, %d archetypes merged\n", res.ROTKReports, res.ROTKDecks, res.ROTKMatched)
		}
		for _, w := range res.Warnings {
			fmt.Printf("  Warning     : %s\n", w)
		}
		if !*listDeckTypes && !*guiMode && *serveAddr == "" && strings.TrimSpace(*autoBuild) == "" && !*autoBuildFromDeck && strings.TrimSpace(*batchDecks) == "" && *batchTop <= 0 && !*brewMode && strings.TrimSpace(*brewSeedCard) == "" && !*optimize {
			return
		}
	}

	banlists, err := deckbuilder.LoadBanlistCatalog(*lflistsDir)
	if err != nil {
		log.Fatalf("LoadBanlistCatalog(%s): %v", *lflistsDir, err)
	}
	if fi, stErr := os.Stat(*deckTypesPath); stErr != nil || fi.IsDir() || fi.Size() == 0 {
		*deckTypesPath = search.ResolveDataAssetPath(filepath.Dir(*indexPath), "deck_types.json")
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
			} else if dt.ROTKTops > 0 {
				fmt.Printf("  %2d. %-28s  TCG=%3d  OCG=%3d (ROTK=%2d/%.1f%%)  MD=%3d  id=%s\n",
					i+1, dt.Name, dt.TCGTops, dt.OCGTops, dt.ROTKTops, dt.ROTKShare, dt.MDTops, dt.ID)
			} else {
				fmt.Printf("  %2d. %-28s  TCG=%3d  OCG=%3d  MD=%3d  AvgMain(T/O/M)=%d/%d/%d  id=%s\n",
					i+1, dt.Name, dt.TCGTops, dt.OCGTops, dt.MDTops, dt.AvgMainTCG, dt.AvgMainOCG, dt.AvgMainMD, dt.ID)
			}
		}
		return
	}

	lookup, err := search.LoadCardLookupWithCDB(*indexPath, *cdbPath)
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

	var artStore *deckoptui.OfflineArtStore
	if *guiMode || *serveAddr != "" {
		picsDirs := deckoptui.DefaultLocalPicsDirs(*picsDir, *cdbPath)
		artStore, err = deckoptui.NewOfflineArtStore(*artDBPath, picsDirs...)
		if err != nil {
			log.Printf("Warning: offline art DB unavailable (%v); using indexed pics/ only", err)
			artStore, _ = deckoptui.NewOfflineArtStore("", picsDirs...)
		}
		if artStore != nil {
			defer artStore.Close()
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
		ArtStore:        artStore,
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
		srv := &http.Server{
			Addr:              *serveAddr,
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
		log.Printf("Serving 100%% Offline Deck Builder & Optimizer UI at http://%s (offline JP cards: %d)", *serveAddr, locale.JACount())
		if err := srv.ListenAndServe(); err != nil {
			log.Fatalf("http server: %v", err)
		}
		return
	}

	timeout := 2 * time.Minute
	if strings.TrimSpace(*batchDecks) != "" || *batchTop > 0 || *brewMode || strings.TrimSpace(*brewSeedCard) != "" || strings.TrimSpace(*compileCombos) != "" {
		timeout = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	if strings.TrimSpace(*compileCombos) != "" {
		deck, derr := deckbuilder.LoadYDK(*deckPath)
		if derr != nil {
			log.Fatalf("LoadYDK(%s): %v", *deckPath, derr)
		}
		if pool == nil {
			log.Fatalf("compile-combos requires ocgcore (-cdb %s, -scripts %s)", *cdbPath, *scriptsDir)
		}
		var compiled *search.ComboBook
		start := time.Now()
		err := pool.Submit(ctx, func(sctx context.Context, env *ocgcore.Env) error {
			var cerr error
			compiled, cerr = search.CompileComboBook(sctx, env, deck.Main, deck.Extra, lookup, search.ComboCompileOptions{
				DeckName: strings.TrimSuffix(filepath.Base(*deckPath), filepath.Ext(*deckPath)),
				Hands:    *comboHands,
				MaxDepth: *comboDepth,
				Seed:     int64(*seed),
			})
			return cerr
		})
		if err != nil {
			log.Fatalf("CompileComboBook: %v", err)
		}
		if existing := search.LoadComboBookIfExists(*compileCombos); existing != nil {
			compiled = search.MergeComboBook(existing, compiled, 512)
		}
		if err := search.SaveComboBook(*compileCombos, compiled); err != nil {
			log.Fatalf("SaveComboBook(%s): %v", *compileCombos, err)
		}
		fmt.Printf("Compiled %d total verified Turn-1 combo lines (%d hands sampled) in %s -> %s\n",
			len(compiled.Lines), compiled.HandsSample, time.Since(start).Round(time.Millisecond), *compileCombos)
		return
	}

	bl := banlists.Get(*format)

	if *brewMode || strings.TrimSpace(*brewSeedCard) != "" {
		fmt.Printf("Brewing off-meta decks (format=%s, seed=%q, count=%d, out=%s, sim-hands=%d, optimize=%v)...\n",
			*format, *brewSeedCard, *brewCount, *brewOut, *simHands, *optimize)
		bres, berr := deckbuilder.BrewDecks(ctx, lookup, catalog, banlists, pool, deckbuilder.BrewConfig{
			SeedCard:        *brewSeedCard,
			Count:           *brewCount,
			Format:          *format,
			OutDir:          *brewOut,
			TargetMainSize:  *targetSize,
			TargetSideSize:  *sideSize,
			ExcludeMeta:     *brewExcludeMeta,
			Optimize:        *optimize,
			Generations:     *gens,
			SimHands:        *simHands,
			OppHandTrapRate: *oppHTRate,
			Seed:            *seed,
		})
		if berr != nil {
			log.Fatalf("BrewDecks: %v", berr)
		}
		fmt.Printf("\nBrewed %d deck(s) (%s) into %s in %s:\n", len(bres.Decks), bres.Mode, bres.OutDir, bres.Elapsed)
		for i, d := range bres.Decks {
			simNote := ""
			if d.Turn1Playable > 0 || d.Turn1Score > 0 {
				simNote = fmt.Sprintf(" | T1 %.0f%% (score %.1f, %.1f disrupt)", d.Turn1Playable, d.Turn1Score, d.Turn1Disrupts)
			}
			fmt.Printf("  #%d  %-34s | %2d/%2d/%2d | Fit %5.1f | Starter %5.1f%% | Brick %4.1f%%%s\n",
				i+1, d.Name, d.MainCount, d.ExtraCount, d.SideCount, d.Fitness, d.StarterPct, d.BrickPct, simNote)
			if len(d.BridgeReasons) > 0 {
				fmt.Printf("      Bridges : %s\n", strings.Join(d.BridgeReasons, " | "))
			}
			if len(d.SurgerySwaps) > 0 {
				fmt.Printf("      Surgery : %s\n", strings.Join(d.SurgerySwaps, " ; "))
			}
			if d.OutPath != "" {
				fmt.Printf("      Saved   : %s\n", d.OutPath)
			}
		}
		return
	}

	if strings.TrimSpace(*batchDecks) != "" || *batchTop > 0 {
		var specs []string
		if strings.TrimSpace(*batchDecks) != "" {
			for _, part := range strings.Split(*batchDecks, ",") {
				if s := strings.TrimSpace(part); s != "" {
					specs = append(specs, s)
				}
			}
		}
		fmt.Printf("Batch-building decks (format=%s, out=%s, optimize=%v, sim-hands=%d)...\n",
			*format, *batchOut, *optimize, *simHands)
		bres, berr := deckbuilder.BatchBuildDecks(ctx, lookup, catalog, banlists, pool, deckbuilder.BatchBuildConfig{
			DeckTypes:       specs,
			TopMeta:         *batchTop,
			Format:          *format,
			Banlist:         bl,
			OutDir:          *batchOut,
			TargetMainSize:  *targetSize,
			TargetSideSize:  *sideSize,
			Optimize:        *optimize,
			Generations:     *gens,
			SimHands:        *simHands,
			OppHandTrapRate: *oppHTRate,
			Seed:            *seed,
			Concurrency:     *batchWorkers,
			SkipExisting:    *batchSkipExisting,
			OnProgress: func(done, total int, it deckbuilder.BatchBuildItem) {
				switch {
				case it.Error != "":
					fmt.Printf("  [%02d/%02d] FAIL  %-26s | %s\n", done, total, it.Query, it.Error)
				case it.Skipped:
					fmt.Printf("  [%02d/%02d] SKIP  %-26s | %s\n", done, total, it.Query, filepath.Base(it.OutPath))
				default:
					simNote := ""
					if it.SimPlayablePct > 0 || it.SimBoardScore > 0 {
						simNote = fmt.Sprintf(" | Sim %.0f%% (%.1f)", it.SimPlayablePct, it.SimBoardScore)
					}
					fmt.Printf("  [%02d/%02d] OK    %-26s | %2d/%2d/%2d | Starter %5.1f%% | Brick %4.1f%% | HT %5.1f%%%s | %s\n",
						done, total, it.DeckTypeName, it.MainCount, it.ExtraCount, it.SideCount,
						it.StarterPct, it.BrickPct, it.HandTrapPct, simNote, it.Elapsed)
				}
			},
		})
		if berr != nil {
			log.Fatalf("BatchBuildDecks: %v", berr)
		}
		fmt.Printf("\nBatch Build Summary (%s | %s in %s): %d built, %d skipped, %d failed\n",
			bres.BanlistName, bres.OutDir, bres.Elapsed, bres.Succeeded, bres.Skipped, bres.Failed)
		fmt.Printf("  Manifest: %s\n", filepath.Join(bres.OutDir, "batch_manifest.json"))
		return
	}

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

package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"edopbot/internal/deckbuilder"
	"edopbot/internal/ocgcore"
	"edopbot/internal/search"
)

//go:embed ui/index.html
var uiHTML []byte

func main() {
	deckPath := flag.String("deck", "./decks/starter_warrior.ydk", "Path to input .ydk deck")
	indexPath := flag.String("index", "./data/card_index.db", "Path to card_index.db")
	cdbPath := flag.String("cdb", "./data/cards.cdb", "Path to cards.cdb")
	scriptsDir := flag.String("scripts", "./third_party/scripts", "Path to CardScripts directory")
	lflistsDir := flag.String("lflists", "./data/lflists", "Optional directory of EDOPro .lflist.conf banlists")
	deckTypesPath := flag.String("deck-types", "./data/deck_types.json", "Optional offline deck_types.json catalog override")
	ypCachePath := flag.String("yugipedia-cache", "./data/yugipedia_cache.json", "Path to local Yugipedia Japanese-name & card-info cache JSON")
	format := flag.String("format", "tcg", "Banlist format: tcg, ocg, md (Master Duel), or none")
	autoBuild := flag.String("autobuild", "", "Auto-build a banlist-legal deck for the given deck-type (e.g. 'Elfnote', 'Sky Striker', 'Branded', or any archetype)")
	autoBuildFromDeck := flag.Bool("autobuild-from-deck", false, "Auto-build a full legal deck around the manually added seed cards in -deck")
	listDeckTypes := flag.Bool("list-deck-types", false, "List offline Yu-Gi-Oh Meta deck-types for the selected -format and exit")
	updateMeta := flag.Bool("update-meta", false, "Download latest TCG/OCG/Master Duel banlists, MD released pool, and meta deck-types into ./data")
	syncYugipedia := flag.Bool("sync-yugipedia", false, "Download Japanese card names & metadata from Yugipedia API into -yugipedia-cache for offline Japanese search")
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
		log.Printf("Updating TCG/OCG/Master Duel banlists & meta deck-types...")
		res, err := deckbuilder.UpdateMetaData(ctx, deckbuilder.UpdateMetaConfig{
			CDBPath:       *cdbPath,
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
		if !*syncYugipedia && !*listDeckTypes && *serveAddr == "" && strings.TrimSpace(*autoBuild) == "" && !*autoBuildFromDeck && !*optimize {
			return
		}
	}

	if *syncYugipedia {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		start := time.Now()
		log.Printf("Syncing Japanese card names from Yugipedia API into %s...", *ypCachePath)
		ypClient := deckbuilder.NewYugipediaClient("", nil)
		ypCache := deckbuilder.LoadYugipediaCache(*ypCachePath)
		items, err := ypClient.SyncCatalog(ctx, 500, 60, func(n int) {
			if n%2000 < 500 {
				log.Printf("  Yugipedia sync progress: %d cards...", n)
			}
		})
		if err != nil {
			log.Fatalf("SyncCatalog: %v", err)
		}
		ypCache.Upsert(items...)
		if err := ypCache.Save(); err != nil {
			log.Fatalf("Save YugipediaCache: %v", err)
		}
		fmt.Printf("Synced %d Japanese card entries (%d total cached) to %s in %s\n",
			len(items), ypCache.Len(), *ypCachePath, time.Since(start).Round(time.Millisecond))
		if !*listDeckTypes && *serveAddr == "" && strings.TrimSpace(*autoBuild) == "" && !*autoBuildFromDeck && !*optimize {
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

	var pool *ocgcore.WorkerPool
	if *simHands > 0 || *serveAddr != "" {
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

	if *serveAddr != "" {
		serveUI(*serveAddr, *deckPath, *format, *cdbPath, *lflistsDir, *deckTypesPath, *ypCachePath, lookup, catalog, banlists, pool)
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

func serveUI(
	addr, defaultDeckPath, defaultFormat, cdbPath, lflistsDir, deckTypesPath, ypCachePath string,
	lookup *search.CardLookup,
	catalog *deckbuilder.DeckTypeCatalog,
	banlists *deckbuilder.BanlistCatalog,
	pool *ocgcore.WorkerPool,
) {
	mux := http.NewServeMux()
	var dataMu sync.RWMutex
	var updating atomic.Bool
	var syncingYP atomic.Bool

	ypCache := deckbuilder.LoadYugipediaCache(ypCachePath)
	ypClient := deckbuilder.NewYugipediaClient("", nil)

	collectJPNames := func(rep deckbuilder.DeckReport) map[uint32]string {
		if ypCache == nil || ypCache.Len() == 0 {
			return nil
		}
		out := make(map[uint32]string)
		for _, c := range rep.Cards {
			if info := ypCache.Get(c.Code); info != nil && info.JapaneseName != "" {
				out[c.Code] = info.JapaneseName
			}
		}
		return out
	}

	getData := func() (*deckbuilder.DeckTypeCatalog, *deckbuilder.BanlistCatalog) {
		dataMu.RLock()
		defer dataMu.RUnlock()
		return catalog, banlists
	}

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(uiHTML)
	})

	mux.HandleFunc("/api/default", func(w http.ResponseWriter, r *http.Request) {
		raw, err := os.ReadFile(defaultDeckPath)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(raw)
	})

	mux.HandleFunc("/api/meta", func(w http.ResponseWriter, r *http.Request) {
		curCat, curBL := getData()
		fmtParam := r.URL.Query().Get("format")
		if fmtParam == "" {
			fmtParam = defaultFormat
		}
		bl := curBL.Get(fmtParam)
		writeJSON(w, map[string]any{
			"default_format":       deckbuilder.NormalizeFormat(defaultFormat),
			"active_banlist":       bl.Summary(),
			"banlists":             curBL.Summaries(),
			"deck_types":           curCat.Summaries(fmtParam),
			"splash_engines":       deckbuilder.PopularSplashEngines(),
			"generated_at":         curCat.GeneratedAt,
			"source":               curCat.Source,
			"yugipedia_cached":     ypCache.Len(),
			"yugipedia_updated_at": ypCache.UpdatedAt(),
		})
	})

	mux.HandleFunc("/api/cards/search", func(w http.ResponseWriter, r *http.Request) {
		_, curBL := getData()
		var req struct {
			Query           string   `json:"query"`
			Mode            string   `json:"mode"`
			Section         string   `json:"section"`
			CardKind        string   `json:"card_kind"`
			CardType        string   `json:"card_type"`
			CardSubtypes    []string `json:"card_subtypes"`
			Race            string   `json:"race"`
			Attribute       string   `json:"attribute"`
			LevelMin        *int     `json:"level_min"`
			LevelMax        *int     `json:"level_max"`
			ScaleMin        *int     `json:"scale_min"`
			ScaleMax        *int     `json:"scale_max"`
			ATKMin          *int     `json:"atk_min"`
			ATKMax          *int     `json:"atk_max"`
			DEFMin          *int     `json:"def_min"`
			DEFMax          *int     `json:"def_max"`
			LinkMarkers     uint32   `json:"link_markers"`
			LinkMarkerExact bool     `json:"link_marker_exact"`
			Role            string   `json:"role"`
			Format          string   `json:"format"`
			OnlyLegal       bool     `json:"only_legal"`
			UseYugipedia    bool     `json:"use_yugipedia"`
			Limit           int      `json:"limit"`
		}
		if r.Method == http.MethodPost {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONErr(w, http.StatusBadRequest, err)
				return
			}
		} else {
			qp := r.URL.Query()
			parseOptInt := func(k string) *int {
				s := strings.TrimSpace(qp.Get(k))
				if s == "" {
					return nil
				}
				if v, err := strconv.Atoi(s); err == nil {
					return &v
				}
				return nil
			}
			req.Query = qp.Get("q")
			req.Mode = qp.Get("mode")
			req.Section = qp.Get("section")
			req.CardKind = qp.Get("card_kind")
			req.CardType = qp.Get("card_type")
			if subs := strings.TrimSpace(qp.Get("card_subtypes")); subs != "" {
				req.CardSubtypes = strings.Split(subs, ",")
			}
			req.Race = qp.Get("race")
			req.Attribute = qp.Get("attribute")
			req.LevelMin = parseOptInt("level_min")
			req.LevelMax = parseOptInt("level_max")
			req.ScaleMin = parseOptInt("scale_min")
			req.ScaleMax = parseOptInt("scale_max")
			req.ATKMin = parseOptInt("atk_min")
			req.ATKMax = parseOptInt("atk_max")
			req.DEFMin = parseOptInt("def_min")
			req.DEFMax = parseOptInt("def_max")
			if lm, err := strconv.ParseUint(strings.TrimSpace(qp.Get("link_markers")), 10, 32); err == nil {
				req.LinkMarkers = uint32(lm)
			}
			req.LinkMarkerExact = qp.Get("link_marker_exact") == "1" || qp.Get("link_marker_exact") == "true"
			req.Role = qp.Get("role")
			req.Format = qp.Get("format")
			req.OnlyLegal = qp.Get("only_legal") == "1" || qp.Get("only_legal") == "true"
			req.UseYugipedia = qp.Get("use_yugipedia") == "1" || qp.Get("use_yugipedia") == "true"
			if v, err := strconv.Atoi(qp.Get("limit")); err == nil {
				req.Limit = v
			}
		}
		if req.Format == "" {
			req.Format = defaultFormat
		}
		bl := curBL.Get(req.Format)
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		res := deckbuilder.SearchCards(ctx, lookup, ypCache, ypClient, deckbuilder.CardSearchQuery{
			Query:           req.Query,
			Mode:            req.Mode,
			Section:         req.Section,
			CardKind:        req.CardKind,
			CardType:        req.CardType,
			CardSubtypes:    req.CardSubtypes,
			Race:            req.Race,
			Attribute:       req.Attribute,
			LevelMin:        req.LevelMin,
			LevelMax:        req.LevelMax,
			ScaleMin:        req.ScaleMin,
			ScaleMax:        req.ScaleMax,
			ATKMin:          req.ATKMin,
			ATKMax:          req.ATKMax,
			DEFMin:          req.DEFMin,
			DEFMax:          req.DEFMax,
			LinkMarkers:     req.LinkMarkers,
			LinkMarkerExact: req.LinkMarkerExact,
			Role:            req.Role,
			Banlist:         bl,
			OnlyLegal:       req.OnlyLegal,
			Limit:           req.Limit,
			UseYugipedia:    req.UseYugipedia,
		})
		writeJSON(w, res)
	})

	mux.HandleFunc("/api/cards/yugipedia", func(w http.ResponseWriter, r *http.Request) {
		_, curBL := getData()
		qp := r.URL.Query()
		var code uint32
		if v, err := strconv.ParseUint(strings.TrimSpace(qp.Get("code")), 10, 32); err == nil {
			code = uint32(v)
		}
		name := strings.TrimSpace(qp.Get("name"))
		refresh := qp.Get("refresh") == "1" || qp.Get("refresh") == "true"
		fmtParam := qp.Get("format")
		if fmtParam == "" {
			fmtParam = defaultFormat
		}
		if code == 0 && name == "" {
			writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("provide code or name"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		info, fromCache, err := deckbuilder.FetchOrGetYugipediaInfo(ctx, code, name, lookup, ypCache, ypClient, refresh)
		if err != nil {
			// Still return local card info alongside the Yugipedia error so UI can display offline card text.
			cd := lookup.Get(code)
			bl := curBL.Get(fmtParam)
			var local any
			if cd != nil {
				sec := "Main"
				if (cd.Type & (0x40 | 0x2000 | 0x800000 | 0x4000000)) != 0 {
					sec = "Extra"
				}
				local = map[string]any{
					"code":       cd.ID,
					"name":       cd.Name,
					"desc":       cd.Desc,
					"section":    sec,
					"type_label": deckbuilder.FormatCardTypeLabel(cd),
					"atk":        cd.ATK,
					"def":        cd.DEF,
					"level":      int(cd.Level & 0xff),
					"attribute":  deckbuilder.FormatAttribute(cd.Attribute),
					"race":       deckbuilder.FormatRace(cd.Race),
					"roles":      cd.RoleMask.Names(),
					"max_copies": bl.MaxCopies(cd),
				}
			}
			writeJSON(w, map[string]any{
				"local":           local,
				"yugipedia":       nil,
				"from_cache":      false,
				"yugipedia_error": err.Error(),
			})
			return
		}
		if code == 0 && info != nil {
			code = info.Code
		}
		bl := curBL.Get(fmtParam)
		var local any
		if cd := lookup.Get(code); cd != nil {
			sec := "Main"
			if (cd.Type & (0x40 | 0x2000 | 0x800000 | 0x4000000)) != 0 {
				sec = "Extra"
			}
			local = map[string]any{
				"code":       cd.ID,
				"name":       cd.Name,
				"desc":       cd.Desc,
				"section":    sec,
				"type_label": deckbuilder.FormatCardTypeLabel(cd),
				"atk":        cd.ATK,
				"def":        cd.DEF,
				"level":      int(cd.Level & 0xff),
				"attribute":  deckbuilder.FormatAttribute(cd.Attribute),
				"race":       deckbuilder.FormatRace(cd.Race),
				"roles":      cd.RoleMask.Names(),
				"max_copies": bl.MaxCopies(cd),
			}
		}
		writeJSON(w, map[string]any{
			"local":      local,
			"yugipedia":  info,
			"from_cache": fromCache,
		})
	})

	mux.HandleFunc("/api/sync-yugipedia", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		if !syncingYP.CompareAndSwap(false, true) {
			writeJSONErr(w, http.StatusConflict, fmt.Errorf("Yugipedia sync already in progress"))
			return
		}
		defer syncingYP.Store(false)

		start := time.Now()
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Minute)
		defer cancel()
		items, err := ypClient.SyncCatalog(ctx, 500, 60, nil)
		if err != nil {
			writeJSONErr(w, http.StatusBadGateway, err)
			return
		}
		ypCache.Upsert(items...)
		if err := ypCache.Save(); err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err)
			return
		}
		elapsed := time.Since(start).Round(time.Millisecond).String()
		log.Printf("Synced %d Japanese card entries from Yugipedia (%d cached) in %s", len(items), ypCache.Len(), elapsed)
		writeJSON(w, map[string]any{
			"synced_count": len(items),
			"cached_total": ypCache.Len(),
			"updated_at":   ypCache.UpdatedAt(),
			"elapsed":      elapsed,
		})
	})

	mux.HandleFunc("/api/update-meta", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		if !updating.CompareAndSwap(false, true) {
			writeJSONErr(w, http.StatusConflict, fmt.Errorf("an update is already in progress"))
			return
		}
		defer updating.Store(false)

		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()

		res, err := deckbuilder.UpdateMetaData(ctx, deckbuilder.UpdateMetaConfig{
			CDBPath:       cdbPath,
			Lookup:        lookup,
			LFListsDir:    lflistsDir,
			DeckTypesPath: deckTypesPath,
		})
		if err != nil {
			writeJSONErr(w, http.StatusBadGateway, err)
			return
		}
		newBL, err := deckbuilder.LoadBanlistCatalog(lflistsDir)
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err)
			return
		}
		newCat, err := deckbuilder.LoadDeckTypeCatalog(deckTypesPath)
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err)
			return
		}
		dataMu.Lock()
		banlists = newBL
		catalog = newCat
		dataMu.Unlock()

		log.Printf("Hot-reloaded offline data: TCG=%s OCG=%s MD=%s (%d released) | %d deck-types (%s)",
			res.TCGBanlist, res.OCGBanlist, res.MDBanlist, res.MDReleased, res.DeckTypesCount, res.Elapsed)
		writeJSON(w, res)
	})

	mux.HandleFunc("/api/autobuild", func(w http.ResponseWriter, r *http.Request) {
		curCat, curBL := getData()
		var req struct {
			DeckType        string   `json:"deck_type"`
			Archetypes      []string `json:"archetypes"`
			Format          string   `json:"format"`
			TargetMainSize  int      `json:"target_main_size"`
			TargetSideSize  int      `json:"target_side_size"`
			Optimize        bool     `json:"optimize"`
			Generations     int      `json:"generations"`
			SimHands        int      `json:"sim_hands"`
			OppHandTrapRate float64  `json:"opp_ht_rate"`
			Seed            uint64   `json:"seed"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		if req.Format == "" {
			req.Format = defaultFormat
		}
		if req.SimHands > 256 {
			req.SimHands = 256
		}
		if deckbuilder.NormalizeFormat(req.Format) == deckbuilder.FormatMD {
			req.TargetSideSize = 0
		} else if req.TargetSideSize <= 0 {
			req.TargetSideSize = 15
		}
		start := time.Now()
		res, err := deckbuilder.AutoBuildDeck(r.Context(), lookup, curCat, curBL, pool, deckbuilder.AutoBuildConfig{
			DeckType:        req.DeckType,
			Archetypes:      req.Archetypes,
			Format:          req.Format,
			TargetMainSize:  req.TargetMainSize,
			TargetSideSize:  req.TargetSideSize,
			Optimize:        req.Optimize,
			Generations:     req.Generations,
			SimHands:        req.SimHands,
			OppHandTrapRate: req.OppHandTrapRate,
			Seed:            req.Seed,
		})
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, map[string]any{
			"result":   res,
			"jp_names": collectJPNames(res.Report),
			"elapsed":  time.Since(start).Round(time.Millisecond).String(),
		})
	})

	mux.HandleFunc("/api/autobuild-from-cards", func(w http.ResponseWriter, r *http.Request) {
		curCat, curBL := getData()
		var req struct {
			YDK             string  `json:"ydk"`
			Format          string  `json:"format"`
			TargetMainSize  int     `json:"target_main_size"`
			TargetSideSize  int     `json:"target_side_size"`
			PreserveSeeds   *bool   `json:"preserve_seeds"`
			Optimize        bool    `json:"optimize"`
			Generations     int     `json:"generations"`
			SimHands        int     `json:"sim_hands"`
			OppHandTrapRate float64 `json:"opp_ht_rate"`
			Seed            uint64  `json:"seed"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		seedDeck, err := deckbuilder.ParseYDK(strings.NewReader(req.YDK))
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		if len(seedDeck.Main)+len(seedDeck.Extra)+len(seedDeck.Side) == 0 {
			writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("add at least one card to build from"))
			return
		}
		if req.Format == "" {
			req.Format = defaultFormat
		}
		if req.SimHands > 256 {
			req.SimHands = 256
		}
		if deckbuilder.NormalizeFormat(req.Format) == deckbuilder.FormatMD {
			req.TargetSideSize = 0
		} else if req.TargetSideSize <= 0 {
			req.TargetSideSize = 15
		}
		preserve := true
		if req.PreserveSeeds != nil {
			preserve = *req.PreserveSeeds
		}
		start := time.Now()
		res, err := deckbuilder.AutoBuildFromSeedDeck(r.Context(), seedDeck, lookup, curCat, curBL, pool, deckbuilder.AutoBuildConfig{
			Format:          req.Format,
			TargetMainSize:  req.TargetMainSize,
			TargetSideSize:  req.TargetSideSize,
			PreserveSeeds:   preserve,
			Optimize:        req.Optimize,
			Generations:     req.Generations,
			SimHands:        req.SimHands,
			OppHandTrapRate: req.OppHandTrapRate,
			Seed:            req.Seed,
		})
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, map[string]any{
			"result":   res,
			"jp_names": collectJPNames(res.Report),
			"elapsed":  time.Since(start).Round(time.Millisecond).String(),
		})
	})

	mux.HandleFunc("/api/repair", func(w http.ResponseWriter, r *http.Request) {
		_, curBL := getData()
		var req struct {
			YDK    string `json:"ydk"`
			Format string `json:"format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		deck, err := deckbuilder.ParseYDK(strings.NewReader(req.YDK))
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		bl := curBL.Get(req.Format)
		repaired, notes := deckbuilder.RepairDeckForBanlist(deck, lookup, bl)
		rep := deckbuilder.AnalyzeDeck(repaired, lookup)
		issues := deckbuilder.ValidateWithBanlist(repaired, lookup, bl)
		writeJSON(w, map[string]any{
			"ydk":               deckbuilder.FormatYDK(repaired),
			"notes":             notes,
			"report":            rep,
			"jp_names":          collectJPNames(rep),
			"banlist":           bl.Summary(),
			"validation_issues": issues,
		})
	})

	mux.HandleFunc("/api/analyze", func(w http.ResponseWriter, r *http.Request) {
		_, curBL := getData()
		var req struct {
			YDK             string  `json:"ydk"`
			Format          string  `json:"format"`
			SimHands        int     `json:"sim_hands"`
			OppHandTrapRate float64 `json:"opp_ht_rate"`
			Seed            uint64  `json:"seed"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		start := time.Now()
		deck, err := deckbuilder.ParseYDK(strings.NewReader(req.YDK))
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		bl := curBL.Get(req.Format)
		rep := deckbuilder.AnalyzeDeck(deck, lookup)
		issues := deckbuilder.ValidateWithBanlist(deck, lookup, bl)
		var simRep *deckbuilder.Turn1Report
		if req.SimHands > 0 && pool != nil {
			if req.SimHands > 512 {
				req.SimHands = 512
			}
			s, err := deckbuilder.SimulateTurn1(r.Context(), deck, pool, lookup, deckbuilder.Turn1Config{
				Hands:           req.SimHands,
				Seed:            req.Seed,
				OppHandTrapRate: req.OppHandTrapRate,
			})
			if err != nil {
				writeJSONErr(w, http.StatusInternalServerError, err)
				return
			}
			simRep = &s
		}
		writeJSON(w, map[string]any{
			"report":            rep,
			"jp_names":          collectJPNames(rep),
			"sim":               simRep,
			"banlist":           bl.Summary(),
			"validation_issues": issues,
			"elapsed":           time.Since(start).Round(time.Millisecond).String(),
		})
	})

	mux.HandleFunc("/api/optimize", func(w http.ResponseWriter, r *http.Request) {
		_, curBL := getData()
		var req struct {
			YDK               string  `json:"ydk"`
			Format            string  `json:"format"`
			TargetMainSize    int     `json:"target_main_size"`
			Generations       int     `json:"generations"`
			SimHands          int     `json:"sim_hands"`
			OppHandTrapRate   float64 `json:"opp_ht_rate"`
			AllowSynergySwaps *bool   `json:"allow_synergy_swaps"`
			Seed              uint64  `json:"seed"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		start := time.Now()
		deck, err := deckbuilder.ParseYDK(strings.NewReader(req.YDK))
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		if req.SimHands > 256 {
			req.SimHands = 256
		}
		allowSwaps := true
		if req.AllowSynergySwaps != nil {
			allowSwaps = *req.AllowSynergySwaps
		}
		bl := curBL.Get(req.Format)
		res, err := deckbuilder.OptimizeRatios(r.Context(), deck, pool, lookup, deckbuilder.OptConfig{
			TargetMainSize:    req.TargetMainSize,
			Generations:       req.Generations,
			SimHands:          req.SimHands,
			OppHandTrapRate:   req.OppHandTrapRate,
			AllowSynergySwaps: allowSwaps,
			Seed:              req.Seed,
			Banlist:           bl,
		})
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err)
			return
		}
		issues := deckbuilder.ValidateWithBanlist(res.AfterDeck, lookup, bl)
		writeJSON(w, map[string]any{
			"result":            res,
			"jp_names":          collectJPNames(res.AfterReport),
			"optimized_ydk":     deckbuilder.FormatYDK(res.AfterDeck),
			"banlist":           bl.Summary(),
			"validation_issues": issues,
			"elapsed":           time.Since(start).Round(time.Millisecond).String(),
		})
	})

	log.Printf("Serving Offline Deck Optimizer & Auto-Builder UI at http://%s", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatalf("http server: %v", err)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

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
	format := flag.String("format", "tcg", "Banlist format: tcg, ocg, md (Master Duel), or none")
	autoBuild := flag.String("autobuild", "", "Auto-build a banlist-legal deck for the given deck-type (e.g. 'Elfnote', 'Sky Striker', 'Branded', or any archetype)")
	listDeckTypes := flag.Bool("list-deck-types", false, "List offline Yu-Gi-Oh Meta deck-types for the selected -format and exit")
	updateMeta := flag.Bool("update-meta", false, "Download latest TCG/OCG/Master Duel banlists, MD released pool, and meta deck-types into ./data")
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
		if !*listDeckTypes && *serveAddr == "" && strings.TrimSpace(*autoBuild) == "" && !*optimize {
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
		serveUI(*serveAddr, *deckPath, *format, *cdbPath, *lflistsDir, *deckTypesPath, lookup, catalog, banlists, pool)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	bl := banlists.Get(*format)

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
	addr, defaultDeckPath, defaultFormat, cdbPath, lflistsDir, deckTypesPath string,
	lookup *search.CardLookup,
	catalog *deckbuilder.DeckTypeCatalog,
	banlists *deckbuilder.BanlistCatalog,
	pool *ocgcore.WorkerPool,
) {
	mux := http.NewServeMux()
	var dataMu sync.RWMutex
	var updating atomic.Bool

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
			"default_format": deckbuilder.NormalizeFormat(defaultFormat),
			"active_banlist": bl.Summary(),
			"banlists":       curBL.Summaries(),
			"deck_types":     curCat.Summaries(fmtParam),
			"generated_at":   curCat.GeneratedAt,
			"source":         curCat.Source,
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
			DeckType        string  `json:"deck_type"`
			Format          string  `json:"format"`
			TargetMainSize  int     `json:"target_main_size"`
			TargetSideSize  int     `json:"target_side_size"`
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
			"result":  res,
			"elapsed": time.Since(start).Round(time.Millisecond).String(),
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

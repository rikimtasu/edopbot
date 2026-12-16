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
	serveAddr := flag.String("serve", "", "Serve local offline Web UI on addr (e.g. 127.0.0.1:8080)")
	optimize := flag.Bool("optimize", false, "Run seeded GA + hill-climbing ratio optimizer in CLI mode")
	targetSize := flag.Int("target-size", 40, "Target Main Deck size for optimizer (40..60)")
	gens := flag.Int("gens", 35, "GA generations")
	simHands := flag.Int("sim-hands", 64, "Number of headless Turn-1 test hands to simulate (0 to skip)")
	seed := flag.Uint64("seed", 42, "Deterministic RNG seed")
	outPath := flag.String("out", "", "Optional output path to save optimized .ydk")
	flag.Parse()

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
		serveUI(*serveAddr, *deckPath, lookup, pool)
		return
	}

	deck, err := deckbuilder.LoadYDK(*deckPath)
	if err != nil {
		log.Fatalf("LoadYDK(%s): %v", *deckPath, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	if *optimize {
		res, err := deckbuilder.OptimizeRatios(ctx, deck, pool, lookup, deckbuilder.OptConfig{
			TargetMainSize: *targetSize,
			Generations:    *gens,
			SimHands:       *simHands,
			Seed:           *seed,
		})
		if err != nil {
			log.Fatalf("OptimizeRatios: %v", err)
		}
		fmt.Printf("=== GA Ratio Optimization (%s) ===\n", deck.Name)
		fmt.Printf("Fitness: %.2f -> %.2f\n", res.BeforeFitness, res.AfterFitness)
		printReport("Before", res.BeforeReport, res.BeforeSim)
		printReport("After", res.AfterReport, res.AfterSim)
		if len(res.Diffs) > 0 {
			fmt.Println("\nRatio Changes:")
			for _, d := range res.Diffs {
				fmt.Printf("  %-36s %d -> %d\n", d.Name, d.Before, d.After)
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
			Hands: *simHands,
			Seed:  *seed,
		})
		if err != nil {
			log.Fatalf("SimulateTurn1: %v", err)
		}
		simRep = &s
	}
	printReport(deck.Name, rep, simRep)
}

func printReport(label string, rep deckbuilder.DeckReport, sim *deckbuilder.Turn1Report) {
	fmt.Printf("\n[%s] Main=%d Extra=%d Side=%d | Synergy=%.1f%%\n",
		label, rep.MainSize, rep.ExtraSize, rep.SideSize, rep.SynergyDensity*100)
	fmt.Printf("  Going 1st (5c): >=1 Starter=%.1f%% | Starter+Ext=%.1f%% | >=1 HT=%.1f%% | Brick=%.1f%%\n",
		rep.GoingFirst5.AtLeast1Starter*100,
		rep.GoingFirst5.StarterAndExtend*100,
		rep.GoingFirst5.AtLeast1HandTrap*100,
		rep.GoingFirst5.BrickHand*100)
	fmt.Printf("  Going 2nd (6c): >=1 Starter=%.1f%% | >=1 Breaker=%.1f%% | >=1 HT=%.1f%%\n",
		rep.GoingSecond6.AtLeast1Starter*100,
		rep.GoingSecond6.AtLeast1Breaker*100,
		rep.GoingSecond6.AtLeast1HandTrap*100)
	if sim != nil {
		fmt.Printf("  Turn-1 Sim (%d hands): Playable=%.1f%% | AvgScore=%.2f | AvgMon=%.2f | AvgBackrow=%.2f | AvgDisrupt=%.2f\n",
			sim.HandsSimulated, sim.PlayableRate*100, sim.AvgBoardScore, sim.AvgMonsters, sim.AvgBackrow, sim.AvgDisruptions)
	}
}

func serveUI(addr, defaultDeckPath string, lookup *search.CardLookup, pool *ocgcore.WorkerPool) {
	mux := http.NewServeMux()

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

	mux.HandleFunc("/api/analyze", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			YDK      string `json:"ydk"`
			SimHands int    `json:"sim_hands"`
			Seed     uint64 `json:"seed"`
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
		rep := deckbuilder.AnalyzeDeck(deck, lookup)
		var simRep *deckbuilder.Turn1Report
		if req.SimHands > 0 && pool != nil {
			if req.SimHands > 512 {
				req.SimHands = 512
			}
			s, err := deckbuilder.SimulateTurn1(r.Context(), deck, pool, lookup, deckbuilder.Turn1Config{
				Hands: req.SimHands,
				Seed:  req.Seed,
			})
			if err != nil {
				writeJSONErr(w, http.StatusInternalServerError, err)
				return
			}
			simRep = &s
		}
		writeJSON(w, map[string]any{
			"report":  rep,
			"sim":     simRep,
			"elapsed": time.Since(start).Round(time.Millisecond).String(),
		})
	})

	mux.HandleFunc("/api/optimize", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			YDK            string `json:"ydk"`
			TargetMainSize int    `json:"target_main_size"`
			Generations    int    `json:"generations"`
			SimHands       int    `json:"sim_hands"`
			Seed           uint64 `json:"seed"`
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
		res, err := deckbuilder.OptimizeRatios(r.Context(), deck, pool, lookup, deckbuilder.OptConfig{
			TargetMainSize: req.TargetMainSize,
			Generations:    req.Generations,
			SimHands:       req.SimHands,
			Seed:           req.Seed,
		})
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, map[string]any{
			"result":        res,
			"optimized_ydk": deckbuilder.FormatYDK(res.AfterDeck),
			"elapsed":       time.Since(start).Round(time.Millisecond).String(),
		})
	})

	log.Printf("Serving Offline Deck Optimizer UI at http://%s", addr)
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

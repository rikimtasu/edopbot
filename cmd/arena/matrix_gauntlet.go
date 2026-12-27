package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"edopbot/internal/deckbuilder"
	"edopbot/internal/ocgcore"
	"edopbot/internal/search"
)

type h2hCell struct {
	Wins   int `json:"wins"`
	Losses int `json:"losses"`
	Draws  int `json:"draws"`
	Games  int `json:"games"`
}

func (c h2hCell) winRate() float64 {
	if c.Games <= 0 {
		return 0
	}
	return 100.0 * float64(c.Wins) / float64(c.Games)
}

func shortDeckLabel(name string, maxLen int) string {
	if len(name) <= maxLen {
		return name
	}
	if maxLen <= 3 {
		return name[:maxLen]
	}
	return name[:maxLen-1] + "."
}

// printMatchupMatrix prints an N x N head-to-head win-rate counter matrix ordered by standings rank.
func printMatchupMatrix(standings []arenaStats, idxByName map[string]int, h2h [][]h2hCell) {
	n := len(standings)
	if n < 2 {
		return
	}
	fmt.Printf("\nHead-to-Head Matchup Counter Matrix (Row vs Col Win%%):\n")
	fmt.Printf("  %-18s", "Deck \\ vs")
	for _, st := range standings {
		fmt.Printf(" %8s", shortDeckLabel(st.name, 8))
	}
	fmt.Println()
	for _, rowSt := range standings {
		ri := idxByName[rowSt.name]
		fmt.Printf("  %-18s", shortDeckLabel(rowSt.name, 18))
		bestOpp, bestRate := "", -1.0
		worstOpp, worstRate := "", 101.0
		for _, colSt := range standings {
			ci := idxByName[colSt.name]
			if ri == ci {
				fmt.Printf(" %8s", "---")
				continue
			}
			cell := h2h[ri][ci]
			wr := cell.winRate()
			fmt.Printf(" %7.1f%%", wr)
			if cell.Games > 0 {
				if wr > bestRate {
					bestRate = wr
					bestOpp = colSt.name
				}
				if wr < worstRate {
					worstRate = wr
					worstOpp = colSt.name
				}
			}
		}
		if bestOpp != "" && worstOpp != "" && bestOpp != worstOpp {
			fmt.Printf("  | best: %s (%.0f%%) | counter: %s (%.0f%%)", shortDeckLabel(bestOpp, 12), bestRate, shortDeckLabel(worstOpp, 12), worstRate)
		}
		fmt.Println()
	}
}

// writeMatchupMatrix exports the ranked head-to-head counter matrix as CSV or JSON (based on extension).
func writeMatchupMatrix(path string, standings []arenaStats, idxByName map[string]int, h2h [][]h2hCell) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if strings.EqualFold(filepath.Ext(path), ".json") {
		type jsonStanding struct {
			Rank    int     `json:"rank"`
			Deck    string  `json:"deck"`
			Wins    int     `json:"wins"`
			Losses  int     `json:"losses"`
			Draws   int     `json:"draws"`
			Games   int     `json:"games"`
			WinRate float64 `json:"win_rate"`
		}
		type jsonMatrix struct {
			Decks     []string       `json:"decks"`
			Standings []jsonStanding `json:"standings"`
			Matrix    [][]h2hCell    `json:"matrix"`
		}
		out := jsonMatrix{
			Decks:     make([]string, len(standings)),
			Standings: make([]jsonStanding, len(standings)),
			Matrix:    make([][]h2hCell, len(standings)),
		}
		for r, rs := range standings {
			out.Decks[r] = rs.name
			out.Standings[r] = jsonStanding{
				Rank:    r + 1,
				Deck:    rs.name,
				Wins:    rs.wins,
				Losses:  rs.losses,
				Draws:   rs.draws,
				Games:   rs.games,
				WinRate: pct(rs.wins, rs.games),
			}
			ri := idxByName[rs.name]
			out.Matrix[r] = make([]h2hCell, len(standings))
			for c, cs := range standings {
				ci := idxByName[cs.name]
				out.Matrix[r][c] = h2h[ri][ci]
			}
		}
		raw, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return err
		}
		return os.WriteFile(path, raw, 0o644)
	}

	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	header := make([]string, 0, len(standings)+1)
	header = append(header, "Deck")
	for _, st := range standings {
		header = append(header, st.name)
	}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, rs := range standings {
		ri := idxByName[rs.name]
		row := make([]string, 0, len(standings)+1)
		row = append(row, rs.name)
		for _, cs := range standings {
			ci := idxByName[cs.name]
			if ri == ci {
				row = append(row, "-")
				continue
			}
			cell := h2h[ri][ci]
			row = append(row, fmt.Sprintf("%dW-%dL-%dD (%.1f%%)", cell.Wins, cell.Losses, cell.Draws, cell.winRate()))
		}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func cloneLookupWithWeights(base *search.CardLookup, weightsPath string) *search.CardLookup {
	if base == nil {
		return nil
	}
	cp := *base
	if weightsPath == "" {
		return &cp
	}
	w := search.LoadEvalWeightsIfExists(weightsPath)
	if w == nil {
		fmt.Printf("  [warn] could not load eval weights snapshot %q; using default weights\n", weightsPath)
		return &cp
	}
	cp.EvalWeights = w
	return &cp
}

func cloneLookupWithOverrides(base *search.CardLookup, weightsPath, configPath, gbdtPath string) *search.CardLookup {
	cp := cloneLookupWithWeights(base, weightsPath)
	if cp == nil {
		return nil
	}
	if configPath != "" {
		if tc := search.LoadSearchConfigIfExists(configPath); tc != nil {
			cp.SearchConfig = tc
		}
	}
	if gbdtPath != "" {
		if strings.EqualFold(gbdtPath, "none") {
			cp.GBDTModel = nil
		} else if gm := search.LoadGBDTModelIfExists(gbdtPath); gm != nil {
			cp.GBDTModel = gm
		} else {
			fmt.Printf("  [warn] could not load GBDT snapshot %q; keeping default model\n", gbdtPath)
		}
	}
	return cp
}

func buildSearchConfigWithSnapshot(base search.Config, configPath string) search.Config {
	if configPath == "" {
		return base
	}
	tc := search.LoadSearchConfigIfExists(configPath)
	if tc == nil {
		fmt.Printf("  [warn] could not load search config snapshot %q; using default config\n", configPath)
		return base
	}
	tc.ApplyDefaultsTo(&base)
	return base
}

func estimateEloDelta(score float64) float64 {
	if score <= 0.01 {
		return -400.0
	}
	if score >= 0.99 {
		return 400.0
	}
	return 400.0 * math.Log10(score/(1.0-score))
}

// runSnapshotGauntlet evaluates botA against every JSON snapshot (search_config or eval_weights)
// found in gauntletDir, reporting per-snapshot win rates and Elo deltas.
func runSnapshotGauntlet(
	ctx context.Context,
	env *ocgcore.Env,
	pool *ocgcore.WorkerPool,
	lookup *search.CardLookup,
	oppProfiles map[string][]uint32,
	botA arenaBot,
	deckB *deckbuilder.Deck,
	nameB string,
	budgetB time.Duration,
	pwB float64,
	beamB int,
	gauntletDir string,
	baseCfg matchConfig,
) int {
	entries, err := os.ReadDir(gauntletDir)
	if err != nil {
		fmt.Printf("Gauntlet error reading %q: %v\n", gauntletDir, err)
		return 0
	}
	var snapFiles []string
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".json") {
			snapFiles = append(snapFiles, filepath.Join(gauntletDir, e.Name()))
		}
	}
	sort.Strings(snapFiles)
	if len(snapFiles) == 0 {
		fmt.Printf("Gauntlet: no .json snapshots found in %s\n", gauntletDir)
		return 0
	}

	fmt.Printf("EDOPBot League Snapshot Gauntlet: %s vs %d snapshots in %s (%d games/snapshot)\n",
		botA.name, len(snapFiles), gauntletDir, baseCfg.games)

	totalW, totalL, totalD, totalSaved := 0, 0, 0, 0
	type gRow struct {
		name  string
		kind  string
		w, l  int
		d     int
		score float64
	}
	rows := make([]gRow, 0, len(snapFiles))

	for idx, path := range snapFiles {
		snapName := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		snapCfg := search.Config{ThinkBudget: budgetB, PWConstant: pwB, BeamWidth: beamB}
		snapLookup := lookup
		kind := "default"

		if w := search.LoadEvalWeightsIfExists(path); w != nil {
			if lookup != nil {
				cp := *lookup
				cp.EvalWeights = w
				snapLookup = &cp
			}
			kind = "eval_weights"
		} else if tc := search.LoadSearchConfigIfExists(path); tc != nil {
			tc.ApplyDefaultsTo(&snapCfg)
			kind = "search_config"
		} else {
			fmt.Printf("  [skip] %s is neither a valid search_config nor eval_weights JSON\n", filepath.Base(path))
			continue
		}

		oppBot := arenaBot{
			name:   fmt.Sprintf("%s[%s]", nameB, snapName),
			deck:   deckB,
			engine: search.NewEngine(pool, snapLookup, snapCfg),
		}
		mcfg := baseCfg
		mcfg.baseSeed = baseCfg.baseSeed + uint64(idx+1)*50021
		mres := playMatch(ctx, env, lookup, oppProfiles, botA, oppBot, mcfg, fmt.Sprintf("gauntlet_%02d", idx+1))
		totalW += mres.winsA
		totalL += mres.winsB
		totalD += mres.draws
		totalSaved += mres.savedReplays

		tot := mres.winsA + mres.winsB + mres.draws
		sc := 0.5
		if tot > 0 {
			sc = (float64(mres.winsA) + 0.5*float64(mres.draws)) / float64(tot)
		}
		rows = append(rows, gRow{name: snapName, kind: kind, w: mres.winsA, l: mres.winsB, d: mres.draws, score: sc})
	}

	fmt.Printf("\nLeague Snapshot Gauntlet Summary (%s):\n", botA.name)
	for _, r := range rows {
		fmt.Printf("  vs %-24s [%-13s]  %2dW-%2dL-%2dD  (%5.1f%%, %+5.0f Elo)\n",
			shortDeckLabel(r.name, 24), r.kind, r.w, r.l, r.d, r.score*100.0, estimateEloDelta(r.score))
	}
	totAll := totalW + totalL + totalD
	if totAll > 0 {
		overall := (float64(totalW) + 0.5*float64(totalD)) / float64(totAll)
		fmt.Printf("  OVERALL GAUNTLET: %dW-%dL-%dD (%.1f%%, %+.0f Elo)\n",
			totalW, totalL, totalD, overall*100.0, estimateEloDelta(overall))
	}
	return totalSaved
}

package deckbuilder

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"edopbot/internal/ocgcore"
	"edopbot/internal/search"
)

// BatchBuildConfig configures parallel offline batch deck building.
type BatchBuildConfig struct {
	DeckTypes       []string // Explicit archetype names or "A + B" hybrid combos
	TopMeta         int      // If > 0 and DeckTypes is empty, auto-select top N archetypes for Format
	Format          string   // tcg, ocg, md, or none
	Banlist         *Banlist
	OutDir          string // Destination directory for .ydk files and batch_manifest.json
	TargetMainSize  int    // 40..60 (0 = meta avg)
	TargetSideSize  int    // 0..15
	Optimize        bool
	Generations     int
	SimHands        int
	OppHandTrapRate float64
	Seed            uint64
	Concurrency     int  // Parallel worker count (0 = auto, capped at 4)
	SkipExisting    bool // Skip writing/rebuilding decks whose <slug>.ydk already exists in OutDir
	OnProgress      func(done, total int, item BatchBuildItem)
}

// BatchBuildItem records the outcome and key metrics of one built deck in a batch run.
type BatchBuildItem struct {
	Query          string  `json:"query"`
	DeckTypeName   string  `json:"deck_type_name,omitempty"`
	Slug           string  `json:"slug"`
	OutPath        string  `json:"out_path,omitempty"`
	SourceMode     string  `json:"source_mode,omitempty"`
	MainCount      int     `json:"main_count"`
	ExtraCount     int     `json:"extra_count"`
	SideCount      int     `json:"side_count"`
	StarterPct     float64 `json:"starter_pct"`      // Going-1st P(>=1 starter) in %
	HandTrapPct    float64 `json:"handtrap_pct"`     // Going-1st P(>=1 hand trap) in %
	BrickPct       float64 `json:"brick_pct"`        // Going-1st P(brick) in %
	SynergyDensity float64 `json:"synergy_density"`  // Deck synergy density
	SimPlayablePct float64 `json:"sim_playable_pct"` // Turn-1 sim playable rate in % (if SimHands > 0)
	SimBoardScore  float64 `json:"sim_board_score"`  // Turn-1 sim avg board score (if SimHands > 0)
	Legal          bool    `json:"legal"`
	Adjustments    int     `json:"adjustments"`
	Skipped        bool    `json:"skipped,omitempty"`
	Elapsed        string  `json:"elapsed"`
	Error          string  `json:"error,omitempty"`
}

// BatchBuildResult summarizes a completed batch deck-building run.
type BatchBuildResult struct {
	GeneratedAt string           `json:"generated_at"`
	Format      string           `json:"format"`
	BanlistName string           `json:"banlist_name"`
	OutDir      string           `json:"out_dir"`
	Total       int              `json:"total"`
	Succeeded   int              `json:"succeeded"`
	Skipped     int              `json:"skipped"`
	Failed      int              `json:"failed"`
	Elapsed     string           `json:"elapsed"`
	Items       []BatchBuildItem `json:"items"`
}

// BatchBuildDecks builds multiple banlist-legal decks in parallel, writes each as
// <OutDir>/<slug>.ydk, and saves a summary <OutDir>/batch_manifest.json.
func BatchBuildDecks(
	ctx context.Context,
	lookup *search.CardLookup,
	catalog *DeckTypeCatalog,
	banlists *BanlistCatalog,
	pool *ocgcore.WorkerPool,
	cfg BatchBuildConfig,
) (*BatchBuildResult, error) {
	start := time.Now()
	fmtNorm := NormalizeFormat(cfg.Format)
	if fmtNorm == "" {
		fmtNorm = FormatTCG
	}
	bl := cfg.Banlist
	if bl == nil && banlists != nil {
		bl = banlists.Get(fmtNorm)
	}
	if cfg.OutDir == "" {
		cfg.OutDir = "./decks/batch"
	}
	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		return nil, fmt.Errorf("create batch out dir %q: %w", cfg.OutDir, err)
	}

	queries := make([]string, 0, len(cfg.DeckTypes)+cfg.TopMeta)
	seenQ := make(map[string]bool)
	for _, raw := range cfg.DeckTypes {
		q := strings.TrimSpace(raw)
		if q == "" {
			continue
		}
		key := strings.ToLower(q)
		if seenQ[key] {
			continue
		}
		seenQ[key] = true
		queries = append(queries, q)
	}
	if len(queries) == 0 && cfg.TopMeta > 0 {
		if catalog == nil {
			return nil, fmt.Errorf("batch-top requires a loaded deck_types.json catalog")
		}
		for _, sm := range catalog.Summaries(fmtNorm) {
			if len(queries) >= cfg.TopMeta {
				break
			}
			key := strings.ToLower(sm.Name)
			if seenQ[key] {
				continue
			}
			seenQ[key] = true
			queries = append(queries, sm.Name)
		}
	}
	if len(queries) == 0 {
		return nil, fmt.Errorf("no deck types specified for batch build")
	}

	workers := cfg.Concurrency
	if workers <= 0 {
		workers = runtime.NumCPU()
		if workers > 4 {
			workers = 4
		}
		if workers < 1 {
			workers = 1
		}
	}
	if workers > len(queries) {
		workers = len(queries)
	}

	items := make([]BatchBuildItem, len(queries))
	type job struct {
		idx   int
		query string
	}
	jobs := make(chan job, len(queries))
	for i, q := range queries {
		jobs <- job{idx: i, query: q}
	}
	close(jobs)

	var (
		wg       sync.WaitGroup
		progMu   sync.Mutex
		doneCnt  int
		baseSeed = cfg.Seed
	)
	if baseSeed == 0 {
		baseSeed = 42
	}

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				itemStart := time.Now()
				slug := slugifyDeckType(j.query)
				if slug == "" {
					slug = fmt.Sprintf("deck-%02d", j.idx+1)
				}
				outPath := filepath.Join(cfg.OutDir, slug+".ydk")
				item := BatchBuildItem{
					Query:   j.query,
					Slug:    slug,
					OutPath: outPath,
				}

				if cfg.SkipExisting {
					if st, serr := os.Stat(outPath); serr == nil && !st.IsDir() && st.Size() > 0 {
						item.DeckTypeName = j.query
						item.Skipped = true
						item.Legal = true
						item.Elapsed = time.Since(itemStart).Round(time.Millisecond).String()
						items[j.idx] = item
						progMu.Lock()
						doneCnt++
						if cfg.OnProgress != nil {
							cfg.OnProgress(doneCnt, len(queries), item)
						}
						progMu.Unlock()
						continue
					}
				}

				res, err := AutoBuildDeck(ctx, lookup, catalog, banlists, pool, AutoBuildConfig{
					DeckType:        j.query,
					Format:          fmtNorm,
					Banlist:         bl,
					TargetMainSize:  cfg.TargetMainSize,
					TargetSideSize:  cfg.TargetSideSize,
					Optimize:        cfg.Optimize,
					Generations:     cfg.Generations,
					SimHands:        cfg.SimHands,
					OppHandTrapRate: cfg.OppHandTrapRate,
					Seed:            baseSeed + uint64(j.idx)*997,
				})
				if err != nil {
					item.Error = err.Error()
					item.Elapsed = time.Since(itemStart).Round(time.Millisecond).String()
				} else {
					if finalSlug := slugifyDeckType(res.DeckTypeName); finalSlug != "" {
						item.Slug = finalSlug
						outPath = filepath.Join(cfg.OutDir, finalSlug+".ydk")
						item.OutPath = outPath
					}
					item.DeckTypeName = res.DeckTypeName
					item.SourceMode = res.SourceMode
					item.MainCount = len(res.Deck.Main)
					item.ExtraCount = len(res.Deck.Extra)
					item.SideCount = len(res.Deck.Side)
					item.StarterPct = round1(res.Report.GoingFirst5.AtLeast1Starter * 100.0)
					item.HandTrapPct = round1(res.Report.GoingFirst5.AtLeast1HandTrap * 100.0)
					item.BrickPct = round1(res.Report.GoingFirst5.BrickHand * 100.0)
					item.SynergyDensity = round2(res.Report.SynergyDensity)
					if res.Sim != nil && res.Sim.HandsSimulated > 0 {
						item.SimPlayablePct = round1(res.Sim.PlayableRate * 100.0)
						item.SimBoardScore = round2(res.Sim.AvgBoardScore)
					}
					item.Legal = len(res.ValidationIssues) == 0
					item.Adjustments = len(res.BanlistAdjustments)
					if serr := SaveYDK(outPath, res.Deck); serr != nil {
						item.Error = fmt.Sprintf("SaveYDK: %v", serr)
					}
					item.Elapsed = time.Since(itemStart).Round(time.Millisecond).String()
				}

				items[j.idx] = item
				progMu.Lock()
				doneCnt++
				if cfg.OnProgress != nil {
					cfg.OnProgress(doneCnt, len(queries), item)
				}
				progMu.Unlock()
			}
		}()
	}
	wg.Wait()

	blName := fmtNorm
	if bl != nil && bl.Name != "" {
		blName = bl.Name
	}
	out := &BatchBuildResult{
		GeneratedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		Format:      fmtNorm,
		BanlistName: blName,
		OutDir:      cfg.OutDir,
		Total:       len(items),
		Elapsed:     time.Since(start).Round(time.Millisecond).String(),
		Items:       items,
	}
	for _, it := range items {
		switch {
		case it.Error != "":
			out.Failed++
		case it.Skipped:
			out.Skipped++
		default:
			out.Succeeded++
		}
	}

	// Write batch_manifest.json alongside the .ydk files.
	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return out, fmt.Errorf("marshal batch manifest: %w", err)
	}
	if err := writeFileAtomic(filepath.Join(cfg.OutDir, "batch_manifest.json"), raw); err != nil {
		return out, fmt.Errorf("write batch manifest: %w", err)
	}
	return out, nil
}

// SortBatchItemsByQuality returns a copy of items sorted by Starter% descending, then Brick% ascending.
func SortBatchItemsByQuality(items []BatchBuildItem) []BatchBuildItem {
	cp := append([]BatchBuildItem(nil), items...)
	sort.SliceStable(cp, func(i, j int) bool {
		if (cp[i].Error == "") != (cp[j].Error == "") {
			return cp[i].Error == ""
		}
		if cp[i].StarterPct != cp[j].StarterPct {
			return cp[i].StarterPct > cp[j].StarterPct
		}
		if cp[i].BrickPct != cp[j].BrickPct {
			return cp[i].BrickPct < cp[j].BrickPct
		}
		return cp[i].DeckTypeName < cp[j].DeckTypeName
	})
	return cp
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
func round2(v float64) float64 { return math.Round(v*100) / 100 }

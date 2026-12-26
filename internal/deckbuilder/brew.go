package deckbuilder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"edopbot/internal/carddb"
	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

// BrewConfig controls off-meta hybrid discovery and "build around one card" deck brewing.
type BrewConfig struct {
	SeedCard        string  `json:"seed_card,omitempty"`   // optional card name or ID to build around
	Count           int     `json:"count"`                 // number of brewed decks to return (default 5)
	Format          string  `json:"format"`                // tcg, ocg, md, none
	OutDir          string  `json:"out_dir,omitempty"`     // optional folder to write .ydk files + brew_manifest.json
	TargetMainSize  int     `json:"target_main_size"`      // default 40
	TargetSideSize  int     `json:"target_side_size"`      // default 15 (0 for MD)
	ExcludeMeta     bool    `json:"exclude_meta"`          // exclude popular deck_types.json meta names in hybrid mode
	Optimize        bool    `json:"optimize"`              // run GA ratio polish on brewed shells
	Generations     int     `json:"generations"`           // GA generations (default 25)
	SimHands        int     `json:"sim_hands"`             // Turn-1 ocgcore sim hands for dead-card surgery (0 to skip)
	OppHandTrapRate float64 `json:"opp_ht_rate,omitempty"` // opponent hand-trap rate during Turn-1 sim
	Seed            uint64  `json:"seed"`                  // deterministic RNG seed
}

// BrewedDeck captures one discovered off-meta or seed-card deck and its evaluation metrics.
type BrewedDeck struct {
	Name          string   `json:"name"`
	Mode          string   `json:"mode"`
	OutPath       string   `json:"out_path,omitempty"`
	Error         string   `json:"error,omitempty"`
	Packages      []string `json:"packages,omitempty"`
	BridgeReasons []string `json:"bridge_reasons,omitempty"`
	SurgerySwaps  []string `json:"surgery_swaps,omitempty"`
	MainCount     int      `json:"main_count"`
	ExtraCount    int      `json:"extra_count"`
	SideCount     int      `json:"side_count"`
	Fitness       float64  `json:"fitness"`
	StarterPct    float64  `json:"starter_pct"`
	BrickPct      float64  `json:"brick_pct"`
	HandTrapPct   float64  `json:"handtrap_pct"`
	Turn1Playable float64  `json:"turn1_playable_pct,omitempty"`
	Turn1Score    float64  `json:"turn1_score,omitempty"`
	Turn1Disrupts float64  `json:"turn1_disrupts,omitempty"`
	Deck          *Deck    `json:"-"`
}

// BrewResult summarizes a BrewDecks run.
type BrewResult struct {
	Format   string       `json:"format"`
	Mode     string       `json:"mode"`
	SeedCard string       `json:"seed_card,omitempty"`
	OutDir   string       `json:"out_dir,omitempty"`
	Elapsed  string       `json:"elapsed"`
	Decks    []BrewedDeck `json:"decks"`
}

// BrewDecks discovers novel off-meta hybrid decks or builds shells around a single SeedCard
// using the offline CardInteractionGraph, EnginePackages, and optional ocgcore Turn-1 surgery.
func BrewDecks(
	ctx context.Context,
	lookup *search.CardLookup,
	catalog *DeckTypeCatalog,
	banlists *BanlistCatalog,
	pool *ocgcore.WorkerPool,
	cfg BrewConfig,
) (BrewResult, error) {
	start := time.Now()
	if lookup == nil || len(lookup.Cards) == 0 {
		return BrewResult{}, fmt.Errorf("BrewDecks requires a loaded CardLookup")
	}

	fmtName := NormalizeFormat(cfg.Format)
	if fmtName == "" {
		fmtName = FormatTCG
	}
	var bl *Banlist
	if banlists != nil {
		bl = banlists.Get(fmtName)
	}
	if cfg.Count <= 0 {
		cfg.Count = 5
	}
	if cfg.Count > 25 {
		cfg.Count = 25
	}
	if cfg.TargetMainSize < 40 || cfg.TargetMainSize > 60 {
		cfg.TargetMainSize = 40
	}
	if fmtName == FormatMD {
		cfg.TargetSideSize = 0
	} else if cfg.TargetSideSize < 0 || cfg.TargetSideSize > 15 {
		cfg.TargetSideSize = 15
	}
	if cfg.Generations <= 0 {
		cfg.Generations = 25
	}
	if cfg.Seed == 0 {
		cfg.Seed = 42
	}

	graph := BuildCardInteractionGraph(lookup, bl)
	pkgs := ExtractEnginePackages(lookup, bl, graph)
	if len(pkgs) == 0 {
		return BrewResult{}, fmt.Errorf("no viable EnginePackages extracted from CardLookup")
	}

	var (
		mode       string
		candidates []BrewedDeck
		seedCode   uint32
		seedName   string
	)

	if strings.TrimSpace(cfg.SeedCard) != "" {
		mode = "seed_card"
		cd := resolveSeedCard(lookup, bl, cfg.SeedCard)
		if cd == nil {
			return BrewResult{}, fmt.Errorf("seed card %q not found or illegal in %s", cfg.SeedCard, fmtName)
		}
		seedCode = cd.ID
		seedName = cd.Name
		candidates = buildSeedCardCandidates(cd, pkgs, graph, lookup, catalog, bl, cfg)
	} else {
		mode = "novel_hybrid"
		excludeMeta := make(map[string]bool)
		if cfg.ExcludeMeta && catalog != nil {
			for i, sm := range catalog.Summaries(fmtName) {
				if i >= 20 {
					break
				}
				excludeMeta[strings.ToLower(strings.TrimSpace(sm.Name))] = true
			}
		}
		pairings := SuggestNovelPairings(pkgs, graph, excludeMeta, cfg.Count*3)
		if len(pairings) == 0 && len(excludeMeta) > 0 {
			// Fallback if synthetic or small DB excluded everything.
			pairings = SuggestNovelPairings(pkgs, graph, nil, cfg.Count*3)
		}
		candidates = buildHybridCandidates(pairings, lookup, catalog, bl, cfg)
	}

	if len(candidates) == 0 {
		return BrewResult{}, fmt.Errorf("no valid brewed decks could be assembled")
	}

	// Stage 1: Analytical sort & prune to top cfg.Count.
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].Fitness != candidates[j].Fitness {
			return candidates[i].Fitness > candidates[j].Fitness
		}
		return candidates[i].Name < candidates[j].Name
	})
	if len(candidates) > cfg.Count {
		candidates = candidates[:cfg.Count]
	}

	// Stage 2: Optional ocgcore Turn-1 dead-card surgery + GA ratio polish.
	for i := range candidates {
		if ctx.Err() != nil {
			break
		}
		d := candidates[i].Deck
		if d == nil {
			continue
		}

		if pool != nil && cfg.SimHands > 0 {
			simRep, serr := SimulateTurn1(ctx, d, pool, lookup, Turn1Config{
				Hands:           cfg.SimHands,
				Seed:            cfg.Seed + uint64(i+1)*1337,
				OppHandTrapRate: cfg.OppHandTrapRate,
			})
			if serr == nil {
				swaps := applyDeadCardSurgery(d, simRep, graph, lookup, catalog, bl, seedCode)
				if len(swaps) > 0 {
					candidates[i].SurgerySwaps = swaps
					if bl != nil {
						d, _ = RepairDeckForBanlist(d, lookup, bl)
					}
					// Re-simulate after dead-card surgery.
					if simRep2, serr2 := SimulateTurn1(ctx, d, pool, lookup, Turn1Config{
						Hands:           cfg.SimHands,
						Seed:            cfg.Seed + uint64(i+1)*1337,
						OppHandTrapRate: cfg.OppHandTrapRate,
					}); serr2 == nil {
						simRep = simRep2
					}
				}
				candidates[i].Turn1Playable = round1(simRep.PlayableRate * 100.0)
				candidates[i].Turn1Score = round2(simRep.AvgBoardScore)
				candidates[i].Turn1Disrupts = round2(simRep.AvgDisruptions)
			}
		}

		if cfg.Optimize {
			optRes, oerr := OptimizeRatios(ctx, d, nil, lookup, OptConfig{
				TargetMainSize:    cfg.TargetMainSize,
				Generations:       cfg.Generations,
				Seed:              cfg.Seed + uint64(i+1)*997,
				Banlist:           bl,
				AllowSynergySwaps: true,
			})
			if oerr == nil && optRes.AfterDeck != nil {
				d = optRes.AfterDeck
				if seedCode != 0 {
					ensureSeedCopies(d, seedCode, lookup, bl)
				}
			}
		}

		rep := AnalyzeDeck(d, lookup)
		candidates[i].Deck = d
		candidates[i].MainCount = len(d.Main)
		candidates[i].ExtraCount = len(d.Extra)
		candidates[i].SideCount = len(d.Side)
		candidates[i].Fitness = round2(EvaluateDeckFitness(rep))
		candidates[i].StarterPct = round1(rep.GoingFirst5.AtLeast1Starter * 100.0)
		candidates[i].BrickPct = round1(rep.GoingFirst5.BrickHand * 100.0)
		candidates[i].HandTrapPct = round1(rep.GoingFirst5.AtLeast1HandTrap * 100.0)
	}

	// Final ranking combining analytical fitness + Turn-1 real board score.
	sort.SliceStable(candidates, func(i, j int) bool {
		si := candidates[i].Fitness + candidates[i].Turn1Score*0.6 + candidates[i].Turn1Disrupts*4.0
		sj := candidates[j].Fitness + candidates[j].Turn1Score*0.6 + candidates[j].Turn1Disrupts*4.0
		if si != sj {
			return si > sj
		}
		return candidates[i].Name < candidates[j].Name
	})

	// Stage 3: Save .ydk files + brew_manifest.json if OutDir is set.
	outDir := strings.TrimSpace(cfg.OutDir)
	var outputErr error
	if outDir != "" {
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return BrewResult{}, fmt.Errorf("mkdir %s: %w", outDir, err)
		}
		usedSlugs := make(map[string]int, len(candidates))
		for i := range candidates {
			slug := brewSlug(candidates[i].Name)
			usedSlugs[slug]++
			if usedSlugs[slug] > 1 {
				slug = fmt.Sprintf("%s_%d", slug, usedSlugs[slug])
			}
			p := filepath.Join(outDir, slug+".ydk")
			candidates[i].Deck.Name = candidates[i].Name
			if err := SaveYDK(p, candidates[i].Deck); err == nil {
				candidates[i].OutPath = p
			} else {
				candidates[i].Error = err.Error()
				outputErr = errors.Join(outputErr, fmt.Errorf("save brewed deck %q: %w", p, err))
			}
		}
	}

	res := BrewResult{
		Format:   fmtName,
		Mode:     mode,
		SeedCard: seedName,
		OutDir:   outDir,
		Elapsed:  time.Since(start).Round(time.Millisecond).String(),
		Decks:    candidates,
	}
	if outDir != "" {
		raw, err := json.MarshalIndent(res, "", "  ")
		if err != nil {
			outputErr = errors.Join(outputErr, fmt.Errorf("marshal brew manifest: %w", err))
		} else if err := writeFileAtomic(filepath.Join(outDir, "brew_manifest.json"), raw); err != nil {
			outputErr = errors.Join(outputErr, fmt.Errorf("write brew manifest: %w", err))
		}
	}
	if outputErr != nil {
		return res, outputErr
	}
	return res, nil
}

func resolveSeedCard(lookup *search.CardLookup, bl *Banlist, query string) *carddb.CardRecord {
	q := strings.TrimSpace(query)
	if q == "" || lookup == nil {
		return nil
	}
	if id, err := strconv.ParseUint(q, 10, 32); err == nil {
		if cd := lookup.Cards[uint32(id)]; cd != nil && (bl == nil || (bl.IsFormatLegal(cd) && bl.MaxCopies(cd) > 0)) {
			return cd
		}
	}
	qLow := strings.ToLower(q)
	var partial *carddb.CardRecord
	for _, cd := range lookup.Cards {
		if cd == nil || cd.Name == "" {
			continue
		}
		if bl != nil && (!bl.IsFormatLegal(cd) || bl.MaxCopies(cd) <= 0) {
			continue
		}
		nLow := strings.ToLower(cd.Name)
		if nLow == qLow {
			return cd
		}
		if partial == nil && strings.Contains(nLow, qLow) {
			partial = cd
		}
	}
	return partial
}

func buildHybridCandidates(
	pairings []PackagePairing,
	lookup *search.CardLookup,
	catalog *DeckTypeCatalog,
	bl *Banlist,
	cfg BrewConfig,
) []BrewedDeck {
	var out []BrewedDeck
	for _, pair := range pairings {
		d := &Deck{Name: fmt.Sprintf("%s + %s", pair.PkgA.Name, pair.PkgB.Name)}
		addPackageToDeck(d, pair.PkgA, lookup, bl, cfg.TargetMainSize, 15)
		addPackageToDeck(d, pair.PkgB, lookup, bl, cfg.TargetMainSize, 15)
		fillBrewStaples(d, lookup, catalog, bl, cfg.TargetMainSize, cfg.TargetSideSize)
		if bl != nil {
			d, _ = RepairDeckForBanlist(d, lookup, bl)
		}
		if len(d.Main) < 40 {
			continue
		}
		rep := AnalyzeDeck(d, lookup)
		out = append(out, BrewedDeck{
			Name:          d.Name,
			Mode:          "novel_hybrid",
			Packages:      []string{pair.PkgA.Name, pair.PkgB.Name},
			BridgeReasons: pair.Reasons,
			MainCount:     len(d.Main),
			ExtraCount:    len(d.Extra),
			SideCount:     len(d.Side),
			Fitness:       round2(EvaluateDeckFitness(rep)),
			StarterPct:    round1(rep.GoingFirst5.AtLeast1Starter * 100.0),
			BrickPct:      round1(rep.GoingFirst5.BrickHand * 100.0),
			HandTrapPct:   round1(rep.GoingFirst5.AtLeast1HandTrap * 100.0),
			Deck:          d,
		})
	}
	return out
}

func buildSeedCardCandidates(
	seed *carddb.CardRecord,
	pkgs []EnginePackage,
	graph *CardInteractionGraph,
	lookup *search.CardLookup,
	catalog *DeckTypeCatalog,
	bl *Banlist,
	cfg BrewConfig,
) []BrewedDeck {
	rev := graph.FindReverseEnablers(seed.ID, 2, 24)
	enablerWeights := make(map[uint32]float64, len(rev))
	for _, e := range rev {
		enablerWeights[e.Src] = float64(e.Weight)
	}

	type scoredPkg struct {
		pkg     EnginePackage
		score   float64
		reasons []string
	}
	var scored []scoredPkg
	for _, p := range pkgs {
		sc := p.QualityScore * 0.4
		var reasons []string
		if seed.Setcodes[0] != 0 && p.Setcode == seed.Setcodes[0] {
			sc += 2.0
			reasons = append(reasons, "native archetype shell")
		}
		for _, cw := range p.CoreMain {
			if w, ok := enablerWeights[cw.Code]; ok {
				sc += w * 1.5
				if cd := lookup.Cards[cw.Code]; cd != nil && len(reasons) < 3 {
					reasons = append(reasons, "enabler: "+cd.Name)
				}
			}
		}
		for _, ex := range p.BridgeExtra {
			if w, ok := enablerWeights[ex]; ok {
				sc += w * 1.6
				if cd := lookup.Cards[ex]; cd != nil && len(reasons) < 3 {
					reasons = append(reasons, "extra bridge: "+cd.Name)
				}
			}
		}
		if seed.Attribute != 0 && (p.Produces.Attributes&seed.Attribute) != 0 {
			sc += 0.25
		}
		if seed.Race != 0 && (p.Produces.Races&seed.Race) != 0 {
			sc += 0.35
		}
		scored = append(scored, scoredPkg{pkg: p, score: sc, reasons: reasons})
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].pkg.Setcode < scored[j].pkg.Setcode
	})
	if len(scored) > cfg.Count*2 {
		scored = scored[:cfg.Count*2]
	}

	var out []BrewedDeck
	for _, sp := range scored {
		d := &Deck{Name: fmt.Sprintf("%s (%s)", seed.Name, sp.pkg.Name)}
		// Always include the seed card first.
		addCardToBrewDeck(d, seed.ID, 3, lookup, bl, cfg.TargetMainSize, 15)
		// Add top reverse enablers (up to 4 unique cards).
		enAdded := 0
		for _, e := range rev {
			if enAdded >= 4 {
				break
			}
			if addCardToBrewDeck(d, e.Src, 3, lookup, bl, cfg.TargetMainSize, 15) {
				enAdded++
			}
		}
		// Add the selected engine package + staples.
		addPackageToDeck(d, sp.pkg, lookup, bl, cfg.TargetMainSize, 15)
		fillBrewStaples(d, lookup, catalog, bl, cfg.TargetMainSize, cfg.TargetSideSize)
		if bl != nil {
			d, _ = RepairDeckForBanlist(d, lookup, bl)
		}
		ensureSeedCopies(d, seed.ID, lookup, bl)
		if len(d.Main) < 40 {
			continue
		}
		rep := AnalyzeDeck(d, lookup)
		out = append(out, BrewedDeck{
			Name:          d.Name,
			Mode:          "seed_card",
			Packages:      []string{sp.pkg.Name},
			BridgeReasons: sp.reasons,
			MainCount:     len(d.Main),
			ExtraCount:    len(d.Extra),
			SideCount:     len(d.Side),
			Fitness:       round2(EvaluateDeckFitness(rep)),
			StarterPct:    round1(rep.GoingFirst5.AtLeast1Starter * 100.0),
			BrickPct:      round1(rep.GoingFirst5.BrickHand * 100.0),
			HandTrapPct:   round1(rep.GoingFirst5.AtLeast1HandTrap * 100.0),
			Deck:          d,
		})
	}
	return out
}

func addPackageToDeck(d *Deck, pkg EnginePackage, lookup *search.CardLookup, bl *Banlist, maxMain, maxExtra int) {
	for _, cw := range pkg.CoreMain {
		addCardToBrewDeck(d, cw.Code, cw.Copies, lookup, bl, maxMain, maxExtra)
	}
	for _, ex := range pkg.BridgeExtra {
		addCardToBrewDeck(d, ex, 1, lookup, bl, maxMain, maxExtra)
	}
}

func addCardToBrewDeck(d *Deck, code uint32, copies int, lookup *search.CardLookup, bl *Banlist, maxMain, maxExtra int) bool {
	if d == nil || code == 0 || copies <= 0 || lookup == nil {
		return false
	}
	cd := lookup.Cards[code]
	if cd == nil {
		return false
	}
	maxLegal := 3
	if bl != nil {
		if !bl.IsFormatLegal(cd) {
			return false
		}
		if mc := bl.MaxCopies(cd); mc < maxLegal {
			maxLegal = mc
		}
	}
	if maxLegal <= 0 {
		return false
	}
	cur := countCopiesInDeck(d, code)
	want := copies
	if cur+want > maxLegal {
		want = maxLegal - cur
	}
	if want <= 0 {
		return false
	}
	added := false
	if isExtraCard(cd) {
		for i := 0; i < want && len(d.Extra) < maxExtra; i++ {
			d.Extra = append(d.Extra, code)
			added = true
		}
	} else {
		for i := 0; i < want && len(d.Main) < maxMain; i++ {
			d.Main = append(d.Main, code)
			added = true
		}
	}
	return added
}

func fillBrewStaples(d *Deck, lookup *search.CardLookup, catalog *DeckTypeCatalog, bl *Banlist, targetMain, targetSide int) {
	mainCopies := catalogStapleCopies(catalog, bl, "main")
	for _, code := range FilterCompatibleStaples(catalogMainStaples(catalog, bl), d, lookup) {
		if len(d.Main) >= targetMain {
			break
		}
		addCardToBrewDeck(d, code, stapleWantCopies(mainCopies, code, 3), lookup, bl, targetMain, 15)
	}
	// If still short (e.g. minimal synthetic lookup in unit tests), pad with high-utility legal main cards.
	if len(d.Main) < targetMain && lookup != nil {
		var pool []*carddb.CardRecord
		for _, cd := range lookup.Cards {
			if cd == nil || isExtraCard(cd) {
				continue
			}
			if bl != nil && (!bl.IsFormatLegal(cd) || bl.MaxCopies(cd) <= 0) {
				continue
			}
			pool = append(pool, cd)
		}
		sort.Slice(pool, func(i, j int) bool {
			si, sj := cardUtilityScore(pool[i]), cardUtilityScore(pool[j])
			if si != sj {
				return si > sj
			}
			return pool[i].ID < pool[j].ID
		})
		for _, cd := range pool {
			if len(d.Main) >= targetMain {
				break
			}
			addCardToBrewDeck(d, cd.ID, 3, lookup, bl, targetMain, 15)
		}
	}
	if targetSide > 0 {
		sideCopies := catalogStapleCopies(catalog, bl, "side")
		for _, code := range catalogSideStaples(catalog, bl) {
			if len(d.Side) >= targetSide {
				break
			}
			cd := lookup.Cards[code]
			if cd == nil {
				continue
			}
			maxLegal := 3
			if bl != nil {
				if !bl.IsFormatLegal(cd) {
					continue
				}
				maxLegal = bl.MaxCopies(cd)
			}
			want := stapleWantCopies(sideCopies, code, 3)
			cur := countCopiesInDeck(d, code)
			for k := 0; k < want && cur < maxLegal && len(d.Side) < targetSide; k++ {
				d.Side = append(d.Side, code)
				cur++
			}
		}
	}
	fillBrewExtra(d, lookup, bl, 15)
}

// fillBrewExtra tops up brewed Extra Decks up to maxExtra (15) with native archetype Extra Deck
// bosses/starters matching Main Deck setcodes first, then generic Link/matching-Rank Xyz staples.
func fillBrewExtra(d *Deck, lookup *search.CardLookup, bl *Banlist, maxExtra int) {
	if d == nil || lookup == nil || len(d.Extra) >= maxExtra {
		return
	}
	setcodeFreq := make(map[uint16]int)
	levelFreq := make(map[uint32]int)
	for _, code := range d.Main {
		cd := lookup.Cards[code]
		if cd == nil {
			continue
		}
		for _, sc := range cd.Setcodes {
			if sc != 0 {
				setcodeFreq[sc]++
			}
		}
		if (cd.Type&protocol.TypeMonster) != 0 && cd.Level > 0 && cd.Level <= 12 {
			levelFreq[cd.Level]++
		}
	}

	type extraCand struct {
		cd      *carddb.CardRecord
		score   float64
		native  bool
		maxCopy int
	}
	var nativePool, genericPool []extraCand
	for _, cd := range lookup.Cards {
		if cd == nil || !isExtraCard(cd) {
			continue
		}
		if bl != nil && (!bl.IsFormatLegal(cd) || bl.MaxCopies(cd) <= 0) {
			continue
		}
		isNative := false
		for _, sc := range cd.Setcodes {
			if sc != 0 && setcodeFreq[sc] >= 2 {
				isNative = true
				break
			}
		}
		util := cardUtilityScore(cd) +
			cd.Scores[carddb.IdxBossPayoff]*2.0 +
			cd.Scores[carddb.IdxOmniNegate]*2.5 +
			cd.Scores[carddb.IdxNegate]*1.8 +
			cd.Scores[carddb.IdxQuickDisruption]*1.5 +
			cd.Scores[carddb.IdxStarter]*1.6
		if isNative {
			copies := 1
			if util >= 2.2 {
				copies = 2
			}
			nativePool = append(nativePool, extraCand{cd: cd, score: util, native: true, maxCopy: copies})
			continue
		}
		// Generic Link-2/3/4 or matching-Rank Xyz toolbox
		isLink := (cd.Type & protocol.TypeLink) != 0
		isXyz := (cd.Type & protocol.TypeXyz) != 0
		if isLink && cd.Level >= 1 && cd.Level <= 4 {
			desc := strings.ToLower(cd.Desc)
			if strings.Contains(desc, "effect monster") || strings.Contains(desc, "2+ monster") || strings.Contains(desc, "2 monster") {
				genericPool = append(genericPool, extraCand{cd: cd, score: util, maxCopy: 1})
			}
		} else if isXyz && levelFreq[cd.Level] >= 4 {
			desc := strings.ToLower(cd.Desc)
			if strings.Contains(desc, "level "+fmt.Sprintf("%d", cd.Level)+" monster") {
				genericPool = append(genericPool, extraCand{cd: cd, score: util + 0.5, maxCopy: 1})
			}
		}
	}

	sortPool := func(pool []extraCand) {
		sort.Slice(pool, func(i, j int) bool {
			if pool[i].score != pool[j].score {
				return pool[i].score > pool[j].score
			}
			return pool[i].cd.ID < pool[j].cd.ID
		})
	}
	sortPool(nativePool)
	sortPool(genericPool)

	// Add up to 12 native archetype Extra Deck slots first.
	nativeCap := maxExtra - 3
	if nativeCap < 10 {
		nativeCap = maxExtra
	}
	for _, c := range nativePool {
		if len(d.Extra) >= nativeCap {
			break
		}
		addCardToBrewDeck(d, c.cd.ID, c.maxCopy, lookup, bl, len(d.Main), maxExtra)
	}
	// Top up remaining slots to 15 with generic Extra Deck staples.
	for _, c := range genericPool {
		if len(d.Extra) >= maxExtra {
			break
		}
		addCardToBrewDeck(d, c.cd.ID, 1, lookup, bl, len(d.Main), maxExtra)
	}
	// If still below maxExtra, fill any remaining slots from nativePool.
	for _, c := range nativePool {
		if len(d.Extra) >= maxExtra {
			break
		}
		addCardToBrewDeck(d, c.cd.ID, c.maxCopy, lookup, bl, len(d.Main), maxExtra)
	}
}

// applyDeadCardSurgery replaces up to 2 frequently dead Main Deck cards from SimulateTurn1
// with high-weight CardInteractionGraph neighbors or compatible starters.
func applyDeadCardSurgery(
	d *Deck,
	sim Turn1Report,
	graph *CardInteractionGraph,
	lookup *search.CardLookup,
	catalog *DeckTypeCatalog,
	bl *Banlist,
	protectCode uint32,
) []string {
	if d == nil || lookup == nil || len(sim.TopDeadCards) == 0 {
		return nil
	}
	// Gather candidate replacements from graph neighbors of existing Main Deck cards.
	candScore := make(map[uint32]float64)
	for _, code := range d.Main {
		if graph != nil {
			for _, e := range graph.Out[code] {
				if cd := lookup.Cards[e.Dst]; cd != nil && !isExtraCard(cd) && cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender|carddb.RoleDrawPower) {
					candScore[e.Dst] += float64(e.Weight)
				}
			}
		}
	}
	for _, code := range FilterCompatibleStaples(catalogMainStaples(catalog, bl), d, lookup) {
		if cd := lookup.Cards[code]; cd != nil && !isExtraCard(cd) {
			candScore[code] += 0.35
		}
	}

	type repl struct {
		code  uint32
		score float64
	}
	var repls []repl
	for code, sc := range candScore {
		repls = append(repls, repl{code: code, score: sc})
	}
	sort.Slice(repls, func(i, j int) bool {
		if repls[i].score != repls[j].score {
			return repls[i].score > repls[j].score
		}
		return repls[i].code < repls[j].code
	})

	var swaps []string
	for _, dc := range sim.TopDeadCards {
		if len(swaps) >= 2 {
			break
		}
		if dc.DeadRate < 0.35 || dc.Code == protectCode {
			continue
		}
		// Pick first legal replacement that isn't already maxed out and isn't the dead card itself.
		var chosen uint32
		for _, r := range repls {
			if r.code == dc.Code {
				continue
			}
			cd := lookup.Cards[r.code]
			if cd == nil || isExtraCard(cd) {
				continue
			}
			maxLegal := 3
			if bl != nil {
				if !bl.IsFormatLegal(cd) {
					continue
				}
				maxLegal = bl.MaxCopies(cd)
			}
			if countCopiesInDeck(d, r.code) < maxLegal {
				chosen = r.code
				break
			}
		}
		if chosen == 0 {
			continue
		}
		// Swap 1 copy of dc.Code for 1 copy of chosen.
		for idx, c := range d.Main {
			if c == dc.Code {
				d.Main[idx] = chosen
				outName := dc.Name
				if outName == "" {
					outName = strconv.FormatUint(uint64(dc.Code), 10)
				}
				inName := strconv.FormatUint(uint64(chosen), 10)
				if cd := lookup.Cards[chosen]; cd != nil && cd.Name != "" {
					inName = cd.Name
				}
				swaps = append(swaps, fmt.Sprintf("-1 %s -> +1 %s (dead %.0f%%)", outName, inName, dc.DeadRate*100))
				break
			}
		}
	}
	return swaps
}

func ensureSeedCopies(d *Deck, seedCode uint32, lookup *search.CardLookup, bl *Banlist) {
	if d == nil || seedCode == 0 || lookup == nil {
		return
	}
	cd := lookup.Cards[seedCode]
	if cd == nil || isExtraCard(cd) {
		return
	}
	if countCopiesInDeck(d, seedCode) > 0 {
		return
	}
	if len(d.Main) > 0 {
		d.Main[len(d.Main)-1] = seedCode
	}
}

func countCopiesInDeck(d *Deck, code uint32) int {
	n := 0
	for _, c := range d.Main {
		if c == code {
			n++
		}
	}
	for _, c := range d.Extra {
		if c == code {
			n++
		}
	}
	for _, c := range d.Side {
		if c == code {
			n++
		}
	}
	return n
}

func brewSlug(name string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		return "brewed-deck"
	}
	return s
}

package deckbuilder

import (
	"context"
	"math"
	"math/rand"
	"sort"

	"edopbot/internal/ocgcore"
	"edopbot/internal/search"
)

// OptConfig controls the seeded GA + Hill-Climbing ratio optimizer.
type OptConfig struct {
	TargetMainSize int      // defaults to 40 (clamped to [40, 60])
	PopulationSize int      // defaults to 40
	Generations    int      // defaults to 35
	SimHands       int      // if > 0 and pool != nil, evaluates top candidates with headless Turn-1 sim
	Seed           uint64
	Banlist        *Banlist // optional TCG/OCG banlist enforced during optimization
}

// RatioDiff records one card copy-count change from Base to Optimized.
type RatioDiff struct {
	Code   uint32 `json:"code"`
	Name   string `json:"name"`
	Before int    `json:"before"`
	After  int    `json:"after"`
}

// OptResult holds before/after decks, reports, diffs, and fitness history.
type OptResult struct {
	BeforeDeck    *Deck        `json:"before_deck"`
	AfterDeck     *Deck        `json:"after_deck"`
	BeforeReport  DeckReport   `json:"before_report"`
	AfterReport   DeckReport   `json:"after_report"`
	BeforeSim     *Turn1Report `json:"before_sim,omitempty"`
	AfterSim      *Turn1Report `json:"after_sim,omitempty"`
	BeforeFitness float64      `json:"before_fitness"`
	AfterFitness  float64      `json:"after_fitness"`
	History       []float64    `json:"history"`
	Diffs         []RatioDiff  `json:"diffs"`
}

// EvaluateDeckFitness computes a deck-agnostic analytical fitness score combining exact hypergeometric
// consistency (going 1st & 2nd), brick avoidance, handtrap/breaker balance, and synergy density.
func EvaluateDeckFitness(rep DeckReport) float64 {
	g1 := rep.GoingFirst5
	g2 := rep.GoingSecond6

	score := 0.0
	score += g1.AtLeast1Starter * 38.0
	score += g1.StarterAndExtend * 22.0
	score += g1.StarterAndHT * 18.0
	score += g1.AtLeast1HandTrap * 14.0
	score += g2.AtLeast1Breaker * 8.0
	score += g2.AtLeast1Starter * 12.0
	score += rep.SynergyDensity * 15.0

	// Penalize bricks and overly bloated decks (>40 cards reduce draw consistency unless justified)
	score -= g1.BrickHand * 45.0
	score -= g1.AtLeast2HandTraps * 6.0 // slight penalty for flooding too many handtraps at expense of engine
	if rep.MainSize > 40 {
		score -= float64(rep.MainSize-40) * 0.45
	}
	if rep.MainSize < 40 || rep.MainSize > 60 {
		score -= 100.0
	}
	return score
}

// OptimizeRatios runs a seeded Genetic Algorithm + steepest-ascent local hill-climbing pass over the
// unique card pool in base.Main, adjusting copy counts in [0..3] to maximize consistency and synergy.
func OptimizeRatios(ctx context.Context, base *Deck, pool *ocgcore.WorkerPool, lookup *search.CardLookup, cfg OptConfig) (OptResult, error) {
	if cfg.TargetMainSize < 40 || cfg.TargetMainSize > 60 {
		cfg.TargetMainSize = 40
	}
	if cfg.PopulationSize < 12 {
		cfg.PopulationSize = 40
	}
	if cfg.Generations < 5 {
		cfg.Generations = 35
	}
	if cfg.Seed == 0 {
		cfg.Seed = 0x2026ed0b
	}

	rng := rand.New(rand.NewSource(int64(cfg.Seed)))

	// Extract unique card pool + initial counts from base.Main, respecting Banlist limits.
	baseCounts := make(map[uint32]int)
	var uniqueCards []uint32
	seenUnique := make(map[uint32]bool)
	for _, code := range base.Main {
		if !seenUnique[code] {
			seenUnique[code] = true
			uniqueCards = append(uniqueCards, code)
		}
		baseCounts[code]++
	}

	// Count Extra Deck usage per alias key so Main + Extra never exceeds banlist limits.
	extraAliasUsed := make(map[uint32]int)
	for _, code := range base.Extra {
		if cd := lookup.Get(code); cd != nil {
			extraAliasUsed[cardAliasKey(cd)]++
		}
	}

	cardMaxCap := func(code uint32) int {
		cd := lookup.Get(code)
		if cd == nil {
			if cfg.Banlist != nil && cfg.Banlist.Format != FormatNone {
				return 0
			}
			return 3
		}
		lim := 3
		if cfg.Banlist != nil {
			lim = cfg.Banlist.MaxCopies(cd)
		}
		rem := lim - extraAliasUsed[cardAliasKey(cd)]
		if rem < 0 {
			return 0
		}
		return rem
	}

	// If banlist filtering reduces legal Main capacity below TargetMainSize, inject legal format staples.
	calcMaxPossible := func() int {
		aliasCap := make(map[uint32]int)
		for _, code := range uniqueCards {
			capLim := cardMaxCap(code)
			if capLim == 0 {
				continue
			}
			key := code
			if cd := lookup.Get(code); cd != nil {
				key = cardAliasKey(cd)
			}
			if capLim > aliasCap[key] {
				aliasCap[key] = capLim
			}
		}
		total := 0
		for _, c := range aliasCap {
			total += c
		}
		return total
	}

	if calcMaxPossible() < cfg.TargetMainSize {
		for _, code := range formatMainStaples(cfg.Banlist) {
			if calcMaxPossible() >= cfg.TargetMainSize {
				break
			}
			if seenUnique[code] || cardMaxCap(code) == 0 {
				continue
			}
			seenUnique[code] = true
			uniqueCards = append(uniqueCards, code)
		}
	}

	sort.Slice(uniqueCards, func(i, j int) bool { return uniqueCards[i] < uniqueCards[j] })
	numUnique := len(uniqueCards)

	maxCaps := make([]int, numUnique)
	aliasKeys := make([]uint32, numUnique)
	aliasGroups := make(map[uint32][]int)
	for i, code := range uniqueCards {
		maxCaps[i] = cardMaxCap(code)
		key := code
		if cd := lookup.Get(code); cd != nil {
			key = cardAliasKey(cd)
		}
		aliasKeys[i] = key
		aliasGroups[key] = append(aliasGroups[key], i)
	}

	// Cap TargetMainSize if legal pool cannot fill it
	maxPossible := calcMaxPossible()
	targetSize := cfg.TargetMainSize
	if targetSize > maxPossible {
		targetSize = maxPossible
	}

	// Repair Extra & Side copies if a banlist is active
	optExtra := append([]uint32(nil), base.Extra...)
	optSide := append([]uint32(nil), base.Side...)
	if cfg.Banlist != nil && cfg.Banlist.Format != FormatNone {
		repaired, _ := RepairDeckForBanlist(&Deck{Name: base.Name, Extra: optExtra, Side: optSide}, lookup, cfg.Banlist)
		optExtra = repaired.Extra
		optSide = repaired.Side
	}

	genomeToDeck := func(g []int) *Deck {
		out := &Deck{
			Name:  base.Name + "_opt",
			Main:  make([]uint32, 0, targetSize),
			Extra: append([]uint32(nil), optExtra...),
			Side:  make([]uint32, 0, len(optSide)),
		}
		used := make(map[uint32]int)
		for i, cnt := range g {
			key := aliasKeys[i]
			for k := 0; k < cnt; k++ {
				out.Main = append(out.Main, uniqueCards[i])
				used[key]++
			}
		}
		for _, code := range out.Extra {
			if cd := lookup.Get(code); cd != nil {
				used[cardAliasKey(cd)]++
			}
		}
		for _, code := range optSide {
			cd := lookup.Get(code)
			lim := 3
			key := code
			if cd != nil {
				key = cardAliasKey(cd)
				if cfg.Banlist != nil {
					lim = cfg.Banlist.MaxCopies(cd)
				}
			}
			if used[key] < lim {
				out.Side = append(out.Side, code)
				used[key]++
			}
		}
		return out
	}

	aliasUsedCount := func(g []int, key uint32) int {
		s := 0
		for _, idx := range aliasGroups[key] {
			s += g[idx]
		}
		return s
	}

	canIncrement := func(g []int, idx int) bool {
		if maxCaps[idx] <= 0 || g[idx] >= maxCaps[idx] {
			return false
		}
		key := aliasKeys[idx]
		nextTotal := aliasUsedCount(g, key) + 1
		if nextTotal > maxCaps[idx] {
			return false
		}
		for _, other := range aliasGroups[key] {
			if g[other] > 0 && nextTotal > maxCaps[other] {
				return false
			}
		}
		return true
	}

	repair := func(g []int) {
		sum := 0
		for i := range g {
			if g[i] < 0 {
				g[i] = 0
			}
			if g[i] > maxCaps[i] {
				g[i] = maxCaps[i]
			}
			sum += g[i]
		}
		// Enforce shared alias caps across alt-arts & always-treated-as cards
		for _, idxs := range aliasGroups {
			if len(idxs) <= 1 {
				continue
			}
			capLim := 3
			total := 0
			for _, idx := range idxs {
				total += g[idx]
				if g[idx] > 0 && maxCaps[idx] < capLim {
					capLim = maxCaps[idx]
				}
			}
			for total > capLim {
				for _, idx := range idxs {
					if g[idx] > 0 && total > capLim {
						g[idx]--
						total--
						sum--
					}
				}
			}
		}
		guard := 0
		for sum < targetSize && guard < numUnique*16+64 {
			guard++
			idx := rng.Intn(numUnique)
			if canIncrement(g, idx) {
				g[idx]++
				sum++
			}
		}
		if sum < targetSize {
			for i := 0; i < numUnique && sum < targetSize; i++ {
				for canIncrement(g, i) && sum < targetSize {
					g[i]++
					sum++
				}
			}
		}
		for sum > targetSize {
			idx := rng.Intn(numUnique)
			if g[idx] > 0 {
				g[idx]--
				sum--
			}
		}
	}

	evalGenome := func(g []int) float64 {
		dk := genomeToDeck(g)
		rep := AnalyzeDeck(dk, lookup)
		return EvaluateDeckFitness(rep)
	}

	type indiv struct {
		g   []int
		fit float64
	}

	// Build initial genome from base deck (clamped to banlist maxCaps)
	initG := make([]int, numUnique)
	for i, code := range uniqueCards {
		c := baseCounts[code]
		if c > maxCaps[i] {
			c = maxCaps[i]
		}
		initG[i] = c
	}

	beforeRep := AnalyzeDeck(base, lookup)
	beforeFit := EvaluateDeckFitness(beforeRep)
	baseIllegal := cfg.Banlist != nil && cfg.Banlist.Format != FormatNone && len(ValidateWithBanlist(base, lookup, cfg.Banlist)) > 0

	// Initialize population: exact base genome (repaired to banlist) + mutated variants
	pop := make([]indiv, cfg.PopulationSize)
	g0 := append([]int(nil), initG...)
	repair(g0)
	pop[0] = indiv{g: g0, fit: evalGenome(g0)}

	for p := 1; p < cfg.PopulationSize; p++ {
		g := append([]int(nil), g0...)
		// Apply 2..6 random copy perturbations
		muts := 2 + rng.Intn(5)
		for m := 0; m < muts && numUnique > 1; m++ {
			a := rng.Intn(numUnique)
			b := rng.Intn(numUnique)
			if a != b && g[a] > 0 && canIncrement(g, b) {
				g[a]--
				g[b]++
			}
		}
		repair(g)
		pop[p] = indiv{g: g, fit: evalGenome(g)}
	}

	history := make([]float64, 0, cfg.Generations+1)
	sortPop := func() {
		sort.SliceStable(pop, func(i, j int) bool { return pop[i].fit > pop[j].fit })
	}
	sortPop()
	history = append(history, pop[0].fit)

	// Genetic Algorithm loop
	eliteCount := cfg.PopulationSize / 5
	if eliteCount < 2 {
		eliteCount = 2
	}
	for gen := 0; gen < cfg.Generations; gen++ {
		if err := ctx.Err(); err != nil {
			return OptResult{}, err
		}
		next := make([]indiv, 0, cfg.PopulationSize)
		for i := 0; i < eliteCount; i++ {
			next = append(next, indiv{g: append([]int(nil), pop[i].g...), fit: pop[i].fit})
		}
		tournament := func() indiv {
			best := pop[rng.Intn(len(pop))]
			for k := 0; k < 2; k++ {
				cand := pop[rng.Intn(len(pop))]
				if cand.fit > best.fit {
					best = cand
				}
			}
			return best
		}
		for len(next) < cfg.PopulationSize {
			p1 := tournament()
			p2 := tournament()
			child := make([]int, numUnique)
			for i := 0; i < numUnique; i++ {
				if rng.Intn(2) == 0 {
					child[i] = p1.g[i]
				} else {
					child[i] = p2.g[i]
				}
			}
			// Mutate 1..2 swaps
			if numUnique > 1 {
				swaps := 1 + rng.Intn(2)
				for s := 0; s < swaps; s++ {
					a := rng.Intn(numUnique)
					b := rng.Intn(numUnique)
					if a != b && child[a] > 0 && canIncrement(child, b) {
						child[a]--
						child[b]++
					}
				}
			}
			repair(child)
			next = append(next, indiv{g: child, fit: evalGenome(child)})
		}
		pop = next
		sortPop()
		history = append(history, pop[0].fit)
	}

	// Local steepest-ascent hill-climbing polish on the best GA genome
	bestG := append([]int(nil), pop[0].g...)
	bestFit := pop[0].fit
	for pass := 0; pass < 6; pass++ {
		improved := false
		for i := 0; i < numUnique; i++ {
			if bestG[i] == 0 {
				continue
			}
			for j := 0; j < numUnique; j++ {
				if i == j || !canIncrement(bestG, j) {
					continue
				}
				bestG[i]--
				bestG[j]++
				f := evalGenome(bestG)
				if f > bestFit+1e-6 {
					bestFit = f
					improved = true
				} else {
					bestG[i]++
					bestG[j]--
				}
			}
		}
		if !improved {
			break
		}
	}

	// Never regress below the starting base deck if base was already legal & optimal
	var afterDeck *Deck
	var afterRep DeckReport
	var afterFit float64
	if bestFit >= beforeFit || baseIllegal {
		afterDeck = genomeToDeck(bestG)
		afterRep = AnalyzeDeck(afterDeck, lookup)
		afterFit = bestFit
	} else {
		afterDeck = base.Clone()
		afterRep = beforeRep
		afterFit = beforeFit
	}

	res := OptResult{
		BeforeDeck:    base.Clone(),
		AfterDeck:     afterDeck,
		BeforeReport:  beforeRep,
		AfterReport:   afterRep,
		BeforeFitness: math.Round(beforeFit*100) / 100,
		AfterFitness:  math.Round(afterFit*100) / 100,
		History:       history,
	}

	// Compute copy-count diff
	afterCounts := make(map[uint32]int)
	for _, c := range afterDeck.Main {
		afterCounts[c]++
	}
	for _, code := range uniqueCards {
		b := baseCounts[code]
		a := afterCounts[code]
		if b != a {
			name := ""
			if cd := lookup.Get(code); cd != nil {
				name = cd.Name
			}
			res.Diffs = append(res.Diffs, RatioDiff{
				Code:   code,
				Name:   name,
				Before: b,
				After:  a,
			})
		}
	}

	// Optional headless Turn-1 simulation validation before & after
	if cfg.SimHands > 0 && pool != nil {
		sBefore, err := SimulateTurn1(ctx, base, pool, lookup, Turn1Config{Hands: cfg.SimHands, Seed: cfg.Seed})
		if err != nil {
			return OptResult{}, err
		}
		sAfter, err := SimulateTurn1(ctx, afterDeck, pool, lookup, Turn1Config{Hands: cfg.SimHands, Seed: cfg.Seed})
		if err != nil {
			return OptResult{}, err
		}
		res.BeforeSim = &sBefore
		res.AfterSim = &sAfter
	}

	return res, nil
}

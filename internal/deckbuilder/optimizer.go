package deckbuilder

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strconv"
	"strings"

	"edopbot/internal/carddb"
	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

// OptConfig controls the seeded GA + Hill-Climbing ratio optimizer.
type OptConfig struct {
	TargetMainSize       int            // defaults to 40 (clamped to [40, 60])
	PopulationSize       int            // defaults to 40
	Generations          int            // defaults to 35
	SimHands             int            // if > 0 and pool != nil, evaluates top finalists with headless Turn-1 sim
	SimFinalists         int            // defaults to 6 (used when SimHands > 0 && pool != nil)
	OppHandTrapRate      float64        // optional opponent hand-trap rate passed to SimulateTurn1 (0.0..1.0)
	AllowSynergySwaps    bool           // expand candidate pool with synergy-backed Main Deck cards
	MaxSynergyCandidates int            // defaults to 12 when AllowSynergySwaps is true
	MinCopies            map[uint32]int // optional per-card minimum copy floor (e.g. preserved manual seed cards)
	Seed                 uint64
	Banlist              *Banlist // optional TCG/OCG/MD banlist enforced during optimization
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

	// Penalize bricks, HOPT duplicate hands, excessive hand-trap flooding (>55% P(2+ HT)),
	// Normal Summon clogs (>10 NS monsters), unsummonable Extra Deck slots, extra Garnet copies,
	// and bloated decks (>40 cards).
	score -= g1.BrickHand * 48.0
	if g1.AtLeast2HandTraps > 0.55 {
		// Allow modern 12-15 hand-trap competitive builds; penalize only over-flooding engine slots.
		score -= (g1.AtLeast2HandTraps - 0.55) * 14.0
	}
	score -= g1.DuplicateHOPTRate * 11.5
	if rep.NormalSummonCount > 10 {
		score -= math.Min(12.0, float64(rep.NormalSummonCount-10)*1.1)
	}
	unsummonable := 0
	for _, ex := range rep.ExtraAudit.Entries {
		if !ex.Summonable {
			unsummonable++
		}
	}
	if unsummonable > 0 {
		score -= math.Min(10.0, float64(unsummonable)*2.0)
	}
	for _, g := range rep.Garnets {
		if g.Copies > 1 {
			score -= float64(g.Copies-1) * 4.5
		}
	}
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
	if base == nil {
		return OptResult{}, fmt.Errorf("optimizer: base deck is required")
	}
	if lookup == nil {
		return OptResult{}, fmt.Errorf("optimizer: card lookup is required")
	}
	if len(base.Main) == 0 {
		return OptResult{}, fmt.Errorf("optimizer: base deck Main Deck is empty")
	}
	if cfg.TargetMainSize < 40 || cfg.TargetMainSize > 60 {
		cfg.TargetMainSize = 40
	}
	if cfg.PopulationSize < 12 {
		cfg.PopulationSize = 40
	}
	if cfg.Generations < 5 {
		cfg.Generations = 35
	}
	if cfg.MaxSynergyCandidates <= 0 {
		cfg.MaxSynergyCandidates = 12
	}
	if cfg.SimFinalists <= 0 {
		cfg.SimFinalists = 6
	}
	if cfg.Seed == 0 {
		cfg.Seed = 0x2026ed0b
	}

	rng := rand.New(rand.NewSource(int64(cfg.Seed)))
	beforeRep := AnalyzeDeck(base, lookup)
	beforeFit := EvaluateDeckFitness(beforeRep)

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
		for _, code := range FilterCompatibleStaples(formatMainStaples(cfg.Banlist), base, lookup) {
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

	// Expand uniqueCards with top synergy-backed Main Deck candidates (baseCounts[code] == 0).
	if cfg.AllowSynergySwaps && lookup != nil {
		synCands := selectSynergyCandidates(base, beforeRep, seenUnique, cardMaxCap, lookup, cfg.MaxSynergyCandidates)
		for _, code := range synCands {
			if seenUnique[code] {
				continue
			}
			seenUnique[code] = true
			uniqueCards = append(uniqueCards, code)
		}
	}

	sort.Slice(uniqueCards, func(i, j int) bool { return uniqueCards[i] < uniqueCards[j] })
	numUnique := len(uniqueCards)

	maxCaps := make([]int, numUnique)
	gaMaxCaps := make([]int, numUnique)
	minCaps := make([]int, numUnique)
	garnetSet := make(map[uint32]bool, len(beforeRep.Garnets))
	for _, g := range beforeRep.Garnets {
		garnetSet[g.Code] = true
	}
	aliasKeys := make([]uint32, numUnique)
	aliasGroups := make(map[uint32][]int)
	for i, code := range uniqueCards {
		maxCaps[i] = cardMaxCap(code)
		gaMaxCaps[i] = maxCaps[i]
		if cfg.MinCopies != nil {
			mc := cfg.MinCopies[code]
			if mc < 0 {
				mc = 0
			}
			if mc > maxCaps[i] {
				mc = maxCaps[i]
			}
			minCaps[i] = mc
		}
		key := code
		if cd := lookup.Get(code); cd != nil {
			key = cardAliasKey(cd)
		}
		aliasKeys[i] = key
		aliasGroups[key] = append(aliasGroups[key], i)
	}

	// Cap TargetMainSize if legal pool cannot fill it
	maxPossible := calcMaxPossible()
	if numUnique == 0 || maxPossible == 0 {
		return OptResult{}, fmt.Errorf("optimizer: no legal Main Deck cards available")
	}
	targetSize := cfg.TargetMainSize
	if targetSize > maxPossible {
		targetSize = maxPossible
	}

	// Soft-cap detected Garnets to 1x during the analytical GA so the GA avoids bumping Garnets
	// above 1x unless Turn-1 simulation proves 2x is better (only when enough non-garnet pool exists).
	if len(garnetSet) > 0 {
		nonGarnetCap := maxPossible
		for i, code := range uniqueCards {
			if garnetSet[code] && gaMaxCaps[i] > 1 {
				nonGarnetCap -= (gaMaxCaps[i] - 1)
			}
		}
		if nonGarnetCap >= targetSize {
			for i, code := range uniqueCards {
				if garnetSet[code] && gaMaxCaps[i] > 1 {
					gaMaxCaps[i] = 1
					if minCaps[i] > gaMaxCaps[i] {
						gaMaxCaps[i] = minCaps[i]
					}
				}
			}
		}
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
		if gaMaxCaps[idx] <= 0 || g[idx] >= gaMaxCaps[idx] {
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
			if g[i] < minCaps[i] {
				g[i] = minCaps[i]
			}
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
		trimGuard := 0
		for sum > targetSize && trimGuard < numUnique*16+64 {
			trimGuard++
			idx := rng.Intn(numUnique)
			if g[idx] > minCaps[idx] {
				g[idx]--
				sum--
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
			if a != b && g[a] > minCaps[a] && canIncrement(g, b) {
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
					if a != b && child[a] > minCaps[a] && canIncrement(child, b) {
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
			if bestG[i] <= minCaps[i] {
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
					if bestG[i] <= minCaps[i] {
						break
					}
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

	// Stage 2: Two-stage evaluation with headless Turn-1 simulation when SimHands > 0 && pool != nil.
	var (
		afterDeck    *Deck
		afterRep     DeckReport
		afterFit     float64
		outBeforeFit = beforeFit
		beforeSimPtr *Turn1Report
		afterSimPtr  *Turn1Report
	)

	if cfg.SimHands > 0 && pool != nil {
		combinedTrueFitness := func(analyticalFit float64, sim Turn1Report) float64 {
			return analyticalFit +
				20.0*sim.PlayableRate +
				2.0*sim.AvgBoardScore +
				4.5*sim.AvgDisruptions -
				5.0*sim.AvgDeadCards
		}

		simCfg := Turn1Config{
			Hands:           cfg.SimHands,
			Seed:            cfg.Seed,
			OppHandTrapRate: cfg.OppHandTrapRate,
		}
		sBefore, err := SimulateTurn1(ctx, base, pool, lookup, simCfg)
		if err != nil {
			return OptResult{}, err
		}
		beforeSimPtr = &sBefore
		beforeTrueFit := combinedTrueFitness(beforeFit, sBefore)
		outBeforeFit = beforeTrueFit

		// Collect up to cfg.SimFinalists unique top genomes (always including hill-climber bestG and repaired base g0).
		finalists := make([]indiv, 0, cfg.SimFinalists)
		seenG := make(map[string]bool, cfg.SimFinalists)
		addFinalist := func(g []int, fit float64) {
			if len(finalists) >= cfg.SimFinalists {
				return
			}
			k := genomeKey(g)
			if seenG[k] {
				return
			}
			seenG[k] = true
			finalists = append(finalists, indiv{g: append([]int(nil), g...), fit: fit})
		}
		addFinalist(bestG, bestFit)
		addFinalist(g0, evalGenome(g0))
		for _, ind := range pop {
			if len(finalists) >= cfg.SimFinalists {
				break
			}
			addFinalist(ind.g, ind.fit)
		}

		var (
			bestFinalG       []int
			bestFinalDeck    *Deck
			bestFinalRep     DeckReport
			bestFinalSim     Turn1Report
			bestFinalTrueFit = math.Inf(-1)
		)
		for _, fin := range finalists {
			dk := genomeToDeck(fin.g)
			var sim Turn1Report
			if sameCardMultiset(base.Main, dk.Main) && sameCardMultiset(base.Extra, dk.Extra) {
				sim = sBefore
			} else {
				var serr error
				sim, serr = SimulateTurn1(ctx, dk, pool, lookup, simCfg)
				if serr != nil {
					return OptResult{}, serr
				}
			}
			tFit := combinedTrueFitness(fin.fit, sim)
			if tFit > bestFinalTrueFit {
				bestFinalTrueFit = tFit
				bestFinalG = append([]int(nil), fin.g...)
				bestFinalDeck = dk
				bestFinalRep = AnalyzeDeck(dk, lookup)
				bestFinalSim = sim
			}
		}

		// Targeted dead-card polish check: if TopDeadCards[0] has DeadRate >= 0.35, test cutting 1 copy
		// into the best legal Starter/Extender candidate on the same seed and keep only if trueFit improves.
		if len(bestFinalSim.TopDeadCards) > 0 && bestFinalSim.TopDeadCards[0].DeadRate >= 0.35 && len(bestFinalG) == numUnique {
			deadCode := bestFinalSim.TopDeadCards[0].Code
			cutIdx := -1
			for i, code := range uniqueCards {
				if code == deadCode && bestFinalG[i] > minCaps[i] {
					cutIdx = i
					break
				}
			}
			addIdx := -1
			bestAddScore := math.Inf(-1)
			for j, code := range uniqueCards {
				if j == cutIdx || !canIncrement(bestFinalG, j) {
					continue
				}
				cd := lookup.Get(code)
				if cd == nil || (!cd.RoleMask.Has(carddb.RoleStarter) && !cd.RoleMask.Has(carddb.RoleExtender)) {
					continue
				}
				sc := cd.Scores[carddb.IdxStarter]*3.0 + cd.Scores[carddb.IdxExtender]*2.0 + cd.Scores[carddb.IdxDrawPower]*1.5
				if sc > bestAddScore {
					bestAddScore = sc
					addIdx = j
				}
			}
			if cutIdx >= 0 && addIdx >= 0 {
				polG := append([]int(nil), bestFinalG...)
				polG[cutIdx]--
				polG[addIdx]++
				polDeck := genomeToDeck(polG)
				polRep := AnalyzeDeck(polDeck, lookup)
				polAnalytical := EvaluateDeckFitness(polRep)
				polSim, serr := SimulateTurn1(ctx, polDeck, pool, lookup, simCfg)
				if serr != nil {
					return OptResult{}, serr
				}
				polTrueFit := combinedTrueFitness(polAnalytical, polSim)
				if polTrueFit > bestFinalTrueFit {
					bestFinalG = polG
					bestFinalDeck = polDeck
					bestFinalRep = polRep
					bestFinalSim = polSim
					bestFinalTrueFit = polTrueFit
				}
			}
		}

		// Never regress below the starting base deck if base was already legal.
		if bestFinalDeck != nil && (bestFinalTrueFit >= beforeTrueFit || baseIllegal) {
			afterDeck = bestFinalDeck
			afterRep = bestFinalRep
			afterFit = bestFinalTrueFit
			simCopy := bestFinalSim
			afterSimPtr = &simCopy
		} else {
			afterDeck = base.Clone()
			afterRep = beforeRep
			afterFit = beforeTrueFit
			simCopy := sBefore
			afterSimPtr = &simCopy
		}
	} else {
		// Pure analytical mode (SimHands == 0 or pool == nil)
		if bestFit >= beforeFit || baseIllegal {
			afterDeck = genomeToDeck(bestG)
			afterRep = AnalyzeDeck(afterDeck, lookup)
			afterFit = bestFit
		} else {
			afterDeck = base.Clone()
			afterRep = beforeRep
			afterFit = beforeFit
		}
	}

	res := OptResult{
		BeforeDeck:    base.Clone(),
		AfterDeck:     afterDeck,
		BeforeReport:  beforeRep,
		AfterReport:   afterRep,
		BeforeSim:     beforeSimPtr,
		AfterSim:      afterSimPtr,
		BeforeFitness: math.Round(outBeforeFit*100) / 100,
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

	return res, nil
}

func selectSynergyCandidates(
	base *Deck,
	beforeRep DeckReport,
	seenUnique map[uint32]bool,
	cardMaxCap func(uint32) int,
	lookup *search.CardLookup,
	maxCands int,
) []uint32 {
	if lookup == nil || maxCands <= 0 {
		return nil
	}

	baseCards := make(map[uint32]bool, len(base.Main)+len(base.Extra))
	baseAliases := make(map[uint32]bool, len(base.Main))
	baseSetcodes := make(map[uint16]bool)
	for _, code := range base.Main {
		baseCards[code] = true
		if cd := lookup.Get(code); cd != nil {
			baseAliases[cardAliasKey(cd)] = true
			for _, sc := range cd.Setcodes {
				if sc != 0 {
					baseSetcodes[sc] = true
				}
			}
		}
	}
	for _, code := range base.Extra {
		baseCards[code] = true
		if cd := lookup.Get(code); cd != nil {
			for _, sc := range cd.Setcodes {
				if sc != 0 {
					baseSetcodes[sc] = true
				}
			}
		}
	}

	// Precompute inbound synergy weights from base.Main and base.Extra.
	inSyn := make(map[uint32]float64)
	for src := range baseCards {
		for dst, w := range lookup.SynergyAdj[src] {
			if !baseCards[dst] {
				inSyn[dst] += w
			}
		}
	}

	needStarter := beforeRep.GoingFirst5.AtLeast1Starter < 0.80
	needHT := beforeRep.GoingFirst5.AtLeast1HandTrap < 0.70

	type scoredCand struct {
		code  uint32
		alias uint32
		score float64
	}
	var cands []scoredCand
	for code, cd := range lookup.Cards {
		if cd == nil || seenUnique[code] || cd.Alias != 0 {
			continue
		}
		if isExtraCard(cd) || (cd.Type&protocol.TypeToken) != 0 {
			continue
		}
		if cd.OT != 0 && (cd.OT&0x3) == 0 {
			continue
		}
		if cardMaxCap(code) <= 0 {
			continue
		}
		aliasKey := cardAliasKey(cd)
		if baseAliases[aliasKey] {
			continue
		}
		if isBrickCard(cd) && inSyn[code] < 0.99 {
			continue
		}

		synScore := inSyn[code]
		for dst, w := range lookup.SynergyAdj[code] {
			if baseCards[dst] {
				synScore += w
			}
		}

		sharesSetcode := false
		for _, sc := range cd.Setcodes {
			if sc == 0 {
				continue
			}
			for bsc := range baseSetcodes {
				if carddb.MatchesSetcode(sc, bsc) || carddb.MatchesSetcode(bsc, sc) {
					sharesSetcode = true
					break
				}
			}
			if sharesSetcode {
				break
			}
		}

		gapBonus := 0.0
		fillsGap := false
		if needStarter && cd.RoleMask.Has(carddb.RoleStarter) {
			gapBonus += 3.5 * cd.Scores[carddb.IdxStarter]
			fillsGap = true
		}
		if needHT && cd.RoleMask.Has(carddb.RoleHandTrap) {
			gapBonus += 3.0 * cd.Scores[carddb.IdxHandTrap]
			fillsGap = true
		}
		if cd.RoleMask.Has(carddb.RoleExtender) {
			gapBonus += 1.2 * cd.Scores[carddb.IdxExtender]
		}
		if cd.RoleMask.Has(carddb.RoleDrawPower) {
			gapBonus += 1.5 * cd.Scores[carddb.IdxDrawPower]
		}

		if synScore <= 0 && !sharesSetcode && !fillsGap {
			continue
		}

		total := synScore*3.0 + gapBonus
		if sharesSetcode {
			total += 2.5
		}
		if synScore > 0 || sharesSetcode {
			total += 1.5
		}
		cands = append(cands, scoredCand{code: code, alias: aliasKey, score: total})
	}

	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].code < cands[j].code
	})

	out := make([]uint32, 0, maxCands)
	usedAlias := make(map[uint32]bool, maxCands)
	for _, c := range cands {
		if usedAlias[c.alias] {
			continue
		}
		usedAlias[c.alias] = true
		out = append(out, c.code)
		if len(out) >= maxCands {
			break
		}
	}
	return out
}

func genomeKey(g []int) string {
	var b strings.Builder
	b.Grow(len(g) * 2)
	for i, v := range g {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(v))
	}
	return b.String()
}

func sameCardMultiset(a, b []uint32) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[uint32]int, len(a))
	for _, c := range a {
		counts[c]++
	}
	for _, c := range b {
		counts[c]--
		if counts[c] < 0 {
			return false
		}
	}
	return true
}

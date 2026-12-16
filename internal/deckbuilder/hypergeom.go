package deckbuilder

import (
	"math"
	"math/big"
	"sort"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

// Comb computes exact binomial coefficient C(n, k) via math/big.
func Comb(n, k int) *big.Int {
	if k < 0 || n < 0 || k > n {
		return big.NewInt(0)
	}
	return new(big.Int).Binomial(int64(n), int64(k))
}

// HypergeomExact returns the exact probability P(X == k) for drawing k successes in n draws without replacement
// from a population of size N containing K successes.
func HypergeomExact(N, K, n, k int) float64 {
	if N <= 0 || n < 0 || n > N || K < 0 || K > N || k < 0 || k > K || k > n || (n-k) > (N-K) {
		return 0.0
	}
	num := new(big.Int).Mul(Comb(K, k), Comb(N-K, n-k))
	den := Comb(N, n)
	if den.Sign() == 0 {
		return 0.0
	}
	r := new(big.Rat).SetFrac(num, den)
	f, _ := r.Float64()
	return f
}

// HypergeomAtLeast returns the exact probability P(X >= minSuccess).
func HypergeomAtLeast(N, K, n, minSuccess int) float64 {
	if minSuccess <= 0 {
		return 1.0
	}
	if N <= 0 || n <= 0 || K < minSuccess || n < minSuccess {
		return 0.0
	}
	maxK := K
	if n < maxK {
		maxK = n
	}
	totalNum := big.NewInt(0)
	for k := minSuccess; k <= maxK; k++ {
		if n-k > N-K {
			continue
		}
		term := new(big.Int).Mul(Comb(K, k), Comb(N-K, n-k))
		totalNum.Add(totalNum, term)
	}
	den := Comb(N, n)
	if den.Sign() == 0 {
		return 0.0
	}
	r := new(big.Rat).SetFrac(totalNum, den)
	f, _ := r.Float64()
	if f > 1.0 {
		return 1.0
	}
	return f
}

// HypergeomAtLeastBothExact computes P(|H ∩ A| >= 1 AND |H ∩ B| >= 1) in an n-card opening hand
// from a deck of size N, accounting accurately for cards belonging to BOTH A and B (overlapAB).
// By inclusion-exclusion: 1 - P(A=0) - P(B=0) + P(A=0 AND B=0) = 1 - C(N-a,n)/C(N,n) - C(N-b,n)/C(N,n) + C(N-(a+b-ab),n)/C(N,n).
func HypergeomAtLeastBothExact(N, countA, countB, overlapAB, n int) float64 {
	if N <= 0 || n <= 0 || n > N || countA <= 0 || countB <= 0 {
		return 0.0
	}
	unionAB := countA + countB - overlapAB
	if unionAB > N {
		unionAB = N
	}
	den := Comb(N, n)
	if den.Sign() == 0 {
		return 0.0
	}
	// num = C(N, n) - C(N-countA, n) - C(N-countB, n) + C(N-unionAB, n)
	num := new(big.Int).Set(den)
	num.Sub(num, Comb(N-countA, n))
	num.Sub(num, Comb(N-countB, n))
	num.Add(num, Comb(N-unionAB, n))
	if num.Sign() <= 0 {
		return 0.0
	}
	r := new(big.Rat).SetFrac(num, den)
	f, _ := r.Float64()
	if f > 1.0 {
		return 1.0
	}
	return f
}

// CardBreakdown summarizes one unique card entry in the deck.
type CardBreakdown struct {
	Code        uint32   `json:"code"`
	Name        string   `json:"name"`
	Copies      int      `json:"copies"`
	Section     string   `json:"section"`
	Roles       []string `json:"roles"`
	RoleMask    uint64   `json:"role_mask"`
	Starter     float64  `json:"starter"`
	Extender    float64  `json:"extender"`
	HandTrap    float64  `json:"handtrap"`
	Breaker     float64  `json:"breaker"`
	Floodgate   float64  `json:"floodgate"`
	SynergyHits int      `json:"synergy_hits"`
}

// HandOdds summarizes exact opening hand probabilities for a given draw count (5 going 1st / 6 going 2nd).
type HandOdds struct {
	DrawCount         int     `json:"draw_count"`
	AtLeast1Starter   float64 `json:"at_least_1_starter"`
	AtLeast2Starters  float64 `json:"at_least_2_starters"`
	AtLeast1Extender  float64 `json:"at_least_1_extender"`
	AtLeast1HandTrap  float64 `json:"at_least_1_handtrap"`
	AtLeast2HandTraps float64 `json:"at_least_2_handtraps"`
	AtLeast1Breaker   float64 `json:"at_least_1_breaker"`
	StarterAndExtend  float64 `json:"starter_and_extender"`
	StarterAndHT      float64 `json:"starter_and_handtrap"`
	BrickHand         float64 `json:"brick_hand"` // 0 playable starters/drawers/normal-summonable bodies
}

// DeckReport is the complete offline analytical summary of a deck.
type DeckReport struct {
	MainSize       int             `json:"main_size"`
	ExtraSize      int             `json:"extra_size"`
	SideSize       int             `json:"side_size"`
	RoleCounts     map[string]int  `json:"role_counts"`
	PlayableCount  int             `json:"playable_count"`
	BrickCount     int             `json:"brick_count"`
	SynergyDensity float64         `json:"synergy_density"`
	GoingFirst5    HandOdds        `json:"going_first_5"`
	GoingSecond6   HandOdds        `json:"going_second_6"`
	ValidationErrs []string        `json:"validation_errs,omitempty"`
	Cards          []CardBreakdown `json:"cards"`
}

// AnalyzeDeck computes exact hypergeometric odds, role counts, synergy density, and per-card breakdowns.
func AnalyzeDeck(d *Deck, lookup *search.CardLookup) DeckReport {
	rep := DeckReport{
		MainSize:       len(d.Main),
		ExtraSize:      len(d.Extra),
		SideSize:       len(d.Side),
		RoleCounts:     make(map[string]int, carddb.NumRoles),
		ValidationErrs: Validate(d, lookup),
	}

	N := len(d.Main)
	if N == 0 {
		return rep
	}

	var (
		nStarter, nExtender, nHandTrap, nBreaker, nPlayable, nBrick int
		nStarterAndExtender, nStarterAndHT                          int
	)

	// Build set of unique card IDs in deck (main + extra) for synergy density calculation.
	inDeck := make(map[uint32]int, len(d.Main)+len(d.Extra))
	for _, c := range d.Main {
		inDeck[c]++
	}
	for _, c := range d.Extra {
		inDeck[c]++
	}

	for _, code := range d.Main {
		cd := lookup.Get(code)
		if cd == nil {
			nBrick++
			continue
		}
		for _, r := range carddb.AllRoles {
			if cd.RoleMask.Has(r.Mask) {
				rep.RoleCounts[r.Name]++
			}
		}
		isStarter := cd.RoleMask.Has(carddb.RoleStarter)
		isExtender := cd.RoleMask.Has(carddb.RoleExtender)
		isHT := cd.RoleMask.Has(carddb.RoleHandTrap)
		isBreaker := cd.RoleMask.Has(carddb.RoleBoardBreaker)
		isDraw := cd.RoleMask.Has(carddb.RoleDrawPower)
		isLowMonster := (cd.Type&protocol.TypeMonster) != 0 && (cd.Type&(protocol.TypeRitual|protocol.TypeSpSummon)) == 0 && cd.Level <= 4 && !isHT

		if isStarter {
			nStarter++
		}
		if isExtender {
			nExtender++
		}
		if isHT {
			nHandTrap++
		}
		if isBreaker {
			nBreaker++
		}
		if isStarter && isExtender {
			nStarterAndExtender++
		}
		if isStarter && isHT {
			nStarterAndHT++
		}
		if isStarter || isDraw || isLowMonster {
			nPlayable++
		} else if !isHT && !isBreaker && !isExtender && !cd.RoleMask.Has(carddb.RoleFloodgate) && !cd.RoleMask.Has(carddb.RoleQuickDisruption) {
			nBrick++
		}
	}

	rep.PlayableCount = nPlayable
	rep.BrickCount = nBrick

	buildOdds := func(drawN int) HandOdds {
		if drawN > N {
			drawN = N
		}
		return HandOdds{
			DrawCount:         drawN,
			AtLeast1Starter:   HypergeomAtLeast(N, nStarter, drawN, 1),
			AtLeast2Starters:  HypergeomAtLeast(N, nStarter, drawN, 2),
			AtLeast1Extender:  HypergeomAtLeast(N, nExtender, drawN, 1),
			AtLeast1HandTrap:  HypergeomAtLeast(N, nHandTrap, drawN, 1),
			AtLeast2HandTraps: HypergeomAtLeast(N, nHandTrap, drawN, 2),
			AtLeast1Breaker:   HypergeomAtLeast(N, nBreaker, drawN, 1),
			StarterAndExtend:  HypergeomAtLeastBothExact(N, nStarter, nExtender, nStarterAndExtender, drawN),
			StarterAndHT:      HypergeomAtLeastBothExact(N, nStarter, nHandTrap, nStarterAndHT, drawN),
			BrickHand:         HypergeomExact(N, nPlayable, drawN, 0),
		}
	}
	rep.GoingFirst5 = buildOdds(5)
	rep.GoingSecond6 = buildOdds(6)

	// Per-card breakdown & synergy density
	uniqueCounts := make(map[uint32]int)
	var mainOrder []uint32
	for _, c := range d.Main {
		if uniqueCounts[c] == 0 {
			mainOrder = append(mainOrder, c)
		}
		uniqueCounts[c]++
	}

	totalSynWeight := 0.0
	for _, code := range mainOrder {
		cd := lookup.Get(code)
		hits := 0
		if lookup != nil {
			if adj := lookup.SynergyAdj[code]; adj != nil {
				for dst, w := range adj {
					if inDeck[dst] > 0 && dst != code {
						hits++
						totalSynWeight += w * float64(uniqueCounts[code])
					}
				}
			}
		}
		cb := CardBreakdown{
			Code:        code,
			Copies:      uniqueCounts[code],
			Section:     "main",
			SynergyHits: hits,
		}
		if cd != nil {
			cb.Name = cd.Name
			cb.Roles = cd.RoleMask.Names()
			cb.RoleMask = uint64(cd.RoleMask)
			cb.Starter = cd.Scores[carddb.IdxStarter]
			cb.Extender = cd.Scores[carddb.IdxExtender]
			cb.HandTrap = cd.Scores[carddb.IdxHandTrap]
			cb.Breaker = cd.Scores[carddb.IdxBoardBreaker]
			cb.Floodgate = cd.Scores[carddb.IdxFloodgate]
		}
		rep.Cards = append(rep.Cards, cb)
	}

	extraCounts := make(map[uint32]int)
	var extraOrder []uint32
	for _, c := range d.Extra {
		if extraCounts[c] == 0 {
			extraOrder = append(extraOrder, c)
		}
		extraCounts[c]++
	}
	for _, code := range extraOrder {
		cd := lookup.Get(code)
		cb := CardBreakdown{
			Code:    code,
			Copies:  extraCounts[code],
			Section: "extra",
		}
		if cd != nil {
			cb.Name = cd.Name
			cb.Roles = cd.RoleMask.Names()
			cb.RoleMask = uint64(cd.RoleMask)
		}
		rep.Cards = append(rep.Cards, cb)
	}

	sort.SliceStable(rep.Cards, func(i, j int) bool {
		if rep.Cards[i].Section != rep.Cards[j].Section {
			return rep.Cards[i].Section == "main"
		}
		if rep.Cards[i].Copies != rep.Cards[j].Copies {
			return rep.Cards[i].Copies > rep.Cards[j].Copies
		}
		return rep.Cards[i].Name < rep.Cards[j].Name
	})

	rep.SynergyDensity = math.Min(1.0, totalSynWeight/float64(N*6))
	return rep
}

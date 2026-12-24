package deckbuilder

import (
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

var combU64 [67][67]uint64

func init() {
	for n := 0; n < len(combU64); n++ {
		combU64[n][0] = 1
		combU64[n][n] = 1
		for k := 1; k < n; k++ {
			combU64[n][k] = combU64[n-1][k-1] + combU64[n-1][k]
		}
	}
}

// Comb computes exact binomial coefficient C(n, k) via math/big.
func Comb(n, k int) *big.Int {
	if k < 0 || n < 0 || k > n {
		return big.NewInt(0)
	}
	if n < len(combU64) {
		return new(big.Int).SetUint64(combU64[n][k])
	}
	return new(big.Int).Binomial(int64(n), int64(k))
}

// HypergeomExact returns the exact probability P(X == k) for drawing k successes in n draws without replacement
// from a population of size N containing K successes.
func HypergeomExact(N, K, n, k int) float64 {
	if N <= 0 || n < 0 || n > N || K < 0 || K > N || k < 0 || k > K || k > n || (n-k) > (N-K) {
		return 0.0
	}
	if N < len(combU64) {
		den := combU64[N][n]
		if den == 0 {
			return 0.0
		}
		num := combU64[K][k] * combU64[N-K][n-k]
		return float64(num) / float64(den)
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
	if N < len(combU64) && n <= N {
		den := combU64[N][n]
		if den == 0 {
			return 0.0
		}
		var totalNum uint64
		for k := minSuccess; k <= maxK; k++ {
			if n-k > N-K {
				continue
			}
			totalNum += combU64[K][k] * combU64[N-K][n-k]
		}
		f := float64(totalNum) / float64(den)
		if f > 1.0 {
			return 1.0
		}
		return f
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
	if N < len(combU64) {
		den := combU64[N][n]
		if den == 0 {
			return 0.0
		}
		var cA, cB, cU uint64
		if N-countA >= n {
			cA = combU64[N-countA][n]
		}
		if N-countB >= n {
			cB = combU64[N-countB][n]
		}
		if N-unionAB >= n {
			cU = combU64[N-unionAB][n]
		}
		pos := den + cU
		neg := cA + cB
		if pos <= neg {
			return 0.0
		}
		f := float64(pos-neg) / float64(den)
		if f > 1.0 {
			return 1.0
		}
		return f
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
	CardType    uint32   `json:"card_type,omitempty"`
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
	BrickHand         float64 `json:"brick_hand"`          // 0 playable starters/drawers/normal-summonable bodies
	DuplicateHOPTRate float64 `json:"duplicate_hopt_rate"` // P(opening >=2 copies of at least one 2x/3x HOPT Spell/Starter)
}

// ExtraDeckAuditEntry summarizes summonability checks for one unique Extra Deck card.
type ExtraDeckAuditEntry struct {
	Code       uint32 `json:"code"`
	Name       string `json:"name"`
	Summonable bool   `json:"summonable"`
	Reason     string `json:"reason,omitempty"`
}

// ExtraDeckAudit reports summonability and Extra Deck lock conflict diagnostics.
type ExtraDeckAudit struct {
	Entries  []ExtraDeckAuditEntry `json:"entries,omitempty"`
	Warnings []string              `json:"warnings,omitempty"`
}

// GarnetInfo identifies a Main Deck brick referenced by another card in the deck.
type GarnetInfo struct {
	Code         uint32   `json:"code"`
	Name         string   `json:"name"`
	Copies       int      `json:"copies"`
	ReferencedBy []string `json:"referenced_by,omitempty"`
}

// SideSwapItem describes one card entry in a Going 1st / Going 2nd siding plan.
type SideSwapItem struct {
	Code   uint32 `json:"code"`
	Name   string `json:"name"`
	Copies int    `json:"copies"`
	Reason string `json:"reason"`
}

// SidePlan recommends Going 1st and Going 2nd side-deck swaps for TCG/OCG Bo3 decks.
type SidePlan struct {
	GoingFirstIn   []SideSwapItem `json:"going_first_in,omitempty"`
	GoingFirstOut  []SideSwapItem `json:"going_first_out,omitempty"`
	GoingSecondIn  []SideSwapItem `json:"going_second_in,omitempty"`
	GoingSecondOut []SideSwapItem `json:"going_second_out,omitempty"`
}

// DeckReport is the complete offline analytical summary of a deck.
type DeckReport struct {
	MainSize          int             `json:"main_size"`
	ExtraSize         int             `json:"extra_size"`
	SideSize          int             `json:"side_size"`
	RoleCounts        map[string]int  `json:"role_counts"`
	PlayableCount     int             `json:"playable_count"`
	BrickCount        int             `json:"brick_count"`
	NormalSummonCount int             `json:"normal_summon_count"`
	SynergyDensity    float64         `json:"synergy_density"`
	GoingFirst5       HandOdds        `json:"going_first_5"`
	GoingSecond6      HandOdds        `json:"going_second_6"`
	ExtraAudit        ExtraDeckAudit  `json:"extra_audit"`
	Garnets           []GarnetInfo    `json:"garnets,omitempty"`
	SidePlan          *SidePlan       `json:"side_plan,omitempty"`
	ValidationErrs    []string        `json:"validation_errs,omitempty"`
	Cards             []CardBreakdown `json:"cards"`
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
		if isLowMonster && (isStarter || strings.Contains(cd.LowerDesc(), "normal summoned")) {
			rep.NormalSummonCount++
		}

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

	// Count unique cards in Main Deck first so DuplicateHOPTRate can inspect 2x/3x HOPT cards.
	uniqueCounts := make(map[uint32]int)
	var mainOrder []uint32
	for _, c := range d.Main {
		if uniqueCounts[c] == 0 {
			mainOrder = append(mainOrder, c)
		}
		uniqueCounts[c]++
	}

	var hoptMultiCounts []int
	for _, code := range mainOrder {
		cnt := uniqueCounts[code]
		if cnt < 2 {
			continue
		}
		if cd := lookup.Get(code); isHOPTSpellOrStarter(cd) {
			hoptMultiCounts = append(hoptMultiCounts, cnt)
		}
	}

	buildOdds := func(drawN int) HandOdds {
		if drawN > N {
			drawN = N
		}
		// Exact P(no HOPT group drawn >= 2 copies) via O(m * drawN) DP.
		dupRate := 0.0
		if len(hoptMultiCounts) > 0 && drawN >= 2 && N > 0 {
			dp := make([]*big.Int, drawN+1)
			for s := range dp {
				dp[s] = big.NewInt(0)
			}
			dp[0] = big.NewInt(1)
			sumK := 0
			for _, k := range hoptMultiCounts {
				sumK += k
				bigK := big.NewInt(int64(k))
				for s := drawN; s >= 1; s-- {
					if dp[s-1].Sign() > 0 {
						dp[s].Add(dp[s], new(big.Int).Mul(dp[s-1], bigK))
					}
				}
			}
			den := Comb(N, drawN)
			if den.Sign() > 0 {
				noDupWays := big.NewInt(0)
				remN := N - sumK
				for s := 0; s <= drawN; s++ {
					if dp[s].Sign() == 0 {
						continue
					}
					waysRest := Comb(remN, drawN-s)
					if waysRest.Sign() > 0 {
						noDupWays.Add(noDupWays, new(big.Int).Mul(dp[s], waysRest))
					}
				}
				pNoDup, _ := new(big.Rat).SetFrac(noDupWays, den).Float64()
				dupRate = 1.0 - pNoDup
			}
		}
		if dupRate < 0 {
			dupRate = 0
		}
		if dupRate > 1 {
			dupRate = 1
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
			DuplicateHOPTRate: dupRate,
		}
	}
	rep.GoingFirst5 = buildOdds(5)
	rep.GoingSecond6 = buildOdds(6)

	// Per-card breakdown & synergy density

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
			cb.CardType = cd.Type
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
			cb.CardType = cd.Type
			cb.Roles = cd.RoleMask.Names()
			cb.RoleMask = uint64(cd.RoleMask)
		}
		rep.Cards = append(rep.Cards, cb)
	}

	sideCounts := make(map[uint32]int)
	var sideOrder []uint32
	for _, code := range d.Side {
		if sideCounts[code] == 0 {
			sideOrder = append(sideOrder, code)
		}
		sideCounts[code]++
	}
	for _, code := range sideOrder {
		cd := lookup.Get(code)
		cb := CardBreakdown{
			Code:    code,
			Copies:  sideCounts[code],
			Section: "side",
		}
		if cd != nil {
			cb.Name = cd.Name
			cb.CardType = cd.Type
			cb.Roles = cd.RoleMask.Names()
			cb.RoleMask = uint64(cd.RoleMask)
		}
		rep.Cards = append(rep.Cards, cb)
	}

	sectionRank := func(section string) int {
		switch section {
		case "main":
			return 0
		case "extra":
			return 1
		case "side":
			return 2
		default:
			return 3
		}
	}
	cardTypeRank := func(t uint32) int {
		switch {
		case (t & protocol.TypeSpell) != 0:
			return 5
		case (t & protocol.TypeTrap) != 0:
			return 6
		case (t & protocol.TypeFusion) != 0:
			return 1
		case (t & protocol.TypeSynchro) != 0:
			return 2
		case (t & protocol.TypeXyz) != 0:
			return 3
		case (t & protocol.TypeLink) != 0:
			return 4
		default:
			return 0
		}
	}
	sort.SliceStable(rep.Cards, func(i, j int) bool {
		if rep.Cards[i].Section != rep.Cards[j].Section {
			return sectionRank(rep.Cards[i].Section) < sectionRank(rep.Cards[j].Section)
		}
		ri, rj := cardTypeRank(rep.Cards[i].CardType), cardTypeRank(rep.Cards[j].CardType)
		if ri != rj {
			return ri < rj
		}
		if rep.Cards[i].Name != rep.Cards[j].Name {
			return rep.Cards[i].Name < rep.Cards[j].Name
		}
		return rep.Cards[i].Code < rep.Cards[j].Code
	})

	rep.SynergyDensity = math.Min(1.0, totalSynWeight/float64(N*6))
	rep.ExtraAudit = AuditExtraDeck(d, lookup)
	rep.Garnets = detectDeckGarnets(d, uniqueCounts, mainOrder, lookup)
	rep.SidePlan = BuildSidePlan(d, lookup)
	return rep
}

func isHOPTSpellOrStarter(cd *carddb.CardRecord) bool {
	if cd == nil {
		return false
	}
	if (cd.Type&protocol.TypeSpell) == 0 && !cd.RoleMask.Has(carddb.RoleStarter) {
		return false
	}
	for _, ef := range cd.Analysis.Effects {
		if strings.TrimSpace(ef.CountLimit) != "" {
			return true
		}
	}
	low := cd.LowerDesc()
	return strings.Contains(low, "you can only activate 1 ") ||
		strings.Contains(low, "you can only use 1 ") ||
		strings.Contains(low, "you can only use each effect of ") ||
		strings.Contains(low, "you can only use this effect of ")
}

func detectDeckGarnets(d *Deck, uniqueCounts map[uint32]int, mainOrder []uint32, lookup *search.CardLookup) []GarnetInfo {
	if lookup == nil || len(mainOrder) == 0 {
		return nil
	}

	// Collect all unique cards in Main + Extra as potential referencers.
	allCards := make([]uint32, 0, len(mainOrder)+len(d.Extra))
	seenAll := make(map[uint32]bool, len(mainOrder)+len(d.Extra))
	for _, code := range mainOrder {
		if !seenAll[code] {
			seenAll[code] = true
			allCards = append(allCards, code)
		}
	}
	for _, code := range d.Extra {
		if !seenAll[code] {
			seenAll[code] = true
			allCards = append(allCards, code)
		}
	}

	var garnets []GarnetInfo
	for _, code := range mainOrder {
		cd := lookup.Get(code)
		if cd == nil || !isBrickCard(cd) {
			continue
		}
		var refs []string
		for _, other := range allCards {
			if other == code {
				continue
			}
			otherCD := lookup.Get(other)
			referenced := false
			if adj := lookup.SynergyAdj[other]; adj != nil && adj[code] > 0 {
				referenced = true
			} else if adj := lookup.SynergyAdj[code]; adj != nil && adj[other] >= 0.99 {
				referenced = true
			}
			if !referenced && otherCD != nil {
				for _, listed := range otherCD.Analysis.ListedNames {
					if listed == code || (cd.Alias != 0 && listed == cd.Alias) {
						referenced = true
						break
					}
				}
			}
			if referenced {
				name := fmt.Sprintf("%d", other)
				if otherCD != nil && otherCD.Name != "" {
					name = otherCD.Name
				}
				refs = append(refs, name)
			}
		}
		if len(refs) > 0 {
			sort.Strings(refs)
			garnets = append(garnets, GarnetInfo{
				Code:         code,
				Name:         cd.Name,
				Copies:       uniqueCounts[code],
				ReferencedBy: refs,
			})
		}
	}
	sort.Slice(garnets, func(i, j int) bool {
		if garnets[i].Copies != garnets[j].Copies {
			return garnets[i].Copies > garnets[j].Copies
		}
		return garnets[i].Code < garnets[j].Code
	})
	return garnets
}

const (
	codeAAZeus        uint32 = 90448279
	codeTYPHON        uint32 = 93039339
	codeChaosAngl     uint32 = 22850702
	codeDragoon       uint32 = 37818794
	codeDarkMagician  uint32 = 46986414
	codeRedEyesFusion uint32 = 6172122
)

type mainDeckAuditContext struct {
	levelCounts     map[uint32]int
	tunerLevels     map[uint32]int
	nonTunerLevels  map[uint32]int
	lightDarkLevels map[uint32]int
	attrCounts      map[uint32]int
	mainCodes       map[uint32]bool
	mainSetcodes    map[uint16]bool
	hasFusionCard   bool
	lockExtraCount  int
}

func buildMainDeckAuditContext(mainDeck []uint32, lookup *search.CardLookup) mainDeckAuditContext {
	ac := mainDeckAuditContext{
		levelCounts:     make(map[uint32]int),
		tunerLevels:     make(map[uint32]int),
		nonTunerLevels:  make(map[uint32]int),
		lightDarkLevels: make(map[uint32]int),
		attrCounts:      make(map[uint32]int),
		mainCodes:       make(map[uint32]bool, len(mainDeck)),
		mainSetcodes:    make(map[uint16]bool),
	}
	for _, code := range mainDeck {
		ac.mainCodes[code] = true
		cd := lookup.Get(code)
		if cd == nil {
			continue
		}
		if cd.RoleMask.Has(carddb.RoleLocksExtraDeck) {
			ac.lockExtraCount++
		}
		for _, sc := range cd.Setcodes {
			if sc != 0 {
				ac.mainSetcodes[sc] = true
			}
		}
		if (cd.Type & protocol.TypeMonster) != 0 {
			if cd.Level > 0 {
				ac.levelCounts[cd.Level]++
				if (cd.Type & protocol.TypeTuner) != 0 {
					ac.tunerLevels[cd.Level]++
				} else {
					ac.nonTunerLevels[cd.Level]++
				}
				if (cd.Attribute & (protocol.AttributeLight | protocol.AttributeDark)) != 0 {
					ac.lightDarkLevels[cd.Level]++
				}
			}
			if cd.Attribute != 0 {
				ac.attrCounts[cd.Attribute]++
			}
		}
		lowDesc := cd.LowerDesc()
		if strings.Contains(lowDesc, "fusion summon") || code == 48130397 || code == 24094653 {
			ac.hasFusionCard = true
		} else {
			for _, ef := range cd.Analysis.Effects {
				if strings.Contains(ef.CategoryExpr, "CATEGORY_FUSION_SUMMON") {
					ac.hasFusionCard = true
					break
				}
			}
		}
	}
	return ac
}

func (ac *mainDeckAuditContext) sharesArchetypeOrSynergy(cd *carddb.CardRecord, lookup *search.CardLookup) bool {
	if cd == nil {
		return false
	}
	for _, sc := range cd.Setcodes {
		if sc == 0 {
			continue
		}
		for msc := range ac.mainSetcodes {
			if carddb.MatchesSetcode(sc, msc) || carddb.MatchesSetcode(msc, sc) {
				return true
			}
		}
	}
	if lookup != nil {
		for mcode := range ac.mainCodes {
			if adj := lookup.SynergyAdj[mcode]; adj != nil && adj[cd.ID] > 0 {
				return true
			}
		}
		if adj := lookup.SynergyAdj[cd.ID]; adj != nil {
			for dst, w := range adj {
				if ac.mainCodes[dst] && w > 0 {
					return true
				}
			}
		}
	}
	return false
}

func (ac *mainDeckAuditContext) canSynchroLevel(target uint32, hasExtraSynchroTuner bool) (bool, string) {
	if len(ac.tunerLevels) == 0 && !hasExtraSynchroTuner {
		return false, fmt.Sprintf("Main Deck has no Tuner monsters for Lv%d Synchro", target)
	}
	// Check 1 Tuner + 1 non-Tuner
	for tLv := range ac.tunerLevels {
		if tLv >= target {
			continue
		}
		rem := target - tLv
		if ac.nonTunerLevels[rem] > 0 {
			return true, ""
		}
		// Check 1 Tuner + 2 non-Tuners
		for nt1, c1 := range ac.nonTunerLevels {
			if nt1 >= rem {
				continue
			}
			nt2 := rem - nt1
			if nt2 == nt1 {
				if c1 >= 2 {
					return true, ""
				}
			} else if ac.nonTunerLevels[nt2] > 0 {
				return true, ""
			}
		}
	}
	if hasExtraSynchroTuner {
		return true, ""
	}
	return false, fmt.Sprintf("No Main Deck Tuner + non-Tuner Levels sum to %d", target)
}

func (ac *mainDeckAuditContext) canSummonChaosAngel() (bool, string) {
	// Chaos Angel: 1 Tuner + 1+ non-Tuner LIGHT or DARK monsters; any LIGHT or DARK monster can be treated as a Tuner.
	// Check 1 standard Tuner + 1-2 LIGHT/DARK non-Tuner monsters.
	for tLv := range ac.tunerLevels {
		if tLv >= 10 {
			continue
		}
		rem := 10 - tLv
		if ac.lightDarkLevels[rem] >= 1 {
			return true, ""
		}
		for lv1, c1 := range ac.lightDarkLevels {
			if lv1 >= rem || c1 < 1 {
				continue
			}
			lv2 := rem - lv1
			need2 := 1
			if lv2 == lv1 {
				need2 = 2
			}
			if ac.lightDarkLevels[lv2] >= need2 {
				return true, ""
			}
		}
	}
	// Check 1 LIGHT/DARK (treated as Tuner) + 1-2 LIGHT/DARK non-Tuner monsters.
	for ldLv := range ac.lightDarkLevels {
		if ldLv >= 10 {
			continue
		}
		rem := 10 - ldLv
		if rem == ldLv {
			if ac.lightDarkLevels[rem] >= 2 {
				return true, ""
			}
		} else if ac.lightDarkLevels[rem] >= 1 {
			return true, ""
		}
		for lv1, c1 := range ac.lightDarkLevels {
			if lv1 >= rem {
				continue
			}
			need1 := 1
			if lv1 == ldLv {
				need1++
			}
			if c1 < need1 {
				continue
			}
			lv2 := rem - lv1
			need2 := 1
			if lv2 == ldLv {
				need2++
			}
			if lv2 == lv1 {
				need2++
			}
			if ac.lightDarkLevels[lv2] >= need2 {
				return true, ""
			}
		}
	}
	return false, "No LIGHT/DARK or Tuner + LIGHT/DARK non-Tuner Levels sum to 10 for Chaos Angel"
}

func canSummonExtraCard(cd *carddb.CardRecord, ac *mainDeckAuditContext, otherExtra []uint32, lookup *search.CardLookup) (bool, string) {
	if cd == nil {
		return true, ""
	}
	switch {
	case (cd.Type & protocol.TypeXyz) != 0:
		if cd.ID == codeTYPHON {
			return true, ""
		}
		otherXyz := 0
		for _, exCode := range otherExtra {
			if exCode == cd.ID {
				continue
			}
			if exCD := lookup.Get(exCode); exCD != nil && (exCD.Type&protocol.TypeXyz) != 0 {
				otherXyz++
			}
		}
		if cd.ID == codeAAZeus {
			if otherXyz > 0 || ac.levelCounts[12] >= 2 {
				return true, ""
			}
			return false, "No other Xyz monsters in Extra Deck (and <2 Lv12 monsters) to summon AA-ZEUS"
		}
		rank := cd.Level
		if rank > 0 && ac.levelCounts[rank] >= 2 {
			return true, ""
		}
		lowDesc := cd.LowerDesc()
		if otherXyz > 0 && (strings.Contains(lowDesc, "xyz monster you control") || strings.Contains(lowDesc, "rank")) {
			return true, ""
		}
		return false, fmt.Sprintf("Main Deck has %d Lv%d monster(s); needs >=2 for Rank %d Xyz", ac.levelCounts[rank], rank, rank)

	case (cd.Type & protocol.TypeSynchro) != 0:
		if cd.ID == codeChaosAngl {
			return ac.canSummonChaosAngel()
		}
		hasExtraSynchroTuner := false
		for _, exCode := range otherExtra {
			if exCode == cd.ID {
				continue
			}
			if exCD := lookup.Get(exCode); exCD != nil && (exCD.Type&protocol.TypeSynchro) != 0 && (exCD.Type&protocol.TypeTuner) != 0 {
				hasExtraSynchroTuner = true
				break
			}
		}
		return ac.canSynchroLevel(cd.Level, hasExtraSynchroTuner)

	case (cd.Type & protocol.TypeLink) != 0:
		// Charmer Link monsters require at least 1 monster of their Attribute.
		if strings.Contains(cd.Name, "Charmer") && cd.Attribute != 0 {
			if ac.attrCounts[cd.Attribute] == 0 {
				return false, fmt.Sprintf("Main Deck has 0 matching-Attribute monsters for %s", cd.Name)
			}
		}
		return true, ""

	case (cd.Type & protocol.TypeFusion) != 0:
		if cd.ID == codeDragoon {
			if ac.mainCodes[codeDarkMagician] || ac.mainCodes[codeRedEyesFusion] {
				return true, ""
			}
			// Allow Dragoon only if a Fusion Substitute monster (e.g. King of the Swamp / Muddy Mudragon) is present.
			for code := range ac.mainCodes {
				if mcd := lookup.Get(code); mcd != nil && strings.Contains(mcd.LowerDesc(), "substitute for any 1 fusion material") {
					return true, ""
				}
			}
			for _, exCode := range otherExtra {
				if ecd := lookup.Get(exCode); ecd != nil && strings.Contains(ecd.LowerDesc(), "substitute for any 1 fusion material") {
					return true, ""
				}
			}
			return false, "Main/Extra Deck lacks Dark Magician, Red-Eyes Fusion, or a Fusion Substitute for Red-Eyes Dark Dragoon"
		}
		if ac.hasFusionCard || ac.sharesArchetypeOrSynergy(cd, lookup) {
			return true, ""
		}
		return false, fmt.Sprintf("No Fusion Spell/effect or archetype material synergy found in Main Deck for %s", cd.Name)
	}
	return true, ""
}

// AuditExtraDeck checks every unique card in d.Extra for Main Deck summonability and Extra Deck lock conflicts.
func AuditExtraDeck(d *Deck, lookup *search.CardLookup) ExtraDeckAudit {
	var audit ExtraDeckAudit
	if d == nil || len(d.Extra) == 0 || lookup == nil {
		return audit
	}
	ac := buildMainDeckAuditContext(d.Main, lookup)

	seen := make(map[uint32]bool, len(d.Extra))
	for _, code := range d.Extra {
		if seen[code] {
			continue
		}
		seen[code] = true
		cd := lookup.Get(code)
		if cd == nil {
			continue
		}
		ok, reason := canSummonExtraCard(cd, &ac, d.Extra, lookup)
		audit.Entries = append(audit.Entries, ExtraDeckAuditEntry{
			Code:       code,
			Name:       cd.Name,
			Summonable: ok,
			Reason:     reason,
		})
		if !ok && reason != "" {
			audit.Warnings = append(audit.Warnings, fmt.Sprintf("%s: %s", cd.Name, reason))
		}
		if ac.lockExtraCount >= 3 && !ac.sharesArchetypeOrSynergy(cd, lookup) {
			audit.Warnings = append(audit.Warnings,
				fmt.Sprintf("%s: off-archetype Extra Deck staple may conflict with %d Extra-Deck lock card(s) in Main Deck", cd.Name, ac.lockExtraCount))
		}
	}
	return audit
}

// BuildSidePlan creates a Going 1st / Going 2nd siding plan for TCG/OCG decks with a Side Deck.
func BuildSidePlan(d *Deck, lookup *search.CardLookup) *SidePlan {
	if d == nil || len(d.Side) == 0 || lookup == nil {
		return nil
	}

	countCards := func(codes []uint32) ([]uint32, map[uint32]int) {
		counts := make(map[uint32]int)
		var order []uint32
		for _, c := range codes {
			if counts[c] == 0 {
				order = append(order, c)
			}
			counts[c]++
		}
		return order, counts
	}
	sideOrder, sideCounts := countCards(d.Side)
	mainOrder, mainCounts := countCards(d.Main)

	isMulcharmy := func(code uint32) bool {
		return code == 42141493 || code == 84192580 // Fuwalos / Purulia (weak going 1st)
	}

	var g1In, g1Out, g2In, g2Out []SideSwapItem

	// Going 1st In (from Side): Floodgates, Trap Negates/OmniNegates, QuickDisruption Traps
	for _, code := range sideOrder {
		cd := lookup.Get(code)
		if cd == nil {
			continue
		}
		isTrap := (cd.Type & protocol.TypeTrap) != 0
		if cd.RoleMask.Has(carddb.RoleFloodgate) {
			g1In = append(g1In, SideSwapItem{Code: code, Name: cd.Name, Copies: sideCounts[code], Reason: "Floodgate going 1st"})
		} else if isTrap && !cd.RoleMask.Has(carddb.RoleHandTrap) && (cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleNegate) || cd.RoleMask.Has(carddb.RoleQuickDisruption)) {
			g1In = append(g1In, SideSwapItem{Code: code, Name: cd.Name, Copies: sideCounts[code], Reason: "Going-1st Trap disruption"})
		}
	}
	// Going 1st Out (from Main): Going-2nd Board Breakers and Mulcharmys
	for _, code := range mainOrder {
		cd := lookup.Get(code)
		if cd == nil {
			continue
		}
		if cd.RoleMask.Has(carddb.RoleBoardBreaker) {
			g1Out = append(g1Out, SideSwapItem{Code: code, Name: cd.Name, Copies: mainCounts[code], Reason: "Going-2nd Board Breaker"})
		} else if isMulcharmy(code) {
			g1Out = append(g1Out, SideSwapItem{Code: code, Name: cd.Name, Copies: mainCounts[code], Reason: "Going-2nd draw Hand Trap"})
		}
	}

	// Going 2nd In (from Side): Board Breakers & Hand Traps
	for _, code := range sideOrder {
		cd := lookup.Get(code)
		if cd == nil {
			continue
		}
		if cd.RoleMask.Has(carddb.RoleBoardBreaker) {
			g2In = append(g2In, SideSwapItem{Code: code, Name: cd.Name, Copies: sideCounts[code], Reason: "Board Breaker going 2nd"})
		} else if cd.RoleMask.Has(carddb.RoleHandTrap) {
			g2In = append(g2In, SideSwapItem{Code: code, Name: cd.Name, Copies: sideCounts[code], Reason: "Hand Trap going 2nd"})
		}
	}
	// Going 2nd Out (from Main): Slow Going-1st Floodgates / non-HandTrap Traps / bricks
	for _, code := range mainOrder {
		cd := lookup.Get(code)
		if cd == nil {
			continue
		}
		isTrap := (cd.Type & protocol.TypeTrap) != 0
		if cd.RoleMask.Has(carddb.RoleFloodgate) {
			g2Out = append(g2Out, SideSwapItem{Code: code, Name: cd.Name, Copies: mainCounts[code], Reason: "Slow Floodgate going 2nd"})
		} else if isTrap && !cd.RoleMask.Has(carddb.RoleHandTrap) {
			g2Out = append(g2Out, SideSwapItem{Code: code, Name: cd.Name, Copies: mainCounts[code], Reason: "Slow Trap going 2nd"})
		}
	}
	// If Main has fewer slow traps than Going 2nd side-ins, also offer cutting non-starter utility / extra extenders
	balancePair := func(inList, outList []SideSwapItem) ([]SideSwapItem, []SideSwapItem) {
		sumCopies := func(items []SideSwapItem) int {
			s := 0
			for _, it := range items {
				s += it.Copies
			}
			return s
		}
		trimTo := func(items []SideSwapItem, target int) []SideSwapItem {
			if target <= 0 {
				return nil
			}
			out := make([]SideSwapItem, 0, len(items))
			rem := target
			for _, it := range items {
				if rem <= 0 {
					break
				}
				c := it.Copies
				if c > rem {
					c = rem
				}
				it.Copies = c
				out = append(out, it)
				rem -= c
			}
			return out
		}
		inSum, outSum := sumCopies(inList), sumCopies(outList)
		n := inSum
		if outSum < n {
			n = outSum
		}
		if n > 9 {
			n = 9
		}
		return trimTo(inList, n), trimTo(outList, n)
	}

	g1In, g1Out = balancePair(g1In, g1Out)
	g2In, g2Out = balancePair(g2In, g2Out)
	if len(g1In) == 0 && len(g2In) == 0 {
		return nil
	}
	return &SidePlan{
		GoingFirstIn:   g1In,
		GoingFirstOut:  g1Out,
		GoingSecondIn:  g2In,
		GoingSecondOut: g2Out,
	}
}

// ApplySidePlan executes valid 1-for-1 swaps between Main and Side decks according to plan
// (goingFirst=true uses GoingFirstIn/GoingFirstOut, goingFirst=false uses GoingSecondIn/GoingSecondOut),
// prioritizing matchup-relevant Side cards based on revealed opponent cards (GY-heavy, backrow-heavy,
// or combo-heavy strategies) while preserving exact Main/Extra/Side total counts and 3-copy limits.
func ApplySidePlan(
	deck *Deck,
	plan *SidePlan,
	goingFirst bool,
	oppSeen []uint32,
	lookup *search.CardLookup,
) *Deck {
	if deck == nil {
		return nil
	}
	out := &Deck{
		Name:  deck.Name,
		Main:  append([]uint32(nil), deck.Main...),
		Extra: append([]uint32(nil), deck.Extra...),
		Side:  append([]uint32(nil), deck.Side...),
	}
	if len(out.Main) < 40 || len(out.Main) > 60 || len(out.Side) == 0 || lookup == nil {
		return out
	}
	if plan == nil {
		plan = BuildSidePlan(out, lookup)
	}
	if plan == nil {
		return out
	}

	var inItems, outItems []SideSwapItem
	if goingFirst {
		inItems = append(inItems, plan.GoingFirstIn...)
		outItems = append(outItems, plan.GoingFirstOut...)
	} else {
		inItems = append(inItems, plan.GoingSecondIn...)
		outItems = append(outItems, plan.GoingSecondOut...)
	}
	if len(inItems) == 0 || len(outItems) == 0 {
		return out
	}

	// Analyze revealed opponent cards to prioritize matchup-relevant side-ins.
	oppGYCount := 0
	oppBackrowCount := 0
	oppComboCount := 0
	seenSet := make(map[uint32]bool, len(oppSeen))
	for _, code := range oppSeen {
		if code == 0 || seenSet[code] {
			continue
		}
		seenSet[code] = true
		cd := lookup.Get(code)
		if cd == nil {
			continue
		}
		lowDesc := cd.LowerDesc()
		if (cd.Type&protocol.TypeTrap) != 0 || ((cd.Type&protocol.TypeSpell) != 0 && (cd.Type&(protocol.TypeContinuous|protocol.TypeField)) != 0) {
			oppBackrowCount++
		}
		if strings.Contains(lowDesc, "graveyard") || strings.Contains(lowDesc, "from your gy") || strings.Contains(lowDesc, "in your gy") {
			oppGYCount++
		}
		if (cd.Type&(protocol.TypeLink|protocol.TypeSynchro|protocol.TypeXyz|protocol.TypeFusion)) != 0 || cd.RoleMask.Has(carddb.RoleStarter) || cd.RoleMask.Has(carddb.RoleExtender) {
			oppComboCount++
		}
	}
	oppBackrowHeavy := oppBackrowCount >= 2
	oppGYHeavy := oppGYCount >= 2
	oppComboHeavy := oppComboCount >= 3

	sidePriority := func(code uint32) float64 {
		cd := lookup.Get(code)
		if cd == nil {
			return 0
		}
		lowDesc := cd.LowerDesc()
		score := 0.0
		if oppBackrowHeavy {
			if code == 18144506 || code == 14532163 || code == 8267140 || code == 43898403 || code == 15693423 || code == 23002292 ||
				strings.Contains(lowDesc, "spell/trap") || strings.Contains(lowDesc, "spells/traps") {
				score += 4.0
			}
		}
		if oppGYHeavy {
			if code == 91800273 || code == 99188141 || code == 73642296 || code == 24508238 || code == 33854624 || code == 6637331 ||
				(strings.Contains(lowDesc, "banish") && (strings.Contains(lowDesc, "gy") || strings.Contains(lowDesc, "graveyard"))) {
				score += 3.5
			}
		}
		if oppComboHeavy {
			if code == 27204311 || code == 94145021 || code == 42141493 || code == 54693926 || code == 24299458 ||
				cd.RoleMask.Has(carddb.RoleHandTrap) || cd.RoleMask.Has(carddb.RoleBoardBreaker) {
				score += 2.5
			}
		}
		return score
	}

	sort.SliceStable(inItems, func(i, j int) bool {
		return sidePriority(inItems[i].Code) > sidePriority(inItems[j].Code)
	})

	mainCounts := make(map[uint32]int, len(out.Main))
	for _, c := range out.Main {
		mainCounts[c]++
	}
	sideCounts := make(map[uint32]int, len(out.Side))
	for _, c := range out.Side {
		sideCounts[c]++
	}

	var inList []uint32
	remSide := make(map[uint32]int, len(sideCounts))
	for k, v := range sideCounts {
		remSide[k] = v
	}
	projMain := make(map[uint32]int, len(mainCounts))
	for k, v := range mainCounts {
		projMain[k] = v
	}
	for _, item := range inItems {
		for k := 0; k < item.Copies; k++ {
			if remSide[item.Code] <= 0 || projMain[item.Code] >= 3 {
				continue
			}
			inList = append(inList, item.Code)
			remSide[item.Code]--
			projMain[item.Code]++
		}
	}

	var outList []uint32
	remMain := make(map[uint32]int, len(mainCounts))
	for k, v := range mainCounts {
		remMain[k] = v
	}
	for _, item := range outItems {
		for k := 0; k < item.Copies; k++ {
			if remMain[item.Code] <= 0 {
				continue
			}
			outList = append(outList, item.Code)
			remMain[item.Code]--
		}
	}

	n := len(inList)
	if len(outList) < n {
		n = len(outList)
	}
	if n == 0 {
		return out
	}

	removeOne := func(slice []uint32, target uint32) ([]uint32, bool) {
		for i, c := range slice {
			if c == target {
				return append(slice[:i], slice[i+1:]...), true
			}
		}
		return slice, false
	}

	for i := 0; i < n; i++ {
		inCode := inList[i]
		outCode := outList[i]
		if inCode == outCode {
			continue
		}
		nextMain, okM := removeOne(out.Main, outCode)
		if !okM {
			continue
		}
		nextSide, okS := removeOne(out.Side, inCode)
		if !okS {
			out.Main = append(nextMain, outCode)
			continue
		}
		out.Main = append(nextMain, inCode)
		out.Side = append(nextSide, outCode)
	}

	return out
}

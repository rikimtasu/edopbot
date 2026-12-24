package deckbuilder

import (
	"fmt"
	"math/big"
	"strings"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

// ComboGroup represents a named disjoint group of Main Deck cards for multivariate hypergeometric odds.
type ComboGroup struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Codes  []uint32 `json:"codes"`
	Copies int      `json:"copies"`
}

// GroupCondition expresses a copy-count constraint (Min <= drawn <= Max) for one ComboGroup in an opening hand.
type GroupCondition struct {
	GroupID string `json:"group_id"`
	Min     int    `json:"min"`
	Max     *int   `json:"max,omitempty"`
}

// ComboRule represents a conjunctive (AND) opening-hand condition across one or more ComboGroups.
type ComboRule struct {
	Name       string           `json:"name"`
	Conditions []GroupCondition `json:"conditions"`
}

// ComboRuleResult holds exact Going 1st (5-card) and Going 2nd (6-card) probabilities for a single ComboRule.
type ComboRuleResult struct {
	Name         string  `json:"name"`
	GoingFirst5  float64 `json:"going_first_5"`
	GoingSecond6 float64 `json:"going_second_6"`
}

// ComboOddsResult contains resolved groups, warnings, per-rule exact probabilities, and exact OR-union probabilities.
type ComboOddsResult struct {
	DeckSize        int               `json:"deck_size"`
	Groups          []ComboGroup      `json:"groups"`
	Warnings        []string          `json:"warnings,omitempty"`
	GoingFirst5     float64           `json:"going_first_5"`
	GoingSecond6    float64           `json:"going_second_6"`
	PerRule         []ComboRuleResult `json:"per_rule"`
	AnyRule5        float64           `json:"any_rule_5"`
	AnyRule6        float64           `json:"any_rule_6"`
	SuggestedGroups []ComboGroup      `json:"suggested_groups,omitempty"`
}

// AutoSuggestComboGroups builds sensible disjoint default groups (Starters, Extenders, Hand Traps,
// Garnets/Bricks) from the current Main Deck so users can test custom odds immediately.
func AutoSuggestComboGroups(deck *Deck, lookup *search.CardLookup) []ComboGroup {
	if deck == nil || len(deck.Main) == 0 || lookup == nil {
		return nil
	}

	rep := AnalyzeDeck(deck, lookup)
	garnetSet := make(map[uint32]bool, len(rep.Garnets))
	for _, g := range rep.Garnets {
		garnetSet[g.Code] = true
	}

	counts := make(map[uint32]int, len(deck.Main))
	order := make([]uint32, 0, len(deck.Main))
	for _, code := range deck.Main {
		if counts[code] == 0 {
			order = append(order, code)
		}
		counts[code]++
	}

	var (
		starterCodes, extenderCodes, htCodes, brickCodes     []uint32
		starterCopies, extenderCopies, htCopies, brickCopies int
	)

	for _, code := range order {
		n := counts[code]
		cd := lookup.Get(code)
		if cd == nil {
			brickCodes = append(brickCodes, code)
			brickCopies += n
			continue
		}
		isGarnet := garnetSet[code]
		isHT := cd.RoleMask.Has(carddb.RoleHandTrap)
		isStarter := cd.RoleMask.Has(carddb.RoleStarter)
		isExtender := cd.RoleMask.Has(carddb.RoleExtender)
		isHighBrick := (cd.Type&protocol.TypeMonster) != 0 &&
			(cd.Type&protocol.TypeRitual) == 0 &&
			(cd.Level&0xff) >= 7 &&
			!isStarter && !isExtender && !isHT &&
			!cd.RoleMask.Has(carddb.RoleBoardBreaker)

		switch {
		case isGarnet || isHighBrick:
			brickCodes = append(brickCodes, code)
			brickCopies += n
		case isStarter:
			starterCodes = append(starterCodes, code)
			starterCopies += n
		case isExtender:
			extenderCodes = append(extenderCodes, code)
			extenderCopies += n
		case isHT:
			htCodes = append(htCodes, code)
			htCopies += n
		}
	}

	groups := make([]ComboGroup, 0, 4)
	if starterCopies > 0 {
		groups = append(groups, ComboGroup{ID: "starters", Name: "Starters", Codes: starterCodes, Copies: starterCopies})
	}
	if extenderCopies > 0 {
		groups = append(groups, ComboGroup{ID: "extenders", Name: "Extenders", Codes: extenderCodes, Copies: extenderCopies})
	}
	if htCopies > 0 {
		groups = append(groups, ComboGroup{ID: "handtraps", Name: "Hand Traps", Codes: htCodes, Copies: htCopies})
	}
	if brickCopies > 0 {
		groups = append(groups, ComboGroup{ID: "bricks", Name: "Garnets / Bricks", Codes: brickCodes, Copies: brickCopies})
	}
	return groups
}

// CalculateComboOdds computes exact multivariate hypergeometric opening-hand probabilities
// for K=5 (Going 1st) and K=6 (Going 2nd) over disjoint card groups and conjunctive/disjunctive rules.
func CalculateComboOdds(
	deck *Deck,
	groups []ComboGroup,
	rules []ComboRule,
	lookup *search.CardLookup,
) ComboOddsResult {
	res := ComboOddsResult{
		PerRule: make([]ComboRuleResult, 0, len(rules)),
	}
	if deck != nil {
		res.DeckSize = len(deck.Main)
		res.SuggestedGroups = AutoSuggestComboGroups(deck, lookup)
	}

	// Count Main Deck copies by passcode.
	mainCounts := make(map[uint32]int)
	if deck != nil {
		for _, code := range deck.Main {
			mainCounts[code]++
		}
	}

	// Resolve group copy counts and guarantee disjointness across groups.
	assignedOwner := make(map[uint32]string)
	resolved := make([]ComboGroup, 0, len(groups))
	groupIdxByID := make(map[string]int, len(groups))
	totalGroupCopies := 0

	for i, rawG := range groups {
		id := strings.TrimSpace(rawG.ID)
		if id == "" {
			id = fmt.Sprintf("group_%d", i+1)
		}
		name := strings.TrimSpace(rawG.Name)
		if name == "" {
			name = id
		}
		if _, dup := groupIdxByID[id]; dup {
			res.Warnings = append(res.Warnings, fmt.Sprintf("Duplicate group ID %q ignored.", id))
			continue
		}

		g := ComboGroup{
			ID:   id,
			Name: name,
		}
		if len(rawG.Codes) > 0 {
			seenInGroup := make(map[uint32]bool, len(rawG.Codes))
			for _, code := range rawG.Codes {
				if code == 0 || seenInGroup[code] {
					continue
				}
				seenInGroup[code] = true
				if prevOwner, taken := assignedOwner[code]; taken {
					cardLabel := fmt.Sprintf("#%d", code)
					if lookup != nil {
						if cd := lookup.Get(code); cd != nil && cd.Name != "" {
							cardLabel = fmt.Sprintf("%s (%d)", cd.Name, code)
						}
					}
					res.Warnings = append(res.Warnings,
						fmt.Sprintf("Card %s appeared in both %q and %q; kept exclusively in %q so groups remain disjoint.",
							cardLabel, prevOwner, name, prevOwner))
					continue
				}
				assignedOwner[code] = name
				g.Codes = append(g.Codes, code)
				g.Copies += mainCounts[code]
			}
		} else if rawG.Copies > 0 {
			// Allow direct copy-count specification (e.g. analytical queries without card codes).
			g.Copies = rawG.Copies
		}

		if res.DeckSize > 0 && totalGroupCopies+g.Copies > res.DeckSize {
			clamped := res.DeckSize - totalGroupCopies
			if clamped < 0 {
				clamped = 0
			}
			res.Warnings = append(res.Warnings,
				fmt.Sprintf("Group %q copy count (%d) exceeded remaining Main Deck size; clamped to %d.", name, g.Copies, clamped))
			g.Copies = clamped
		}
		totalGroupCopies += g.Copies
		groupIdxByID[id] = len(resolved)
		resolved = append(resolved, g)
	}
	res.Groups = resolved

	// If no deck size was given (e.g. empty deck), return gracefully with 0 odds.
	N := res.DeckSize
	if N <= 0 || len(rules) == 0 {
		for i, rule := range rules {
			rName := strings.TrimSpace(rule.Name)
			if rName == "" {
				rName = fmt.Sprintf("Combo %d", i+1)
			}
			res.PerRule = append(res.PerRule, ComboRuleResult{Name: rName})
		}
		return res
	}

	// Identify active groups referenced by at least one rule to keep state enumeration minimal.
	activeMap := make(map[int]int) // resolved index -> active index
	var activeCounts []int
	type compiledCond struct {
		activeIdx  int
		minVal     int
		hasMax     bool
		maxVal     int
		impossible bool
	}
	type compiledRule struct {
		name       string
		conds      []compiledCond
		impossible bool
	}

	compiledRules := make([]compiledRule, 0, len(rules))
	for i, rule := range rules {
		rName := strings.TrimSpace(rule.Name)
		if rName == "" {
			rName = fmt.Sprintf("Combo %d", i+1)
		}
		cr := compiledRule{name: rName}
		if len(rule.Conditions) == 0 {
			cr.impossible = true
		}
		for _, cond := range rule.Conditions {
			gIdx, ok := groupIdxByID[strings.TrimSpace(cond.GroupID)]
			if !ok {
				res.Warnings = append(res.Warnings, fmt.Sprintf("Rule %q references unknown group %q.", rName, cond.GroupID))
				cr.impossible = true
				continue
			}
			aIdx, exists := activeMap[gIdx]
			if !exists {
				aIdx = len(activeCounts)
				activeMap[gIdx] = aIdx
				activeCounts = append(activeCounts, resolved[gIdx].Copies)
			}
			minV := cond.Min
			if minV < 0 {
				minV = 0
			}
			cc := compiledCond{activeIdx: aIdx, minVal: minV}
			if cond.Max != nil {
				cc.hasMax = true
				cc.maxVal = *cond.Max
				if cc.maxVal < cc.minVal {
					cc.impossible = true
					cr.impossible = true
				}
			}
			cr.conds = append(cr.conds, cc)
		}
		compiledRules = append(compiledRules, cr)
	}

	activeSum := 0
	for _, c := range activeCounts {
		activeSum += c
	}
	otherCount := N - activeSum
	if otherCount < 0 {
		otherCount = 0
	}

	evalForDraw := func(drawK int) (perRule []float64, anyProb float64) {
		perRule = make([]float64, len(compiledRules))
		if drawK <= 0 || drawK > N {
			return perRule, 0.0
		}

		// Fast exact uint64 path for all standard Yu-Gi-Oh! deck sizes (N <= 66).
		if N < len(combU64) {
			den := combU64[N][drawK]
			if den == 0 {
				return perRule, 0.0
			}
			m := len(activeCounts)
			var drawnBuf [16]int
			var drawn []int
			if m <= len(drawnBuf) {
				drawn = drawnBuf[:m]
			} else {
				drawn = make([]int, m)
			}
			var ruleNumsBuf [16]uint64
			var ruleNums []uint64
			if len(compiledRules) <= len(ruleNumsBuf) {
				ruleNums = ruleNumsBuf[:len(compiledRules)]
			} else {
				ruleNums = make([]uint64, len(compiledRules))
			}
			var anyNum uint64

			var dfsU64 func(idx int, rem int, accWays uint64)
			dfsU64 = func(idx int, rem int, accWays uint64) {
				if idx == m {
					if rem > otherCount {
						return
					}
					wOther := combU64[otherCount][rem]
					if wOther == 0 {
						return
					}
					stateWays := accWays * wOther
					anyMatched := false
					for rIdx, cr := range compiledRules {
						if cr.impossible {
							continue
						}
						ok := true
						for _, cc := range cr.conds {
							v := drawn[cc.activeIdx]
							if v < cc.minVal || (cc.hasMax && v > cc.maxVal) {
								ok = false
								break
							}
						}
						if ok {
							ruleNums[rIdx] += stateWays
							anyMatched = true
						}
					}
					if anyMatched {
						anyNum += stateWays
					}
					return
				}

				cnt := activeCounts[idx]
				maxTake := cnt
				if rem < maxTake {
					maxTake = rem
				}
				for take := 0; take <= maxTake; take++ {
					w := combU64[cnt][take]
					if w == 0 {
						continue
					}
					drawn[idx] = take
					dfsU64(idx+1, rem-take, accWays*w)
				}
				drawn[idx] = 0
			}

			dfsU64(0, drawK, 1)
			invDen := 1.0 / float64(den)
			for i := range compiledRules {
				f := float64(ruleNums[i]) * invDen
				if f > 1.0 {
					f = 1.0
				}
				perRule[i] = f
			}
			anyProb = float64(anyNum) * invDen
			if anyProb > 1.0 {
				anyProb = 1.0
			}
			return perRule, anyProb
		}

		den := Comb(N, drawK)
		if den.Sign() == 0 {
			return perRule, 0.0
		}

		// Precompute Comb(activeCounts[i], k) for k=0..drawK and Comb(otherCount, k) for k=0..drawK.
		m := len(activeCounts)
		combTab := make([][]*big.Int, m)
		for i := 0; i < m; i++ {
			combTab[i] = make([]*big.Int, drawK+1)
			for k := 0; k <= drawK; k++ {
				combTab[i][k] = Comb(activeCounts[i], k)
			}
		}
		otherTab := make([]*big.Int, drawK+1)
		for k := 0; k <= drawK; k++ {
			otherTab[k] = Comb(otherCount, k)
		}

		ruleNums := make([]*big.Int, len(compiledRules))
		for i := range ruleNums {
			ruleNums[i] = big.NewInt(0)
		}
		anyNum := big.NewInt(0)

		drawn := make([]int, m)
		var dfs func(idx int, rem int, accWays *big.Int)
		dfs = func(idx int, rem int, accWays *big.Int) {
			if idx == m {
				if rem > otherCount {
					return
				}
				stateWays := new(big.Int).Mul(accWays, otherTab[rem])
				if stateWays.Sign() == 0 {
					return
				}
				anyMatched := false
				for rIdx, cr := range compiledRules {
					if cr.impossible {
						continue
					}
					ok := true
					for _, cc := range cr.conds {
						v := drawn[cc.activeIdx]
						if v < cc.minVal || (cc.hasMax && v > cc.maxVal) {
							ok = false
							break
						}
					}
					if ok {
						ruleNums[rIdx].Add(ruleNums[rIdx], stateWays)
						anyMatched = true
					}
				}
				if anyMatched {
					anyNum.Add(anyNum, stateWays)
				}
				return
			}

			maxTake := activeCounts[idx]
			if rem < maxTake {
				maxTake = rem
			}
			for take := 0; take <= maxTake; take++ {
				w := combTab[idx][take]
				if w.Sign() == 0 {
					continue
				}
				drawn[idx] = take
				nextWays := new(big.Int).Mul(accWays, w)
				dfs(idx+1, rem-take, nextWays)
			}
			drawn[idx] = 0
		}

		dfs(0, drawK, big.NewInt(1))

		toFloat := func(num *big.Int) float64 {
			if num.Sign() <= 0 {
				return 0.0
			}
			f, _ := new(big.Rat).SetFrac(num, den).Float64()
			if f > 1.0 {
				return 1.0
			}
			if f < 0.0 {
				return 0.0
			}
			return f
		}

		for i := range compiledRules {
			perRule[i] = toFloat(ruleNums[i])
		}
		anyProb = toFloat(anyNum)
		return perRule, anyProb
	}

	per5, any5 := evalForDraw(5)
	per6, any6 := evalForDraw(6)

	for i, cr := range compiledRules {
		res.PerRule = append(res.PerRule, ComboRuleResult{
			Name:         cr.name,
			GoingFirst5:  per5[i],
			GoingSecond6: per6[i],
		})
	}
	res.AnyRule5 = any5
	res.AnyRule6 = any6
	res.GoingFirst5 = any5
	res.GoingSecond6 = any6
	return res
}

package deckbuilder

import (
	"fmt"
	"sort"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

// SmallWorldCardRef is a compact stat summary of a Main Deck monster for Small World bridging.
type SmallWorldCardRef struct {
	Code      uint32   `json:"code"`
	Name      string   `json:"name"`
	Attribute string   `json:"attribute,omitempty"`
	Race      string   `json:"race,omitempty"`
	Level     int      `json:"level"`
	ATK       int      `json:"atk"`
	DEF       int      `json:"def"`
	Roles     []string `json:"roles,omitempty"`
}

// SmallWorldPath describes one legal Reveal -> Bridge -> Target Small World line.
type SmallWorldPath struct {
	Reveal SmallWorldCardRef `json:"reveal"`
	Bridge SmallWorldCardRef `json:"bridge"`
	Target SmallWorldCardRef `json:"target"`
	Stat1  string            `json:"stat1"`
	Stat2  string            `json:"stat2"`
}

// SmallWorldExternalBridge ranks a legal Main Deck monster outside the current deck by how many
// (Reveal, Target) pairs it bridges when added to the deck.
type SmallWorldExternalBridge struct {
	Card               SmallWorldCardRef `json:"card"`
	PairsConnected     int               `json:"pairs_connected"`
	RevealsConnected   int               `json:"reveals_connected"`
	TargetsConnected   int               `json:"targets_connected"`
	NewRevealsUnlocked int               `json:"new_reveals_unlocked"`
	Score              float64           `json:"score"`
	SamplePaths        []string          `json:"sample_paths,omitempty"`
}

// SmallWorldReport summarizes in-deck Small World coverage, paths, and top external bridge recommendations.
type SmallWorldReport struct {
	TotalMainMonsters  int                        `json:"total_main_monsters"`
	UniqueMainMonsters int                        `json:"unique_main_monsters"`
	ReachableCopies    int                        `json:"reachable_copies"`
	ReachableRate      float64                    `json:"reachable_rate"`
	Targets            []SmallWorldCardRef        `json:"targets"`
	InDeckPaths        []SmallWorldPath           `json:"in_deck_paths"`
	ExternalBridges    []SmallWorldExternalBridge `json:"external_bridges"`
}

func isMainDeckMonster(cd *carddb.CardRecord) bool {
	if cd == nil {
		return false
	}
	if (cd.Type & protocol.TypeMonster) == 0 {
		return false
	}
	if isExtraCard(cd) {
		return false
	}
	if (cd.Type & (protocol.TypeToken | typeSkill)) != 0 {
		return false
	}
	return true
}

func smallWorldMatchStat(a, b *carddb.CardRecord) (int, string) {
	if !isMainDeckMonster(a) || !isMainDeckMonster(b) {
		return 0, ""
	}
	matches := 0
	stat := ""
	if a.Race != 0 && a.Race == b.Race {
		matches++
		stat = "Type (" + FormatRace(a.Race) + ")"
	}
	if a.Attribute != 0 && a.Attribute == b.Attribute {
		matches++
		stat = "Attribute (" + FormatAttribute(a.Attribute) + ")"
	}
	lvA := a.Level & 0xff
	lvB := b.Level & 0xff
	if lvA > 0 && lvA == lvB {
		matches++
		stat = fmt.Sprintf("Level %d", lvA)
	}
	if a.ATK >= 0 && b.ATK >= 0 && a.ATK == b.ATK {
		matches++
		stat = fmt.Sprintf("ATK %d", a.ATK)
	}
	if a.DEF >= 0 && b.DEF >= 0 && a.DEF == b.DEF {
		matches++
		stat = fmt.Sprintf("DEF %d", a.DEF)
	}
	return matches, stat
}

// IsSmallWorldBridge reports whether Main Deck monsters a and b share exactly 1 of:
// Monster Type (Race), Attribute, Level, ATK (>= 0), or DEF (>= 0).
func IsSmallWorldBridge(a, b *carddb.CardRecord) bool {
	matches, _ := smallWorldMatchStat(a, b)
	return matches == 1
}

func toSmallWorldCardRef(cd *carddb.CardRecord) SmallWorldCardRef {
	if cd == nil {
		return SmallWorldCardRef{}
	}
	return SmallWorldCardRef{
		Code:      cd.ID,
		Name:      cd.Name,
		Attribute: FormatAttribute(cd.Attribute),
		Race:      FormatRace(cd.Race),
		Level:     int(cd.Level & 0xff),
		ATK:       int(cd.ATK),
		DEF:       int(cd.DEF),
		Roles:     cd.RoleMask.Names(),
	}
}

// AnalyzeSmallWorld computes all valid in-deck Reveal -> Bridge -> Target Small World paths
// for the current Main Deck monsters and ranks the top external banlist-legal bridge monsters.
func AnalyzeSmallWorld(
	deck *Deck,
	targetCodes []uint32,
	lookup *search.CardLookup,
	bl *Banlist,
	topExternal int,
) SmallWorldReport {
	rep := SmallWorldReport{
		Targets:         []SmallWorldCardRef{},
		InDeckPaths:     []SmallWorldPath{},
		ExternalBridges: []SmallWorldExternalBridge{},
	}
	if deck == nil || lookup == nil {
		return rep
	}
	if bl == nil {
		bl = UnlimitedBanlist()
	}
	if topExternal <= 0 {
		topExternal = 15
	}
	if topExternal > 50 {
		topExternal = 50
	}

	// Collect unique Main Deck monsters and their copy counts.
	mainMonCopies := make(map[uint32]int)
	mainMonOrder := make([]*carddb.CardRecord, 0, len(deck.Main))
	inMainAlias := make(map[uint32]bool)
	totalMainMon := 0

	for _, code := range deck.Main {
		cd := lookup.Get(code)
		if !isMainDeckMonster(cd) {
			continue
		}
		totalMainMon++
		inMainAlias[cardAliasKey(cd)] = true
		if mainMonCopies[cd.ID] == 0 {
			mainMonOrder = append(mainMonOrder, cd)
		}
		mainMonCopies[cd.ID]++
	}
	rep.TotalMainMonsters = totalMainMon
	rep.UniqueMainMonsters = len(mainMonOrder)

	if len(mainMonOrder) == 0 {
		return rep
	}

	// Resolve targets (explicit targetCodes, or default to Main Deck Starters -> Extenders -> first 3 monsters).
	var targets []*carddb.CardRecord
	seenTarget := make(map[uint32]bool)
	addTarget := func(cd *carddb.CardRecord) {
		if !isMainDeckMonster(cd) || seenTarget[cd.ID] {
			return
		}
		seenTarget[cd.ID] = true
		targets = append(targets, cd)
	}

	for _, code := range targetCodes {
		addTarget(lookup.Get(code))
	}
	if len(targets) == 0 {
		for _, cd := range mainMonOrder {
			if cd.RoleMask.Has(carddb.RoleStarter) {
				addTarget(cd)
			}
		}
	}
	if len(targets) == 0 {
		for _, cd := range mainMonOrder {
			if cd.RoleMask.Has(carddb.RoleExtender) {
				addTarget(cd)
			}
		}
	}
	if len(targets) == 0 {
		for i := 0; i < len(mainMonOrder) && i < 3; i++ {
			addTarget(mainMonOrder[i])
		}
	}

	for _, t := range targets {
		rep.Targets = append(rep.Targets, toSmallWorldCardRef(t))
	}
	if len(targets) == 0 {
		return rep
	}

	// 1. Compute all valid in-deck Reveal -> Bridge -> Target paths.
	reachableReveal := make(map[uint32]bool)
	for _, reveal := range mainMonOrder {
		for _, bridge := range mainMonOrder {
			m1, s1 := smallWorldMatchStat(reveal, bridge)
			if m1 != 1 {
				continue
			}
			for _, target := range targets {
				if reveal.ID == target.ID && mainMonCopies[target.ID] < 2 {
					continue
				}
				m2, s2 := smallWorldMatchStat(bridge, target)
				if m2 != 1 {
					continue
				}
				reachableReveal[reveal.ID] = true
				rep.InDeckPaths = append(rep.InDeckPaths, SmallWorldPath{
					Reveal: toSmallWorldCardRef(reveal),
					Bridge: toSmallWorldCardRef(bridge),
					Target: toSmallWorldCardRef(target),
					Stat1:  s1,
					Stat2:  s2,
				})
			}
		}
	}

	reachableCopies := 0
	for id := range reachableReveal {
		reachableCopies += mainMonCopies[id]
	}
	rep.ReachableCopies = reachableCopies
	if totalMainMon > 0 {
		rep.ReachableRate = float64(reachableCopies) / float64(totalMainMon)
	}

	// 2. Scan all legal external Main Deck monsters and rank best bridges.
	var externals []SmallWorldExternalBridge
	for _, ext := range lookup.Cards {
		if !isMainDeckMonster(ext) {
			continue
		}
		if bl.MaxCopies(ext) == 0 {
			continue
		}
		if inMainAlias[cardAliasKey(ext)] {
			continue
		}
		if ext.Alias != 0 {
			if base := lookup.Get(ext.Alias); base != nil && bl.MaxCopies(base) > 0 {
				continue
			}
		}

		// Quick filter: must bridge to at least 1 target first.
		type hitTarget struct {
			cd   *carddb.CardRecord
			stat string
		}
		var hitTargets []hitTarget
		for _, t := range targets {
			if m, s := smallWorldMatchStat(ext, t); m == 1 {
				hitTargets = append(hitTargets, hitTarget{cd: t, stat: s})
			}
		}
		if len(hitTargets) == 0 {
			continue
		}

		pairs := 0
		revealsHit := 0
		newUnlocked := 0
		var samples []string

		for _, r := range mainMonOrder {
			m1, s1 := smallWorldMatchStat(r, ext)
			if m1 != 1 {
				continue
			}
			connectedAny := false
			for _, ht := range hitTargets {
				if r.ID == ht.cd.ID && mainMonCopies[ht.cd.ID] < 2 {
					continue
				}
				pairs++
				connectedAny = true
				if len(samples) < 3 {
					samples = append(samples, fmt.Sprintf("%s -[%s]-> %s -[%s]-> %s",
						r.Name, s1, ext.Name, ht.stat, ht.cd.Name))
				}
			}
			if connectedAny {
				revealsHit++
				if !reachableReveal[r.ID] {
					newUnlocked++
				}
			}
		}
		if pairs == 0 {
			continue
		}

		score := float64(pairs) + float64(newUnlocked)*2.5
		if ext.RoleMask.Has(carddb.RoleHandTrap) {
			score += 3.0
		}
		if ext.RoleMask.Has(carddb.RoleStarter) {
			score += 2.0
		}
		if ext.RoleMask.Has(carddb.RoleExtender) {
			score += 1.8
		}
		if ext.RoleMask.Has(carddb.RoleBoardBreaker) {
			score += 1.0
		}
		if (ext.Type & protocol.TypeNormal) != 0 {
			score -= 1.5
		}

		externals = append(externals, SmallWorldExternalBridge{
			Card:               toSmallWorldCardRef(ext),
			PairsConnected:     pairs,
			RevealsConnected:   revealsHit,
			TargetsConnected:   len(hitTargets),
			NewRevealsUnlocked: newUnlocked,
			Score:              score,
			SamplePaths:        samples,
		})
	}

	sort.Slice(externals, func(i, j int) bool {
		if externals[i].Score != externals[j].Score {
			return externals[i].Score > externals[j].Score
		}
		if externals[i].PairsConnected != externals[j].PairsConnected {
			return externals[i].PairsConnected > externals[j].PairsConnected
		}
		return externals[i].Card.Code < externals[j].Card.Code
	})
	if len(externals) > topExternal {
		externals = externals[:topExternal]
	}
	rep.ExternalBridges = externals
	return rep
}

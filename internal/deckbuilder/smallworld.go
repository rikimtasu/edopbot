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

func swSharesExactlyOne(
	aRace uint64, aAttr, aLv uint32, aATK, aDEF int32,
	bRace uint64, bAttr, bLv uint32, bATK, bDEF int32,
) bool {
	matches := 0
	if aRace != 0 && aRace == bRace {
		matches++
	}
	if aAttr != 0 && aAttr == bAttr {
		matches++
		if matches > 1 {
			return false
		}
	}
	if aLv > 0 && aLv == bLv {
		matches++
		if matches > 1 {
			return false
		}
	}
	if aATK >= 0 && bATK >= 0 && aATK == bATK {
		matches++
		if matches > 1 {
			return false
		}
	}
	if aDEF >= 0 && bDEF >= 0 && aDEF == bDEF {
		matches++
	}
	return matches == 1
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
	if !isMainDeckMonster(a) || !isMainDeckMonster(b) {
		return false
	}
	return swSharesExactlyOne(
		a.Race, a.Attribute, a.Level&0xff, a.ATK, a.DEF,
		b.Race, b.Attribute, b.Level&0xff, b.ATK, b.DEF,
	)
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

type swMon struct {
	cd        *carddb.CardRecord
	id        uint32
	race      uint64
	attr      uint32
	level     uint32
	atk       int32
	def       int32
	copies    int
	reachable bool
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
	mainMonCopies := make(map[uint32]int, len(deck.Main))
	mainMonOrder := make([]*carddb.CardRecord, 0, len(deck.Main))
	inMainAlias := make(map[uint32]bool, len(deck.Main))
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

	// Precompute compact flat structs and cached refs for in-deck monsters and targets.
	mainMons := make([]swMon, len(mainMonOrder))
	mainRefs := make([]SmallWorldCardRef, len(mainMonOrder))
	for i, cd := range mainMonOrder {
		mainMons[i] = swMon{
			cd:     cd,
			id:     cd.ID,
			race:   cd.Race,
			attr:   cd.Attribute,
			level:  cd.Level & 0xff,
			atk:    cd.ATK,
			def:    cd.DEF,
			copies: mainMonCopies[cd.ID],
		}
		mainRefs[i] = toSmallWorldCardRef(cd)
	}
	targetMons := make([]swMon, len(targets))
	for i, cd := range targets {
		targetMons[i] = swMon{
			cd:     cd,
			id:     cd.ID,
			race:   cd.Race,
			attr:   cd.Attribute,
			level:  cd.Level & 0xff,
			atk:    cd.ATK,
			def:    cd.DEF,
			copies: mainMonCopies[cd.ID],
		}
	}

	// 1. Compute all valid in-deck Reveal -> Bridge -> Target paths.
	for ri := range mainMons {
		r := &mainMons[ri]
		for bi := range mainMons {
			b := &mainMons[bi]
			if !swSharesExactlyOne(r.race, r.attr, r.level, r.atk, r.def, b.race, b.attr, b.level, b.atk, b.def) {
				continue
			}
			var s1 string
			for ti := range targetMons {
				t := &targetMons[ti]
				if r.id == t.id && t.copies < 2 {
					continue
				}
				if !swSharesExactlyOne(b.race, b.attr, b.level, b.atk, b.def, t.race, t.attr, t.level, t.atk, t.def) {
					continue
				}
				if s1 == "" {
					_, s1 = smallWorldMatchStat(r.cd, b.cd)
				}
				_, s2 := smallWorldMatchStat(b.cd, t.cd)
				r.reachable = true
				rep.InDeckPaths = append(rep.InDeckPaths, SmallWorldPath{
					Reveal: mainRefs[ri],
					Bridge: mainRefs[bi],
					Target: rep.Targets[ti],
					Stat1:  s1,
					Stat2:  s2,
				})
			}
		}
	}

	reachableCopies := 0
	for i := range mainMons {
		if mainMons[i].reachable {
			reachableCopies += mainMons[i].copies
		}
	}
	rep.ReachableCopies = reachableCopies
	if totalMainMon > 0 {
		rep.ReachableRate = float64(reachableCopies) / float64(totalMainMon)
	}

	// 2. Scan all legal external Main Deck monsters using zero-alloc integer math,
	// deferring CardRef and SamplePaths formatting to the final topExternal winners.
	type extCand struct {
		cd          *carddb.CardRecord
		pairs       int
		revealsHit  int
		targetsHit  int
		newUnlocked int
		score       float64
	}
	var cands []extCand
	var hitSingleCopyIDsBuf [16]uint32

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

		eRace := ext.Race
		eAttr := ext.Attribute
		eLv := ext.Level & 0xff
		eATK := ext.ATK
		eDEF := ext.DEF

		// Quick filter: must bridge to at least 1 target first.
		hitTargetsCount := 0
		hitSingleCopyIDs := hitSingleCopyIDsBuf[:0]
		for ti := range targetMons {
			t := &targetMons[ti]
			if swSharesExactlyOne(eRace, eAttr, eLv, eATK, eDEF, t.race, t.attr, t.level, t.atk, t.def) {
				hitTargetsCount++
				if t.copies < 2 {
					hitSingleCopyIDs = append(hitSingleCopyIDs, t.id)
				}
			}
		}
		if hitTargetsCount == 0 {
			continue
		}

		pairs := 0
		revealsHit := 0
		newUnlocked := 0

		for ri := range mainMons {
			r := &mainMons[ri]
			if !swSharesExactlyOne(r.race, r.attr, r.level, r.atk, r.def, eRace, eAttr, eLv, eATK, eDEF) {
				continue
			}
			addPairs := hitTargetsCount
			if len(hitSingleCopyIDs) > 0 {
				for _, sid := range hitSingleCopyIDs {
					if r.id == sid {
						addPairs--
						break
					}
				}
			}
			if addPairs > 0 {
				pairs += addPairs
				revealsHit++
				if !r.reachable {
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

		cands = append(cands, extCand{
			cd:          ext,
			pairs:       pairs,
			revealsHit:  revealsHit,
			targetsHit:  hitTargetsCount,
			newUnlocked: newUnlocked,
			score:       score,
		})
	}

	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		if cands[i].pairs != cands[j].pairs {
			return cands[i].pairs > cands[j].pairs
		}
		return cands[i].cd.ID < cands[j].cd.ID
	})
	if len(cands) > topExternal {
		cands = cands[:topExternal]
	}

	externals := make([]SmallWorldExternalBridge, len(cands))
	for i, c := range cands {
		ext := c.cd
		var samples []string
		for ri := range mainMons {
			if len(samples) >= 3 {
				break
			}
			r := &mainMons[ri]
			m1, s1 := smallWorldMatchStat(r.cd, ext)
			if m1 != 1 {
				continue
			}
			for ti := range targetMons {
				if len(samples) >= 3 {
					break
				}
				t := &targetMons[ti]
				if r.id == t.id && t.copies < 2 {
					continue
				}
				m2, s2 := smallWorldMatchStat(ext, t.cd)
				if m2 != 1 {
					continue
				}
				samples = append(samples, fmt.Sprintf("%s -[%s]-> %s -[%s]-> %s",
					r.cd.Name, s1, ext.Name, s2, t.cd.Name))
			}
		}
		externals[i] = SmallWorldExternalBridge{
			Card:               toSmallWorldCardRef(ext),
			PairsConnected:     c.pairs,
			RevealsConnected:   c.revealsHit,
			TargetsConnected:   c.targetsHit,
			NewRevealsUnlocked: c.newUnlocked,
			Score:              c.score,
			SamplePaths:        samples,
		}
	}
	rep.ExternalBridges = externals
	return rep
}

package deckbuilder

import (
	"fmt"
	"sort"
	"strings"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

// LockProfile summarizes summoning/attribute/race restrictions imposed by an engine package.
type LockProfile struct {
	AllowedAttrs     uint32 `json:"allowed_attrs,omitempty"`      // non-zero => locks to these attributes
	AllowedRaces     uint64 `json:"allowed_races,omitempty"`      // non-zero => locks to these races
	LocksExtraDeck   bool   `json:"locks_extra_deck,omitempty"`   // restricts Extra Deck summons
	LocksToArchetype bool   `json:"locks_to_archetype,omitempty"` // strict archetype-only lock
}

// BodyProfile summarizes the monster bodies an engine puts on board (for Extra Deck bridges).
type BodyProfile struct {
	Attributes uint32   `json:"attributes,omitempty"`
	Races      uint64   `json:"races,omitempty"`
	Levels     []uint32 `json:"levels,omitempty"`
	HasTuner   bool     `json:"has_tuner,omitempty"`
}

// EnginePackage represents a compact, reusable 3–10 card archetype/engine module extracted
// automatically from cards.cdb (including non-meta archetypes absent from deck_types.json).
type EnginePackage struct {
	ID               string       `json:"id"`
	Name             string       `json:"name"`
	Setcode          uint16       `json:"setcode"`
	CoreMain         []CardWeight `json:"core_main"`
	BridgeExtra      []uint32     `json:"bridge_extra,omitempty"`
	Locks            LockProfile  `json:"locks"`
	Produces         BodyProfile  `json:"produces"`
	NormalSummonDeps int          `json:"normal_summon_deps"` // 0 = splashable, 1 = NS-hungry
	QualityScore     float64      `json:"quality_score"`
}

// PackagePairing describes a compatible two-engine hybrid discovered via the CardInteractionGraph.
type PackagePairing struct {
	PkgA        EnginePackage `json:"pkg_a"`
	PkgB        EnginePackage `json:"pkg_b"`
	BridgeScore float64       `json:"bridge_score"`
	Reasons     []string      `json:"reasons"`
}

// ExtractEnginePackages scans all legal cards in CardLookup, groups them by primary setcode,
// and constructs compact reusable EnginePackages for every viable archetype (meta or rogue).
func ExtractEnginePackages(lookup *search.CardLookup, bl *Banlist, graph *CardInteractionGraph) []EnginePackage {
	if lookup == nil || len(lookup.Cards) == 0 {
		return nil
	}

	bySetcode := make(map[uint16][]*carddb.CardRecord)
	for _, cd := range lookup.Cards {
		if cd == nil || cd.ID == 0 || (cd.Type&protocol.TypeToken) != 0 {
			continue
		}
		if bl != nil && (!bl.IsFormatLegal(cd) || bl.MaxCopies(cd) <= 0) {
			continue
		}
		sc := cd.Setcodes[0]
		if sc == 0 {
			continue
		}
		bySetcode[sc] = append(bySetcode[sc], cd)
	}

	var pkgs []EnginePackage
	for sc, cards := range bySetcode {
		if len(cards) < 3 {
			continue
		}
		var mainCards, extraCards []*carddb.CardRecord
		for _, cd := range cards {
			if isExtraCard(cd) {
				extraCards = append(extraCards, cd)
			} else {
				mainCards = append(mainCards, cd)
			}
		}
		if len(mainCards) < 2 {
			continue
		}

		sort.Slice(mainCards, func(i, j int) bool {
			si, sj := cardUtilityScore(mainCards[i]), cardUtilityScore(mainCards[j])
			if si != sj {
				return si > sj
			}
			return mainCards[i].ID < mainCards[j].ID
		})
		sort.Slice(extraCards, func(i, j int) bool {
			si, sj := cardUtilityScore(extraCards[i]), cardUtilityScore(extraCards[j])
			if si != sj {
				return si > sj
			}
			return extraCards[i].ID < extraCards[j].ID
		})

		// Require at least one real starter/extender so dead vanilla setcodes are skipped.
		starterLike := 0
		for _, cd := range mainCards {
			if cd.RoleMask.Has(carddb.RoleStarter) || cd.RoleMask.Has(carddb.RoleExtender) || cardUtilityScore(cd) >= 0.35 {
				starterLike++
			}
		}
		if starterLike == 0 {
			continue
		}

		pkg := EnginePackage{
			ID:      fmt.Sprintf("sc_%04x", sc),
			Name:    inferPackageName(mainCards, extraCards, sc),
			Setcode: sc,
		}

		lvSet := make(map[uint32]bool)
		nsMonsters := 0
		ssExtenders := 0
		qualitySum := 0.0

		maxCore := 6
		if len(mainCards) < maxCore {
			maxCore = len(mainCards)
		}
		for _, cd := range mainCards[:maxCore] {
			copies := 3
			if bl != nil {
				if mc := bl.MaxCopies(cd); mc < copies {
					copies = mc
				}
			}
			u := cardUtilityScore(cd)
			if u < 0.35 && copies > 2 {
				copies = 2
			}
			if copies <= 0 {
				continue
			}
			pkg.CoreMain = append(pkg.CoreMain, CardWeight{
				Code:   cd.ID,
				Copies: copies,
				Rate:   u * 100.0,
			})
			qualitySum += u

			if (cd.Type & protocol.TypeMonster) != 0 {
				pkg.Produces.Attributes |= cd.Attribute
				pkg.Produces.Races |= cd.Race
				lv := cd.Level & 0xff
				if lv > 0 && lv <= 12 {
					lvSet[lv] = true
				}
				if (cd.Type & protocol.TypeTuner) != 0 {
					pkg.Produces.HasTuner = true
				}
				if lv >= 1 && lv <= 4 && !cd.RoleMask.Has(carddb.RoleExtender) {
					nsMonsters++
				}
				if cd.RoleMask.Has(carddb.RoleExtender) {
					ssExtenders++
				}
			}
			mergeLockProfile(&pkg.Locks, cd)
		}

		maxEx := 3
		if len(extraCards) < maxEx {
			maxEx = len(extraCards)
		}
		for _, ex := range extraCards[:maxEx] {
			pkg.BridgeExtra = append(pkg.BridgeExtra, ex.ID)
			mergeLockProfile(&pkg.Locks, ex)
		}

		for lv := range lvSet {
			pkg.Produces.Levels = append(pkg.Produces.Levels, lv)
		}
		sort.Slice(pkg.Produces.Levels, func(i, j int) bool { return pkg.Produces.Levels[i] < pkg.Produces.Levels[j] })

		if nsMonsters >= 2 && ssExtenders == 0 {
			pkg.NormalSummonDeps = 1
		}
		if len(pkg.CoreMain) > 0 {
			pkg.QualityScore = qualitySum / float64(len(pkg.CoreMain))
		}
		// Boost packages that have outgoing cross-archetype graph edges.
		if graph != nil {
			for _, cw := range pkg.CoreMain {
				for _, e := range graph.Out[cw.Code] {
					if e.Kind == EdgeStatTutor || e.Kind == EdgeExtraBridge || e.Kind == EdgeTriggerCost {
						pkg.QualityScore += 0.02
						break
					}
				}
			}
		}

		pkgs = append(pkgs, pkg)
	}

	sort.Slice(pkgs, func(i, j int) bool {
		if pkgs[i].QualityScore != pkgs[j].QualityScore {
			return pkgs[i].QualityScore > pkgs[j].QualityScore
		}
		return pkgs[i].Setcode < pkgs[j].Setcode
	})
	return pkgs
}

// PackagesCompatible reports whether two EnginePackages can be safely combined in one deck
// without lock collisions or double Normal-Summon bottlenecks.
func PackagesCompatible(a, b EnginePackage) (bool, string) {
	if a.Setcode == b.Setcode && a.Setcode != 0 {
		return false, "same setcode"
	}
	if a.Locks.LocksToArchetype || b.Locks.LocksToArchetype {
		return false, "strict archetype lock"
	}
	if a.Locks.AllowedAttrs != 0 && b.Produces.Attributes != 0 && (a.Locks.AllowedAttrs&b.Produces.Attributes) == 0 {
		return false, "attribute lock conflict"
	}
	if b.Locks.AllowedAttrs != 0 && a.Produces.Attributes != 0 && (b.Locks.AllowedAttrs&a.Produces.Attributes) == 0 {
		return false, "attribute lock conflict"
	}
	if a.Locks.AllowedRaces != 0 && b.Produces.Races != 0 && (a.Locks.AllowedRaces&b.Produces.Races) == 0 {
		return false, "race lock conflict"
	}
	if b.Locks.AllowedRaces != 0 && a.Produces.Races != 0 && (b.Locks.AllowedRaces&a.Produces.Races) == 0 {
		return false, "race lock conflict"
	}
	if a.NormalSummonDeps+b.NormalSummonDeps > 1 {
		return false, "both packages are Normal-Summon dependent"
	}
	return true, ""
}

// SuggestNovelPairings scores lock-compatible EnginePackage pairs using CardInteractionGraph
// bridge edges and shared Attribute/Race/Level synergy, optionally excluding known meta names.
func SuggestNovelPairings(
	pkgs []EnginePackage,
	graph *CardInteractionGraph,
	excludeMeta map[string]bool,
	limit int,
) []PackagePairing {
	if len(pkgs) < 2 {
		return nil
	}
	if limit <= 0 {
		limit = 15
	}

	// Cap candidate pool to top 80 quality packages so pairwise scoring stays sub-millisecond.
	pool := make([]EnginePackage, 0, len(pkgs))
	for _, p := range pkgs {
		if excludeMeta != nil && excludeMeta[strings.ToLower(strings.TrimSpace(p.Name))] {
			continue
		}
		pool = append(pool, p)
		if len(pool) >= 80 {
			break
		}
	}

	// Precompute card code sets per package for O(1) cross-edge lookups.
	codeSets := make([]map[uint32]bool, len(pool))
	for i, p := range pool {
		s := make(map[uint32]bool, len(p.CoreMain)+len(p.BridgeExtra))
		for _, cw := range p.CoreMain {
			s[cw.Code] = true
		}
		for _, ex := range p.BridgeExtra {
			s[ex] = true
		}
		codeSets[i] = s
	}

	var out []PackagePairing
	for i := 0; i < len(pool); i++ {
		for j := i + 1; j < len(pool); j++ {
			ok, _ := PackagesCompatible(pool[i], pool[j])
			if !ok {
				continue
			}

			score := (pool[i].QualityScore + pool[j].QualityScore) * 0.5
			var reasons []string

			// 1. Direct graph edges between PkgA and PkgB.
			if graph != nil {
				edgeHits := 0
				for code := range codeSets[i] {
					for _, e := range graph.Out[code] {
						if codeSets[j][e.Dst] {
							score += float64(e.Weight) * 1.4
							edgeHits++
							if len(reasons) < 3 && e.Reason != "" {
								reasons = append(reasons, e.Kind.String()+": "+e.Reason)
							}
						}
					}
				}
				for code := range codeSets[j] {
					for _, e := range graph.Out[code] {
						if codeSets[i][e.Dst] {
							score += float64(e.Weight) * 1.4
							edgeHits++
							if len(reasons) < 3 && e.Reason != "" {
								reasons = append(reasons, e.Kind.String()+": "+e.Reason)
							}
						}
					}
				}
				_ = edgeHits
			}

			// 2. Shared Attribute / Race / Level body synergy (enables generic Xyz/Link/Synchro bridges).
			if sharedAttr := pool[i].Produces.Attributes & pool[j].Produces.Attributes; sharedAttr != 0 {
				score += 0.35
				if s := FormatAttribute(lowestBitU32(sharedAttr)); s != "" && len(reasons) < 4 {
					reasons = append(reasons, "shared "+s)
				}
			}
			if sharedRace := pool[i].Produces.Races & pool[j].Produces.Races; sharedRace != 0 {
				score += 0.45
				if s := FormatRace(sharedRace); s != "" && len(reasons) < 4 {
					reasons = append(reasons, "shared "+s)
				}
			}
			if lv := firstSharedLevel(pool[i].Produces.Levels, pool[j].Produces.Levels); lv != 0 {
				score += 0.30
				if len(reasons) < 4 {
					reasons = append(reasons, fmt.Sprintf("shared Level %d (Xyz bridge)", lv))
				}
			}
			if pool[i].Produces.HasTuner != pool[j].Produces.HasTuner {
				score += 0.15
			}

			if len(reasons) == 0 {
				continue // skip completely unrelated pairs
			}
			out = append(out, PackagePairing{
				PkgA:        pool[i],
				PkgB:        pool[j],
				BridgeScore: score,
				Reasons:     reasons,
			})
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].BridgeScore != out[j].BridgeScore {
			return out[i].BridgeScore > out[j].BridgeScore
		}
		return out[i].PkgA.Setcode < out[j].PkgA.Setcode
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func mergeLockProfile(lp *LockProfile, cd *carddb.CardRecord) {
	if lp == nil || cd == nil {
		return
	}
	if cd.RoleMask.Has(carddb.RoleLocksExtraDeck) {
		lp.LocksExtraDeck = true
	}
	low := strings.ToLower(cd.Desc)
	if !strings.Contains(low, "cannot special summon") {
		return
	}
	// Check for explicit Attribute lock ("cannot Special Summon monsters, except DARK monsters").
	attrMap := []struct {
		tok  string
		attr uint32
	}{
		{"except earth", protocol.AttributeEarth},
		{"except water", protocol.AttributeWater},
		{"except fire", protocol.AttributeFire},
		{"except wind", protocol.AttributeWind},
		{"except light", protocol.AttributeLight},
		{"except dark", protocol.AttributeDark},
	}
	for _, a := range attrMap {
		if strings.Contains(low, a.tok) {
			lp.AllowedAttrs |= a.attr
		}
	}
	// Check for explicit Race lock ("except Cyberse monsters").
	for _, r := range raceLookupTable {
		if strings.Contains(low, "except "+strings.ToLower(r.name)) {
			lp.AllowedRaces |= r.bit
		}
	}
	// Check for strict archetype-only lock ("except \"...\" monsters").
	if strings.Contains(low, `except "`) && strings.Contains(low, `" monsters`) && lp.AllowedAttrs == 0 && lp.AllowedRaces == 0 {
		lp.LocksToArchetype = true
	}
}

func inferPackageName(mainCards, extraCards []*carddb.CardRecord, sc uint16) string {
	// Find the longest common word prefix across the first few cards in the setcode.
	var names []string
	for _, cd := range mainCards {
		if cd.Name != "" {
			names = append(names, cd.Name)
		}
		if len(names) >= 4 {
			break
		}
	}
	if len(names) == 0 && len(extraCards) > 0 {
		return extraCards[0].Name
	}
	if len(names) == 1 {
		return names[0]
	}
	firstWords := strings.Fields(names[0])
	common := 0
	for i := 0; i < len(firstWords); i++ {
		w := strings.ToLower(firstWords[i])
		allMatch := true
		for _, n := range names[1:] {
			ws := strings.Fields(n)
			if i >= len(ws) || strings.ToLower(ws[i]) != w {
				allMatch = false
				break
			}
		}
		if !allMatch {
			break
		}
		common++
	}
	if common > 0 {
		return strings.Join(firstWords[:common], " ")
	}
	return fmt.Sprintf("%s (0x%04x)", names[0], sc)
}

func lowestBitU32(v uint32) uint32 {
	return v & (^v + 1)
}

func firstSharedLevel(a, b []uint32) uint32 {
	for _, la := range a {
		for _, lb := range b {
			if la == lb {
				return la
			}
		}
	}
	return 0
}

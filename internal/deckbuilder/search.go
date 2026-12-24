package deckbuilder

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

// Link Marker bitmask constants matching YGOPro/EDOPro constant.lua.
const (
	LinkMarkerBottomLeft  uint32 = 0x001
	LinkMarkerBottom      uint32 = 0x002
	LinkMarkerBottomRight uint32 = 0x004
	LinkMarkerLeft        uint32 = 0x008
	LinkMarkerRight       uint32 = 0x020
	LinkMarkerTopLeft     uint32 = 0x040
	LinkMarkerTop         uint32 = 0x080
	LinkMarkerTopRight    uint32 = 0x100
)

// CardSearchQuery controls 100% offline card searching across English names, Japanese names
// (from local cards_ja.cdb), archetype setnames, English & Japanese card effect text, passcodes,
// and rich Yu-Gi-Oh attribute/stat/type filters.
type CardSearchQuery struct {
	Query           string
	Mode            string   // "all" (default), "name", "jp", "text", "code"
	Section         string   // "", "main", "extra"
	CardKind        string   // "", "monster", "main_monster", "spell", "trap", "extra" (alias: CardType)
	CardType        string   // legacy alias for CardKind
	CardSubtypes    []string // e.g. ["normal","effect","fusion","synchro","xyz","link","ritual","pendulum","tuner","quick_play","field","counter",...]
	Race            string   // Monster Type / Race (e.g. "Dragon", "Spellcaster", "Cyberse", "Illusion")
	Attribute       string   // "EARTH","WATER","FIRE","WIND","LIGHT","DARK","DIVINE"
	LevelMin        *int     // Level / Rank / Link Rating minimum
	LevelMax        *int     // Level / Rank / Link Rating maximum
	ScaleMin        *int     // Pendulum Scale minimum
	ScaleMax        *int     // Pendulum Scale maximum
	ATKMin          *int     // Monster ATK minimum
	ATKMax          *int     // Monster ATK maximum
	DEFMin          *int     // Monster DEF minimum (excludes Link monsters)
	DEFMax          *int     // Monster DEF maximum (excludes Link monsters)
	LinkMarkers     uint32   // Required Link Arrow bitmask
	LinkMarkerExact bool     // If true, require exact Link Arrow bitmask match
	Role            string   // optional carddb role name (e.g. "Starter", "HandTrap")
	Banlist         *Banlist
	OnlyLegal       bool
	Limit           int
}

// CardSearchResult represents one matched card returned to the deckbuilder UI/API.
type CardSearchResult struct {
	Code          uint32   `json:"code"`
	Name          string   `json:"name"`
	JapaneseName  string   `json:"japanese_name,omitempty"`
	Desc          string   `json:"desc"`
	JapaneseDesc  string   `json:"japanese_desc,omitempty"`
	Archetypes    []string `json:"archetypes,omitempty"`
	ArchetypesJA  []string `json:"archetypes_ja,omitempty"`
	Section       string   `json:"section"` // "Main" or "Extra"
	TypeLabel     string   `json:"type_label"`
	ATK           int      `json:"atk"`
	DEF           int      `json:"def"`
	Level         int      `json:"level"`
	PendulumScale int      `json:"pendulum_scale,omitempty"`
	IsPendulum    bool     `json:"is_pendulum,omitempty"`
	LinkMarkers   uint32   `json:"link_markers,omitempty"`
	LinkArrows    string   `json:"link_arrows,omitempty"`
	Attribute     string   `json:"attribute,omitempty"`
	Race          string   `json:"race,omitempty"`
	Roles         []string `json:"roles"`
	MaxCopies     int      `json:"max_copies"`
	Legal         bool     `json:"legal"`
	MatchReason   string   `json:"match_reason"`
	score         float64
}

// CardSearchResponse wraps offline search results and local Japanese DB metadata.
type CardSearchResponse struct {
	Query          string             `json:"query"`
	Mode           string             `json:"mode"`
	TotalMatches   int                `json:"total_matches"`
	Results        []CardSearchResult `json:"results"`
	OfflineJACount int                `json:"offline_ja_count"`
}

// SynergyCardRef describes one top synergistic card from local card_index.db.
type SynergyCardRef struct {
	Code         uint32  `json:"code"`
	Name         string  `json:"name"`
	JapaneseName string  `json:"japanese_name,omitempty"`
	Section      string  `json:"section"`
	Weight       float64 `json:"weight"`
}

// OfflineCardDetail holds complete 100% offline card metadata for the deckbuilder card inspector.
type OfflineCardDetail struct {
	Code          uint32            `json:"code"`
	Name          string            `json:"name"`
	JapaneseName  string            `json:"japanese_name,omitempty"`
	Desc          string            `json:"desc"`
	JapaneseDesc  string            `json:"japanese_desc,omitempty"`
	Section       string            `json:"section"`
	CardType      uint32            `json:"card_type"`
	TypeLabel     string            `json:"type_label"`
	ATK           int               `json:"atk"`
	DEF           int               `json:"def"`
	Level         int               `json:"level"`
	PendulumScale int               `json:"pendulum_scale,omitempty"`
	RScale        int               `json:"rscale,omitempty"`
	IsPendulum    bool              `json:"is_pendulum,omitempty"`
	LinkMarkers   uint32            `json:"link_markers,omitempty"`
	LinkArrows    string            `json:"link_arrows,omitempty"`
	Attribute     string            `json:"attribute,omitempty"`
	Race          string            `json:"race,omitempty"`
	Roles         []string          `json:"roles"`
	Archetypes    []string          `json:"archetypes,omitempty"`
	ArchetypesJA  []string          `json:"archetypes_ja,omitempty"`
	MaxCopies     int               `json:"max_copies"`
	FormatStatus  map[string]string `json:"format_status"`
	Synergies     []SynergyCardRef  `json:"synergies,omitempty"`
	HasLocalArt   bool              `json:"has_local_art"`
}

type indexedCard struct {
	cd         *carddb.CardRecord
	codeStr    string
	nameNorm   string
	jaName     string
	jaNameNorm string
	descNorm   string
	jaDesc     string
	jaDescNorm string
	archEN     []string
	archJA     []string
	archENNorm []string
	archJANorm []string
	hasJA      bool
}

// SearchIndex stores a pre-normalized flat slice of searchable cards built once from CardLookup
// and OfflineLocaleData so queries perform zero per-card NormalizeSearchText calls or map scans.
type SearchIndex struct {
	cards          []indexedCard
	altArtByCode   map[uint32]indexedCard
	offlineJACount int
	hasLocale      bool
}

// NewSearchIndex precomputes normalized English/Japanese names, card texts, archetype labels,
// and passcode strings once, skipping tokens and separating base-aliased alt arts.
func NewSearchIndex(lookup *search.CardLookup, locale *OfflineLocaleData) *SearchIndex {
	idx := &SearchIndex{
		offlineJACount: locale.JACount(),
		hasLocale:      locale != nil,
	}
	if lookup == nil || len(lookup.Cards) == 0 {
		return idx
	}

	idx.cards = make([]indexedCard, 0, len(lookup.Cards))
	idx.altArtByCode = make(map[uint32]indexedCard)

	buildEntry := func(code uint32, cd *carddb.CardRecord) indexedCard {
		ja, hasJA := locale.GetJA(code)
		archEN, archJA := locale.CardArchetypes(cd)
		var archENNorm, archJANorm []string
		if len(archEN) > 0 {
			archENNorm = make([]string, len(archEN))
			for i, a := range archEN {
				archENNorm[i] = NormalizeSearchText(a)
			}
		}
		if len(archJA) > 0 {
			archJANorm = make([]string, len(archJA))
			for i, a := range archJA {
				archJANorm[i] = NormalizeSearchText(a)
			}
		}
		ic := indexedCard{
			cd:         cd,
			codeStr:    strconv.FormatUint(uint64(cd.ID), 10),
			nameNorm:   NormalizeSearchText(cd.Name),
			descNorm:   NormalizeSearchText(cd.Desc),
			archEN:     archEN,
			archJA:     archJA,
			archENNorm: archENNorm,
			archJANorm: archJANorm,
			hasJA:      hasJA,
		}
		if hasJA {
			ic.jaName = ja.Name
			ic.jaDesc = ja.Desc
			if ja.Name != "" {
				ic.jaNameNorm = NormalizeSearchText(ja.Name)
			}
			if ja.Desc != "" {
				ic.jaDescNorm = NormalizeSearchText(ja.Desc)
			}
		}
		return ic
	}

	for code, cd := range lookup.Cards {
		if cd == nil || (cd.Type&protocol.TypeToken) != 0 {
			continue
		}
		ic := buildEntry(code, cd)
		if cd.Alias != 0 {
			if _, hasBase := lookup.Cards[cd.Alias]; hasBase {
				idx.altArtByCode[code] = ic
				continue
			}
		}
		idx.cards = append(idx.cards, ic)
	}

	sort.Slice(idx.cards, func(i, j int) bool {
		return idx.cards[i].cd.ID < idx.cards[j].cd.ID
	})
	return idx
}

// SearchCards performs 100% offline card search over lookup + locale (cards_ja.cdb + strings*.conf).
// For repeated queries (e.g. GUI/API), build a SearchIndex once with NewSearchIndex and call SearchCardsIndexed.
func SearchCards(
	lookup *search.CardLookup,
	locale *OfflineLocaleData,
	q CardSearchQuery,
) CardSearchResponse {
	return SearchCardsIndexed(NewSearchIndex(lookup, locale), q)
}

// SearchCardsIndexed executes a 100% offline card search against a pre-normalized SearchIndex
// without per-card text normalization or map iteration.
func SearchCardsIndexed(idx *SearchIndex, q CardSearchQuery) CardSearchResponse {
	mode := strings.ToLower(strings.TrimSpace(q.Mode))
	if mode == "" {
		mode = "all"
	}
	if q.Limit <= 0 {
		q.Limit = 50
	}
	if q.Limit > 150 {
		q.Limit = 150
	}
	rawQuery := strings.TrimSpace(q.Query)
	resp := CardSearchResponse{
		Query: rawQuery,
		Mode:  mode,
	}
	if idx == nil {
		return resp
	}
	resp.OfflineJACount = idx.offlineJACount
	if len(idx.cards) == 0 && len(idx.altArtByCode) == 0 {
		return resp
	}

	sectionFilter := strings.ToLower(strings.TrimSpace(q.Section))
	kindFilter := strings.ToLower(strings.TrimSpace(q.CardKind))
	if kindFilter == "" {
		kindFilter = strings.ToLower(strings.TrimSpace(q.CardType))
	}
	attrFilter := parseAttributeFilter(q.Attribute)
	raceFilter := parseRaceFilter(q.Race)
	roleFilter := parseRoleFilter(q.Role)
	bl := q.Banlist
	if bl == nil {
		bl = UnlimitedBanlist()
	}

	normQuery := NormalizeSearchText(rawQuery)
	tokens := strings.Fields(normQuery)

	var numericCode uint32
	if v, err := strconv.ParseUint(rawQuery, 10, 32); err == nil && v > 0 {
		numericCode = uint32(v)
	}

	matchesFilters := func(cd *carddb.CardRecord) (int, bool) {
		if cd == nil || (cd.Type&protocol.TypeToken) != 0 {
			return 0, false
		}
		maxC := bl.MaxCopies(cd)
		if q.OnlyLegal && maxC == 0 {
			return 0, false
		}
		extra := isExtraCard(cd)
		isMon := (cd.Type & protocol.TypeMonster) != 0
		isLink := (cd.Type & protocol.TypeLink) != 0
		isPend := (cd.Type & protocol.TypePendulum) != 0

		if sectionFilter == "main" && extra {
			return 0, false
		}
		if sectionFilter == "extra" && !extra {
			return 0, false
		}
		switch kindFilter {
		case "monster":
			if !isMon {
				return 0, false
			}
		case "main_monster":
			if !isMon || extra {
				return 0, false
			}
		case "extra":
			if !extra {
				return 0, false
			}
		case "spell":
			if (cd.Type & protocol.TypeSpell) == 0 {
				return 0, false
			}
		case "trap":
			if (cd.Type & protocol.TypeTrap) == 0 {
				return 0, false
			}
		}
		for _, sub := range q.CardSubtypes {
			if !matchesCardSubtype(cd, sub) {
				return 0, false
			}
		}
		if attrFilter != 0 && cd.Attribute != attrFilter {
			return 0, false
		}
		if raceFilter != 0 && (cd.Race&raceFilter) == 0 {
			return 0, false
		}
		if q.LevelMin != nil || q.LevelMax != nil {
			if !isMon {
				return 0, false
			}
			lv := int(cd.Level & 0xff)
			if q.LevelMin != nil && lv < *q.LevelMin {
				return 0, false
			}
			if q.LevelMax != nil && lv > *q.LevelMax {
				return 0, false
			}
		}
		if q.ScaleMin != nil || q.ScaleMax != nil {
			if !isPend {
				return 0, false
			}
			sc := int(cd.LScale)
			if q.ScaleMin != nil && sc < *q.ScaleMin {
				return 0, false
			}
			if q.ScaleMax != nil && sc > *q.ScaleMax {
				return 0, false
			}
		}
		if q.ATKMin != nil || q.ATKMax != nil {
			if !isMon || cd.ATK < 0 {
				return 0, false
			}
			if q.ATKMin != nil && int(cd.ATK) < *q.ATKMin {
				return 0, false
			}
			if q.ATKMax != nil && int(cd.ATK) > *q.ATKMax {
				return 0, false
			}
		}
		if q.DEFMin != nil || q.DEFMax != nil {
			if !isMon || isLink || cd.DEF < 0 {
				return 0, false
			}
			if q.DEFMin != nil && int(cd.DEF) < *q.DEFMin {
				return 0, false
			}
			if q.DEFMax != nil && int(cd.DEF) > *q.DEFMax {
				return 0, false
			}
		}
		if q.LinkMarkers != 0 {
			if !isLink {
				return 0, false
			}
			if q.LinkMarkerExact {
				if cd.LinkMarker != q.LinkMarkers {
					return 0, false
				}
			} else if (cd.LinkMarker & q.LinkMarkers) != q.LinkMarkers {
				return 0, false
			}
		}
		if roleFilter != 0 && !cd.RoleMask.Has(roleFilter) {
			return 0, false
		}
		return maxC, true
	}

	buildResult := func(ic *indexedCard, maxC int, reason string, sc float64) CardSearchResult {
		cd := ic.cd
		sec := "Main"
		if isExtraCard(cd) {
			sec = "Extra"
		}
		r := CardSearchResult{
			Code:         cd.ID,
			Name:         cd.Name,
			Desc:         cd.Desc,
			Archetypes:   ic.archEN,
			ArchetypesJA: ic.archJA,
			Section:      sec,
			TypeLabel:    FormatCardTypeLabel(cd),
			ATK:          int(cd.ATK),
			DEF:          int(cd.DEF),
			Level:        int(cd.Level & 0xff),
			IsPendulum:   (cd.Type & protocol.TypePendulum) != 0,
			Attribute:    FormatAttribute(cd.Attribute),
			Race:         FormatRace(cd.Race),
			Roles:        cd.RoleMask.Names(),
			MaxCopies:    maxC,
			Legal:        maxC > 0,
			MatchReason:  reason,
			score:        sc,
		}
		if r.IsPendulum {
			r.PendulumScale = int(cd.LScale)
		}
		if (cd.Type & protocol.TypeLink) != 0 {
			r.LinkMarkers = cd.LinkMarker
			r.LinkArrows = FormatLinkArrows(cd.LinkMarker)
		}
		if ic.hasJA {
			r.JapaneseName = ic.jaName
			r.JapaneseDesc = ic.jaDesc
		}
		return r
	}

	scoreCard := func(ic *indexedCard) (float64, string, bool) {
		cd := ic.cd
		if rawQuery == "" {
			sc := cd.Scores[carddb.IdxStarter]*3.0 + cd.Scores[carddb.IdxHandTrap]*2.8 +
				cd.Scores[carddb.IdxExtender]*2.0 + cd.Scores[carddb.IdxBoardBreaker]*1.8 +
				cd.Scores[carddb.IdxOmniNegate]*2.2 + float64(cd.ATK)/5000.0
			return sc, "browse", true
		}

		bestScore := 0.0
		bestReason := ""
		consider := func(sc float64, reason string) {
			if sc > bestScore {
				bestScore = sc
				bestReason = reason
			}
		}

		// 1. Passcode match
		if numericCode > 0 && (mode == "all" || mode == "code" || mode == "name") {
			if cd.ID == numericCode {
				consider(200.0, "passcode")
			} else if strings.HasPrefix(ic.codeStr, rawQuery) {
				consider(110.0, "passcode")
			}
		}

		// 2. English name match
		if mode == "all" || mode == "name" {
			if ic.nameNorm == normQuery {
				consider(180.0, "name")
			} else if strings.HasPrefix(ic.nameNorm, normQuery) {
				consider(145.0, "name")
			} else if strings.Contains(ic.nameNorm, normQuery) {
				consider(120.0, "name")
			} else if len(tokens) > 1 && containsAllTokens(ic.nameNorm, tokens) {
				consider(105.0, "name")
			}
		}

		// 3. Japanese name match (offline cards_ja.cdb)
		if ic.hasJA && ic.jaName != "" && (mode == "all" || mode == "name" || mode == "jp") {
			if ic.jaNameNorm == normQuery {
				consider(185.0, "japanese_name")
			} else if strings.HasPrefix(ic.jaNameNorm, normQuery) {
				consider(155.0, "japanese_name")
			} else if strings.Contains(ic.jaNameNorm, normQuery) {
				consider(135.0, "japanese_name")
			} else if len(tokens) > 1 && containsAllTokens(ic.jaNameNorm, tokens) {
				consider(118.0, "japanese_name")
			}
		}

		// 4. Offline archetype / setname match (EN & JA)
		if idx.hasLocale && (mode == "all" || mode == "name" || mode == "jp") {
			if mode != "jp" {
				for _, an := range ic.archENNorm {
					if an == normQuery {
						consider(115.0, "archetype")
					} else if strings.Contains(an, normQuery) {
						consider(98.0, "archetype")
					}
				}
			}
			for _, an := range ic.archJANorm {
				if an == normQuery {
					consider(125.0, "japanese_archetype")
				} else if strings.Contains(an, normQuery) {
					consider(105.0, "japanese_archetype")
				}
			}
		}

		// 5. Card text / effect description match (English Desc + offline Japanese Desc)
		if mode == "all" || mode == "text" {
			if ic.descNorm != "" {
				if strings.Contains(ic.descNorm, normQuery) {
					consider(85.0, "card_text")
				} else if len(tokens) > 1 && containsAllTokens(ic.descNorm, tokens) {
					consider(68.0, "card_text")
				}
			}
			if ic.hasJA && ic.jaDescNorm != "" {
				if strings.Contains(ic.jaDescNorm, normQuery) {
					consider(90.0, "japanese_text")
				} else if len(tokens) > 1 && containsAllTokens(ic.jaDescNorm, tokens) {
					consider(72.0, "japanese_text")
				}
			}
		}

		if bestScore <= 0 {
			return 0, "", false
		}
		if cd.Alias == 0 {
			bestScore += 2.0
		}
		bestScore += cd.Scores[carddb.IdxStarter]*1.2 + cd.Scores[carddb.IdxHandTrap]*1.0 + cd.Scores[carddb.IdxExtender]*0.8
		return bestScore, bestReason, true
	}

	type searchCand struct {
		ic     *indexedCard
		maxC   int
		reason string
		score  float64
	}
	cands := make([]searchCand, 0, q.Limit*2)
	for i := range idx.cards {
		ic := &idx.cards[i]
		maxC, ok := matchesFilters(ic.cd)
		if !ok {
			continue
		}
		sc, reason, hit := scoreCard(ic)
		if !hit {
			continue
		}
		cands = append(cands, searchCand{ic: ic, maxC: maxC, reason: reason, score: sc})
	}

	// Preserve exact passcode lookup for base-aliased alt-art cards.
	if numericCode > 0 {
		if ic, ok := idx.altArtByCode[numericCode]; ok {
			if maxC, fok := matchesFilters(ic.cd); fok {
				if sc, reason, hit := scoreCard(&ic); hit {
					icCopy := ic
					cands = append(cands, searchCand{ic: &icCopy, maxC: maxC, reason: reason, score: sc})
				}
			}
		}
	}

	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		if cands[i].ic.cd.Name != cands[j].ic.cd.Name {
			return cands[i].ic.cd.Name < cands[j].ic.cd.Name
		}
		return cands[i].ic.cd.ID < cands[j].ic.cd.ID
	})

	resp.TotalMatches = len(cands)
	if len(cands) > q.Limit {
		cands = cands[:q.Limit]
	}
	results := make([]CardSearchResult, len(cands))
	for i, c := range cands {
		results[i] = buildResult(c.ic, c.maxC, c.reason, c.score)
	}
	resp.Results = results
	return resp
}

// BuildOfflineCardDetail assembles complete card details 100% offline from local lookup,
// cards_ja.cdb, strings*.conf, banlists, and synergy edges.
func BuildOfflineCardDetail(
	code uint32,
	lookup *search.CardLookup,
	locale *OfflineLocaleData,
	banlists *BanlistCatalog,
	activeFmt string,
	hasLocalArt bool,
) (*OfflineCardDetail, error) {
	if lookup == nil {
		return nil, fmt.Errorf("card index unavailable")
	}
	cd := lookup.Get(code)
	if cd == nil {
		return nil, fmt.Errorf("card %d not found in local index", code)
	}
	sec := "Main"
	if isExtraCard(cd) {
		sec = "Extra"
	}
	archEN, archJA := locale.CardArchetypes(cd)
	ja, hasJA := locale.GetJA(code)

	statusMap := make(map[string]string, 3)
	maxC := 3
	formatLimitLabel := func(bl *Banlist) string {
		if bl == nil {
			return "Unlimited (3)"
		}
		if !bl.IsFormatLegal(cd) {
			return "Unreleased"
		}
		switch bl.MaxCopies(cd) {
		case 0:
			return "Forbidden (0)"
		case 1:
			return "Limited (1)"
		case 2:
			return "Semi-Limited (2)"
		default:
			return "Unlimited (3)"
		}
	}
	if banlists != nil {
		statusMap["tcg"] = formatLimitLabel(banlists.Get(FormatTCG))
		statusMap["ocg"] = formatLimitLabel(banlists.Get(FormatOCG))
		statusMap["md"] = formatLimitLabel(banlists.Get(FormatMD))
		maxC = banlists.Get(activeFmt).MaxCopies(cd)
	}

	// Collect top 12 synergistic cards from local card_index.db.
	var syns []SynergyCardRef
	for dst, w := range lookup.SynergyAdj[code] {
		if dst == code {
			continue
		}
		dcd := lookup.Get(dst)
		if dcd == nil || (dcd.Alias != 0 && lookup.Get(dcd.Alias) != nil) {
			continue
		}
		dSec := "Main"
		if isExtraCard(dcd) {
			dSec = "Extra"
		}
		dJA, _ := locale.GetJA(dst)
		syns = append(syns, SynergyCardRef{
			Code:         dst,
			Name:         dcd.Name,
			JapaneseName: dJA.Name,
			Section:      dSec,
			Weight:       w,
		})
	}
	sort.Slice(syns, func(i, j int) bool {
		if syns[i].Weight != syns[j].Weight {
			return syns[i].Weight > syns[j].Weight
		}
		return syns[i].Name < syns[j].Name
	})
	if len(syns) > 12 {
		syns = syns[:12]
	}

	det := &OfflineCardDetail{
		Code:         cd.ID,
		Name:         cd.Name,
		Desc:         cd.Desc,
		Section:      sec,
		CardType:     cd.Type,
		TypeLabel:    FormatCardTypeLabel(cd),
		ATK:          int(cd.ATK),
		DEF:          int(cd.DEF),
		Level:        int(cd.Level & 0xff),
		IsPendulum:   (cd.Type & protocol.TypePendulum) != 0,
		Attribute:    FormatAttribute(cd.Attribute),
		Race:         FormatRace(cd.Race),
		Roles:        cd.RoleMask.Names(),
		Archetypes:   archEN,
		ArchetypesJA: archJA,
		MaxCopies:    maxC,
		FormatStatus: statusMap,
		Synergies:    syns,
		HasLocalArt:  hasLocalArt,
	}
	if det.IsPendulum {
		det.PendulumScale = int(cd.LScale)
		det.RScale = int(cd.RScale)
	}
	if (cd.Type & protocol.TypeLink) != 0 {
		det.LinkMarkers = cd.LinkMarker
		det.LinkArrows = FormatLinkArrows(cd.LinkMarker)
	}
	if hasJA {
		det.JapaneseName = ja.Name
		det.JapaneseDesc = ja.Desc
	}
	return det, nil
}

func containsAllTokens(haystack string, tokens []string) bool {
	for _, tok := range tokens {
		if tok != "" && !strings.Contains(haystack, tok) {
			return false
		}
	}
	return len(tokens) > 0
}

func parseRoleFilter(name string) carddb.RoleMask {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return 0
	}
	for _, r := range carddb.AllRoles {
		if strings.ToLower(r.Name) == low {
			return r.Mask
		}
	}
	return 0
}

func parseAttributeFilter(attr string) uint32 {
	switch strings.ToUpper(strings.TrimSpace(attr)) {
	case "EARTH":
		return protocol.AttributeEarth
	case "WATER":
		return protocol.AttributeWater
	case "FIRE":
		return protocol.AttributeFire
	case "WIND":
		return protocol.AttributeWind
	case "LIGHT":
		return protocol.AttributeLight
	case "DARK":
		return protocol.AttributeDark
	case "DIVINE":
		return protocol.AttributeDivine
	default:
		return 0
	}
}

var raceLookupTable = []struct {
	bit  uint64
	name string
}{
	{0x1, "Warrior"},
	{0x2, "Spellcaster"},
	{0x4, "Fairy"},
	{0x8, "Fiend"},
	{0x10, "Zombie"},
	{0x20, "Machine"},
	{0x40, "Aqua"},
	{0x80, "Pyro"},
	{0x100, "Rock"},
	{0x200, "Winged Beast"},
	{0x400, "Plant"},
	{0x800, "Insect"},
	{0x1000, "Thunder"},
	{0x2000, "Dragon"},
	{0x4000, "Beast"},
	{0x8000, "Beast-Warrior"},
	{0x10000, "Dinosaur"},
	{0x20000, "Fish"},
	{0x40000, "Sea Serpent"},
	{0x80000, "Reptile"},
	{0x100000, "Psychic"},
	{0x200000, "Divine-Beast"},
	{0x400000, "Creator God"},
	{0x800000, "Wyrm"},
	{0x1000000, "Cyberse"},
	{0x2000000, "Illusion"},
}

func parseRaceFilter(race string) uint64 {
	norm := strings.ToLower(strings.TrimSpace(race))
	if norm == "" {
		return 0
	}
	norm = strings.NewReplacer("-", "", " ", "", "_", "").Replace(norm)
	for _, r := range raceLookupTable {
		rn := strings.NewReplacer("-", "", " ", "", "_", "").Replace(strings.ToLower(r.name))
		if rn == norm {
			return r.bit
		}
	}
	return 0
}

func matchesCardSubtype(cd *carddb.CardRecord, sub string) bool {
	s := strings.ToLower(strings.TrimSpace(sub))
	if s == "" {
		return true
	}
	s = strings.NewReplacer("-", "_", " ", "_").Replace(s)
	t := cd.Type
	isSpell := (t & protocol.TypeSpell) != 0
	isTrap := (t & protocol.TypeTrap) != 0
	isMon := (t & protocol.TypeMonster) != 0

	switch s {
	case "normal":
		if isMon {
			return (t & protocol.TypeNormal) != 0
		}
		if isSpell {
			return (t & (protocol.TypeQuickPlay | protocol.TypeContinuous | protocol.TypeField | protocol.TypeEquip | protocol.TypeRitual)) == 0
		}
		if isTrap {
			return (t & (protocol.TypeContinuous | protocol.TypeCounter)) == 0
		}
		return false
	case "normal_monster":
		return isMon && (t&protocol.TypeNormal) != 0
	case "effect":
		return isMon && (t&protocol.TypeEffect) != 0
	case "fusion":
		return isMon && (t&protocol.TypeFusion) != 0
	case "synchro":
		return isMon && (t&protocol.TypeSynchro) != 0
	case "xyz":
		return isMon && (t&protocol.TypeXyz) != 0
	case "link":
		return isMon && (t&protocol.TypeLink) != 0
	case "ritual":
		return (t & protocol.TypeRitual) != 0
	case "ritual_monster":
		return isMon && (t&protocol.TypeRitual) != 0
	case "pendulum":
		return isMon && (t&protocol.TypePendulum) != 0
	case "tuner":
		return isMon && (t&protocol.TypeTuner) != 0
	case "flip":
		return isMon && (t&protocol.TypeFlip) != 0
	case "spirit":
		return isMon && (t&protocol.TypeSpirit) != 0
	case "union":
		return isMon && (t&protocol.TypeUnion) != 0
	case "gemini":
		return isMon && (t&protocol.TypeGemini) != 0
	case "toon":
		return isMon && (t&protocol.TypeToon) != 0
	case "special_summon", "spsummon":
		return isMon && (t&protocol.TypeSpSummon) != 0
	case "normal_spell":
		return isSpell && (t&(protocol.TypeQuickPlay|protocol.TypeContinuous|protocol.TypeField|protocol.TypeEquip|protocol.TypeRitual)) == 0
	case "quick_play", "quickplay":
		return isSpell && (t&protocol.TypeQuickPlay) != 0
	case "continuous_spell":
		return isSpell && (t&protocol.TypeContinuous) != 0
	case "field", "field_spell":
		return isSpell && (t&protocol.TypeField) != 0
	case "equip", "equip_spell":
		return isSpell && (t&protocol.TypeEquip) != 0
	case "ritual_spell":
		return isSpell && (t&protocol.TypeRitual) != 0
	case "normal_trap":
		return isTrap && (t&(protocol.TypeContinuous|protocol.TypeCounter)) == 0
	case "continuous_trap":
		return isTrap && (t&protocol.TypeContinuous) != 0
	case "counter", "counter_trap":
		return isTrap && (t&protocol.TypeCounter) != 0
	case "continuous":
		return (t & protocol.TypeContinuous) != 0
	default:
		return false
	}
}

// FormatLinkArrows converts an OCGCore LinkMarker bitmask into readable directional arrows.
func FormatLinkArrows(mask uint32) string {
	if mask == 0 {
		return ""
	}
	order := []struct {
		bit uint32
		sym string
	}{
		{LinkMarkerTopLeft, "↖"},
		{LinkMarkerTop, "↑"},
		{LinkMarkerTopRight, "↗"},
		{LinkMarkerLeft, "←"},
		{LinkMarkerRight, "→"},
		{LinkMarkerBottomLeft, "↙"},
		{LinkMarkerBottom, "↓"},
		{LinkMarkerBottomRight, "↘"},
	}
	var out []string
	for _, o := range order {
		if (mask & o.bit) != 0 {
			out = append(out, o.sym)
		}
	}
	return strings.Join(out, "")
}

// FormatCardTypeLabel builds a concise human-readable card type string (e.g. "Link-2 Monster", "Quick-Play Spell").
func FormatCardTypeLabel(cd *carddb.CardRecord) string {
	if cd == nil {
		return "Unknown"
	}
	t := cd.Type
	switch {
	case (t & protocol.TypeSpell) != 0:
		switch {
		case (t & protocol.TypeQuickPlay) != 0:
			return "Quick-Play Spell"
		case (t & protocol.TypeContinuous) != 0:
			return "Continuous Spell"
		case (t & protocol.TypeField) != 0:
			return "Field Spell"
		case (t & protocol.TypeEquip) != 0:
			return "Equip Spell"
		case (t & protocol.TypeRitual) != 0:
			return "Ritual Spell"
		default:
			return "Normal Spell"
		}
	case (t & protocol.TypeTrap) != 0:
		switch {
		case (t & protocol.TypeCounter) != 0:
			return "Counter Trap"
		case (t & protocol.TypeContinuous) != 0:
			return "Continuous Trap"
		default:
			return "Normal Trap"
		}
	case (t & protocol.TypeMonster) != 0:
		lv := int(cd.Level & 0xff)
		var parts []string
		switch {
		case (t & protocol.TypeLink) != 0:
			parts = append(parts, fmt.Sprintf("Link-%d", lv))
		case (t & protocol.TypeXyz) != 0:
			parts = append(parts, fmt.Sprintf("Rank %d Xyz", lv))
		case (t & protocol.TypeSynchro) != 0:
			parts = append(parts, fmt.Sprintf("Lv%d Synchro", lv))
		case (t & protocol.TypeFusion) != 0:
			parts = append(parts, fmt.Sprintf("Lv%d Fusion", lv))
		case (t & protocol.TypeRitual) != 0:
			parts = append(parts, fmt.Sprintf("Lv%d Ritual", lv))
		default:
			if lv > 0 {
				parts = append(parts, fmt.Sprintf("Lv%d", lv))
			}
		}
		if (t & protocol.TypePendulum) != 0 {
			parts = append(parts, "Pendulum")
		}
		if (t & protocol.TypeTuner) != 0 {
			parts = append(parts, "Tuner")
		}
		if (t & protocol.TypeNormal) != 0 {
			parts = append(parts, "Normal")
		} else if (t & protocol.TypeEffect) != 0 {
			parts = append(parts, "Effect")
		}
		return strings.Join(parts, " ") + " Monster"
	default:
		return "Card"
	}
}

// FormatAttribute returns the display name of an OCGCore attribute bitmask.
func FormatAttribute(attr uint32) string {
	switch attr {
	case protocol.AttributeEarth:
		return "EARTH"
	case protocol.AttributeWater:
		return "WATER"
	case protocol.AttributeFire:
		return "FIRE"
	case protocol.AttributeWind:
		return "WIND"
	case protocol.AttributeLight:
		return "LIGHT"
	case protocol.AttributeDark:
		return "DARK"
	case protocol.AttributeDivine:
		return "DIVINE"
	default:
		return ""
	}
}

// FormatRace returns the display name of an OCGCore monster race bitmask.
func FormatRace(race uint64) string {
	for _, n := range raceLookupTable {
		if (race & n.bit) != 0 {
			return n.name
		}
	}
	return ""
}

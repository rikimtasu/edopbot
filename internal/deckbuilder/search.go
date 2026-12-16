package deckbuilder

import (
	"context"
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

// CardSearchQuery controls card searching across English names, Japanese names (Kanji/Kana/Romaji),
// card effect text, passcodes, and rich Yu-Gi-Oh attribute/stat/type filters.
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
	UseYugipedia    bool // query live Yugipedia API when local cache has sparse/zero matches (e.g. JP queries)
}

// CardSearchResult represents one matched card returned to the deckbuilder UI/API.
type CardSearchResult struct {
	Code          uint32   `json:"code"`
	Name          string   `json:"name"`
	JapaneseName  string   `json:"japanese_name,omitempty"`
	JapaneseKana  string   `json:"japanese_kana,omitempty"`
	RomajiName    string   `json:"romaji_name,omitempty"`
	Desc          string   `json:"desc"`
	JapaneseLore  string   `json:"japanese_lore,omitempty"`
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
	YugipediaURL  string   `json:"yugipedia_url,omitempty"`
	score         float64
}

// CardSearchResponse wraps search results and metadata about local vs Yugipedia hits.
type CardSearchResponse struct {
	Query            string             `json:"query"`
	Mode             string             `json:"mode"`
	TotalMatches     int                `json:"total_matches"`
	Results          []CardSearchResult `json:"results"`
	YugipediaQueried bool               `json:"yugipedia_queried"`
	YugipediaAdded   int                `json:"yugipedia_added,omitempty"`
	YugipediaError   string             `json:"yugipedia_error,omitempty"`
	CachedJPCount    int                `json:"cached_jp_count"`
}

// SearchCards searches lookup + ypCache by English name, Japanese name (Kanji/Kana/Romaji),
// card text (English & cached Japanese lore), or passcode, with optional live Yugipedia API fallback.
func SearchCards(
	ctx context.Context,
	lookup *search.CardLookup,
	ypCache *YugipediaCache,
	ypClient *YugipediaClient,
	q CardSearchQuery,
) CardSearchResponse {
	mode := strings.ToLower(strings.TrimSpace(q.Mode))
	if mode == "" {
		mode = "all"
	}
	if q.Limit <= 0 {
		q.Limit = 40
	}
	if q.Limit > 100 {
		q.Limit = 100
	}
	rawQuery := strings.TrimSpace(q.Query)
	resp := CardSearchResponse{
		Query:         rawQuery,
		Mode:          mode,
		CachedJPCount: ypCache.Len(),
	}
	if lookup == nil {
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
	isJPQuery := ContainsJapanese(rawQuery)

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

	buildResult := func(cd *carddb.CardRecord, yp *YugipediaCardInfo, maxC int, reason string, sc float64) CardSearchResult {
		sec := "Main"
		if isExtraCard(cd) {
			sec = "Extra"
		}
		r := CardSearchResult{
			Code:        cd.ID,
			Name:        cd.Name,
			Desc:        cd.Desc,
			Section:     sec,
			TypeLabel:   FormatCardTypeLabel(cd),
			ATK:         int(cd.ATK),
			DEF:         int(cd.DEF),
			Level:       int(cd.Level & 0xff),
			IsPendulum:  (cd.Type & protocol.TypePendulum) != 0,
			Attribute:   FormatAttribute(cd.Attribute),
			Race:        FormatRace(cd.Race),
			Roles:       cd.RoleMask.Names(),
			MaxCopies:   maxC,
			Legal:       maxC > 0,
			MatchReason: reason,
			score:       sc,
		}
		if r.IsPendulum {
			r.PendulumScale = int(cd.LScale)
		}
		if (cd.Type & protocol.TypeLink) != 0 {
			r.LinkMarkers = cd.LinkMarker
			r.LinkArrows = FormatLinkArrows(cd.LinkMarker)
		}
		if yp != nil {
			r.JapaneseName = yp.JapaneseName
			r.JapaneseKana = yp.JapaneseKana
			r.RomajiName = yp.RomajiName
			r.JapaneseLore = yp.JapaneseLore
			r.YugipediaURL = yp.URL
		}
		return r
	}

	// Score one card locally against query + cached Yugipedia metadata.
	scoreCard := func(cd *carddb.CardRecord, yp *YugipediaCardInfo) (float64, string, bool) {
		if rawQuery == "" {
			// Empty query with filters returns high-utility cards first.
			sc := cd.Scores[carddb.IdxStarter]*3.0 + cd.Scores[carddb.IdxHandTrap]*2.8 +
				cd.Scores[carddb.IdxExtender]*2.0 + cd.Scores[carddb.IdxBoardBreaker]*1.8 +
				cd.Scores[carddb.IdxOmniNegate]*2.2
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
			} else if strings.HasPrefix(strconv.FormatUint(uint64(cd.ID), 10), rawQuery) {
				consider(110.0, "passcode")
			}
		}

		// 2. English name match
		if mode == "all" || mode == "name" {
			nameNorm := NormalizeSearchText(cd.Name)
			if nameNorm == normQuery {
				consider(180.0, "name")
			} else if strings.HasPrefix(nameNorm, normQuery) {
				consider(145.0, "name")
			} else if strings.Contains(nameNorm, normQuery) {
				consider(120.0, "name")
			} else if len(tokens) > 1 && containsAllTokens(nameNorm, tokens) {
				consider(105.0, "name")
			}
		}

		// 3. Japanese name / Kana / Romaji match (from YugipediaCache)
		if yp != nil && (mode == "all" || mode == "name" || mode == "jp") {
			jpBaseNorm := NormalizeSearchText(yp.JapaneseName)
			jpKanaNorm := NormalizeSearchText(yp.JapaneseKana)
			romajiNorm := NormalizeSearchText(yp.RomajiName)

			if jpBaseNorm != "" {
				if jpBaseNorm == normQuery {
					consider(185.0, "japanese_name")
				} else if strings.HasPrefix(jpBaseNorm, normQuery) {
					consider(155.0, "japanese_name")
				} else if strings.Contains(jpBaseNorm, normQuery) {
					consider(135.0, "japanese_name")
				} else if len(tokens) > 1 && containsAllTokens(jpBaseNorm, tokens) {
					consider(118.0, "japanese_name")
				}
			}
			if jpKanaNorm != "" {
				if jpKanaNorm == normQuery {
					consider(175.0, "japanese_kana")
				} else if strings.HasPrefix(jpKanaNorm, normQuery) {
					consider(145.0, "japanese_kana")
				} else if strings.Contains(jpKanaNorm, normQuery) {
					consider(125.0, "japanese_kana")
				} else if len(tokens) > 1 && containsAllTokens(jpKanaNorm, tokens) {
					consider(110.0, "japanese_kana")
				}
			}
			if romajiNorm != "" {
				if romajiNorm == normQuery {
					consider(165.0, "romaji_name")
				} else if strings.HasPrefix(romajiNorm, normQuery) {
					consider(130.0, "romaji_name")
				} else if strings.Contains(romajiNorm, normQuery) {
					consider(112.0, "romaji_name")
				} else if len(tokens) > 1 && containsAllTokens(romajiNorm, tokens) {
					consider(102.0, "romaji_name")
				}
			}
		}

		// 4. Card text / effect description match (English Desc + cached Japanese lore)
		if mode == "all" || mode == "text" {
			descNorm := NormalizeSearchText(cd.Desc)
			if descNorm != "" {
				if strings.Contains(descNorm, normQuery) {
					consider(85.0, "card_text")
				} else if len(tokens) > 1 && containsAllTokens(descNorm, tokens) {
					consider(68.0, "card_text")
				}
			}
			if yp != nil && yp.JapaneseLore != "" {
				jpLoreNorm := NormalizeSearchText(yp.JapaneseLore)
				if strings.Contains(jpLoreNorm, normQuery) {
					consider(90.0, "japanese_text")
				} else if len(tokens) > 1 && containsAllTokens(jpLoreNorm, tokens) {
					consider(72.0, "japanese_text")
				}
			}
		}

		if bestScore <= 0 {
			return 0, "", false
		}
		// Tie-break slightly toward competitively useful / non-alt-art base cards.
		if cd.Alias == 0 {
			bestScore += 2.0
		}
		bestScore += cd.Scores[carddb.IdxStarter]*1.2 + cd.Scores[carddb.IdxHandTrap]*1.0 + cd.Scores[carddb.IdxExtender]*0.8
		return bestScore, bestReason, true
	}

	// Pass 1: fast local search over lookup + ypCache.
	byCode := make(map[uint32]CardSearchResult, q.Limit*2)
	scanLocal := func() {
		for code, cd := range lookup.Cards {
			maxC, ok := matchesFilters(cd)
			if !ok {
				continue
			}
			// Skip alt-art duplicates unless the user searched by exact passcode.
			if cd.Alias != 0 && numericCode != code {
				if _, hasBase := lookup.Cards[cd.Alias]; hasBase {
					continue
				}
			}
			yp := ypCache.Get(code)
			sc, reason, hit := scoreCard(cd, yp)
			if !hit {
				continue
			}
			byCode[code] = buildResult(cd, yp, maxC, reason, sc)
		}
	}
	scanLocal()

	// Pass 2: optional live Yugipedia API lookup when local matches are sparse/empty
	// (especially Japanese queries when the user hasn't synced the full offline JP cache yet).
	shouldQueryYP := q.UseYugipedia && ypClient != nil && rawQuery != "" && numericCode == 0 && (
		(isJPQuery && len(byCode) < 10) ||
		(mode == "jp" && len(byCode) < 10) ||
		(len(byCode) == 0 && len([]rune(rawQuery)) >= 2))

	if shouldQueryYP {
		resp.YugipediaQueried = true
		ypItems, err := ypClient.Search(ctx, rawQuery, mode, q.Limit)
		if err != nil {
			resp.YugipediaError = err.Error()
		} else if len(ypItems) > 0 {
			if ypCache != nil {
				ypCache.Upsert(ypItems...)
				_ = ypCache.Save()
				resp.CachedJPCount = ypCache.Len()
			}
			// Build a quick English-name map for fallback matching if passcode differs (e.g. alt-art).
			var nameMap map[string]uint32
			for _, item := range ypItems {
				cd := lookup.Get(item.Code)
				if cd == nil && item.EnglishName != "" {
					if nameMap == nil {
						nameMap = make(map[string]uint32, len(lookup.Cards))
						for code, c := range lookup.Cards {
							if c.Alias == 0 {
								nameMap[strings.ToLower(c.Name)] = code
							}
						}
					}
					if code, ok := nameMap[strings.ToLower(item.EnglishName)]; ok {
						cd = lookup.Get(code)
						if item.Code == 0 {
							item.Code = code
						}
					}
				}
				if cd == nil {
					continue
				}
				maxC, ok := matchesFilters(cd)
				if !ok {
					continue
				}
				ypCopy := item
				sc, reason, hit := scoreCard(cd, &ypCopy)
				if !hit {
					sc = 120.0
					if isJPQuery || mode == "jp" {
						reason = "japanese_name"
					} else if mode == "text" {
						reason = "yugipedia_text"
					} else {
						reason = "yugipedia"
					}
				}
				if prev, exists := byCode[cd.ID]; !exists || sc > prev.score {
					if !exists {
						resp.YugipediaAdded++
					}
					byCode[cd.ID] = buildResult(cd, &ypCopy, maxC, reason, sc)
				}
			}
		}
	}

	all := make([]CardSearchResult, 0, len(byCode))
	for _, r := range byCode {
		all = append(all, r)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score > all[j].score
		}
		if all[i].Name != all[j].Name {
			return all[i].Name < all[j].Name
		}
		return all[i].Code < all[j].Code
	})

	resp.TotalMatches = len(all)
	if len(all) > q.Limit {
		all = all[:q.Limit]
	}
	resp.Results = all
	return resp
}

// FetchOrGetYugipediaInfo returns detailed Yugipedia metadata for a card (by passcode or name),
// serving from ypCache when DetailFetched is true unless forceRefresh is requested.
func FetchOrGetYugipediaInfo(
	ctx context.Context,
	code uint32,
	name string,
	lookup *search.CardLookup,
	ypCache *YugipediaCache,
	ypClient *YugipediaClient,
	forceRefresh bool,
) (*YugipediaCardInfo, bool, error) {
	if code == 0 && name != "" && lookup != nil {
		low := strings.ToLower(strings.TrimSpace(name))
		for c, cd := range lookup.Cards {
			if strings.ToLower(cd.Name) == low && cd.Alias == 0 {
				code = c
				break
			}
		}
	}
	if !forceRefresh && code > 0 && ypCache != nil {
		if cached := ypCache.Get(code); cached != nil && cached.DetailFetched {
			return cached, true, nil
		}
	}
	if ypClient == nil {
		if cached := ypCache.Get(code); cached != nil {
			return cached, true, nil
		}
		return nil, false, fmt.Errorf("yugipedia client unavailable")
	}

	var (
		info *YugipediaCardInfo
		err  error
	)
	if code > 0 {
		info, err = ypClient.LookupByPasscode(ctx, code)
		if err != nil && name == "" && lookup != nil {
			if cd := lookup.Get(code); cd != nil {
				name = cd.Name
			}
		}
	}
	if (info == nil || err != nil) && strings.TrimSpace(name) != "" {
		info, err = ypClient.LookupByName(ctx, name)
	}
	if err != nil {
		if cached := ypCache.Get(code); cached != nil {
			return cached, true, nil
		}
		return nil, false, err
	}
	if info.Code == 0 && code > 0 {
		info.Code = code
	}
	if ypCache != nil && info.Code > 0 {
		ypCache.Upsert(*info)
		_ = ypCache.Save()
	}
	return info, false, nil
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
		return true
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

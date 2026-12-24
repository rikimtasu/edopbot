package deckbuilder

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

// EdgeKind classifies how two cards interact in the offline Card Interaction Graph.
type EdgeKind uint8

const (
	EdgeDirectName  EdgeKind = iota // ListedNames explicit card mention
	EdgeSetcode                     // ListedSeries / shared archetype setcode
	EdgeStatTutor                   // Searches / mills / SS-from-Deck by Attribute, Race, Level, or Tuner
	EdgeTriggerCost                 // A discards/banishes/destroys/mills -> B triggers on that event
	EdgeExtraBridge                 // Generic Extra Deck monster bridging bodies into a tutor/dump target
)

func (k EdgeKind) String() string {
	switch k {
	case EdgeDirectName:
		return "direct_name"
	case EdgeSetcode:
		return "setcode"
	case EdgeStatTutor:
		return "stat_tutor"
	case EdgeTriggerCost:
		return "trigger_cost"
	case EdgeExtraBridge:
		return "extra_bridge"
	default:
		return "unknown"
	}
}

// GraphEdge is a directed card-to-card synergy edge (Src enables/tutors/bridges into Dst).
type GraphEdge struct {
	Src    uint32   `json:"src"`
	Dst    uint32   `json:"dst"`
	Kind   EdgeKind `json:"kind"`
	Weight float32  `json:"weight"`
	Reason string   `json:"reason,omitempty"`
}

// CardInteractionGraph stores forward (Out) and reverse (In) synergy edges across legal cards.
type CardInteractionGraph struct {
	Out map[uint32][]GraphEdge
	In  map[uint32][]GraphEdge
}

// statTutorSpec captures a parsed search/dump/SS-from-Deck filter from card text/Lua.
type statTutorSpec struct {
	Attr      uint32
	Race      uint64
	MaxLevel  uint32
	ExactLv   uint32
	WantTuner bool
	Verb      string // "search", "ss_deck", "mill"
}

const (
	trigBitDiscard uint8 = 1 << iota
	trigBitBanish
	trigBitDestroy
	trigBitGY
)

var (
	reLevelOrLower = regexp.MustCompile(`level\s+(\d+)\s+or\s+lower`)
	reExactLevel   = regexp.MustCompile(`level\s+(\d+)\s+[a-z0-9\- ]*monster`)

	tutorAttrTokens = [...]struct {
		tok  string
		attr uint32
	}{
		{"earth ", protocol.AttributeEarth},
		{"water ", protocol.AttributeWater},
		{"fire ", protocol.AttributeFire},
		{"wind ", protocol.AttributeWind},
		{"light ", protocol.AttributeLight},
		{"dark ", protocol.AttributeDark},
	}

	raceTutorOnce   sync.Once
	raceTutorTokens []struct {
		monsterTok string
		tunerTok   string
		bit        uint64
	}
)

func getRaceTutorTokens() []struct {
	monsterTok string
	tunerTok   string
	bit        uint64
} {
	raceTutorOnce.Do(func() {
		raceTutorTokens = make([]struct {
			monsterTok string
			tunerTok   string
			bit        uint64
		}, len(raceLookupTable))
		for i, r := range raceLookupTable {
			rLow := strings.ToLower(r.name)
			raceTutorTokens[i].monsterTok = rLow + " monster"
			raceTutorTokens[i].tunerTok = rLow + " tuner"
			raceTutorTokens[i].bit = r.bit
		}
	})
	return raceTutorTokens
}

// BuildCardInteractionGraph constructs an offline directed synergy graph directly from
// CardLookup (cards.cdb + parsed Lua effects) without any neural network or external API.
func BuildCardInteractionGraph(lookup *search.CardLookup, bl *Banlist) *CardInteractionGraph {
	g := &CardInteractionGraph{
		Out: make(map[uint32][]GraphEdge),
		In:  make(map[uint32][]GraphEdge),
	}
	if lookup == nil || len(lookup.Cards) == 0 {
		return g
	}

	// 1. Collect legal, playable cards and index them by setcode and monster stat buckets.
	legal := make([]*carddb.CardRecord, 0, len(lookup.Cards))
	utilMap := make(map[uint32]float64, len(lookup.Cards))
	bySetcode := make(map[uint16][]*carddb.CardRecord)
	monsters := make([]*carddb.CardRecord, 0, len(lookup.Cards)/2)

	var (
		trigDiscard []*carddb.CardRecord
		trigBanish  []*carddb.CardRecord
		trigDestroy []*carddb.CardRecord
		trigGY      []*carddb.CardRecord
	)

	for _, cd := range lookup.Cards {
		if cd == nil || cd.ID == 0 {
			continue
		}
		if (cd.Type & protocol.TypeToken) != 0 {
			continue
		}
		if bl != nil && (!bl.IsFormatLegal(cd) || bl.MaxCopies(cd) <= 0) {
			continue
		}
		legal = append(legal, cd)
		utilMap[cd.ID] = cardUtilityScore(cd)
		for _, sc := range cd.Setcodes {
			if sc != 0 {
				bySetcode[sc] = append(bySetcode[sc], cd)
			}
		}
		if (cd.Type&protocol.TypeMonster) != 0 && !isExtraCard(cd) {
			monsters = append(monsters, cd)
		}
		tMask := detectTriggerPayoffBits(cd)
		if (tMask & trigBitDiscard) != 0 {
			trigDiscard = append(trigDiscard, cd)
		}
		if (tMask & trigBitBanish) != 0 {
			trigBanish = append(trigBanish, cd)
		}
		if (tMask & trigBitDestroy) != 0 {
			trigDestroy = append(trigDestroy, cd)
		}
		if (tMask & trigBitGY) != 0 {
			trigGY = append(trigGY, cd)
		}
	}

	// Deterministic ordering for reproducible top-K caps (precomputed utility scores).
	sortByUtility := func(list []*carddb.CardRecord) {
		sort.Slice(list, func(i, j int) bool {
			si, sj := utilMap[list[i].ID], utilMap[list[j].ID]
			if math.Abs(si-sj) > 1e-6 {
				return si > sj
			}
			return list[i].ID < list[j].ID
		})
	}
	sort.Slice(legal, func(i, j int) bool { return legal[i].ID < legal[j].ID })
	sortByUtility(monsters)
	sortByUtility(trigDiscard)
	sortByUtility(trigBanish)
	sortByUtility(trigDestroy)
	sortByUtility(trigGY)
	seriesReason := make(map[uint16]string, len(bySetcode))
	for sc := range bySetcode {
		sortByUtility(bySetcode[sc])
		seriesReason[sc] = fmt.Sprintf("series 0x%x", sc)
	}

	seen := make(map[uint64]struct{}, len(legal)*8)
	addEdge := func(src, dst uint32, kind EdgeKind, weight float32, reason string) {
		if src == 0 || dst == 0 || src == dst || weight <= 0 {
			return
		}
		key := (uint64(src) << 36) ^ (uint64(dst) << 4) ^ uint64(kind)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		e := GraphEdge{Src: src, Dst: dst, Kind: kind, Weight: weight, Reason: reason}
		g.Out[src] = append(g.Out[src], e)
		g.In[dst] = append(g.In[dst], e)
	}

	const (
		maxSetcodeTargets = 12
		maxTutorTargets   = 18
		maxTriggerTargets = 10
	)

	// Precompute compact monster stats for fast stat-tutor scanning.
	type flatMon struct {
		cd   *carddb.CardRecord
		id   uint32
		attr uint32
		race uint64
		lv   uint32
		typ  uint32
		util float64
	}
	flatMons := make([]flatMon, len(monsters))
	for i, m := range monsters {
		flatMons[i] = flatMon{
			cd:   m,
			id:   m.ID,
			attr: m.Attribute,
			race: m.Race,
			lv:   m.Level & 0xff,
			typ:  m.Type,
			util: utilMap[m.ID],
		}
	}

	for _, cd := range legal {
		// 2a. Explicit ListedNames edges.
		for _, targetID := range cd.Analysis.ListedNames {
			if t := lookup.Cards[targetID]; t != nil {
				if bl != nil && (!bl.IsFormatLegal(t) || bl.MaxCopies(t) <= 0) {
					continue
				}
				addEdge(cd.ID, targetID, EdgeDirectName, 1.0, "mentions "+t.Name)
			}
		}

		isEx := isExtraCard(cd)

		// 2b. ListedSeries / setcode edges (capped to top utility cards in the series).
		for _, sc := range cd.Analysis.ListedSeries {
			if sc == 0 {
				continue
			}
			pool := bySetcode[sc]
			if len(pool) == 0 {
				continue
			}
			kind := EdgeSetcode
			w := float32(0.75)
			if isEx {
				kind = EdgeExtraBridge
				w = 0.85
			}
			reason := seriesReason[sc]
			added := 0
			for _, t := range pool {
				if t.ID == cd.ID {
					continue
				}
				addEdge(cd.ID, t.ID, kind, w, reason)
				added++
				if added >= maxSetcodeTargets {
					break
				}
			}
		}

		// 2c. Stat-based tutor / mill / SS-from-Deck edges.
		if spec, ok := parseStatTutorSpec(cd); ok {
			reason := ""
			added := 0
			for i := range flatMons {
				m := &flatMons[i]
				if m.id == cd.ID {
					continue
				}
				if spec.Attr != 0 && (m.attr&spec.Attr) == 0 {
					continue
				}
				if spec.Race != 0 && (m.race&spec.Race) == 0 {
					continue
				}
				if spec.MaxLevel != 0 && (m.lv == 0 || m.lv > spec.MaxLevel) {
					continue
				}
				if spec.ExactLv != 0 && m.lv != spec.ExactLv {
					continue
				}
				if spec.WantTuner && (m.typ&protocol.TypeTuner) == 0 {
					continue
				}
				if reason == "" {
					reason = formatTutorReason(spec)
				}
				kind := EdgeStatTutor
				w := float32(0.55 + 0.35*m.util)
				if isEx {
					kind = EdgeExtraBridge
					w += 0.10
				}
				addEdge(cd.ID, m.id, kind, w, reason)
				added++
				if added >= maxTutorTargets {
					break
				}
			}
		}

		// 2d. Trigger-to-cost edges (enabler discards/banishes/destroys/mills -> cross-archetype payoff).
		cMask := detectCostEnablerBits(cd)
		if cMask != 0 {
			linkTriggers := func(bit uint8, pool []*carddb.CardRecord, label string) {
				if (cMask & bit) == 0 {
					return
				}
				added := 0
				for _, t := range pool {
					if t.ID == cd.ID {
						continue
					}
					w := float32(0.45 + 0.30*utilMap[t.ID])
					if !sharesAnySetcode(cd, t) {
						w += 0.08 // slight boost for genuine cross-archetype synergy
					}
					addEdge(cd.ID, t.ID, EdgeTriggerCost, w, label)
					added++
					if added >= maxTriggerTargets {
						break
					}
				}
			}
			linkTriggers(trigBitDiscard, trigDiscard, "discard enabler")
			linkTriggers(trigBitBanish, trigBanish, "banish enabler")
			linkTriggers(trigBitDestroy, trigDestroy, "self-destroy enabler")
			linkTriggers(trigBitGY, trigGY, "GY send/mill enabler")
		}
	}

	// Sort adjacency lists by descending weight for fast top-K queries.
	sortEdges := func(m map[uint32][]GraphEdge) {
		for k := range m {
			edges := m[k]
			sort.Slice(edges, func(i, j int) bool {
				if edges[i].Weight != edges[j].Weight {
					return edges[i].Weight > edges[j].Weight
				}
				if edges[i].Src != edges[j].Src {
					return edges[i].Src < edges[j].Src
				}
				return edges[i].Dst < edges[j].Dst
			})
			m[k] = edges
		}
	}
	sortEdges(g.Out)
	sortEdges(g.In)
	return g
}

// FindReverseEnablers walks backward up to maxHops (1 or 2) from seedCode to find cards
// that search, summon, dump, or trigger seedCode (and cards that enable those enablers).
func (g *CardInteractionGraph) FindReverseEnablers(seedCode uint32, maxHops, limit int) []GraphEdge {
	if g == nil || seedCode == 0 {
		return nil
	}
	if maxHops < 1 {
		maxHops = 1
	}
	if maxHops > 2 {
		maxHops = 2
	}
	if limit <= 0 {
		limit = 20
	}

	best := make(map[uint32]GraphEdge)
	for _, e := range g.In[seedCode] {
		if e.Src == seedCode {
			continue
		}
		if cur, ok := best[e.Src]; !ok || e.Weight > cur.Weight {
			best[e.Src] = e
		}
	}

	if maxHops >= 2 {
		hop1 := make([]GraphEdge, 0, len(best))
		for _, e := range best {
			hop1 = append(hop1, e)
		}
		sort.Slice(hop1, func(i, j int) bool { return hop1[i].Weight > hop1[j].Weight })
		if len(hop1) > 12 {
			hop1 = hop1[:12]
		}
		for _, h1 := range hop1 {
			for _, e2 := range g.In[h1.Src] {
				if e2.Src == seedCode || e2.Src == h1.Src {
					continue
				}
				decayed := GraphEdge{
					Src:    e2.Src,
					Dst:    seedCode,
					Kind:   e2.Kind,
					Weight: e2.Weight * h1.Weight * 0.72,
					Reason: fmt.Sprintf("2-hop via %d (%s)", h1.Src, e2.Reason),
				}
				if cur, ok := best[e2.Src]; !ok || decayed.Weight > cur.Weight {
					best[e2.Src] = decayed
				}
			}
		}
	}

	out := make([]GraphEdge, 0, len(best))
	for _, e := range best {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Weight != out[j].Weight {
			return out[i].Weight > out[j].Weight
		}
		return out[i].Src < out[j].Src
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func cardUtilityScore(cd *carddb.CardRecord) float64 {
	if cd == nil {
		return 0
	}
	s := cd.Scores[carddb.IdxStarter]*1.0 +
		cd.Scores[carddb.IdxExtender]*0.75 +
		cd.Scores[carddb.IdxBossPayoff]*0.45 +
		cd.Scores[carddb.IdxDrawPower]*0.35 +
		cd.Scores[carddb.IdxGYResource]*0.30
	if cd.RoleMask.Has(carddb.RoleStarter) {
		s += 0.25
	}
	if cd.RoleMask.Has(carddb.RoleExtender) {
		s += 0.15
	}
	if s > 1.5 {
		s = 1.5
	}
	return s / 1.5
}

func parseStatTutorSpec(cd *carddb.CardRecord) (statTutorSpec, bool) {
	if cd == nil || cd.Desc == "" {
		return statTutorSpec{}, false
	}
	low := cd.LowerDesc()
	verb := ""
	switch {
	case strings.Contains(low, "add") && strings.Contains(low, "from your deck to your hand"):
		verb = "search"
	case strings.Contains(low, "special summon") && strings.Contains(low, "from your deck"):
		verb = "ss_deck"
	case strings.Contains(low, "send") && strings.Contains(low, "from your deck to the gy"):
		verb = "mill"
	default:
		return statTutorSpec{}, false
	}

	spec := statTutorSpec{Verb: verb}
	// Parse Attribute filter.
	for i := range tutorAttrTokens {
		if strings.Contains(low, tutorAttrTokens[i].tok) {
			spec.Attr |= tutorAttrTokens[i].attr
		}
	}

	// Parse Race filter using pre-lowercased race tokens.
	if strings.Contains(low, " monster") || strings.Contains(low, " tuner") {
		raceTokens := getRaceTutorTokens()
		for i := range raceTokens {
			if strings.Contains(low, raceTokens[i].monsterTok) || strings.Contains(low, raceTokens[i].tunerTok) {
				spec.Race |= raceTokens[i].bit
			}
		}
	}

	// Parse Level / Tuner filter (gated by literal substring check).
	if strings.Contains(low, "level ") {
		if strings.Contains(low, " or lower") {
			if m := reLevelOrLower.FindStringSubmatch(low); len(m) == 2 {
				if lv, err := strconv.Atoi(m[1]); err == nil && lv > 0 && lv <= 12 {
					spec.MaxLevel = uint32(lv)
				}
			}
		}
		if spec.MaxLevel == 0 {
			if m := reExactLevel.FindStringSubmatch(low); len(m) == 2 {
				if lv, err := strconv.Atoi(m[1]); err == nil && lv > 0 && lv <= 12 {
					spec.ExactLv = uint32(lv)
				}
			}
		}
	}
	if strings.Contains(low, "tuner") && !strings.Contains(low, "non-tuner") {
		spec.WantTuner = true
	}

	// Require at least one concrete stat constraint so ultra-generic text doesn't spam edges.
	if spec.Attr == 0 && spec.Race == 0 && spec.MaxLevel == 0 && spec.ExactLv == 0 && !spec.WantTuner {
		return statTutorSpec{}, false
	}
	return spec, true
}

func matchesStatTutor(m *carddb.CardRecord, spec statTutorSpec) bool {
	if m == nil || (m.Type&protocol.TypeMonster) == 0 {
		return false
	}
	if spec.Attr != 0 && (m.Attribute&spec.Attr) == 0 {
		return false
	}
	if spec.Race != 0 && (m.Race&spec.Race) == 0 {
		return false
	}
	lv := m.Level & 0xff
	if spec.MaxLevel != 0 && (lv == 0 || lv > spec.MaxLevel) {
		return false
	}
	if spec.ExactLv != 0 && lv != spec.ExactLv {
		return false
	}
	if spec.WantTuner && (m.Type&protocol.TypeTuner) == 0 {
		return false
	}
	return true
}

func formatTutorReason(spec statTutorSpec) string {
	var parts []string
	if spec.ExactLv != 0 {
		parts = append(parts, fmt.Sprintf("Lv%d", spec.ExactLv))
	} else if spec.MaxLevel != 0 {
		parts = append(parts, fmt.Sprintf("Lv<=%d", spec.MaxLevel))
	}
	if spec.Attr != 0 {
		if s := FormatAttribute(spec.Attr); s != "" {
			parts = append(parts, s)
		}
	}
	if spec.Race != 0 {
		if s := FormatRace(spec.Race); s != "" {
			parts = append(parts, s)
		}
	}
	if spec.WantTuner {
		parts = append(parts, "Tuner")
	}
	return spec.Verb + " " + strings.Join(parts, " ")
}

func detectCostEnablerBits(cd *carddb.CardRecord) uint8 {
	if cd == nil {
		return 0
	}
	low := cd.LowerDesc()
	var mask uint8
	if strings.Contains(low, "discard 1") || strings.Contains(low, "discards 1") || strings.Contains(low, "discard up to") || strings.Contains(low, "send 1 card from your hand to the gy") {
		mask |= trigBitDiscard
	}
	if strings.Contains(low, "banish 1") && (strings.Contains(low, "from your gy") || strings.Contains(low, "from your hand") || strings.Contains(low, "from your deck")) {
		mask |= trigBitBanish
	}
	if strings.Contains(low, "destroy 1") && (strings.Contains(low, "you control") || strings.Contains(low, "in your hand")) {
		mask |= trigBitDestroy
	}
	if strings.Contains(low, "send") && strings.Contains(low, "from your deck to the gy") {
		mask |= trigBitGY
	}
	return mask
}

func detectTriggerPayoffBits(cd *carddb.CardRecord) uint8 {
	if cd == nil {
		return 0
	}
	low := cd.LowerDesc()
	var mask uint8
	if strings.Contains(low, "if this card is discarded") || strings.Contains(low, "when this card is discarded") {
		mask |= trigBitDiscard
	}
	if strings.Contains(low, "if this card is banished") || strings.Contains(low, "when this card is banished") {
		mask |= trigBitBanish
	}
	if strings.Contains(low, "if this card is destroyed") || strings.Contains(low, "when this card is destroyed") {
		mask |= trigBitDestroy
	}
	if strings.Contains(low, "if this card is sent to the gy") || strings.Contains(low, "you can banish this card from your gy") {
		mask |= trigBitGY
	}
	return mask
}

func cardHasSetcode(cd *carddb.CardRecord, sc uint16) bool {
	if cd == nil || sc == 0 {
		return false
	}
	for _, csc := range cd.Setcodes {
		if carddb.MatchesSetcode(csc, sc) {
			return true
		}
	}
	return false
}

func sharesAnySetcode(a, b *carddb.CardRecord) bool {
	if a == nil || b == nil {
		return false
	}
	for _, sa := range a.Setcodes {
		if sa == 0 {
			continue
		}
		for _, sb := range b.Setcodes {
			if sb != 0 && (carddb.MatchesSetcode(sa, sb) || carddb.MatchesSetcode(sb, sa)) {
				return true
			}
		}
	}
	return false
}

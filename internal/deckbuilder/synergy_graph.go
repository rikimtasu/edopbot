package deckbuilder

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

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
	reLevelOrLower = regexp.MustCompile(`(?i)level\s+(\d+)\s+or\s+lower`)
	reExactLevel   = regexp.MustCompile(`(?i)level\s+(\d+)\s+[a-z0-9\- ]*monster`)
)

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

	// Deterministic ordering for reproducible top-K caps.
	sortByUtility := func(list []*carddb.CardRecord) {
		sort.Slice(list, func(i, j int) bool {
			si, sj := cardUtilityScore(list[i]), cardUtilityScore(list[j])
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
	for sc := range bySetcode {
		sortByUtility(bySetcode[sc])
	}

	seen := make(map[uint64]bool, len(legal)*8)
	addEdge := func(src, dst uint32, kind EdgeKind, weight float32, reason string) {
		if src == 0 || dst == 0 || src == dst || weight <= 0 {
			return
		}
		key := (uint64(src) << 36) ^ (uint64(dst) << 4) ^ uint64(kind)
		if seen[key] {
			return
		}
		seen[key] = true
		e := GraphEdge{Src: src, Dst: dst, Kind: kind, Weight: weight, Reason: reason}
		g.Out[src] = append(g.Out[src], e)
		g.In[dst] = append(g.In[dst], e)
	}

	const (
		maxSetcodeTargets = 12
		maxTutorTargets   = 18
		maxTriggerTargets = 10
	)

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

		// 2b. ListedSeries / setcode edges (capped to top utility cards in the series).
		for _, sc := range cd.Analysis.ListedSeries {
			if sc == 0 {
				continue
			}
			added := 0
			for _, t := range bySetcode[sc] {
				if t.ID == cd.ID {
					continue
				}
				kind := EdgeSetcode
				w := float32(0.75)
				if isExtraCard(cd) {
					kind = EdgeExtraBridge
					w = 0.85
				}
				addEdge(cd.ID, t.ID, kind, w, fmt.Sprintf("series 0x%x", sc))
				added++
				if added >= maxSetcodeTargets {
					break
				}
			}
		}

		// 2c. Stat-based tutor / mill / SS-from-Deck edges.
		if spec, ok := parseStatTutorSpec(cd); ok {
			isEx := isExtraCard(cd)
			added := 0
			for _, m := range monsters {
				if m.ID == cd.ID || !matchesStatTutor(m, spec) {
					continue
				}
				kind := EdgeStatTutor
				w := float32(0.55 + 0.35*cardUtilityScore(m))
				if isEx {
					kind = EdgeExtraBridge
					w += 0.10
				}
				addEdge(cd.ID, m.ID, kind, w, formatTutorReason(spec))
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
					w := float32(0.45 + 0.30*cardUtilityScore(t))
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

// FindCrossArchetypeBridges returns the strongest edges connecting cards inside setcode
// to cards outside setcode (stat tutors, trigger partners, and Extra Deck bridges).
func (g *CardInteractionGraph) FindCrossArchetypeBridges(lookup *search.CardLookup, setcode uint16, limit int) []GraphEdge {
	if g == nil || lookup == nil || setcode == 0 {
		return nil
	}
	if limit <= 0 {
		limit = 20
	}
	var out []GraphEdge
	for _, cd := range lookup.Cards {
		if cd == nil || !cardHasSetcode(cd, setcode) {
			continue
		}
		for _, e := range g.Out[cd.ID] {
			dst := lookup.Cards[e.Dst]
			if dst == nil || cardHasSetcode(dst, setcode) {
				continue
			}
			out = append(out, e)
		}
		for _, e := range g.In[cd.ID] {
			src := lookup.Cards[e.Src]
			if src == nil || cardHasSetcode(src, setcode) {
				continue
			}
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Weight != out[j].Weight {
			return out[i].Weight > out[j].Weight
		}
		if out[i].Src != out[j].Src {
			return out[i].Src < out[j].Src
		}
		return out[i].Dst < out[j].Dst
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
	low := strings.ToLower(cd.Desc)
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
	attrMap := []struct {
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
	for _, a := range attrMap {
		if strings.Contains(low, a.tok) {
			spec.Attr |= a.attr
		}
	}

	// Parse Race filter using search.go's raceLookupTable.
	for _, r := range raceLookupTable {
		rLow := strings.ToLower(r.name)
		if strings.Contains(low, rLow+" monster") || strings.Contains(low, rLow+" tuner") {
			spec.Race |= r.bit
		}
	}

	// Parse Level / Tuner filter.
	if m := reLevelOrLower.FindStringSubmatch(low); len(m) == 2 {
		if lv, err := strconv.Atoi(m[1]); err == nil && lv > 0 && lv <= 12 {
			spec.MaxLevel = uint32(lv)
		}
	} else if m := reExactLevel.FindStringSubmatch(low); len(m) == 2 {
		if lv, err := strconv.Atoi(m[1]); err == nil && lv > 0 && lv <= 12 {
			spec.ExactLv = uint32(lv)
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
	low := strings.ToLower(cd.Desc)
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
	low := strings.ToLower(cd.Desc)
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

package search

import (
	"maps"
	"math"
	"sort"
	"strings"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// HandtrapTag groups interchangeable threats for sequencing. Sampling still
// uses each card's own weight and the remaining inventory, including copies.
type HandtrapTag uint8

const (
	unknownHandtrap HandtrapTag = iota
	BeliefTagAsh
	BeliefTagMaxxC
	BeliefTagImpermVeiler
	BeliefTagNibiru
	BeliefTagGhostOgre
	BeliefTagGhostBelle
	BeliefTagDroll
	handtrapCount
)

var handtrapGroups = [handtrapCount]struct {
	name    string
	opening float64 // P(at least one in five) without a supplied deck list
	codes   []uint32
}{
	BeliefTagAsh:          {"ASH_BLOSSOM", .35, ashOnlyHandTraps},
	BeliefTagMaxxC:        {"MAXX_C", .30, specialSummonWindowHandTraps},
	BeliefTagImpermVeiler: {"IMPERM_VEILER", .30, summonWindowHandTraps},
	BeliefTagNibiru:       {"NIBIRU", .15, fifthSummonWindowHandTraps},
	BeliefTagGhostOgre:    {"GHOST_OGRE", .18, ogreOnlyHandTraps},
	BeliefTagGhostBelle:   {"GHOST_BELLE", .15, graveWindowHandTraps[:1]},
	BeliefTagDroll:        {"DROLL", .18, drollOnlyHandTraps},
}

func ClassifyHandtrapTag(code uint32, lookup *CardLookup) HandtrapTag {
	canonical := canonicalCode(code, lookup)
	for tag := BeliefTagAsh; tag < handtrapCount; tag++ {
		for _, id := range handtrapGroups[tag].codes {
			if canonical == id {
				return tag
			}
		}
	}
	if cd := lookup.Get(code); cd != nil {
		for i := range cd.Analysis.Effects {
			f := cd.Analysis.Effects[i].Flags
			if !f.Has(carddb.IRHandTrap) {
				continue
			}
			switch {
			case f.Has(carddb.IRNegate):
				return BeliefTagImpermVeiler
			case f.Has(carddb.IRDraw):
				return BeliefTagMaxxC
			case f.Has(carddb.IRDestroy):
				return BeliefTagGhostOgre
			}
		}
	}
	return unknownHandtrap
}

// The public ledger and six overlapping strategy estimates follow the
// Belief-Engine design in YZJEDG/ygo-duel-ai and EDOProMod. Current copies
// deplete the sample pool; historical maxima describe what we have seen.
type opponentLedger struct {
	unknownHand, facedown, deck int
	known                       map[uint32]int
	chains, attacks, maxSummons int
	knownHand                   [handtrapCount]bool
	spent                       [handtrapCount]int
	passes, unanswered          [handtrapCount]int
	priorSize                   int
	priorCopies                 [handtrapCount]int
}

func newOpponentLedger() opponentLedger {
	return opponentLedger{unknownHand: 5, known: make(map[uint32]int)}
}

func (b *BeliefTracker) updateSeenCopiesLocked(st *state.BoardState, me uint8, lookup *CardLookup) {
	opp := 1 - (me & 1)
	ps := &st.Players[opp]
	l := &b.ledger
	if b.seenCopies == nil {
		b.seenCopies = make(map[uint32]int)
	}
	if l.known == nil {
		l.known = make(map[uint32]int)
	}
	l.deck = ps.DeckCount
	l.facedown = 0
	for _, zone := range [][]*state.CardInstance{ps.MZone[:], ps.SZone[:]} {
		for _, c := range zone {
			if c != nil && c.Position&protocol.PosFaceDown != 0 {
				l.facedown++
			}
		}
	}
	if st.TurnPlayer&1 == opp {
		l.maxSummons = max(l.maxSummons, st.SelfSummonsThisTurn)
	}
	clear(b.seenCopies)
	visitPublicCards(ps, func(code uint32) { b.seenCopies[code]++ })
	l.knownHand = [handtrapCount]bool{}
	for _, h := range ps.Hand {
		if h.Public && h.Code != 0 {
			l.knownHand[ClassifyHandtrapTag(h.Code, lookup)] = true
		}
	}
	hidden, pinned := opponentHandSlots(st, opp)
	l.unknownHand = hidden - len(pinned)
	for _, code := range pinned {
		l.knownHand[ClassifyHandtrapTag(code, lookup)] = true
		b.seenCopies[code]++
	}
	for code, count := range b.seenCopies {
		l.known[code] = max(l.known[code], count)
	}
}

// LoadOpponentPriorDeck is for an explicitly known main deck, e.g. open
// deck lists. Never feed the other seat's private arena deck to this API.
func (b *BeliefTracker) LoadOpponentPriorDeck(deck []uint32, lookup *CardLookup) {
	if b == nil || len(deck) == 0 {
		return
	}
	var copies [handtrapCount]int
	for _, code := range deck {
		copies[ClassifyHandtrapTag(code, lookup)]++
	}
	b.mu.Lock()
	b.ledger.priorSize, b.ledger.priorCopies = len(deck), copies
	b.mu.Unlock()
}

func (b *BeliefTracker) probabilityLocked(tag HandtrapTag, hidden int) float64 {
	if tag <= unknownHandtrap || tag >= handtrapCount {
		return 0
	}
	group := handtrapGroups[tag]
	if b != nil && b.ledger.knownHand[tag] {
		return 1
	}
	if hidden <= 0 {
		return 0
	}
	base := group.opening
	if hidden != 5 {
		base = 1 - math.Pow(1-group.opening, float64(hidden)/5)
	}
	if b == nil {
		return base
	}
	l := &b.ledger
	if l.priorSize > 0 {
		// Exact probability of drawing at least one, without replacement.
		miss := 1.0
		for n := l.priorSize; n > max(0, l.priorSize-hidden); n-- {
			miss *= float64(max(0, n-l.priorCopies[tag])) / float64(n)
		}
		base = 1 - miss
	}
	weight := 0.0
	for _, code := range group.codes {
		weight += b.weightLocked(code)
	}
	// A public activation is positive evidence for inclusion in the deck,
	// but the opponent just spent a copy from the current hand.
	weight /= float64(len(group.codes))
	if l.spent[tag] > 0 {
		weight *= math.Pow(.45, float64(l.spent[tag]))
	}
	return min(.99, base*weight)
}

func (b *BeliefTracker) Prob(tag HandtrapTag) float64 {
	if b == nil {
		return 0
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.probabilityLocked(tag, b.ledger.unknownHand)
}

type HandtrapBelief struct {
	Tag         string  `json:"tag"`
	Probability float64 `json:"probability"`
	Passes      int     `json:"passes"`
	Unanswered  int     `json:"unanswered"`
}

type OpponentArchetypeProfile struct {
	ReflectThreat   float64 `json:"reflect_threat"`
	OTKThreat       float64 `json:"otk_threat"`
	BurnFTKThreat   float64 `json:"burn_ftk_threat"`
	HeavyTrapThreat float64 `json:"heavy_trap_threat"`
	ComboMetaThreat float64 `json:"combo_meta_threat"`
	HandtrapDensity float64 `json:"handtrap_density"`
}

type BeliefSnapshot struct {
	UnknownHand int                      `json:"unknown_hand"`
	Facedown    int                      `json:"facedown"`
	Deck        int                      `json:"deck"`
	Revealed    map[uint32]int           `json:"revealed"`
	Handtraps   []HandtrapBelief         `json:"handtraps"`
	Profile     OpponentArchetypeProfile `json:"profile"`
}

// Snapshot is a detached, deterministic readout for decision traces. The
// search hot path uses Prob or HandTrapThreatSummary without copying maps.
func (b *BeliefTracker) Snapshot(lookup *CardLookup) *BeliefSnapshot {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	l := b.ledger
	s := &BeliefSnapshot{UnknownHand: l.unknownHand, Facedown: l.facedown, Deck: l.deck, Revealed: maps.Clone(l.known)}
	var mean float64
	for tag := BeliefTagAsh; tag < handtrapCount; tag++ {
		p := b.probabilityLocked(tag, l.unknownHand)
		mean += p
		s.Handtraps = append(s.Handtraps, HandtrapBelief{handtrapGroups[tag].name, p, l.passes[tag], l.unanswered[tag]})
	}
	b.mu.RUnlock()
	sort.SliceStable(s.Handtraps, func(i, j int) bool { return s.Handtraps[i].Probability > s.Handtraps[j].Probability })
	s.Profile = estimateProfile(s.Revealed, lookup, l, mean/float64(len(s.Handtraps)))
	return s
}

func estimateProfile(known map[uint32]int, lookup *CardLookup, l opponentLedger, mean float64) OpponentArchetypeProfile {
	var total, reflect, otk, burn, traps, combo, handtraps int
	for code, n := range known {
		total += n
		cd := lookup.Get(code)
		if ClassifyHandtrapTag(code, lookup) != unknownHandtrap || cd != nil && cd.RoleMask.Has(carddb.RoleHandTrap) {
			handtraps += n
		}
		if cd == nil {
			continue
		}
		name := cd.LowerName()
		f := cd.Analysis.Flags
		if f.Has(carddb.IRReflectBattle) || lookup.Protection(code).Has(ProtReflectBattleDamage) || strings.Contains(name, "mikanko") || strings.Contains(name, "yubel") {
			reflect += n
		}
		if cd.ATK >= 2400 || isOTKCloser(cd) || f.Has(carddb.IRATKChange) || strings.Contains(name, "tenpai") || strings.Contains(name, "lunalight") {
			otk += n
		}
		if f.Has(carddb.IRDamage) || lookup.MonsterEffects(code).Has(EffBurnOrTax) {
			burn += n
		}
		if cd.Type&protocol.TypeTrap != 0 || strings.Contains(name, "labrynth") || strings.Contains(name, "traptrix") || strings.Contains(name, "eldlich") {
			traps += n
		}
		if f.Has(carddb.IRSearch|carddb.IRSpecialSummon) || cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender) {
			combo += n
		}
	}
	// A small sample floor keeps one revealed card from defining a strategy.
	rate := func(n int) float64 { return float64(n) / float64(max(4, total)) }
	return OpponentArchetypeProfile{
		ReflectThreat:   min(1, 2*rate(reflect)),
		OTKThreat:       min(1, rate(otk)+.2*min(1, float64(l.attacks)/4)),
		BurnFTKThreat:   min(1, 1.5*rate(burn)+.15*min(1, float64(l.chains)/8)),
		HeavyTrapThreat: min(1, rate(traps)+.25*min(1, float64(l.facedown)/5)),
		ComboMetaThreat: min(1, .65*rate(combo)+.35*min(1, float64(l.maxSummons)/8)),
		HandtrapDensity: .5 * (rate(handtraps) + mean),
	}
}

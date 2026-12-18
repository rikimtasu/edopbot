package search

import (
	"math"
	"math/rand"
	"sync"

	"edopbot/internal/state"
)

// PassWindowKind classifies an opponent priority window where the opponent chose to pass
// without activating a hand trap or quick-effect disruption.
type PassWindowKind uint8

const (
	PassWindowSearch PassWindowKind = iota + 1
	PassWindowNormalSummon
	PassWindowSpecialSummon
	PassWindowFifthSummon
	PassWindowSpellTrap
)

// Common competitive hand-trap passcodes mapped to the pass windows that would normally trigger them.
var (
	searchWindowHandTraps = []uint32{
		14558127, // Ash Blossom & Joyous Spring
		94145021, // Droll & Lock Bird
	}
	summonWindowHandTraps = []uint32{
		97268402, // Effect Veiler
		10045474, // Infinite Impermanence
		52038441, // Ghost Mourner & Moonlit Chill
	}
	specialSummonWindowHandTraps = []uint32{
		23434538, // Maxx "C"
		42141493, // Mulcharmy Fuwalos
		84192580, // Mulcharmy Purulia
	}
	fifthSummonWindowHandTraps = []uint32{
		27204311, // Nibiru, the Primal Being
	}
	spellTrapWindowHandTraps = []uint32{
		59438930, // Ghost Ogre & Snow Rabbit
		14558127, // Ash Blossom & Joyous Spring
	}
)

// BeliefTracker maintains action-conditioned Bayesian posterior weights over unseen opponent cards
// for weighted ISMCTS / SDMCTS determinization sampling.
type BeliefTracker struct {
	mu                sync.RWMutex
	cardWeights       map[uint32]float64
	lastTurn          int
	lastSelfActions   int
	lastSelfSummons   int
	lastOppActivity   int
	passedFifthSummon bool
	passedWindows     int
}

func NewBeliefTracker() *BeliefTracker {
	return &BeliefTracker{
		cardWeights: make(map[uint32]float64, 32),
		lastTurn:    -1,
	}
}

func (b *BeliefTracker) Reset() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.cardWeights = make(map[uint32]float64, 32)
	b.lastTurn = -1
	b.lastSelfActions = 0
	b.lastSelfSummons = 0
	b.lastOppActivity = 0
	b.passedFifthSummon = false
	b.passedWindows = 0
	b.mu.Unlock()
}

// Weight returns the current Bayesian likelihood multiplier for code in [0.05, 4.0].
func (b *BeliefTracker) Weight(code uint32) float64 {
	if b == nil || code == 0 {
		return 1.0
	}
	b.mu.RLock()
	w, ok := b.cardWeights[code]
	b.mu.RUnlock()
	if !ok {
		return 1.0
	}
	return w
}

// RecordOpponentPassWindow applies a Bayesian likelihood decay to hand traps that would
// typically have been activated in the given priority window.
func (b *BeliefTracker) RecordOpponentPassWindow(kind PassWindowKind) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.recordPassWindowLocked(kind)
}

func (b *BeliefTracker) recordPassWindowLocked(kind PassWindowKind) {
	if b.cardWeights == nil {
		b.cardWeights = make(map[uint32]float64, 32)
	}
	decay := func(codes []uint32, factor float64) {
		for _, c := range codes {
			cur, ok := b.cardWeights[c]
			if !ok {
				cur = 1.0
			}
			next := cur * factor
			if next < 0.05 {
				next = 0.05
			}
			b.cardWeights[c] = next
		}
	}
	b.passedWindows++
	switch kind {
	case PassWindowSearch:
		decay(searchWindowHandTraps, 0.55)
	case PassWindowNormalSummon:
		decay(summonWindowHandTraps, 0.60)
	case PassWindowSpecialSummon:
		decay(specialSummonWindowHandTraps, 0.50)
	case PassWindowFifthSummon:
		b.passedFifthSummon = true
		decay(fifthSummonWindowHandTraps, 0.25)
	case PassWindowSpellTrap:
		decay(spellTrapWindowHandTraps, 0.70)
	}
}

// ObserveStateDelta inspects progression in st on our turn and infers uncontested pass windows
// when we performed actions/summons while the opponent held >= 2 hidden cards without responding.
func (b *BeliefTracker) ObserveStateDelta(st *state.BoardState, me uint8, lookup *CardLookup) {
	if b == nil || st == nil {
		return
	}
	me &= 0x1
	opp := 1 - me
	oppActivity := opponentActivitySignature(st, me)

	b.mu.Lock()
	defer b.mu.Unlock()

	if st.Turn != b.lastTurn {
		b.lastTurn = st.Turn
		b.lastSelfActions = st.SelfActionsThisTurn
		b.lastSelfSummons = st.SelfSummonsThisTurn
		b.lastOppActivity = oppActivity
		b.passedFifthSummon = false
		return
	}

	// Only infer opponent pass windows on our turn when opponent has hidden hand cards and stayed quiet.
	if (st.TurnPlayer & 0x1) == me {
		hiddenOpp := 0
		for _, h := range st.Players[opp].Hand {
			if h.Code == 0 {
				hiddenOpp++
			}
		}
		if hiddenOpp >= 2 && oppActivity == b.lastOppActivity {
			if st.SelfActionsThisTurn > b.lastSelfActions {
				b.recordPassWindowLocked(PassWindowSearch)
			}
			if st.SelfSummonsThisTurn > b.lastSelfSummons {
				if b.lastSelfSummons == 0 {
					b.recordPassWindowLocked(PassWindowNormalSummon)
				} else {
					b.recordPassWindowLocked(PassWindowSpecialSummon)
				}
			}
			if st.SelfSummonsThisTurn >= 5 && !b.passedFifthSummon {
				b.recordPassWindowLocked(PassWindowFifthSummon)
			}
		}
	}

	b.lastSelfActions = st.SelfActionsThisTurn
	b.lastSelfSummons = st.SelfSummonsThisTurn
	b.lastOppActivity = oppActivity
	_ = lookup
}

// HandTrapInjectionProb scales the baseline hand-trap injection probability by the average
// remaining Bayesian posterior weight of common hand traps.
func (b *BeliefTracker) HandTrapInjectionProb(baseProb float64) float64 {
	if b == nil || baseProb <= 0 {
		return baseProb
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if len(b.cardWeights) == 0 {
		return baseProb
	}
	coreHTs := []uint32{14558127, 97268402, 10045474, 27204311, 94145021}
	sum := 0.0
	for _, c := range coreHTs {
		w, ok := b.cardWeights[c]
		if !ok {
			w = 1.0
		}
		sum += w
	}
	avg := sum / float64(len(coreHTs))
	scaled := baseProb * avg
	if scaled < 0.08 {
		scaled = 0.08
	}
	if scaled > baseProb {
		scaled = baseProb
	}
	return scaled
}

// SampleWeighted selects a card code from pool using Bayesian belief weights combined with
// optional SDMCTS replay-mined behavioral priors P(a_o | u_i).
func (b *BeliefTracker) SampleWeighted(pool []uint32, replayPriors *ReplayPriors, rng *rand.Rand) uint32 {
	if len(pool) == 0 {
		return 0
	}
	if len(pool) == 1 || rng == nil {
		return pool[0]
	}
	weights := make([]float64, len(pool))
	total := 0.0
	for i, code := range pool {
		w := 1.0
		if b != nil {
			w *= b.Weight(code)
		}
		if replayPriors != nil && code != 0 {
			// Boost cards observed frequently as high-impact openers/choke points in replays (SDMCTS prior).
			if bonus := replayPriors.OpenerPriorBonus(code, 1); bonus > 0 {
				w *= 1.0 + math.Min(bonus, 3.0)*0.20
			}
		}
		if w < 0.05 {
			w = 0.05
		}
		weights[i] = w
		total += w
	}
	if total <= 0 {
		return pool[rng.Intn(len(pool))]
	}
	r := rng.Float64() * total
	acc := 0.0
	for i, w := range weights {
		acc += w
		if r <= acc {
			return pool[i]
		}
	}
	return pool[len(pool)-1]
}

func opponentActivitySignature(st *state.BoardState, me uint8) int {
	if st == nil {
		return 0
	}
	opp := 1 - (me & 0x1)
	ps := &st.Players[opp]
	return st.OpponentInterruptionCount*1000 + len(ps.Grave)*10 + len(ps.Removed)
}

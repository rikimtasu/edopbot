package search

import (
	"encoding/binary"
	"math"
	"math/rand"
	"strings"
	"sync"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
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
	PassWindowFieldMonsterEffect
	PassWindowGraveEffect
	PassWindowDeckEffect    // Ash on activation, including deck summons and mills
	PassWindowAfterSearch   // Droll after a card actually reached the hand
	PassWindowSpecialLanded // targeted negates after the summon succeeds
)

// Common competitive hand-trap passcodes mapped to the pass windows that would normally trigger them.
var (
	searchWindowHandTraps = []uint32{
		14558127, // Ash Blossom & Joyous Spring
		94145021, // Droll & Lock Bird
	}
	ashOnlyHandTraps = []uint32{
		14558127, // Ash Blossom & Joyous Spring
	}
	drollOnlyHandTraps = []uint32{
		94145021, // Droll & Lock Bird
	}
	summonWindowHandTraps = []uint32{
		97268402, // Effect Veiler
		10045474, // Infinite Impermanence
		52038441, // Ghost Mourner & Moonlit Chill
	}
	veilerOnlyHandTraps          = summonWindowHandTraps[:1]
	impermOnlyHandTraps          = summonWindowHandTraps[1:2]
	mournerOnlyHandTraps         = summonWindowHandTraps[2:]
	specialSummonWindowHandTraps = []uint32{
		23434538, // Maxx "C"
		42141493, // Mulcharmy Fuwalos
		84192580, // Mulcharmy Purulia
		87126721, // Mulcharmy Meowls
	}
	fifthSummonWindowHandTraps = []uint32{
		27204311, // Nibiru, the Primal Being
	}
	spellTrapWindowHandTraps = []uint32{
		59438930, // Ghost Ogre & Snow Rabbit
		14558127, // Ash Blossom & Joyous Spring
	}
	ogreOnlyHandTraps    = spellTrapWindowHandTraps[:1]
	graveWindowHandTraps = []uint32{
		73642296, // Ghost Belle & Haunted Mansion
		24508238, // D.D. Crow
	}
)

const (
	beliefBluffFloorV2     = 0.10
	beliefParticlePoolSize = 32
)

type handParticle struct {
	hand   []uint32
	weight float64
}

type responseWindow struct {
	kind          PassWindowKind
	oppFieldEmpty bool
	mainPhase     bool
	afterChain    bool // summon landing or Droll: opponent can still respond after resolution
}

// BeliefTracker maintains action-conditioned Bayesian posterior weights over unseen opponent cards
// for weighted ISMCTS / SDMCTS determinization sampling.
//
// Effective weight for card c = clamp(priorWeights[c] * passDecayWeights[c] * copyMultiplier(seenCopies[c]), 0.05, 4.0).
// - priorWeights: positive evidence (e.g. hand traps seen in Game 1/2 of a Bo3 match or chained live).
// - passDecayWeights: likelihood decay when opponent passes priority windows without disrupting.
// - seenCopies: live public-zone copy count depletion (max 3 copies per card).
type BeliefTracker struct {
	mu                      sync.RWMutex
	negativeBeliefV2        bool
	priorWeights            map[uint32]float64
	passDecayWeights        map[uint32]float64
	seenCopies              map[uint32]int
	ledger                  opponentLedger
	pendingWindows          []responseWindow
	pendingSummon           PassWindowKind
	chainAnswered           bool
	protocolObserverActive  bool
	protocolWindowsThisTurn bool
	lastTurn                int
	lastSelfActions         int
	lastSelfSummons         int
	lastOppActivity         int
	passedFifthSummon       bool
	passedWindows           int
	particles               []handParticle
	particleHiddenSlots     int
}

func NewBeliefTracker() *BeliefTracker {
	return &BeliefTracker{
		negativeBeliefV2: true,
		priorWeights:     make(map[uint32]float64, 32),
		passDecayWeights: make(map[uint32]float64, 32),
		seenCopies:       make(map[uint32]int, 32),
		ledger:           newOpponentLedger(),
		lastTurn:         -1,
	}
}

// SetNegativeBeliefV2 toggles Phase 2 negative-evidence likelihoods, MSG_DRAW recovery,
// bluff-floor clamping, and weighted particle filtering.
func (b *BeliefTracker) SetNegativeBeliefV2(enabled bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.negativeBeliefV2 = enabled
	b.mu.Unlock()
}

func (b *BeliefTracker) Reset() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.priorWeights = make(map[uint32]float64, 32)
	b.passDecayWeights = make(map[uint32]float64, 32)
	b.seenCopies = make(map[uint32]int, 32)
	b.ledger = newOpponentLedger()
	b.pendingWindows = nil
	b.pendingSummon = 0
	b.chainAnswered = false
	b.protocolObserverActive = false
	b.protocolWindowsThisTurn = false
	b.lastTurn = -1
	b.lastSelfActions = 0
	b.lastSelfSummons = 0
	b.lastOppActivity = 0
	b.passedFifthSummon = false
	b.passedWindows = 0
	b.particles = nil
	b.particleHiddenSlots = 0
	b.mu.Unlock()
}

// SeedMatchSeenCards boosts prior weights for hand traps and interactive disruption cards
// that were actually observed from this opponent in previous games of a Bo3 match.
func (b *BeliefTracker) SeedMatchSeenCards(codes []uint32, lookup *CardLookup) {
	if b == nil || len(codes) == 0 {
		return
	}
	counts := make(map[uint32]int, len(codes))
	for _, code := range codes {
		if code != 0 {
			counts[canonicalCode(code, lookup)]++
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.priorWeights == nil {
		b.priorWeights = make(map[uint32]float64, 32)
	}
	for code, cnt := range counts {
		isInteractive := isTrackedHandTrap(code)
		if !isInteractive && lookup != nil {
			if cd := lookup.Get(code); cd != nil {
				if cd.RoleMask.Has(carddb.RoleHandTrap) || cd.Scores[carddb.IdxHandTrap] >= 0.5 ||
					cd.RoleMask.Has(carddb.RoleBoardBreaker) || cd.Scores[carddb.IdxBoardBreaker] >= 0.6 {
					isInteractive = true
				}
			}
		}
		if !isInteractive {
			continue
		}
		boost := 1.60
		if cnt >= 2 {
			boost = 2.00
		}
		if cur := b.priorWeights[code]; boost > cur {
			b.priorWeights[code] = boost
		}
	}
}

func isTrackedHandTrap(code uint32) bool {
	for _, list := range [][]uint32{
		searchWindowHandTraps,
		summonWindowHandTraps,
		specialSummonWindowHandTraps,
		fifthSummonWindowHandTraps,
		spellTrapWindowHandTraps,
		graveWindowHandTraps,
	} {
		for _, c := range list {
			if c == code {
				return true
			}
		}
	}
	return false
}

func copyDepletionMultiplier(seen int) float64 {
	switch {
	case seen <= 0:
		return 1.0
	case seen == 1:
		return 0.67
	case seen == 2:
		return 0.33
	default:
		return 0.05
	}
}

func (b *BeliefTracker) weightLocked(code uint32) float64 {
	return b.weightForSampleLocked(code, true)
}

func (b *BeliefTracker) weightForSampleLocked(code uint32, includeSeenCopies bool) float64 {
	if code == 0 {
		return 1.0
	}
	prior := 1.0
	if w, ok := b.priorWeights[code]; ok && w > 0 {
		prior = w
	}
	decay := 1.0
	if w, ok := b.passDecayWeights[code]; ok && w > 0 {
		decay = w
	}
	copyMult := 1.0
	if includeSeenCopies {
		copyMult = copyDepletionMultiplier(b.seenCopies[code])
	}
	w := prior * decay * copyMult
	if w < 0.05 {
		w = 0.05
	}
	if w > 4.0 {
		w = 4.0
	}
	return w
}

// Weight returns the current Bayesian likelihood multiplier for code in [0.05, 4.0].
func (b *BeliefTracker) Weight(code uint32) float64 {
	if b == nil || code == 0 {
		return 1.0
	}
	b.mu.RLock()
	w := b.weightLocked(code)
	b.mu.RUnlock()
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
	b.recordPassWindowWithContextLocked(kind, true, true, false)
}

func (b *BeliefTracker) recordPassWindowWithContextLocked(kind PassWindowKind, oppFieldEmpty, mainPhase, unanswered bool) {
	if b.passDecayWeights == nil {
		b.passDecayWeights = make(map[uint32]float64, 32)
	}
	floor := 0.05
	if b.negativeBeliefV2 {
		floor = beliefBluffFloorV2
	}
	var counted [handtrapCount]bool
	decay := func(codes []uint32, factor float64) {
		if unanswered && b.negativeBeliefV2 {
			// A clean resolution is stronger evidence than an inferred pass.
			factor *= .85
		}
		for _, c := range codes {
			if tag := ClassifyHandtrapTag(c, nil); tag != unknownHandtrap && !counted[tag] {
				counted[tag] = true
				if unanswered {
					b.ledger.unanswered[tag]++
				} else {
					b.ledger.passes[tag]++
				}
			}
			cur, ok := b.passDecayWeights[c]
			if !ok {
				cur = 1.0
			}
			next := cur * factor
			if next < floor {
				next = floor
			}
			b.passDecayWeights[c] = next
		}
		// Reweight live particles that contain any downweighted handtrap.
		if b.negativeBeliefV2 && len(b.particles) > 0 {
			for i := range b.particles {
				for _, card := range b.particles[i].hand {
					for _, c := range codes {
						if card == c {
							b.particles[i].weight *= factor
							if b.particles[i].weight < floor {
								b.particles[i].weight = floor
							}
							break
						}
					}
				}
			}
		}
	}
	b.passedWindows++
	if !b.negativeBeliefV2 {
		switch kind {
		case PassWindowSearch:
			decay(searchWindowHandTraps, 0.55)
		case PassWindowDeckEffect:
			decay(ashOnlyHandTraps, 0.55)
		case PassWindowAfterSearch:
			decay(drollOnlyHandTraps, 0.55)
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
		return
	}
	switch kind {
	case PassWindowSearch, PassWindowDeckEffect:
		decay(ashOnlyHandTraps, 0.20)
		if kind == PassWindowSearch && mainPhase {
			decay(drollOnlyHandTraps, 0.30)
		}
	case PassWindowAfterSearch:
		if mainPhase {
			decay(drollOnlyHandTraps, 0.30)
		}
	case PassWindowNormalSummon, PassWindowSpecialLanded:
		if mainPhase {
			decay(veilerOnlyHandTraps, 0.45)
		}
		if oppFieldEmpty {
			decay(impermOnlyHandTraps, 0.45)
		}
		if kind == PassWindowSpecialLanded {
			decay(mournerOnlyHandTraps, 0.45)
		}
	case PassWindowFieldMonsterEffect:
		if mainPhase {
			decay(veilerOnlyHandTraps, 0.25)
		}
		decay(ogreOnlyHandTraps, 0.60)
		if oppFieldEmpty {
			decay(impermOnlyHandTraps, 0.25)
		}
	case PassWindowSpecialSummon:
		if oppFieldEmpty {
			decay(specialSummonWindowHandTraps, 0.25)
		} else {
			decay(specialSummonWindowHandTraps[:1], 0.25) // Mulcharmies require an empty field
		}
	case PassWindowFifthSummon:
		b.passedFifthSummon = true
		decay(fifthSummonWindowHandTraps, 0.28)
	case PassWindowSpellTrap:
		decay(ogreOnlyHandTraps, 0.60)
	case PassWindowGraveEffect:
		decay(graveWindowHandTraps, 0.30)
	}
}

// RecordOpponentDraw partially restores decayed hand-trap weights toward their prior
// proportional to the fraction of the opponent's hand represented by newly drawn unknown cards.
func (b *BeliefTracker) RecordOpponentDraw(newDraws int, oppHandSize int) {
	if b == nil || newDraws <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ledger.unknownHand = max(newDraws, oppHandSize)
	b.recordOpponentDrawLocked(newDraws, oppHandSize)
}

func (b *BeliefTracker) recordOpponentDrawLocked(newDraws int, oppHandSize int) {
	if !b.negativeBeliefV2 || newDraws <= 0 {
		return
	}
	if oppHandSize < newDraws {
		oppHandSize = newDraws
	}
	if oppHandSize <= 0 {
		oppHandSize = 1
	}
	alpha := float64(newDraws) / float64(oppHandSize)
	if alpha < 0.15 {
		alpha = 0.15
	}
	if alpha > 0.85 {
		alpha = 0.85
	}
	for code, w := range b.passDecayWeights {
		next := (1.0-alpha)*w + alpha*1.0
		if next > 1.0 {
			next = 1.0
		}
		b.passDecayWeights[code] = next
	}
	// Hand composition changed via unknown draws; invalidate cached particles so they resample cleanly.
	b.particles = nil
}

// HandTrapThreatSummary returns strictly player-visible posterior threat estimates for core
// hand traps based solely on public belief weights and the opponent's hidden hand size.
func (b *BeliefTracker) HandTrapThreatSummary(oppHiddenHandSize int) (ashThreat, impermVeilerThreat, nibiruThreat, maxxCThreat float64) {
	if b != nil {
		b.mu.RLock()
		defer b.mu.RUnlock()
	}
	return b.probabilityLocked(BeliefTagAsh, oppHiddenHandSize),
		b.probabilityLocked(BeliefTagImpermVeiler, oppHiddenHandSize),
		b.probabilityLocked(BeliefTagNibiru, oppHiddenHandSize),
		b.probabilityLocked(BeliefTagMaxxC, oppHiddenHandSize)
}

// SampleSharedOpponentHands draws K opponent-hand determinizations using systematic resampling
// over a consistent P=32 weighted particle pool (or direct weighted sampling if v2 disabled).
func (b *BeliefTracker) SampleSharedOpponentHands(
	k int,
	deck []uint32,
	hiddenSlots int,
	visible []uint32,
	pinned []uint32,
	replayPriors *ReplayPriors,
	rng *rand.Rand,
) [][]uint32 {
	if k <= 0 {
		return nil
	}
	out := make([][]uint32, k)
	if hiddenSlots <= 0 {
		return out
	}
	useParticles := false
	if b != nil {
		b.mu.RLock()
		useParticles = b.negativeBeliefV2
		b.mu.RUnlock()
	}
	if !useParticles || rng == nil {
		for i := 0; i < k; i++ {
			hand, _ := sampleHiddenOpponentHand(deck, hiddenSlots, visible, pinned, b, replayPriors, rng)
			out[i] = hand
		}
		return out
	}

	b.mu.Lock()
	// Build or refresh a P=32 particle pool consistent with current visible/pinned inventory and posterior.
	pool := make([]handParticle, 0, beliefParticlePoolSize)
	// Reuse existing surviving particles that still match hiddenSlots and inventory availability.
	if b.particleHiddenSlots == hiddenSlots && len(b.particles) > 0 {
		avail := make(map[uint32]int, len(deck))
		for _, c := range deck {
			if c != 0 {
				avail[c]++
			}
		}
		for _, c := range visible {
			if avail[c] > 0 {
				avail[c]--
			}
		}
		for _, p := range b.particles {
			if len(p.hand) != hiddenSlots || p.weight <= 0 {
				continue
			}
			if particleConsistent(p.hand, avail, pinned) {
				pool = append(pool, p)
			}
		}
	}
	b.mu.Unlock()

	for len(pool) < beliefParticlePoolSize {
		hand, _ := sampleHiddenOpponentHand(deck, hiddenSlots, visible, pinned, b, replayPriors, rng)
		w := 1.0
		b.mu.RLock()
		for _, code := range hand {
			w *= math.Sqrt(b.weightForSampleLocked(code, false))
		}
		b.mu.RUnlock()
		if w < beliefBluffFloorV2 {
			w = beliefBluffFloorV2
		}
		pool = append(pool, handParticle{hand: hand, weight: w})
	}

	b.mu.Lock()
	// Keep the weights being resampled here independent of concurrent passes.
	b.particles = append(b.particles[:0], pool...)
	b.particleHiddenSlots = hiddenSlots
	b.mu.Unlock()

	// Systematic resampling of K shared worlds from the normalized P=32 particle pool.
	totalW := 0.0
	for _, p := range pool {
		totalW += p.weight
	}
	if totalW <= 0 {
		for i := 0; i < k; i++ {
			out[i] = append([]uint32(nil), pool[i%len(pool)].hand...)
		}
		return out
	}
	step := totalW / float64(k)
	u0 := rng.Float64() * step
	cdf := 0.0
	pIdx := 0
	for i := 0; i < k; i++ {
		target := u0 + float64(i)*step
		for pIdx < len(pool)-1 && cdf+pool[pIdx].weight < target {
			cdf += pool[pIdx].weight
			pIdx++
		}
		out[i] = append([]uint32(nil), pool[pIdx].hand...)
	}
	return out
}

func particleConsistent(hand []uint32, avail map[uint32]int, pinned []uint32) bool {
	used := make(map[uint32]int, len(hand))
	for _, c := range hand {
		used[c]++
		if used[c] > avail[c] {
			return false
		}
	}
	pinNeed := make(map[uint32]int, len(pinned))
	for _, c := range pinned {
		if c != 0 {
			pinNeed[c]++
		}
	}
	for code, need := range pinNeed {
		if used[code] < need {
			return false
		}
	}
	return true
}

func oppFieldIsEmpty(st *state.BoardState, opp uint8) bool {
	if st == nil {
		return true
	}
	ps := &st.Players[opp&0x1]
	for _, m := range ps.MZone {
		if m != nil {
			return false
		}
	}
	for _, s := range ps.SZone {
		if s != nil {
			return false
		}
	}
	return true
}

func (b *BeliefTracker) syncTurnLocked(st *state.BoardState, me uint8) {
	if st.Turn == b.lastTurn {
		return
	}
	b.lastTurn = st.Turn
	b.lastSelfActions = st.SelfActionsThisTurn
	b.lastSelfSummons = st.SelfSummonsThisTurn
	b.lastOppActivity = opponentActivitySignature(st, me)
	b.passedFifthSummon = false
	b.pendingWindows = b.pendingWindows[:0]
	b.pendingSummon = 0
	b.chainAnswered = false
	b.ledger.spent = [handtrapCount]int{}
	b.protocolWindowsThisTurn = false
}

func (b *BeliefTracker) flushPendingWindowsLocked(openPlay bool) {
	keep := b.pendingWindows[:0]
	for _, w := range b.pendingWindows {
		if w.afterChain && !openPlay {
			keep = append(keep, w)
			continue
		}
		if w.kind == PassWindowFifthSummon && b.passedFifthSummon {
			continue
		}
		b.recordPassWindowWithContextLocked(w.kind, w.oppFieldEmpty, w.mainPhase, !w.afterChain)
		b.protocolWindowsThisTurn = true
	}
	b.pendingWindows = keep
}

// Match the effect that actually started the link. In particular, a spell
// activation alone says nothing about Ash, nor does a GY cost imply Belle.
func responseFlags(cd *carddb.CardRecord, desc uint64, loc uint8) carddb.EffectFlags {
	if cd == nil {
		return 0
	}
	f := cd.EffectFor(desc, loc).Flags
	if f.Has(carddb.IRActivated) {
		return f
	}
	if cd.Analysis.Flags.Has(carddb.IRActivated) {
		return 0 // ambiguous multi-effect card
	}
	text := cd.LowerDesc()
	if isAshableDeckTrigger(cd) {
		f |= carddb.IRSearch
	}
	if strings.Contains(text, "draw 1 card") || strings.Contains(text, "draw 2 cards") {
		f |= carddb.IRDraw
	}
	if strings.Contains(text, "special summon") {
		f |= carddb.IRSpecialSummon
	}
	if strings.Contains(text, "from your gy") || strings.Contains(text, "from either gy") {
		f |= carddb.IRGraveAccess
	}
	return f
}

// ObserveProtocolMsg consumes the seat's filtered frame after BoardState has
// applied it. Only public outcomes are observed; private prompts are unknown.
func (b *BeliefTracker) ObserveProtocolMsg(
	msg protocol.RawMsg,
	dialect protocol.ProtocolDialect,
	st *state.BoardState,
	me uint8,
	lookup *CardLookup,
) {
	if b == nil || st == nil {
		return
	}
	me &= 0x1
	opp := 1 - me
	body := msg.Body

	b.mu.Lock()
	defer b.mu.Unlock()
	b.protocolObserverActive = true
	b.syncTurnLocked(st, me)
	b.updateSeenCopiesLocked(st, me, lookup)
	mainPhase := st.Phase == protocol.PhaseMain1 || st.Phase == protocol.PhaseMain2
	arm := func(kind PassWindowKind, afterChain bool) {
		if st.TurnPlayer&1 != me || b.ledger.unknownHand == 0 || b.chainAnswered && !afterChain {
			return
		}
		for _, w := range b.pendingWindows {
			if w.kind == kind {
				return // activation and resulting moves are one opportunity
			}
		}
		b.pendingWindows = append(b.pendingWindows, responseWindow{kind, oppFieldIsEmpty(st, opp), mainPhase, afterChain})
	}

	switch msg.Type {
	case protocol.MsgConfirmCards, protocol.MsgConfirmDeckTop, protocol.MsgConfirmExtraTop:
		counts := make(map[uint32]int)
		protocol.VisitConfirmedCards(msg, dialect, me, func(code uint32, controller, _ uint8) {
			if controller == opp {
				counts[code]++
				b.ledger.known[code] = max(b.ledger.known[code], counts[code])
			}
		})
	case protocol.MsgAttack:
		if len(body) > 0 && body[0]&1 == opp {
			b.ledger.attacks++
		}
	case protocol.MsgDraw:
		if len(body) < 2 {
			return
		}
		cnt := int(body[1])
		if dialect != protocol.DialectYGOPro {
			if len(body) < 5 {
				return
			}
			cnt = int(binary.LittleEndian.Uint32(body[1:5]))
		}
		if body[0]&1 == opp {
			hand := st.Players[opp].Hand
			unknown := 0
			for _, c := range hand[max(0, len(hand)-cnt):] {
				if !c.Public {
					unknown++
				}
			}
			b.recordOpponentDrawLocked(unknown, b.ledger.unknownHand)
		} else if cnt > 0 && mainPhase {
			arm(PassWindowDeckEffect, false)
			arm(PassWindowAfterSearch, true)
		}

	case protocol.MsgMove:
		// Detect our searches/adds from Deck -> Hand or GY moves on our turn.
		var prevCon, prevLoc, currCon, currLoc uint8
		reasonOffset := 24
		if dialect == protocol.DialectYGOPro && len(body) >= 12 {
			reasonOffset = 12
			prevCon = body[4] & 0x1
			prevLoc = body[5]
			currCon = body[8] & 0x1
			currLoc = body[9]
		} else if len(body) >= 24 {
			prevCon = body[4] & 0x1
			prevLoc = body[5]
			currCon = body[14] & 0x1
			currLoc = body[15]
		} else {
			return
		}
		const reasonCost = 0x80
		if len(body) > reasonOffset && body[reasonOffset]&reasonCost != 0 {
			return
		}
		if (st.TurnPlayer&0x1) == me && prevCon == me {
			if currCon == me && uint32(prevLoc) == protocol.LocationDeck &&
				(uint32(currLoc) == protocol.LocationHand || uint32(currLoc) == protocol.LocationGrave || uint32(currLoc) == protocol.LocationMZone) {
				arm(PassWindowDeckEffect, false)
				if uint32(currLoc) == protocol.LocationHand && mainPhase {
					arm(PassWindowAfterSearch, true)
				}
			}
			if uint32(prevLoc) == protocol.LocationGrave &&
				(uint32(currLoc) == protocol.LocationRemoved || uint32(currLoc) == protocol.LocationMZone || uint32(currLoc) == protocol.LocationHand || uint32(currLoc) == protocol.LocationDeck) {
				arm(PassWindowGraveEffect, false)
			}
		}

	case protocol.MsgSummoning, protocol.MsgSpSummoning:
		if len(body) >= 5 && st.TurnPlayer&1 == me && body[4]&1 == me {
			b.pendingSummon = PassWindowNormalSummon
			if msg.Type == protocol.MsgSpSummoning {
				b.pendingSummon = PassWindowSpecialSummon
			}
		}

	case protocol.MsgSummoned, protocol.MsgSpSummoned:
		if b.pendingSummon != 0 {
			arm(b.pendingSummon, true)
			if b.pendingSummon == PassWindowSpecialSummon {
				arm(PassWindowSpecialLanded, true)
			}
			if mainPhase && st.SelfSummonsThisTurn >= 5 && !b.passedFifthSummon {
				arm(PassWindowFifthSummon, true)
			}
			b.pendingSummon = 0
		}

	case protocol.MsgChaining:
		var code uint32
		var cc, cl uint8
		var desc uint64
		if dialect == protocol.DialectYGOPro && len(body) >= 12 {
			code = binary.LittleEndian.Uint32(body[0:4])
			cc = body[8] & 0x1
			cl = body[9]
			if len(body) >= 15 {
				desc = uint64(binary.LittleEndian.Uint32(body[11:15]))
			}
		} else if len(body) >= 20 {
			code = binary.LittleEndian.Uint32(body[0:4])
			cc = body[14] & 0x1
			cl = body[15]
			if len(body) >= 28 {
				desc = binary.LittleEndian.Uint64(body[20:28])
			}
		} else {
			return
		}
		if cc == opp {
			// Opponent responded! Cancel pending uncontested pass windows.
			b.pendingWindows = b.pendingWindows[:0]
			b.pendingSummon = 0
			b.chainAnswered = true
			b.ledger.chains++
			if code != 0 {
				b.ledger.known[code] = max(1, b.ledger.known[code])
				if tag := ClassifyHandtrapTag(code, lookup); tag != unknownHandtrap {
					b.ledger.spent[tag]++
				}
			}
			// Positive evidence: opponent confirmed running this card if activated from hand or tracked HT.
			code = canonicalCode(code, lookup)
			if code != 0 && (uint32(cl) == protocol.LocationHand || isTrackedHandTrap(code)) {
				if b.priorWeights == nil {
					b.priorWeights = make(map[uint32]float64, 32)
				}
				if b.priorWeights[code] < 1.65 {
					b.priorWeights[code] = 1.65
				}
			}
		} else if (st.TurnPlayer & 0x1) == me {
			cd := lookup.Get(code)
			f := responseFlags(cd, desc, cl)
			if f.Has(carddb.IRDeckEffect) {
				arm(PassWindowDeckEffect, false)
			}
			if f.Has(carddb.IRSpecialSummon) {
				arm(PassWindowSpecialSummon, false)
			}
			if f.Has(carddb.IRGraveAccess) {
				arm(PassWindowGraveEffect, false)
			}
			if uint32(cl) == protocol.LocationMZone {
				arm(PassWindowFieldMonsterEffect, false)
			} else if uint32(cl) == protocol.LocationSZone && f.Has(carddb.IRActivated) && !f.Has(carddb.IRSpellTrapActivation) {
				arm(PassWindowSpellTrap, false)
			}
		}

	case protocol.MsgChainNegated, protocol.MsgChainDisabled:
		b.pendingWindows = b.pendingWindows[:0]
		b.chainAnswered = true
	case protocol.MsgChainEnd:
		b.flushPendingWindowsLocked(false)
		b.chainAnswered = false
	case protocol.MsgNewPhase, protocol.MsgSelectIdleCmd, protocol.MsgSelectBattleCmd:
		b.flushPendingWindowsLocked(true)
	}
}

// ObserveStateDelta inspects progression in st on our turn, updates seen copy counts,
// and infers uncontested pass windows as a fallback when protocol-level hooks aren't active.
func (b *BeliefTracker) ObserveStateDelta(st *state.BoardState, me uint8, lookup *CardLookup) {
	b.observeStateDelta(st, me, lookup, true)
}

func (b *BeliefTracker) observeStateDelta(st *state.BoardState, me uint8, lookup *CardLookup, openPlay bool) {
	if b == nil || st == nil {
		return
	}
	me &= 0x1
	oppActivity := opponentActivitySignature(st, me)

	b.mu.Lock()
	defer b.mu.Unlock()

	b.syncTurnLocked(st, me)
	b.updateSeenCopiesLocked(st, me, lookup)
	if openPlay && len(st.CurrentChain) == 0 {
		b.flushPendingWindowsLocked(true)
	}

	// Use coarse state deltas only when no protocol observer is feeding exact message windows.
	// Mixing the fallback with live messages can turn unrelated actions into phantom passed windows.
	if !b.protocolObserverActive && !b.protocolWindowsThisTurn && (st.TurnPlayer&0x1) == me {
		if b.ledger.unknownHand >= 1 && oppActivity == b.lastOppActivity {
			mainPhase := st.Phase == protocol.PhaseMain1 || st.Phase == protocol.PhaseMain2
			empty := oppFieldIsEmpty(st, 1-me)
			if st.SelfActionsThisTurn > b.lastSelfActions && st.SelfSummonsThisTurn == b.lastSelfSummons {
				b.recordPassWindowWithContextLocked(PassWindowDeckEffect, empty, mainPhase, false)
			}
			if st.SelfSummonsThisTurn > b.lastSelfSummons {
				if b.lastSelfSummons == 0 {
					b.recordPassWindowWithContextLocked(PassWindowNormalSummon, empty, mainPhase, false)
				} else {
					b.recordPassWindowWithContextLocked(PassWindowSpecialSummon, empty, mainPhase, false)
				}
			}
			if st.SelfSummonsThisTurn >= 5 && b.lastSelfSummons < 5 && !b.passedFifthSummon && mainPhase {
				b.recordPassWindowLocked(PassWindowFifthSummon)
			}
		}
	}

	b.lastSelfActions = st.SelfActionsThisTurn
	b.lastSelfSummons = st.SelfSummonsThisTurn
	b.lastOppActivity = oppActivity
}

// HandTrapInjectionProb reports a legacy aggregate estimate from the common hand-trap posterior.
// Search determinizations now sample from the remaining opponent deck inventory directly, so this
// estimate is retained for diagnostics and compatibility rather than used to inject a hand trap.
func (b *BeliefTracker) HandTrapInjectionProb(baseProb float64) float64 {
	if b == nil || baseProb <= 0 {
		return baseProb
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if len(b.passDecayWeights) == 0 && len(b.priorWeights) == 0 && len(b.seenCopies) == 0 {
		return baseProb
	}
	coreHTs := []uint32{14558127, 97268402, 10045474, 27204311, 94145021}
	sum := 0.0
	for _, c := range coreHTs {
		sum += b.weightLocked(c)
	}
	avg := sum / float64(len(coreHTs))
	scaled := baseProb * avg
	if scaled < 0.08 {
		scaled = 0.08
	}
	maxProb := baseProb * 1.35
	if maxProb > 0.92 {
		maxProb = 0.92
	}
	if scaled > maxProb {
		scaled = maxProb
	}
	return scaled
}

// SampleWeighted selects a card code from pool using Bayesian belief weights combined with
// optional SDMCTS replay-mined behavioral priors P(a_o | u_i).
func (b *BeliefTracker) SampleWeighted(pool []uint32, replayPriors *ReplayPriors, rng *rand.Rand) uint32 {
	return b.sampleWeighted(pool, replayPriors, rng, true)
}

// sampleWeightedRemaining samples from an inventory that already excludes publicly seen copies.
// In that case copy depletion has already been accounted for by the inventory itself and must not
// be applied a second time to the posterior weight.
func (b *BeliefTracker) sampleWeightedRemaining(pool []uint32, replayPriors *ReplayPriors, rng *rand.Rand) uint32 {
	return b.sampleWeighted(pool, replayPriors, rng, false)
}

func (b *BeliefTracker) sampleWeighted(pool []uint32, replayPriors *ReplayPriors, rng *rand.Rand, includeSeenCopies bool) uint32 {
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
			b.mu.RLock()
			w *= b.weightForSampleLocked(code, includeSeenCopies)
			b.mu.RUnlock()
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

// sampleHiddenOpponentHand samples a hand from the remaining deck inventory after removing
// publicly known and pinned cards. Each sampled card is removed before the next draw, so a
// determinization cannot invent extra copies or put a revealed card back into the hidden hand.
// The returned remaining slice can be used for subsequent hidden-card samples in the same state.
func sampleHiddenOpponentHand(
	deck []uint32,
	hiddenSlots int,
	visible []uint32,
	pinned []uint32,
	belief *BeliefTracker,
	replayPriors *ReplayPriors,
	rng *rand.Rand,
) (hand []uint32, remaining []uint32) {
	remaining = append([]uint32(nil), deck...)
	if hiddenSlots <= 0 {
		return nil, remaining
	}
	removeOne := func(code uint32) bool {
		for i, candidate := range remaining {
			if candidate == code {
				remaining = append(remaining[:i], remaining[i+1:]...)
				return true
			}
		}
		return false
	}
	for _, code := range visible {
		if code != 0 {
			removeOne(code)
		}
	}
	hand = make([]uint32, 0, hiddenSlots)
	for _, code := range pinned {
		if code == 0 || len(hand) >= hiddenSlots {
			continue
		}
		hand = append(hand, code)
		removeOne(code)
	}
	for len(hand) < hiddenSlots && len(remaining) > 0 {
		code := belief.sampleWeightedRemaining(remaining, replayPriors, rng)
		hand = append(hand, code)
		removeOne(code)
	}
	return hand, remaining
}

func opponentActivitySignature(st *state.BoardState, me uint8) int {
	if st == nil {
		return 0
	}
	opp := 1 - (me & 0x1)
	ps := &st.Players[opp]
	return st.OpponentInterruptionCount*1000 + len(ps.Grave)*10 + len(ps.Removed)
}

// SearchPosture represents the bot's dynamic macro-strategy risk posture derived from live game state.
type SearchPosture uint8

const (
	PostureNeutral SearchPosture = iota
	PostureAhead
	PostureBehind
)

// liveSearchPosture carries adaptive search multipliers for exploration, Smooth-UCT mixing,
// and hand-trap paranoia based on whether we are ahead, even, or behind.
type liveSearchPosture struct {
	Mode             SearchPosture
	ExplorationCMult float64
	SmoothGammaMult  float64
	HandTrapProbMult float64
}

func computeLivePosture(st *state.BoardState, me uint8) liveSearchPosture {
	neutral := liveSearchPosture{
		Mode:             PostureNeutral,
		ExplorationCMult: 1.0,
		SmoothGammaMult:  1.0,
		HandTrapProbMult: 1.0,
	}
	if st == nil {
		return neutral
	}
	selfP := me & 0x1
	oppP := 1 - selfP
	selfPS := &st.Players[selfP]
	oppPS := &st.Players[oppP]

	countField := func(ps *state.PlayerState) int {
		n := 0
		for _, c := range ps.MZone {
			if c != nil {
				n++
			}
		}
		for _, c := range ps.SZone {
			if c != nil {
				n++
			}
		}
		return n
	}

	selfField := countField(selfPS)
	oppField := countField(oppPS)
	selfRes := len(selfPS.Hand) + selfField
	oppRes := len(oppPS.Hand) + oppField
	resDiff := selfRes - oppRes
	lpDiff := selfPS.LP - oppPS.LP
	adv := float64(resDiff) + float64(lpDiff)/2500.0

	// Behind / comeback mode: widen search, sharpen exploitation of high-upside lines,
	// and avoid playing scared around every hypothetical hand trap when already losing.
	if adv <= -2.0 || (selfPS.LP <= 2500 && oppPS.LP >= selfPS.LP+2500) {
		return liveSearchPosture{
			Mode:             PostureBehind,
			ExplorationCMult: 1.18,
			SmoothGammaMult:  0.80,
			HandTrapProbMult: 0.78,
		}
	}

	// Ahead / protecting a lead: tighten exploration, prefer high-floor consistent lines,
	// and respect unseen hand traps/disruption slightly more.
	if adv >= 2.0 || (st.Turn == 1 && (st.TurnPlayer&0x1) == selfP && selfRes >= 5 && oppField == 0) {
		return liveSearchPosture{
			Mode:             PostureAhead,
			ExplorationCMult: 0.90,
			SmoothGammaMult:  1.15,
			HandTrapProbMult: 1.12,
		}
	}

	return neutral
}

// OpponentPlaystyle classifies the opponent's observed macro strategy so tactical scoring can adapt
// against Burn (e.g. Chain Burn) and Backrow-Heavy / Trap-Monster control decks.
type OpponentPlaystyle uint8

const (
	PlaystyleStandard OpponentPlaystyle = iota
	PlaystyleBackrowHeavy
	PlaystyleBurn
)

// DetectOpponentPlaystyle inspects the opponent's revealed cards and field geometry to detect
// Burn or Backrow-Heavy strategies without requiring hardcoded deck names.
func DetectOpponentPlaystyle(st *state.BoardState, me uint8, lookup *CardLookup) OpponentPlaystyle {
	if st == nil {
		return PlaystyleStandard
	}
	opp := 1 - (me & 0x1)
	op := &st.Players[opp]

	oppSetST := 0
	oppFaceUpST := 0
	oppMonsters := 0
	for _, m := range op.MZone {
		if m != nil {
			oppMonsters++
		}
	}
	for _, s := range op.SZone {
		if s == nil {
			continue
		}
		if (s.Position & protocol.PosFaceDown) != 0 {
			oppSetST++
		} else {
			oppFaceUpST++
		}
	}

	burnCards := 0
	trapCards := 0
	revealedTotal := 0
	seen := make(map[uint32]struct{}, 16)
	inspect := func(code uint32) {
		if code == 0 {
			return
		}
		if _, dup := seen[code]; dup {
			return
		}
		seen[code] = struct{}{}
		revealedTotal++
		if lookup == nil {
			return
		}
		cd := lookup.Get(code)
		if cd != nil && (cd.Type&protocol.TypeTrap) != 0 {
			trapCards++
		}
		if lookup.MonsterEffects(code).Has(EffBurnOrTax) {
			burnCards++
		}
	}
	visitPublicCards(op, inspect)
	for _, code := range st.OppKnownHand[opp] {
		inspect(code)
	}

	if burnCards >= 2 || (burnCards >= 1 && oppSetST >= 3 && oppMonsters == 0) {
		return PlaystyleBurn
	}
	if (oppSetST+oppFaceUpST >= 3 && oppMonsters == 0) ||
		(revealedTotal >= 3 && trapCards*100 >= revealedTotal*60) {
		return PlaystyleBackrowHeavy
	}
	return PlaystyleStandard
}

package search

import (
	"math"
	"math/rand"
	"sync"
)

const (
	maxLGREntries         = 4096
	maxMOObserverEntries  = 8192
	maxAMAFEntriesPerNode = 32
	defaultSmoothUCTGamma = 0.15
	defaultSmoothUCTD     = 0.35
	defaultGRAVERefThresh = 16
	defaultGRAVEBiasB     = 0.05
)

// amafEntry stores All-Moves-As-First (RAVE / GRAVE) normalized Q statistics for an action key.
type amafEntry struct {
	visits   int
	sumNormQ float64
}

// lgrTable implements the Last-Good-Reply with Forgetting (LGRF) policy.
// It caches the best counter-move (reply) to a preceding opponent/self action on positive rollouts
// and immediately forgets the reply if it appears in a losing/negative rollout.
type lgrTable struct {
	mu      sync.RWMutex
	replies [2]map[string]string
}

func newLGRTable() *lgrTable {
	return &lgrTable{
		replies: [2]map[string]string{
			make(map[string]string, 128),
			make(map[string]string, 128),
		},
	}
}

func (t *lgrTable) Reset() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.replies[0] = make(map[string]string, 128)
	t.replies[1] = make(map[string]string, 128)
	t.mu.Unlock()
}

// Lookup returns the cached Last-Good-Reply for player in response to prevAction, if any.
func (t *lgrTable) Lookup(player uint8, prevAction string) (string, bool) {
	if t == nil || prevAction == "" {
		return "", false
	}
	t.mu.RLock()
	reply, ok := t.replies[player&0x1][prevAction]
	t.mu.RUnlock()
	return reply, ok && reply != ""
}

// Record updates the LGRF table for a (prevAction -> replyAction) pair given normalized outcome normQ in [-1, 1]
// from the perspective of player. Positive outcomes record the reply; negative outcomes forget it if it matches.
func (t *lgrTable) Record(player uint8, prevAction, replyAction string, normQ float64) {
	if t == nil || prevAction == "" || replyAction == "" {
		return
	}
	p := player & 0x1
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.replies[p] == nil {
		t.replies[p] = make(map[string]string, 128)
	}
	if normQ > 0.05 {
		if _, exists := t.replies[p][prevAction]; !exists && len(t.replies[p]) >= maxLGREntries {
			return
		}
		t.replies[p][prevAction] = replyAction
	} else if normQ < -0.05 {
		if existing, ok := t.replies[p][prevAction]; ok && existing == replyAction {
			delete(t.replies[p], prevAction)
		}
	}
}

// RecordSequence updates LGRF pairs along a chronological alternating action trace.
func (t *lgrTable) RecordSequence(trace []actionTraceStep, rootPerspective uint8, episodeVal float64) {
	if t == nil || len(trace) < 2 {
		return
	}
	rootNorm := normalizeQ(episodeVal)
	for i := 1; i < len(trace); i++ {
		prev := trace[i-1]
		cur := trace[i]
		if prev.key == "" || cur.key == "" {
			continue
		}
		norm := rootNorm
		if cur.player != rootPerspective {
			norm = -rootNorm
		}
		t.Record(cur.player, prev.key, cur.key, norm)
	}
}

type actionTraceStep struct {
	player uint8
	key    string
}

// moObserverKey indexes a Multi-Observer ISMCTS information-set action entry.
type moObserverKey struct {
	observer   uint8
	stateHash  uint64
	promptType uint8
	actionKey  string
}

type moObserverEntry struct {
	visits   int
	sumNormQ float64 // normalized Q in [-1, 1] from observer's own perspective
}

// moObserverTable maintains separate per-observer information-set statistics (MO-ISMCTS)
// so opponent decision nodes aggregate values in the opponent's own information set,
// mitigating single-observer strategy fusion.
type moObserverTable struct {
	mu      sync.RWMutex
	entries map[moObserverKey]moObserverEntry
}

func newMOObserverTable() *moObserverTable {
	return &moObserverTable{
		entries: make(map[moObserverKey]moObserverEntry, 256),
	}
}

func (m *moObserverTable) Reset() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.entries = make(map[moObserverKey]moObserverEntry, 256)
	m.mu.Unlock()
}

func (m *moObserverTable) Lookup(observer uint8, stateHash uint64, promptType uint8, actionKey string) (int, float64) {
	if m == nil || stateHash == 0 || actionKey == "" {
		return 0, 0
	}
	m.mu.RLock()
	e := m.entries[moObserverKey{
		observer:   observer & 0x1,
		stateHash:  stateHash,
		promptType: promptType,
		actionKey:  actionKey,
	}]
	m.mu.RUnlock()
	if e.visits == 0 {
		return 0, 0
	}
	return e.visits, e.sumNormQ / float64(e.visits)
}

func (m *moObserverTable) Record(observer uint8, stateHash uint64, promptType uint8, actionKey string, normQ float64) {
	if m == nil || stateHash == 0 || actionKey == "" {
		return
	}
	k := moObserverKey{
		observer:   observer & 0x1,
		stateHash:  stateHash,
		promptType: promptType,
		actionKey:  actionKey,
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e, exists := m.entries[k]
	if !exists && len(m.entries) >= maxMOObserverEntries {
		return
	}
	e.visits++
	e.sumNormQ += normQ
	m.entries[k] = e
}

// graveLookup implements Generalized RAVE (GRAVE): walks up from curNode until finding
// the nearest ancestor with visits >= refThreshold (or the root) and returns its AMAF stats
// for actionKey. Caller must hold treeMu.
func graveLookupLocked(curNode *mctsNode, actionKey string, refThreshold int) (int, float64) {
	if curNode == nil || actionKey == "" {
		return 0, 0
	}
	if refThreshold <= 0 {
		refThreshold = defaultGRAVERefThresh
	}
	ref := curNode
	for ref.parent != nil && ref.visits < refThreshold {
		ref = ref.parent
	}
	if ref.amaf == nil {
		return 0, 0
	}
	e, ok := ref.amaf[actionKey]
	if !ok || e.visits == 0 {
		return 0, 0
	}
	return e.visits, e.sumNormQ / float64(e.visits)
}

// raveBeta computes the Silver & Gelly RAVE/GRAVE blending weight beta in [0, 1].
func raveBeta(nodeVisits, amafVisits int, biasB float64) float64 {
	if amafVisits <= 0 {
		return 0
	}
	if nodeVisits <= 0 {
		return 0.5
	}
	n := float64(nodeVisits)
	na := float64(amafVisits)
	denom := n + na + 4.0*biasB*biasB*n*na
	if denom <= 0 {
		return 0
	}
	beta := na / denom
	if beta > 0.65 {
		beta = 0.65
	}
	return beta
}

// recordAMAFOnNodeLocked records normalized outcome normQ (from node's player perspective)
// for a set of action keys played by that player later in the episode. Caller must hold treeMu.
func recordAMAFOnNodeLocked(n *mctsNode, keys []string, normQ float64) {
	if n == nil || len(keys) == 0 {
		return
	}
	if n.amaf == nil {
		n.amaf = make(map[string]amafEntry, 8)
	}
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		e, exists := n.amaf[k]
		if !exists && len(n.amaf) >= maxAMAFEntriesPerNode {
			continue
		}
		e.visits++
		e.sumNormQ += normQ
		n.amaf[k] = e
	}
}

// smoothUCTSelect implements Smooth-UCT average-strategy mixing:
// with probability eta_k = max(gamma, 1 / (1 + d * sqrt(N))), samples an expanded legal child
// proportionally to its empirical visit share N(u, a) / sum N(u, a').
// Returns (child, edge, true) if an average-strategy sample was taken; otherwise (nil, {}, false)
// to fall back to standard PUCT/GRAVE/LGRF argmax. Caller must hold treeMu.
func smoothUCTSelectLocked(
	curNode *mctsNode,
	edges []legalEdge,
	gamma float64,
	d float64,
	rng *rand.Rand,
) (*mctsNode, legalEdge, bool) {
	if curNode == nil || rng == nil || gamma <= 0 || curNode.visits < 4 {
		return nil, legalEdge{}, false
	}
	if d <= 0 {
		d = defaultSmoothUCTD
	}
	eta := 1.0 / (1.0 + d*math.Sqrt(float64(curNode.visits)))
	if eta < gamma {
		eta = gamma
	}
	if eta > 0.50 {
		eta = 0.50
	}
	if rng.Float64() >= eta {
		return nil, legalEdge{}, false
	}

	totalVisits := 0
	for _, e := range edges {
		ch := curNode.children[e.key]
		if ch != nil && ch.visits > 0 && !(ch.visits == 0 && ch.failures >= 2) {
			totalVisits += ch.visits
		}
	}
	if totalVisits <= 0 {
		return nil, legalEdge{}, false
	}

	pick := rng.Intn(totalVisits)
	acc := 0
	for _, e := range edges {
		ch := curNode.children[e.key]
		if ch == nil || ch.visits <= 0 {
			continue
		}
		acc += ch.visits
		if pick < acc {
			return ch, e, true
		}
	}
	return nil, legalEdge{}, false
}

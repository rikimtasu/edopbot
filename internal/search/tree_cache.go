package search

import (
	"hash/fnv"
	"math/bits"
	"sort"
	"sync"

	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// TurnCacheSig uniquely identifies a player-visible intra-turn decision point for subtree reuse.
// It hashes strictly public board state + the acting player's own hand multiset (never hidden opponent cards).
type TurnCacheSig struct {
	Turn            int
	Phase           uint16
	PublicBoardHash uint64
	OwnHandHash     uint64
	ChainDepth      int
	PromptKind      uint8
}

// ComputeTurnCacheSig computes the player-visible TurnTreeCache signature for (st, prompt, me).
func ComputeTurnCacheSig(st *state.BoardState, prompt protocol.Prompt, me uint8) TurnCacheSig {
	if st == nil {
		return TurnCacheSig{}
	}
	me &= 0x1
	opp := 1 - me
	promptKind := uint8(0)
	if prompt != nil {
		promptKind = prompt.MsgType()
	}

	writeU32 := func(h interface{ Write([]byte) (int, error) }, v uint32) {
		var buf [4]byte
		buf[0] = byte(v)
		buf[1] = byte(v >> 8)
		buf[2] = byte(v >> 16)
		buf[3] = byte(v >> 24)
		_, _ = h.Write(buf[:])
	}

	// 1. Public board hash (visible zones + counts only; ignores unrevealed opponent hand codes).
	pubH := fnv.New64a()
	writeU32(pubH, uint32(st.Turn))
	writeU32(pubH, uint32(st.TurnPlayer&0x1))
	writeU32(pubH, uint32(st.Phase))
	for p := 0; p < 2; p++ {
		ps := &st.Players[p]
		writeU32(pubH, uint32(ps.LP))
		writeU32(pubH, uint32(ps.DeckCount))
		writeU32(pubH, uint32(len(ps.Hand)))
		writeU32(pubH, uint32(len(ps.Grave)))
		writeU32(pubH, uint32(len(ps.Removed)))
		for seq, m := range ps.MZone {
			if m == nil {
				continue
			}
			writeU32(pubH, uint32(seq)|0x100)
			if uint8(p) == me || (m.Position&protocol.PosFaceUp) != 0 || m.Public {
				writeU32(pubH, m.Code)
				writeU32(pubH, uint32(m.Attack))
			}
			writeU32(pubH, m.Position)
		}
		for seq, s := range ps.SZone {
			if s == nil {
				continue
			}
			writeU32(pubH, uint32(seq)|0x200)
			if uint8(p) == me || (s.Position&protocol.PosFaceUp) != 0 || s.Public {
				writeU32(pubH, s.Code)
			}
			writeU32(pubH, s.Position)
		}
		for _, g := range ps.Grave {
			writeU32(pubH, g.Code)
		}
		for _, r := range ps.Removed {
			if r.Public || (r.Position&protocol.PosFaceUp) != 0 || uint8(p) == me {
				writeU32(pubH, r.Code)
			} else {
				writeU32(pubH, 0xFFFFFFFF)
			}
		}
	}
	// Include publicly revealed opponent hand cards (ignoring hidden Code==0 slots).
	var oppPubHand []uint32
	for _, c := range st.Players[opp].Hand {
		if c.Code != 0 && c.Public {
			oppPubHand = append(oppPubHand, c.Code)
		}
	}
	sort.Slice(oppPubHand, func(i, j int) bool { return oppPubHand[i] < oppPubHand[j] })
	for _, code := range oppPubHand {
		writeU32(pubH, code)
	}

	// 2. Own hand multiset hash (order-insensitive so shuffling hand doesn't miss cache).
	ownH := fnv.New64a()
	ownCodes := make([]uint32, 0, len(st.Players[me].Hand))
	for _, c := range st.Players[me].Hand {
		ownCodes = append(ownCodes, c.Code)
	}
	sort.Slice(ownCodes, func(i, j int) bool { return ownCodes[i] < ownCodes[j] })
	for _, code := range ownCodes {
		writeU32(ownH, code)
	}

	return TurnCacheSig{
		Turn:            st.Turn,
		Phase:           st.Phase,
		PublicBoardHash: pubH.Sum64(),
		OwnHandHash:     ownH.Sum64(),
		ChainDepth:      len(st.CurrentChain),
		PromptKind:      promptKind,
	}
}

type cachedSubtree struct {
	node              *mctsNode
	expectedStateHash uint64
	promptKind        uint8
}

// TurnTreeCache retains intra-turn ISMCTS subtrees across sequential prompts within the same turn,
// promoting matching child subtrees with visit decay and hard-invalidating on turn changes,
// opponent chain interruptions, or board-hash mismatches.
type TurnTreeCache struct {
	mu               sync.Mutex
	turn             int
	oppInterruptions int
	directChild      *cachedSubtree
	byStateHash      map[uint64]*cachedSubtree
	hits             int
	misses           int
	invalidations    int
}

func NewTurnTreeCache() *TurnTreeCache {
	return &TurnTreeCache{
		turn:        -1,
		byStateHash: make(map[uint64]*cachedSubtree, 16),
	}
}

func (c *TurnTreeCache) Reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.clearLocked(false)
	c.mu.Unlock()
}

func (c *TurnTreeCache) clearLocked(countInvalidation bool) {
	if countInvalidation && (c.directChild != nil || len(c.byStateHash) > 0) {
		c.invalidations++
	}
	c.turn = -1
	c.oppInterruptions = 0
	c.directChild = nil
	c.byStateHash = make(map[uint64]*cachedSubtree, 16)
}

func (c *TurnTreeCache) Stats() (hits, misses, invalidations int) {
	if c == nil {
		return 0, 0, 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits, c.misses, c.invalidations
}

// Store saves the chosen child subtree from root and indexes its shallow descendants by state hash
// for reuse on subsequent prompts within the same turn.
func (c *TurnTreeCache) Store(root *mctsNode, chosenKey string, st *state.BoardState, prompt protocol.Prompt, me uint8) {
	if c == nil || root == nil || chosenKey == "" || st == nil {
		return
	}
	chosen := root.children[chosenKey]
	if chosen == nil || len(chosen.children) == 0 {
		c.mu.Lock()
		c.directChild = nil
		c.byStateHash = make(map[uint64]*cachedSubtree, 16)
		c.turn = st.Turn
		c.oppInterruptions = st.OpponentInterruptionCount
		c.mu.Unlock()
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.turn = st.Turn
	c.oppInterruptions = st.OpponentInterruptionCount
	c.directChild = &cachedSubtree{
		node:              chosen,
		expectedStateHash: chosen.expectedStateHash,
		promptKind:        chosen.promptType,
	}
	c.byStateHash = make(map[uint64]*cachedSubtree, 16)
	var indexDescendants func(n *mctsNode, depth int)
	indexDescendants = func(n *mctsNode, depth int) {
		if n == nil || depth > 2 || len(n.children) == 0 {
			return
		}
		if n.expectedStateHash != 0 {
			c.byStateHash[n.expectedStateHash] = &cachedSubtree{
				node:              n,
				expectedStateHash: n.expectedStateHash,
				promptKind:        n.promptType,
			}
		}
		for _, ch := range n.children {
			indexDescendants(ch, depth+1)
		}
	}
	indexDescendants(chosen, 0)
	_ = prompt
	_ = me
}

// LookupAndPromote checks whether a cached subtree matches the realized observation state st.
// On a valid match, promotes ONLY children whose canonical keys exist in current legal edges,
// applying visit/value decay (0.75 when opponent holds unknown cards, 0.85 otherwise).
// Hard-invalidates on new turn, opponent chain link, or opponent interruption count change.
func (c *TurnTreeCache) LookupAndPromote(
	root *mctsNode,
	st *state.BoardState,
	prompt protocol.Prompt,
	edges []legalEdge,
	me uint8,
) bool {
	if c == nil || root == nil || st == nil || len(edges) == 0 {
		return false
	}
	me &= 0x1
	opp := 1 - me

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.turn == -1 || (c.directChild == nil && len(c.byStateHash) == 0) {
		c.misses++
		return false
	}

	// Hard invalidation on new turn or unexpected opponent interruption / chain link.
	if st.Turn != c.turn || st.OpponentInterruptionCount != c.oppInterruptions {
		c.clearLocked(true)
		c.misses++
		return false
	}
	for _, link := range st.CurrentChain {
		if (link.Controller & 0x1) != me {
			c.clearLocked(true)
			c.misses++
			return false
		}
	}

	promptKind := uint8(0)
	if prompt != nil {
		promptKind = prompt.MsgType()
	}
	liveHash := st.StateHash()

	var matched *mctsNode
	if entry, ok := c.byStateHash[liveHash]; ok && entry != nil && entry.node != nil {
		if entry.promptKind == 0 || promptKind == 0 || entry.promptKind == promptKind {
			matched = entry.node
		}
	}
	if matched == nil && c.directChild != nil && c.directChild.node != nil {
		// Accept direct continuation when prompt kind matches and either no hash was recorded
		// or the realized state hash matches.
		hashOK := c.directChild.expectedStateHash == 0 || c.directChild.expectedStateHash == liveHash
		kindOK := c.directChild.promptKind == 0 || promptKind == 0 || c.directChild.promptKind == promptKind
		if hashOK && kindOK {
			matched = c.directChild.node
		}
	}

	if matched == nil {
		c.clearLocked(true)
		c.misses++
		return false
	}

	// Determine decay factor: 0.75 if opponent could have reacted with hidden hand cards, 0.85 otherwise.
	decay := 0.85
	for _, h := range st.Players[opp].Hand {
		if h.Code == 0 {
			decay = 0.75
			break
		}
	}

	promoted := 0
	for _, edge := range edges {
		old := matched.children[edge.key]
		if old == nil || old.visits <= 0 {
			continue
		}
		seed := cloneDecayedNode(old, root, decay)
		seed.sampleResp = append(seed.sampleResp[:0], edge.rootResp...)
		root.children[edge.key] = seed
		root.visits += seed.visits
		root.sumVal += seed.sumVal
		root.normVisits += seed.normVisits
		root.sumNormVal += seed.sumNormVal
		promoted++
	}
	if promoted == 0 {
		c.clearLocked(true)
		c.misses++
		return false
	}
	c.hits++
	return true
}

func cloneDecayedNode(source, parent *mctsNode, decay float64) *mctsNode {
	visits := int(float64(source.visits)*decay + 0.5)
	if visits < 1 && source.visits > 0 {
		visits = 1
	}
	if visits > 24 {
		visits = 24
	}
	avail := int(float64(source.availVisits)*decay + 0.5)
	if avail < 1 {
		avail = 1
	}
	seed := &mctsNode{
		parent:            parent,
		key:               source.key,
		player:            source.player,
		visits:            visits,
		availVisits:       avail,
		failures:          source.failures,
		prior:             source.prior,
		rawPrior:          source.rawPrior,
		expectedStateHash: source.expectedStateHash,
		promptType:        source.promptType,
		actionPlayer:      source.actionPlayer,
		hasActionPlayer:   source.hasActionPlayer,
		actionPromptType:  source.actionPromptType,
		sampleResp:        append([]byte(nil), source.sampleResp...),
	}
	if source.visits > 0 && visits > 0 {
		ratio := float64(visits) / float64(source.visits)
		seed.sumVal = source.sumVal * ratio
		if source.normVisits > 0 {
			seed.normVisits = visits
			seed.sumNormVal = (source.sumNormVal / float64(source.normVisits)) * float64(visits)
		}
	}
	if len(source.children) > 0 {
		seed.children = make(map[string]*mctsNode, len(source.children))
		for key, ch := range source.children {
			seed.children[key] = cloneDecayedNode(ch, seed, decay)
		}
	}
	return seed
}

// tryMacroCollapsePrompt deterministically resolves low-branching / forced micro-prompts inside
// MCTS inner tree nodes (depth >= 1) and rollouts without allocating tree nodes or running full
// combination enumeration + scoring. Never called at the real search root (depth == 0).
func tryMacroCollapsePrompt(pr protocol.Prompt, st *state.BoardState, lookup *CardLookup) ([]byte, bool) {
	if pr == nil {
		return nil, false
	}
	switch p := pr.(type) {
	case *protocol.SelectCardPrompt:
		// Forced selection: every listed card must be chosen.
		if !p.Cancelable && p.Min > 0 && int(p.Min) == len(p.Cards) {
			indices := make([]uint32, len(p.Cards))
			for i := range p.Cards {
				indices[i] = uint32(i)
			}
			return protocol.EncodeCardListResponse(indices), true
		}

	case *protocol.SelectTributePrompt:
		// Forced tribute where every card contributes 1 tribute and all cards are required.
		if !p.Cancelable && p.Min > 0 && int(p.Min) == len(p.Cards) {
			allUnit := true
			for _, c := range p.Cards {
				if c.ReleaseParam > 1 {
					allUnit = false
					break
				}
			}
			if allUnit {
				indices := make([]uint32, len(p.Cards))
				for i := range p.Cards {
					indices[i] = uint32(i)
				}
				return protocol.EncodeCardListResponse(indices), true
			}
		}

	case *protocol.SelectPositionPrompt:
		mask := p.Positions & uint8(protocol.PosFaceUpAttack|protocol.PosFaceDownAttack|protocol.PosFaceUpDefense|protocol.PosFaceDownDefense)
		if mask == 0 {
			return nil, false
		}
		// Single legal position bit -> trivial collapse.
		if bits.OnesCount8(mask) == 1 {
			return protocol.EncodeI32Response(int32(mask)), true
		}
		// Unambiguous ATK vs. DEF dominance using card stats.
		if lookup != nil && p.Code != 0 {
			if cd := lookup.Get(p.Code); cd != nil {
				canATK := (mask & uint8(protocol.PosFaceUpAttack)) != 0
				canDEF := (mask & uint8(protocol.PosFaceUpDefense)) != 0
				if canATK && canDEF {
					isTurn1 := st != nil && st.Turn == 1
					if cd.ATK == 0 || (isTurn1 && cd.DEF > cd.ATK && cd.ATK < 1200) {
						return protocol.EncodeI32Response(int32(protocol.PosFaceUpDefense)), true
					}
					if cd.ATK >= 1500 && cd.ATK >= cd.DEF {
						return protocol.EncodeI32Response(int32(protocol.PosFaceUpAttack)), true
					}
				}
			}
		}

	case *protocol.SelectPlacePrompt:
		cnt := p.Count
		if cnt == 0 {
			cnt = 1
		}
		if cnt != 1 {
			return nil, false
		}
		return collapseSimplePlacePrompt(p, st, lookup)
	}
	return nil, false
}

// collapseSimplePlacePrompt picks a safe open zone deterministically when zone geometry has
// no Link-arrow or opponent set-S/T column (Imperm) ambiguity.
func collapseSimplePlacePrompt(p *protocol.SelectPlacePrompt, st *state.BoardState, lookup *CardLookup) ([]byte, bool) {
	avail := ^p.Flag
	self := p.PlayerID & 0x1
	opp := 1 - self

	// Do not collapse if any Link monster is on field (Link arrows make zone choice strategic).
	if st != nil && lookup != nil {
		for pl := 0; pl < 2; pl++ {
			for _, m := range st.Players[pl].MZone {
				if m != nil && m.Code != 0 {
					if cd := lookup.Get(m.Code); cd != nil && (cd.Type&protocol.TypeLink) != 0 {
						return nil, false
					}
				}
			}
		}
	}

	mzoneMask := avail & 0x1f      // Main Monster Zones 0..4
	emzMask := (avail >> 5) & 0x03 // Extra Monster Zones 5..6
	szoneMask := (avail >> 8) & 0x1f
	oppMask := (avail >> 16) & 0xffff

	// Only collapse single-category self-side placements (avoid collapsing EMZ or opponent-side choices).
	if oppMask != 0 || emzMask != 0 {
		return nil, false
	}
	if mzoneMask != 0 && szoneMask == 0 {
		// Prefer center/edge slots away from EMZ columns (2, 0, 4, 1, 3).
		order := [5]uint8{2, 0, 4, 1, 3}
		for _, seq := range order {
			if (mzoneMask & (1 << seq)) != 0 {
				return protocol.EncodePlaceResponse([]protocol.ZoneSelection{{
					Player:   self,
					Location: uint8(protocol.LocationMZone),
					Sequence: seq,
				}}), true
			}
		}
	}
	if szoneMask != 0 && mzoneMask == 0 {
		// Avoid columns facing opponent set S/T (Infinite Impermanence column awareness).
		order := [5]uint8{0, 4, 2, 1, 3}
		for _, seq := range order {
			if (szoneMask & (1 << seq)) == 0 {
				continue
			}
			oppCol := 4 - seq
			if st != nil && oppCol < 5 && st.Players[opp].SZone[oppCol] != nil {
				continue
			}
			return protocol.EncodePlaceResponse([]protocol.ZoneSelection{{
				Player:   self,
				Location: uint8(protocol.LocationSZone),
				Sequence: seq,
			}}), true
		}
		// Fallback to first available S/T slot if all open slots face opp backrow.
		for _, seq := range order {
			if (szoneMask & (1 << seq)) != 0 {
				return protocol.EncodePlaceResponse([]protocol.ZoneSelection{{
					Player:   self,
					Location: uint8(protocol.LocationSZone),
					Sequence: seq,
				}}), true
			}
		}
	}
	return nil, false
}

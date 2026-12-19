package search

import (
	"sort"

	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

const (
	smartSubsetMaxResults = 48
	smartSubsetMaxNodes   = 2048
)

// LegalResponsesForSearch returns legal responses for prompt, using value-ranked
// subset generation for large multi-card SelectCardPrompt and SelectTributePrompt
// pools so the search and heuristic scorer never miss high-value cards at later
// indices due to lexicographical backtracking truncation.
func LegalResponsesForSearch(p protocol.Prompt, st *state.BoardState, lookup *CardLookup) ([][]byte, error) {
	var decl []protocol.DeclarableCard
	if lookup != nil {
		decl = lookup.Declarable
	}
	switch pr := p.(type) {
	case *protocol.SelectCardPrompt:
		n := len(pr.Cards)
		maxSel := int(pr.Max)
		if maxSel > n {
			maxSel = n
		}
		if maxSel > 1 && n > 6 {
			if out := smartSelectCardSubsets(pr, st, lookup); len(out) > 0 {
				return out, nil
			}
		}
	case *protocol.SelectTributePrompt:
		if len(pr.Cards) > 6 {
			if out := smartSelectTributeSubsets(pr, st, lookup); len(out) > 0 {
				return out, nil
			}
		}
	}
	return protocol.LegalResponses(p, decl)
}

func smartSelectCardSubsets(pr *protocol.SelectCardPrompt, st *state.BoardState, lookup *CardLookup) [][]byte {
	n := len(pr.Cards)
	maxSel := int(pr.Max)
	if maxSel > n {
		maxSel = n
	}
	minSel := int(pr.Min)
	if minSel > maxSel {
		minSel = maxSel
	}
	me := pr.Player() & 0x1
	opp := 1 - me
	hint := uint64(0)
	if st != nil {
		hint = st.LastSelectHint[me]
	}

	type scoredIdx struct {
		idx   uint32
		score float64
	}
	ranked := make([]scoredIdx, n)
	for i := 0; i < n; i++ {
		ranked[i] = scoredIdx{
			idx:   uint32(i),
			score: scoreSelectItemDelta(pr.Cards[i], me, opp, hint, st, lookup),
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		return ranked[i].score > ranked[j].score
	})

	var out [][]byte
	seen := make(map[string]struct{}, smartSubsetMaxResults)
	addSubset := func(idxs []uint32) {
		if len(out) >= smartSubsetMaxResults {
			return
		}
		sorted := append([]uint32(nil), idxs...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		resp := protocol.EncodeCardListResponse(sorted)
		key := string(resp)
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		out = append(out, resp)
	}

	if pr.Cancelable {
		out = append(out, protocol.EncodeI32Response(-1))
	}

	// 1. Always emit the exact greedy-optimal subset for every valid cardinality k in [minSel, maxSel].
	greedy := make([]uint32, 0, maxSel)
	for k := 1; k <= maxSel; k++ {
		greedy = append(greedy, ranked[k-1].idx)
		if k >= minSel {
			addSubset(greedy)
		}
	}

	// 2. Enumerate top alternative combinations from the highest-scoring candidate pool.
	poolCap := maxSel + 4
	if poolCap < 8 {
		poolCap = 8
	}
	if poolCap > n {
		poolCap = n
	}
	cur := make([]uint32, 0, maxSel)
	nodes := 0
	var bt func(start int)
	bt = func(start int) {
		nodes++
		if len(out) >= smartSubsetMaxResults || nodes > smartSubsetMaxNodes {
			return
		}
		if len(cur) >= minSel {
			addSubset(cur)
		}
		if len(cur) == maxSel {
			return
		}
		for i := start; i < poolCap; i++ {
			if poolCap-i+len(cur) < minSel {
				break
			}
			cur = append(cur, ranked[i].idx)
			bt(i + 1)
			cur = cur[:len(cur)-1]
			if len(out) >= smartSubsetMaxResults || nodes > smartSubsetMaxNodes {
				return
			}
		}
	}
	bt(0)
	return out
}

func smartSelectTributeSubsets(pr *protocol.SelectTributePrompt, st *state.BoardState, lookup *CardLookup) [][]byte {
	n := len(pr.Cards)
	me := pr.Player() & 0x1
	opp := 1 - me

	type scoredTrib struct {
		idx    uint32
		weight uint32
		score  float64
	}
	ranked := make([]scoredTrib, n)
	for i := 0; i < n; i++ {
		item := pr.Cards[i]
		ctrl := item.Controller & 0x1
		var sc float64
		if ctrl == opp {
			sc = 8.0 + opponentThreatValue(item.Code, ctrl, item.Location, item.Sequence, st, lookup)
		} else {
			sc = -ownSacrificeCost(item.Code, ctrl, item.Location, item.Sequence, protocol.HintMsgRelease, st, lookup)
		}
		ranked[i] = scoredTrib{
			idx:    uint32(i),
			weight: uint32(item.ReleaseParam),
			score:  sc,
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		return ranked[i].score > ranked[j].score
	})

	var out [][]byte
	foundTribute := false
	seen := make(map[string]struct{}, smartSubsetMaxResults)
	addSubset := func(idxs []uint32) {
		if len(out) >= smartSubsetMaxResults {
			return
		}
		sorted := append([]uint32(nil), idxs...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		resp := protocol.EncodeCardListResponse(sorted)
		key := string(resp)
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		out = append(out, resp)
		foundTribute = true
	}

	if pr.Cancelable {
		out = append(out, protocol.EncodeI32Response(-1))
	}

	maxCap := int(pr.Max)
	if maxCap > n {
		maxCap = n
	}
	cur := make([]uint32, 0, maxCap)
	nodes := 0
	var bt func(start int, weight uint32)
	bt = func(start int, weight uint32) {
		nodes++
		if len(out) >= smartSubsetMaxResults || nodes > smartSubsetMaxNodes {
			return
		}
		if weight >= pr.Min && weight <= pr.Max && (len(cur) > 0 || pr.Min == 0) {
			addSubset(cur)
		}
		if weight >= pr.Max {
			return
		}
		for i := start; i < n; i++ {
			cur = append(cur, ranked[i].idx)
			bt(i+1, weight+ranked[i].weight)
			cur = cur[:len(cur)-1]
			if len(out) >= smartSubsetMaxResults || nodes > smartSubsetMaxNodes {
				return
			}
		}
	}
	bt(0, 0)
	if !foundTribute {
		return nil
	}
	return out
}

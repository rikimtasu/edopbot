package search

import (
	"encoding/binary"
	"sort"
	"strings"

	"edopbot/internal/carddb"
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
	case *protocol.AnnounceCardPrompt:
		if st != nil && chainSource(st, pr.Player()&1) == crossout {
			if top := answeredLink(st, pr.Player()&1); top != nil && top.Code != 0 {
				id := canonicalCode(top.Code, lookup)
				for _, card := range decl {
					if card.Code == id && protocol.IsDeclarable(card, pr.Opcodes) {
						return [][]byte{protocol.EncodeI32Response(int32(id))}, nil
					}
				}
			}
		}
	case *protocol.SelectIdleCmdPrompt:
		out, err := protocol.LegalResponses(p, decl)
		if err != nil || len(out) <= 1 {
			return out, err
		}
		me := pr.Player() & 0x1
		opp := 1 - me
		myMonsters := 0
		oppMonsters := 0
		maxMyATK := int32(0)
		totalDirectATK := int32(0)
		minOppATK := int32(1 << 20)
		if st != nil {
			for seq, m := range st.Players[me].MZone {
				if m != nil {
					myMonsters++
					atk := effectiveATK(m, lookup)
					if atk > maxMyATK {
						maxMyATK = atk
					}
					if (m.Position&protocol.PosFaceUpAttack) != 0 && !wasAttackedThisTurn(st, me, uint32(seq)) &&
						atk > 0 && (lookup == nil || !lookup.Protection(m.Code).Has(ProtOpponentNoBattleDamage)) {
						totalDirectATK += atk
					}
				}
			}
			for _, m := range st.Players[opp].MZone {
				if m != nil {
					oppMonsters++
					atk := effectiveATK(m, lookup)
					if (m.Position&protocol.PosFaceUpAttack) != 0 && atk < minOppATK {
						minOppATK = atk
					} else if (m.Position & protocol.PosDefense) != 0 {
						if def := effectiveDEF(m, lookup); def < minOppATK {
							minOppATK = def
						}
					}
				}
			}
			if oppMonsters == 0 {
				minOppATK = 0
			}
		}
		hasBoard := st != nil && myMonsters > 0
		filtered := make([][]byte, 0, len(out))
		for _, r := range out {
			if len(r) >= 4 {
				v := binary.LittleEndian.Uint32(r[:4])
				cmdType := v & 0xffff
				idx := int(v >> 16)
				if cmdType == 8 {
					continue // Never search or sample no-op Shuffle Hand (idle:8)
				}
				if cmdType == 3 && st != nil && idx < len(pr.MSetable) && breaksEngineSet(pr.MSetable[idx], pr, st) {
					continue
				}
				if cmdType == 1 && pr.CanBP && st != nil && oppMonsters == 0 && countSZone(st.Players[opp]) == 0 && idx < len(pr.SpSummonable) {
					c := pr.SpSummonable[idx]
					if uint32(c.Location) == protocol.LocationExtra && projectLink(st, me, lookup.Get(c.Code), lookup).delay {
						continue // Attack first; the same material can be used in Main Phase 2.
					}
				}
				// Never skip an open-board Battle Phase directly to End Phase when we have 1500+
				// free direct damage on board (entering BP still gives full access to MP2 afterwards).
				if cmdType == 7 && pr.CanBP && st != nil && st.Turn >= 2 && st.Phase == protocol.PhaseMain1 &&
					oppMonsters == 0 && totalDirectATK >= 1500 && st.LingeringDrawActive[opp] == 0 &&
					countSZone(st.Players[opp]) <= 1 && DetectOpponentPlaystyle(st, me, lookup) != PlaystyleBurn {
					continue
				}
				// Never Normal Summon or Set a pure low-ATK hand trap (e.g. Ash Blossom, Veiler, Fuwalos)
				// onto an empty Monster Zone when no Extra Deck climb exists or on Turn 1 / Main Phase 2.
				if (cmdType == 0 || cmdType == 3) && st != nil && lookup != nil && myMonsters == 0 {
					var htCode uint32
					if cmdType == 0 && idx >= 0 && idx < len(pr.Summonable) {
						htCode = pr.Summonable[idx].Code
					} else if cmdType == 3 && idx >= 0 && idx < len(pr.MSetable) {
						htCode = pr.MSetable[idx].Code
					}
					if cd := lookup.Get(htCode); isStrandedFieldHandTrap(cd) &&
						(cmdType == 3 || st.Turn == 1 || !pr.CanBP || st.Phase == protocol.PhaseMain2 || cd.ATK <= 500 || len(pr.SpSummonable) == 0) {
						continue
					}
				}
				if cmdType == 4 && st != nil && lookup != nil && len(st.Players[me].Hand) <= 6 && idx >= 0 && idx < len(pr.SSetable) {
					// Never waste S/T zones or MCTS visits setting non-Quick-Play Spells face-down
					// (e.g. Normal, Continuous, Field, Equip, Ritual Spells like Kashtiratheosis or Kashtira Birth).
					if cd := lookup.Get(pr.SSetable[idx].Code); cd != nil && (cd.Type&protocol.TypeSpell) != 0 &&
						(cd.Type&protocol.TypeQuickPlay) == 0 {
						continue
					}
				}
				// Filter out strictly self-sabotaging Link-1 summons on Turn 1 / Main Phase 2
				// (e.g. Kagari with 0 Spells in GY, or Battle-Phase-only Hayate when no BP exists)
				// when our sole monster is already on board and another legal play (e.g. Shizuku or End Phase) exists.
				if cmdType == 1 && st != nil && lookup != nil && myMonsters == 1 &&
					(st.Turn == 1 || !pr.CanBP || st.Phase == protocol.PhaseMain2) &&
					idx >= 0 && idx < len(pr.SpSummonable) {
					if cd := lookup.Get(pr.SpSummonable[idx].Code); cd != nil && (cd.Type&protocol.TypeLink) != 0 && (cd.Level&0xff) == 1 {
						lowDesc := strings.ToLower(cd.Desc)
						needsGYSpell := (strings.Contains(lowDesc, "spell in your gy") || strings.Contains(lowDesc, "spell card in your gy")) &&
							!hasSpellInGY(st.Players[me], lookup)
						battleOnlyNoBP := (strings.Contains(lowDesc, "can attack directly") || strings.Contains(lowDesc, "if this card battled")) &&
							!strings.Contains(lowDesc, "during the end phase")
						if needsGYSpell || battleOnlyNoBP {
							continue
						}
					}
				}
				if cmdType == 5 && st != nil && idx >= 0 && idx < len(pr.Activatables) {
					act := pr.Activatables[idx]
					if wasteEngineActivation(st, me, act, pr, lookup) {
						continue
					}
					if isOnFieldCardDisabled(st, me, act.Location, act.Sequence) {
						continue // Never pay costs to activate a negated on-field card (e.g. Impermed Accesscode Talker)
					}
					if lookup != nil && uint32(act.Location) == protocol.LocationHand {
						if cd := lookup.Get(act.Code); cd != nil && (cd.Type&protocol.TypeField) != 0 {
							if existing := st.Players[me].SZone[5]; existing != nil && isFaceUpFieldCard(existing) && existing.Code == cd.ID {
								hasOnAct := strings.Contains(cd.LowerDesc(), "when this card is activated")
								if !hasOnAct || st.ActivatedThisTurn[cd.ID] > 0 || lookup.IsHardOncePerTurn(cd.ID) {
									continue // Never overwrite an identical face-up Field Spell for pure -1
								}
							}
						}
					}
				}
				if cmdType == 1 && st != nil && idx < len(pr.SpSummonable) && lookup != nil && protectEngineBoard(st, me, pr.SpSummonable[idx], pr, lookup) {
					continue
				}
				if cmdType == 3 && lookup != nil && idx >= 0 && idx < len(pr.MSetable) {
					code := pr.MSetable[idx].Code
					if cd := lookup.Get(code); cd != nil && cd.DEF < 1500 &&
						!lookup.MonsterEffects(code).Has(EffFlipEffect) &&
						(cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender) || cd.Scores[carddb.IdxStarter] >= 0.45 || cd.Scores[carddb.IdxExtender] >= 0.45) &&
						idleHasSummonableCode(pr.Summonable, code) {
						continue // Never Set a fragile non-Flip Starter/Extender face-down when Normal Summoning it is legal
					}
				}
				if hasBoard && lookup != nil && (cmdType == 0 || cmdType == 3) {
					var code uint32
					if cmdType == 0 && idx >= 0 && idx < len(pr.Summonable) {
						code = pr.Summonable[idx].Code
					} else if cmdType == 3 && idx >= 0 && idx < len(pr.MSetable) {
						code = pr.MSetable[idx].Code
					}
					if cd := lookup.Get(code); cd != nil && (cd.Level&0xff) >= 5 {
						lowDesc := strings.ToLower(cd.Desc)
						isPureHT := (cd.RoleMask.Has(carddb.RoleHandTrap) || cd.Scores[carddb.IdxHandTrap] >= 0.5) && !cd.RoleMask.Has(carddb.RoleStarter)
						isTributePayoff := strings.Contains(lowDesc, "tribute summon") &&
							(strings.Contains(lowDesc, "if this card is tribute summoned") ||
								strings.Contains(lowDesc, "when this card is tribute summoned") ||
								strings.Contains(lowDesc, "while this tribute summoned"))
						unlocksLethal := cmdType == 0 && pr.CanBP && st.Turn >= 2 && st.Phase == protocol.PhaseMain1 &&
							wouldUnlockLethalBySummon(st, me, cd.ATK, lookup)
						clearsOpp := !isPureHT && cmdType == 0 && pr.CanBP && st.Turn >= 2 && st.Phase == protocol.PhaseMain1 &&
							len(pr.SpSummonable) == 0 && oppMonsters > 0 && cd.ATK >= maxMyATK+1000 && cd.ATK >= minOppATK
						if !isTributePayoff && !unlocksLethal && !clearsOpp {
							continue // Never waste MCTS or Tribute away an established board for a non-payoff Level 5+ monster
						}
					}
				}
			}
			filtered = append(filtered, r)
		}
		if len(filtered) > 0 {
			return filtered, nil
		}
		return out, nil
	case *protocol.SelectBattleCmdPrompt:
		out, err := protocol.LegalResponses(p, decl)
		if err != nil || len(out) <= 1 {
			return out, err
		}
		me := pr.Player() & 0x1
		filtered := make([][]byte, 0, len(out))
		for _, r := range out {
			if len(r) >= 4 {
				v := binary.LittleEndian.Uint32(r[:4])
				cmdType := v & 0xffff
				idx := int(v >> 16)
				if cmdType == 3 && pr.CanM2 && pr.CanEP {
					continue // Never skip Main Phase 2 (battle:3) when Main Phase 2 (battle:2) is legal
				}
				if cmdType == 0 && st != nil && st.TurnPlayer == me && idx >= 0 && idx < len(pr.Activatables) {
					code := pr.Activatables[idx].Code
					var cd *carddb.CardRecord
					if lookup != nil {
						cd = lookup.Get(code)
					}
					if isLingeringDrawHandtrap(code) || isLingerDrawHandTrap(cd) {
						continue // Never waste Maxx "C" / Mulcharmys during our own Battle Phase
					}
				}
			}
			filtered = append(filtered, r)
		}
		if len(filtered) > 0 {
			return filtered, nil
		}
		return out, nil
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
	case *protocol.SortCardPrompt:
		if len(pr.Cards) >= 2 {
			if out := smartSortCardResponses(pr, st, lookup); len(out) > 0 {
				return out, nil
			}
		}
	}
	return protocol.LegalResponses(p, decl)
}

func smartSortCardResponses(pr *protocol.SortCardPrompt, st *state.BoardState, lookup *CardLookup) [][]byte {
	n := len(pr.Cards)
	if n <= 1 {
		return nil
	}
	type rankedItem struct {
		origIdx int
		prio    float64
	}
	items := make([]rankedItem, n)
	for i, c := range pr.Cards {
		items[i] = rankedItem{
			origIdx: i,
			prio:    sortCardSlotOnePriority(pr.Type, c.Code, st, lookup),
		}
	}
	// Highest priority gets rank 0 (Chain Link 1 in MSG_SORT_CHAIN so later chain links
	// chain-block Ash Blossom/negates; #1 top-of-deck card in MSG_SORT_CARD).
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].prio > items[j].prio
	})
	optPerm := make([]byte, n)
	for rank, it := range items {
		optPerm[it.origIdx] = byte(rank)
	}
	identity := make([]byte, n)
	reverse := make([]byte, n)
	for i := 0; i < n; i++ {
		identity[i] = byte(i)
		reverse[i] = byte(n - 1 - i)
	}
	out := make([][]byte, 0, 3)
	seen := make(map[string]bool, 3)
	for _, cand := range [][]byte{optPerm, identity, reverse} {
		k := string(cand)
		if !seen[k] {
			seen[k] = true
			out = append(out, cand)
		}
	}
	return out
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

package search

import (
	"math/bits"
	"strings"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

const (
	whiteBinder   = 95454996
	heartsCrypter = 21848500
)

func isMaliss(c *carddb.CardRecord) bool {
	if c == nil {
		return false
	}
	for _, sc := range c.Setcodes {
		if sc&0xfff == 0x1bf {
			return true
		}
	}
	return strings.HasPrefix(c.LowerName(), "maliss ")
}

// Binder can banish a pawn used as material and revive it; Crypter
// needs a face-up banished card to interact.
func malissPayoff(cd *carddb.CardRecord, st *state.BoardState, me uint8, lookup *CardLookup) float64 {
	if st == nil || cd == nil {
		return 0
	}
	ps := &st.Players[me]
	switch cd.ID {
	case heartsCrypter:
		for _, c := range ps.Removed {
			if c.Position&protocol.PosFaceDown == 0 && isMaliss(lookup.Get(c.Code)) {
				if countMZone(st.Players[1-me]) > 0 || countSZone(st.Players[1-me]) > 0 {
					return 9 // A live banish can immediately remove an opposing card.
				}
				return 6
			}
		}
	case whiteBinder:
		for _, m := range ps.MZone {
			if m != nil && liveBanishRevival(lookup.Get(m.Code), st, me) {
				return 5
			}
		}
		for _, c := range ps.Grave {
			if liveBanishRevival(lookup.Get(c.Code), st, me) {
				return 5
			}
		}
	}
	return 0
}

func liveBanishRevival(c *carddb.CardRecord, st *state.BoardState, me uint8) bool {
	if !isMaliss(c) || c.Type&protocol.TypeMonster == 0 {
		return false
	}
	ir := c.EffectFor(0, uint8(protocol.LocationRemoved))
	if !ir.Flags.Has(carddb.IRSpecialSummon) && !strings.Contains(c.LowerDesc(), "lp; special summon it") {
		return false
	}
	cost := ir.LPCost
	if cost == 0 {
		cost = 300
		if c.Type&protocol.TypeLink != 0 {
			cost = 900
		}
	}
	if ir.StringIndex > 0 {
		for _, shift := range []uint{4, 20} {
			key := uint64(c.ID)<<32 | uint64(c.ID<<shift|uint32(ir.StringIndex-1))
			if st.ActivatedEffectsThisTurn[key] != 0 {
				return false
			}
		}
	} else if st.SpecialSummonedThisTurn[c.ID] > 0 {
		return false
	}
	return st.Players[me].LP > cost
}

type linkProjection struct {
	known, lethal, delay bool
	materials            uint8
}

// Each face-up body can contribute one or its full Link rating. Unknown
// text restrictions make this optimistic; the core selects legal materials.
func projectLink(st *state.BoardState, me uint8, cd *carddb.CardRecord, lookup *CardLookup) linkProjection {
	var result linkProjection
	if st == nil || st.Turn < 2 || st.Phase != protocol.PhaseMain1 || cd == nil || cd.Type&protocol.TypeLink == 0 || hasBattleEquip(st) {
		return result
	}
	rating := int(cd.Level & 255)
	if rating < 1 || rating > 6 {
		return result
	}
	minBodies := min(2, rating)
	if text := cd.LowerDesc(); len(text) > 1 && text[0] >= '1' && text[0] <= '6' && (text[1] == '+' || text[1] == ' ') {
		minBodies = int(text[0] - '0')
	}
	var available, family uint8
	var weights [7]uint32
	for i, m := range st.Players[me].MZone {
		if !isFaceUpFieldCard(m) {
			continue
		}
		available |= 1 << i
		c := lookup.Get(m.Code)
		if isMaliss(c) {
			family |= 1 << i
		}
		weights[i] = m.Link
		if c != nil && c.Type&protocol.TypeLink != 0 {
			weights[i] = c.Level & 255
		}
	}
	if bits.OnesCount8(available) < minBodies {
		return result
	}
	before := visibleBattle(st, me, lookup)
	best := int32(-1)
	for mask := available; mask != 0; mask = (mask - 1) & available {
		n := bits.OnesCount8(mask)
		if n < minBodies || n > rating || (cd.ID == heartsCrypter && n != 3) || (cd.ID == heartsCrypter || cd.ID == whiteBinder) && mask&family == 0 {
			continue
		}
		possible := uint32(1)
		after := *st
		for i, w := range weights {
			if mask&(1<<i) == 0 {
				continue
			}
			after.Players[me].MZone[i] = nil
			if w > 1 {
				possible = possible<<1 | possible<<w
			} else {
				possible <<= 1
			}
		}
		if possible&(1<<rating) == 0 {
			continue
		}
		slot := bits.TrailingZeros8(mask)
		after.Players[me].MZone[slot] = &state.CardInstance{Code: cd.ID, Attack: cd.ATK, Position: protocol.PosFaceUpAttack, Public: true}
		plan := visibleBattle(&after, me, lookup)
		if plan.Damage > best || plan.Lethal {
			best, result.known, result.materials, result.lethal = plan.Damage, true, mask, plan.Lethal
		}
		if plan.Lethal {
			break
		}
	}
	result.delay = result.known && !result.lethal && before.Damage > best && !hasBattleDamageEffect(cd)
	return result
}

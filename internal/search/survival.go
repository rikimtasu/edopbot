package search

import (
	"strings"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// Only project attacks from public, unspent bodies. A declared attack is
// already marked spent by MSG_ATTACK, but its damage is still preventable.
func visibleBattle(st *state.BoardState, side uint8, lookup *CardLookup) BattlePlan {
	var cards [7]protocol.AttackableCard
	bp := protocol.SelectBattleCmdPrompt{PlayerID: side, Attackables: cards[:0]}
	open := countMZone(st.Players[1-side]) == 0 && !hasBattleEquip(st)
	var damage int32
	for seq, m := range st.Players[side].MZone {
		if m == nil || !isFaceUpFieldCard(m) || (m.Position&protocol.PosFaceUpAttack == 0 && !canAttackWhileInDefense(m, lookup)) || wasAttackedThisTurn(st, side, uint32(seq)) {
			continue
		}
		if open {
			if !lookup.Protection(m.Code).Has(ProtOpponentNoBattleDamage) {
				damage += max(0, effectiveAttackStat(m, lookup))
			}
			continue
		}
		bp.Attackables = append(bp.Attackables, protocol.AttackableCard{Code: m.Code, Controller: side, Location: uint8(protocol.LocationMZone), Sequence: uint8(seq)})
	}
	if open {
		lp := st.Players[1-side].LP
		return BattlePlan{Damage: damage, Lethal: lp > 0 && damage >= lp}
	}
	return SolveBattlePhase(st, side, &bp, lookup)
}

func incomingLethal(st *state.BoardState, me uint8, lookup *CardLookup) bool {
	opp := 1 - me
	if st == nil || st.TurnPlayer != opp || st.Players[me].LP <= 0 || st.Winner >= 0 {
		return false
	}
	switch st.Phase {
	case protocol.PhaseMain1:
		if st.Turn == 1 {
			return false
		}
	case protocol.PhaseBattleStart, protocol.PhaseBattleStep, protocol.PhaseDamage, protocol.PhaseDamageCal, protocol.PhaseBattle:
	default:
		return false
	}
	if !st.PendingAttack || st.ActiveAttackerSeq < 0 || st.ActiveAttackerSeq >= 7 {
		return visibleBattle(st, opp, lookup).Lethal
	}
	next := *st
	a, ok := attackerAt(st, opp, uint8(st.ActiveAttackerSeq), 0, lookup)
	if ok {
		if i := st.AttackTargetSeq; i < 0 {
			if !a.prot.Has(ProtOpponentNoBattleDamage) {
				next.Players[me].LP -= a.atk
			}
		} else if i < 7 && st.Players[me].MZone[i] != nil {
			o := evaluateBattleOutcome(a, defenderAt(st, me, i, lookup))
			next.Players[me].LP -= max(0, o.damage)
			if o.destroyDefender {
				next.Players[me].MZone[i] = nil
			}
		}
	}
	next.Players[opp].MZone[st.ActiveAttackerSeq] = nil
	return next.Players[me].LP <= 0 || visibleBattle(&next, opp, lookup).Lethal
}

func activationRisk(ir carddb.EffectIR, st *state.BoardState, me uint8, lookup *CardLookup) float64 {
	if st == nil || ir.LPCost <= 0 || ir.LPCost >= st.Players[me].LP {
		return 0
	}
	remaining := st.Players[me].LP - ir.LPCost
	penalty := min(4.0, float64(ir.LPCost)/float64(remaining))
	if st.TurnPlayer != me {
		after := *st
		after.Players[me].LP = remaining
		if incomingLethal(&after, me, lookup) && !incomingLethal(st, me, lookup) && !ir.Flags.Has(carddb.IRDestroy|carddb.IRBanish|carddb.IRSpecialSummon|carddb.IRNegate) {
			penalty += 12
		}
	}
	return penalty
}

// Removal can stop a continuous effect, but popping a resolving Normal
// Spell/Trap alone spends a card without changing the chain's outcome.
func transientBackrow(cd *carddb.CardRecord) bool {
	return cd != nil && cd.Type&(protocol.TypeSpell|protocol.TypeTrap) != 0 && cd.Type&(protocol.TypeContinuous|protocol.TypeField|protocol.TypeEquip) == 0
}

func defensiveChainScore(st *state.BoardState, me uint8, cd *carddb.CardRecord, ir carddb.EffectIR, eff MonsterEffectMask, negate bool, lookup *CardLookup) (float64, bool) {
	if st == nil || cd == nil || negate || ir.Flags.Productive() {
		return 0, false
	}
	opp := 1 - me
	backrow := eff.Has(EffBackrowRemoval) || ir.Flags.Has(carddb.IRBackrowOnly)
	if backrow && len(st.CurrentChain) > 0 {
		top := st.CurrentChain[len(st.CurrentChain)-1]
		if top.Controller&1 == opp && uint32(top.Location) == protocol.LocationSZone && transientBackrow(lookup.Get(top.Code)) {
			for i, c := range st.Players[opp].SZone {
				if c != nil && uint32(i) != top.Sequence {
					return 0, false
				}
			}
			return -4, true
		}
	}
	if st.TurnPlayer != opp || ir.Flags.Has(carddb.IRBackrowOnly) {
		return 0, false
	}
	text := cd.LowerDesc()
	prevents := strings.Contains(text, "take no battle damage") || strings.Contains(text, "cannot declare an attack") || strings.Contains(text, "negate the attack") || strings.Contains(text, "end the battle phase")
	removes := !backrow && (ir.Flags.Has(carddb.IRDestroy|carddb.IRBanish) || eff.Has(EffNonDestructRemoval|EffControlSteal) || strings.Contains(text, "destroy that monster") || strings.Contains(text, "destroy all attack position monsters"))
	if (prevents || removes) && incomingLethal(st, me, lookup) {
		if prevents {
			return 25, true
		}
		return 20, true
	}
	return 0, false
}

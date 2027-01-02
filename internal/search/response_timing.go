package search

import (
	"encoding/binary"
	"slices"

	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

const crossout = 65681983

// Depending on the core and the prompt, our response can already be the
// newest chain link when the player selects a target or declares a name.
// Inspect only the immediately preceding link; an intervening effect matters.
func answeredLink(st *state.BoardState, me uint8) *state.ChainLink {
	i := len(st.CurrentChain) - 1
	if st.PendingEffect == 0 {
		if st.ResolvingLink() != nil {
			i = st.ResolvingChainIndex - 1
		}
		if i >= 0 && st.CurrentChain[i].Controller&1 == me {
			i--
		}
	}
	if i < 0 || st.CurrentChain[i].Controller&1 == me || st.CurrentChain[i].Negated {
		return nil
	}
	return &st.CurrentChain[i]
}

func targetsGraveCard(link *state.ChainLink, item protocol.SelectCardItem) bool {
	for _, target := range link.GraveTargets {
		if target.Code == item.Code && target.Loc.Controller == item.Loc.Controller && target.Loc.Sequence == item.Loc.Sequence {
			return true
		}
	}
	return false
}

// Crossout must banish a copy from our remaining Main Deck. Only our list
// and public cards are available here. The announcement's opcode filter is
// the final authority on which name can be declared.
func crossoutResponse(st *state.BoardState, pr *protocol.SelectChainPrompt, live *LiveContext, lookup *CardLookup, responses [][]byte) [][]byte {
	if pr.Forced || len(live.SelfMainDeck) == 0 {
		return responses
	}
	for i, ch := range pr.Chains {
		if ch.Code != crossout {
			continue
		}
		if n := len(st.CurrentChain); n > 0 {
			top := st.CurrentChain[n-1]
			if !top.Negated && top.Controller&1 != pr.Player()&1 && top.Code != 0 {
				id := canonicalCode(top.Code, lookup)
				for _, c := range st.DeterminizeRemainingDeck(pr.Player(), live.SelfMainDeck, nil) {
					if canonicalCode(c, lookup) == id {
						return responses
					}
				}
			}
		}
		if len(responses) > 1 {
			responses = slices.DeleteFunc(responses, func(resp []byte) bool { return len(resp) == 4 && binary.LittleEndian.Uint32(resp) == uint32(i) })
		}
	}
	return responses
}

// Price a response against the remaining targets and the links already
// committed. The opponent's private card identities are never needed.
func responseTiming(st *state.BoardState, me uint8, ch protocol.ChainItem, lookup *CardLookup) (float64, bool) {
	if st == nil || ch.Loc.Controller&1 != me {
		return 0, false
	}
	self, opp := &st.Players[me], &st.Players[1-me]
	theirTurn := st.TurnPlayer != me
	monsters := countMZone(*opp)
	field := monsters + countSZone(*opp)
	chain := st.CurrentChain
	var top *state.ChainLink
	if len(chain) > 0 {
		top = &chain[len(chain)-1]
	}
	responding := top != nil && top.Controller&1 != me && !top.Negated
	main := st.Phase == protocol.PhaseMain1 || st.Phase == protocol.PhaseMain2
	battle := st.Phase >= protocol.PhaseBattleStart && st.Phase <= protocol.PhaseBattle
	switch ch.Code {
	case ignisterAchichi:
		if !theirTurn && uint32(ch.Loc.Location) == protocol.LocationGrave {
			return -20, true
		}
	case terahertz:
		if uint32(ch.Loc.Location) == protocol.LocationMZone {
			return 20, true
		}
	case heartsCrypter:
		if uint32(ch.Loc.Location) == protocol.LocationMZone {
			if field == 0 {
				return -4, true
			}
			if theirTurn && (responding || monsters > 0) {
				return 19, true
			}
		}
	case crossout:
		if responding && top.Code != 0 {
			return 22, true
		}
		return 0, true
	case 24224830: // Called by the Grave
		if responding {
			if cd := lookup.Get(top.Code); cd != nil && cd.Type&protocol.TypeMonster != 0 && hasPiece(opp.Grave, top.Code) {
				return 25, true
			}
			for _, target := range top.GraveTargets {
				if target.Loc.Controller != 1-me || target.Loc.Sequence >= uint32(len(opp.Grave)) || opp.Grave[target.Loc.Sequence].Code != target.Code {
					continue
				}
				if cd := lookup.Get(target.Code); cd != nil && cd.Type&protocol.TypeMonster != 0 {
					return 16, true
				}
			}
		}
		return 0, true
	case 24068492, 18252559, 27053506, 91623717, 29843091, 12607053, 36361633, 62279055, 75249652, 37576645, 67443336:
		return burnTiming(st, me, ch.Code, monsters, field, battle)
	case returnia, mikailis, magnifica:
		if ch.Code == magnifica && optionIs(ch.Desc, magnifica, 1) {
			// Tag out only after spending the non-targeting banish, or
			// to escape removal. Don't give up the double attack for free.
			if responding && (st.ActivatedThisTurn[magnifica] > 0 || lookup.MonsterEffects(top.Code).Has(EffNonDestructRemoval|EffControlSteal)) {
				return 14, true
			}
			return 0, true
		}
		if ch.Code == returnia && self.LP <= 800 {
			return -10, true
		}
		if top != nil && top.Controller&1 == me {
			return 0, true
		}
		if monsters == 0 && (!responding || uint32(top.Location) != protocol.LocationSZone || transientBackrow(lookup.Get(top.Code))) && !battle && st.Phase != protocol.PhaseEnd {
			return 0, true
		}
		if monsters > 0 || field > 0 && (!theirTurn || responding || st.Phase == protocol.PhaseEnd) {
			if ch.Code == magnifica {
				return 16, true
			}
			if ch.Code == mikailis {
				return 14, true
			}
			return 12, true
		}
	case vadis:
		if self.LP <= 800 {
			return -10, true
		}
		if responding && (uint32(top.Location) == protocol.LocationGrave || lookup.MonsterEffects(top.Code).Has(EffGYDisruption)) {
			return 14, true
		}
		if theirTurn && (main || battle) && top == nil && monsters > 0 {
			return 6, true
		}
		return 0, true
	case martha, elis, stella, sophia, irene:
		// The sisters can rank up when the opponent moves graveyard cards.
		if uint32(ch.Loc.Location) == protocol.LocationMZone && theirTurn {
			return 17, true
		}
	case 95561146, 85888377: // Apophis traps: develop Serpent first; reserve the negate for a face-up card.
		if !theirTurn {
			return 7, true
		}
		if ch.Code == 95561146 && main {
			return 13, true
		}
		if responding && (uint32(top.Location) == protocol.LocationMZone || uint32(top.Location) == protocol.LocationSZone) {
			return 16, true
		}
		if (battle || st.Phase == protocol.PhaseMain2) && monsters > 0 {
			return 8, true
		}
		return 0, true
	case 83326048: // Dimensional Barrier cannot stop Links. Wait for evidence.
		if !theirTurn {
			return 0, true
		}
		if monsters >= 2 || responding && lookup.MonsterEffects(top.Code).Has(EffSummonSpell) {
			return 13, true
		}
		return 0, true
	case 30748475: // Daruma Karma Cannon
		if !theirTurn && monsters == 0 || top != nil && top.Controller&1 == me {
			return -2, true
		}
		if monsters >= 2 && (battle || monsters > countMZone(*self)) {
			return 16, true
		}
		if battle && st.PendingAttack && monsters != 0 {
			return 13, true
		}
		return 0, true
	case bigWelcome, welcomeLab:
		if uint32(ch.Loc.Location) != protocol.LocationSZone {
			return 0, false
		}
		if top != nil && top.Controller&1 == me {
			return 0, true
		}
		if ch.Code == welcomeLab {
			return 11, true
		}
		if faceUpCopy(self.MZone[:], lovelyLab) && field == 0 && !responding && theirTurn && !main {
			return 0, true
		}
		return 10, true
	case ladyLab:
		if uint32(ch.Loc.Location) == protocol.LocationMZone {
			return 16, true
		}
		return 8, true
	case chandra, stovie:
		if uint32(ch.Loc.Location) == protocol.LocationGrave {
			return 12, true
		}
		if accessible(self, bigWelcome) && accessible(self, welcomeLab) || top != nil && top.Controller&1 == me || len(self.Hand) == 2 && hasPiece(self.Hand, arianna) && !st.NormalSummonedThisTurn[me] {
			return 0, true
		}
		if theirTurn && len(self.Hand) > 1 && !accessible(self, bigWelcome) {
			return 10, true
		}
	case drones:
		// Keep the Main Monster Zone clear for the rest of the spell suite.
		if !battle && (!theirTurn || st.Phase != protocol.PhaseEnd) {
			return 0, true
		}
	case widow:
		if !responding && !battle && theirTurn {
			return 0, true
		}
		if responding && uint32(top.Location) == protocol.LocationMZone {
			return 15, true
		}
	}
	return 0, false
}

// Damage is counted at resolution, in reverse chain order. In particular,
// chain Ojama Trio above Just Desserts, not below it.
func burnTiming(st *state.BoardState, me uint8, code uint32, monsters, field int, battle bool) (float64, bool) {
	opp := &st.Players[1-me]
	chain := st.CurrentChain
	damage := 0
	switch code {
	case 24068492:
		damage = 500 * monsters // Just Desserts
	case 18252559:
		damage = 300 * field // Secret Blast
	case 27053506:
		damage = 200 * (field + len(opp.Hand)) // Secret Barrel
	case 91623717:
		damage = 400 * (len(chain) + 1) // Chain Strike
	case 29843091:
		for _, l := range chain {
			if l.Controller&1 == me && (l.Code == 24068492 || l.Code == 18252559 || l.Code == 27053506) {
				return 19, true
			}
		}
		if st.TurnPlayer != me && monsters >= 2 && len(chain) == 0 {
			return 9, true
		}
		return 0, true
	case 12607053, 36361633:
		if st.TurnPlayer == me || !battle || monsters == 0 {
			return 0, true
		}
		for _, l := range chain {
			if l.Controller&1 == me && (l.Code == 12607053 || l.Code == 36361633 || l.Code == 75249652 || l.Code == 62279055) {
				return 0, true
			}
		}
		return 11, true
	case 62279055, 75249652:
		if code == 75249652 {
			var recoil int32
			for _, m := range st.Players[1-me].MZone {
				if m != nil && (m.Position&protocol.PosFaceUpAttack) != 0 {
					recoil += max(0, m.BaseAttack)
				}
			}
			if recoil/2 >= st.Players[me].LP {
				return -10, true
			}
		}
		if st.PendingAttack || battle {
			return 18, true
		}
		return 0, true
	case 37576645:
		if len(chain) == 0 && st.Phase != protocol.PhaseEnd {
			return 0, true
		}
		return 8, true
	case 67443336:
		return 14, true
	}
	if opp.LP > 0 && damage >= int(opp.LP) {
		return 30, true
	}
	if code == 91623717 && len(chain) < 3 {
		return 0, true
	}
	if damage >= 1500 || damage >= 800 && (len(chain) >= 2 || battle || st.Phase == protocol.PhaseEnd) {
		return 9 + float64(damage)/500, true
	}
	if damage > 0 && accessible(&st.Players[me], 29843091) && monsters <= 2 && len(chain) > 0 && code != 91623717 {
		return 8, true
	}
	return 0, true
}

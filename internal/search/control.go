package search

import (
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// These effects depend on sequencing, target ownership or damage calculation,
// information the static role labels cannot express.
const (
	denkoSekka        = 13974207
	solemnAccusation  = 78114463
	inspectorBoarder  = 15397015
	fossilDyna        = 42009836
	thunderKing       = 71564252
	banisherRadiance  = 94853057
	moonMirrorShield  = 19508728
	magePower         = 83746708
	powerOfGuardians  = 1118137
	unitedWeStand     = 56747793
	cardOfDemise      = 59750328
	potOfDuality      = 98645731
	potOfExtravagance = 49238328
	timeTearing       = 19403423
	raigeki           = 12580477
	featherDuster     = 18144506
	heavyStorm        = 19613556
	lightningStorm    = 14532163
	solemnStrike      = 40605147
	solemnJudgment    = 41420027
	darkBribe         = 77538567
	mirrorForce       = 44095762
	evenlyMatched     = 15693423
	redReboot         = 23002292
)

func isCombatEquip(code uint32) bool {
	switch code {
	case moonMirrorShield, magePower, powerOfGuardians, unitedWeStand:
		return true
	}
	return false
}

func faceUpCopy(cards []*state.CardInstance, code uint32) bool {
	for _, m := range cards {
		if m != nil && m.Code == code && isFaceUpFieldCard(m) {
			return true
		}
	}
	return false
}

func hasEquip(st *state.BoardState, me uint8, seq uint32, code uint32) bool {
	if st == nil {
		return false
	}
	for _, s := range st.Players[me].SZone {
		if s != nil && s.Code == code && isFaceUpFieldCard(s) && s.EquipTarget.Controller == me && uint32(s.EquipTarget.Location) == protocol.LocationMZone && s.EquipTarget.Sequence == seq {
			return true
		}
	}
	return false
}

func hasBattleEquip(st *state.BoardState) bool {
	for p := range st.Players {
		for _, c := range st.Players[p].SZone {
			if c != nil && (c.Code == moonMirrorShield || c.Code == powerOfGuardians) && isFaceUpFieldCard(c) && uint32(c.EquipTarget.Location) == protocol.LocationMZone {
				return true
			}
		}
	}
	return false
}

func setBackrow(ps *state.PlayerState) int {
	n := 0
	for _, s := range ps.SZone[:5] {
		if s != nil && !isFaceUpFieldCard(s) {
			n++
		}
	}
	return n
}

// An empty field lets us activate Evenly Matched from hand at the end of
// battle. Leave the normal summon and sets for Main Phase 2. The trap itself
// counts as one card, so two opposing cards only give a one-for-one trade.
func canBreakBoardInBattle(st *state.BoardState, me uint8) bool {
	if st == nil || st.Phase != protocol.PhaseMain1 || st.Turn <= 1 {
		return false
	}
	own, opp := &st.Players[me], &st.Players[1-me]
	if countMZone(*own)+countSZone(*own) != 0 || countMZone(*opp)+countSZone(*opp) < 3 {
		return false
	}
	for _, c := range own.Hand {
		if c.Code == evenlyMatched {
			return true
		}
	}
	return false
}

func controlSummon(code uint32, st *state.BoardState, me uint8) (float64, bool) {
	if st == nil {
		return 0, false
	}
	own := &st.Players[me]
	if faceUpCopy(own.MZone[:], code) {
		return 0, false
	}
	switch code {
	case denkoSekka:
		if setBackrow(own) == 0 && setBackrow(&st.Players[1-me]) > 0 {
			return 17, true
		}
	case inspectorBoarder:
		// Boarder cannot follow another Normal Summon.
		return 13, true
	case fossilDyna:
		// Establish the lock before passing if we have battle protection.
		for _, c := range own.Hand {
			if isCombatEquip(c.Code) || c.Code == mirrorForce {
				return 12, true
			}
		}
		return 8.5, true
	case thunderKing:
		return 10, true
	case banisherRadiance:
		return 9, true
	}
	return 0, false
}

func controlActivation(a protocol.ActivatableCard, pr *protocol.SelectIdleCmdPrompt, st *state.BoardState, me uint8, lookup *CardLookup) (float64, bool) {
	if st == nil {
		return 0, false
	}
	own, opp := &st.Players[me], &st.Players[1-me]
	if uint32(a.Location) == protocol.LocationGrave {
		if a.Code == timeTearing && len(pr.Summonable) == 0 {
			return -1, true
		}
		return 0, false
	}
	switch a.Code {
	case potOfExtravagance:
		// Only legal at the very start of Main Phase 1.
		return 24, true
	case potOfDuality:
		// Duality must resolve before a search lock like Rai-Oh.
		return 16, true
	case timeTearing:
		return 15, true
	case cardOfDemise:
		// Demise prevents all damage for the rest of this turn and discards
		// the hand in the End Phase. Attack first and spend cards before drawing.
		if pr.CanBP && st.Turn > 1 {
			for _, m := range own.MZone {
				if m != nil && m.Position&protocol.PosFaceUpAttack != 0 && effectiveATK(m, lookup) > 0 {
					return -2, true
				}
			}
		}
		if len(pr.Summonable) > 0 || len(pr.SSetable) > 0 || len(pr.Activatables) > 1 {
			return 3, true
		}
		return 9, true
	case featherDuster:
		if countSZone(*opp) > 0 {
			return 20, true
		}
		return -3, true
	case heavyStorm:
		if countSZone(*opp) > countSZone(*own) {
			return 19, true
		}
		return -4, true
	case lightningStorm:
		if countSZone(*opp) > 0 {
			return 19, true
		}
		for _, m := range opp.MZone {
			if m != nil && m.Position&protocol.PosFaceUpAttack != 0 {
				return 18, true
			}
		}
		return -4, true
	case raigeki:
		for _, m := range opp.MZone {
			if m != nil {
				return 17, true
			}
		}
		return -4, true
	case moonMirrorShield, magePower, powerOfGuardians, unitedWeStand:
		best := -6.0
		for i, m := range own.MZone {
			if !isFaceUpFieldCard(m) {
				continue
			}
			if a.Code == moonMirrorShield && hasEquip(st, me, uint32(i), moonMirrorShield) {
				continue
			}
			best = 10
		}
		return best, true
	}
	return 0, false
}

func controlTarget(item protocol.SelectCardItem, me uint8, hint uint64, st *state.BoardState, lookup *CardLookup) (float64, bool) {
	if st == nil {
		return 0, false
	}
	if hint == protocol.HintMsgEquip && isCombatEquip(st.LastHintCardCode) && uint32(item.Loc.Location) == protocol.LocationMZone {
		// A boost spell may legally equip the opponent. Rank the actual
		// beneficiaries, spreading Shields and keeping useful locks alive.
		if item.Loc.Controller != me {
			return -60, true
		}
		seq := item.Loc.Sequence
		if seq >= 7 {
			return 0, false
		}
		m := st.Players[me].MZone[seq]
		if m == nil {
			return 0, false
		}
		sc := 10.0
		if hasEquip(st, me, seq, moonMirrorShield) {
			sc -= 8
		}
		if m.Position&protocol.PosFaceUpAttack == 0 {
			sc -= 4
		}
		if m.Code == fossilDyna {
			sc += 3
		}
		if m.Code == inspectorBoarder {
			sc += 1
		}
		if st.LastHintCardCode == moonMirrorShield {
			sc -= float64(effectiveATK(m, lookup)) / 1000
		}
		return sc, true
	}
	// An excavation can expose powerful but currently unusable duplicates.
	if hint == protocol.HintMsgAToHand && item.Loc.Controller == me && uint32(item.Loc.Location) == protocol.LocationDeck {
		link := st.ResolvingLink()
		if link == nil || link.Code != potOfDuality {
			return 0, false
		}
		own := &st.Players[me]
		needBody, needEquip := true, true
		for _, m := range own.MZone {
			if m != nil {
				needBody = false
			}
		}
		for _, c := range own.Hand {
			if cd := lookup.Get(c.Code); cd != nil && cd.Type&protocol.TypeMonster != 0 {
				needBody = false
			}
			if isCombatEquip(c.Code) {
				needEquip = false
			}
		}
		if needBody {
			if sc, ok := controlSummon(item.Code, st, me); ok {
				return 20 + sc, true
			}
		}
		if item.Code == denkoSekka && setBackrow(own) == 0 && setBackrow(&st.Players[1-me]) > 0 {
			return 19, true
		}
		if (item.Code == featherDuster || item.Code == lightningStorm) && countSZone(st.Players[1-me]) >= 2 {
			return 18, true
		}
		if item.Code == timeTearing && st.Turn <= 3 {
			return 15, true
		}
		if isCombatEquip(item.Code) && needEquip && !needBody {
			return 12, true
		}
		if item.Code == potOfDuality {
			return 1, true
		}
	}
	return 0, false
}

// Card-specific option IDs are stable across translations. Both the classic
// and EDOPro clients share this scorer.
func optionIs(opt uint64, code uint32, idx uint64) bool {
	return opt == uint64(code)<<20|idx || opt == uint64(code)<<4|idx
}

func controlOption(opt uint64, me uint8, st *state.BoardState, lookup *CardLookup) (float64, bool) {
	if st == nil {
		return 0, false
	}
	own, opp := &st.Players[me], &st.Players[1-me]
	switch {
	case optionIs(opt, potOfExtravagance, 1):
		// The 6-card cost draws two. The 3-card option only replaces the Pot.
		return 8, true
	case optionIs(opt, potOfExtravagance, 0):
		return 2, true
	case optionIs(opt, moonMirrorShield, 0), optionIs(opt, moonMirrorShield, 1):
		// Avoid drawing a recycled Shield onto an empty field instead of a monster.
		need := false
		for _, m := range own.MZone {
			if isFaceUpFieldCard(m) {
				need = true
			}
		}
		if optionIs(opt, moonMirrorShield, 0) == need {
			return 5, true
		}
		return 1, true
	case optionIs(opt, solemnAccusation, 2):
		// The lower-cost choice already negates the activation.
		return 6, true
	case optionIs(opt, lightningStorm, 0), optionIs(opt, lightningStorm, 1):
		monsterValue, spellValue := 0.0, float64(countSZone(*opp))
		for _, m := range opp.MZone {
			if m == nil || m.Position&protocol.PosFaceUpAttack == 0 || lookup.Protection(m.Code).Has(ProtUnaffected|ProtEffectIndestructible) {
				continue
			}
			monsterValue += 1
			if effectiveATK(m, lookup) >= 2500 {
				monsterValue += 0.6
			}
		}
		for _, c := range own.Hand {
			if c.Code == raigeki {
				monsterValue *= 0.2
			}
			if c.Code == featherDuster {
				spellValue *= 0.2
			}
		}
		if optionIs(opt, lightningStorm, 0) {
			return monsterValue, true
		}
		return spellValue, true
	}
	return 0, false
}

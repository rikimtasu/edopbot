package search

import (
	"slices"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// Prefer a cheap opening draw/search ahead of an exposed engine Spell. Only
// count hidden slots and public reveals, including reveals retained on shuffle.
func openingBaitBonus(st *state.BoardState, lookup *CardLookup, pr *protocol.SelectIdleCmdPrompt, play protocol.ActivatableCard) float64 {
	me := pr.PlayerID & 1
	if st == nil || lookup == nil || st.Turn != 1 || st.TurnPlayer != me || st.Phase != protocol.PhaseMain1 ||
		play.ClientMode != 0 || play.Controller != me || uint32(play.Location) != protocol.LocationHand ||
		st.Players[me].DeckCount < 2 || st.ActivatedThisTurn[ashBlossom] != 0 || st.ActivatedThisTurn[play.Code] != 0 {
		return 0
	}
	const upstart = 70368879
	rule := lookup.ChokePoints.Get(play.Code, lookup)
	if play.Code != upstart && (rule == nil || !rule.HoldBait) {
		return 0
	}
	for _, other := range pr.Activatables {
		if other.Code == play.Code || other.ClientMode != 0 || other.Controller != me || uint32(other.Location) != protocol.LocationHand || st.ActivatedThisTurn[other.Code] != 0 {
			continue
		}
		key := lookup.ChokePoints.Get(other.Code, lookup)
		if key == nil || !key.MustInterrupt || !slices.Contains(key.BestHandTraps, uint32(ashBlossom)) {
			continue
		}
		opp := 1 - me
		for _, card := range st.Players[opp].Hand {
			if card.Public && canonicalCode(card.Code, lookup) == ashBlossom {
				return 6
			}
		}
		hidden, known := opponentHandSlots(st, opp)
		for _, code := range known {
			if canonicalCode(code, lookup) == ashBlossom {
				return 6
			}
		}
		if hidden > 0 {
			return 3
		}
		break
	}
	return 0
}

const (
	ashBlossom = 14558127
	veiler     = 97268402
	imperm     = 10045474
	droll      = 94145021
	maxxC      = 23434538
	purulia    = 84192580
	fuwalos    = 42141493
	meowls     = 87126721
)

// The simulator can populate private slots. Only use cards the other player
// has shown and the public hand multiset retained after a shuffle.
func revealedSearchSpell(st *state.BoardState, lookup *CardLookup, opp uint8) bool {
	searches := func(code uint32) bool {
		c := lookup.Get(code)
		return c != nil && c.Type&protocol.TypeSpell != 0 &&
			c.EffectFor(0, uint8(protocol.LocationSZone)).Flags.Has(carddb.IRSearch|carddb.IRDraw)
	}
	for _, c := range st.Players[opp].Hand {
		if c.Public && searches(c.Code) {
			return true
		}
	}
	_, known := opponentHandSlots(st, opp)
	for _, code := range known {
		if searches(code) {
			return true
		}
	}
	return false
}

// Score only an offered response with a specific public prediction. Otherwise
// let the normal chain and choke-point scorer decide when to use it.
func predictedChainScore(st *state.BoardState, lookup *CardLookup, pr *protocol.SelectChainPrompt, ch protocol.ChainItem) (float64, bool) {
	me := pr.PlayerID & 1
	opp := 1 - me
	if st == nil || st.TurnPlayer != opp || st.ResolvingChainIndex != 0 || pr.Forced || pr.SpeCount == 0x7f ||
		ch.ClientMode != 0 || ch.Loc.Controller&1 != me || (st.Phase != protocol.PhaseMain1 && st.Phase != protocol.PhaseMain2) {
		return 0, false
	}
	if ch.Code == droll && len(st.CurrentChain) == 0 && st.LingeringDrawActive[me] == 0 && revealedSearchSpell(st, lookup, opp) {
		return 15, true
	}
	if len(st.CurrentChain) == 0 || (!isLingeringDrawHandtrap(ch.Code) && ch.Code != veiler && ch.Code != imperm) {
		return 0, false
	}
	top := st.CurrentChain[len(st.CurrentChain)-1]
	if top.Controller&1 != opp || top.Negated {
		return 0, false
	}
	ir := lookup.Get(top.Code).EffectFor(top.Desc, top.Location)
	if ch.Code == veiler || ch.Code == imperm {
		// Save Ash for the known Spell only when the offered field negate
		// must be able to target the current source.
		if len(st.CurrentChain) != 1 || uint32(top.Location) != protocol.LocationMZone || !ir.Flags.Has(carddb.IRDeckEffect) {
			return 0, false
		}
		for _, item := range pr.Chains {
			if item.Code != ashBlossom || item.ClientMode != 0 || item.Loc.Controller&1 != me || !revealedSearchSpell(st, lookup, opp) {
				continue
			}
			live := false
			for seq, c := range st.Players[opp].MZone {
				if c == nil || c.Position&protocol.PosFaceUp == 0 {
					continue
				}
				if uint32(seq) != top.Sequence || c.Code != top.Code || c.Status&protocol.StatusDisabled != 0 {
					return 0, false
				}
				live = true
			}
			return 16, live
		}
		return 0, false
	}
	for _, link := range st.CurrentChain {
		if link.Controller&1 == me && link.Code == ch.Code || link.Code == droll && !link.Negated {
			return 0.2, true
		}
	}
	if n := st.Players[me].DeckCount; n > 0 && n <= 18 {
		return 0.2, true
	}
	// Two locations within the same group still predict the same Mulcharmy.
	var match uint32
	switch src := ir.SummonSources; {
	case src == 0:
		return 0, false
	case src == protocol.LocationHand:
		match = purulia
	case src&^(protocol.LocationDeck|protocol.LocationExtra) == 0:
		match = fuwalos
	case src&^(protocol.LocationGrave|protocol.LocationRemoved) == 0:
		match = meowls
	default:
		return 0, false
	}
	if ch.Code == match || ch.Code == maxxC {
		return 15, true
	}
	return 0.5, true // Below passing: this summon won't give us a draw.
}

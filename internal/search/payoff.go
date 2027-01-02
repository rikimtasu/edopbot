package search

import (
	"encoding/binary"

	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

const (
	sharvara         = 41165831
	detonator        = 34909328
	typhon           = 93039339
	infinityDragon   = 10443957
	cyberdarkChimera = 5370235
	iceRyzeal        = 8633261
	swordRyzeal      = 35844557
	alembertian      = 85692042
)

// payoffResponse refines a single tactical choice using only the acting
// player's view. Keep cancellations, phase changes and chain windows intact.
func payoffResponse(st *state.BoardState, p protocol.Prompt, proposed []byte) []byte {
	if st == nil || p == nil || p.Player() > 1 {
		return proposed
	}
	me := p.Player()
	switch q := p.(type) {
	case *protocol.SelectCardPrompt:
		if q.Cancelable || q.Min != 1 || q.Max != 1 || len(q.Cards) < 2 || len(proposed) != 12 || binary.LittleEndian.Uint32(proposed) != 0 || binary.LittleEndian.Uint32(proposed[4:]) != 1 {
			return proposed
		}
		idx := int(binary.LittleEndian.Uint32(proposed[8:]))
		if idx < 0 || idx >= len(q.Cards) {
			return proposed
		}
		link := st.ResolvingLink()
		if link == nil || link.Controller != me || link.Negated {
			return proposed
		}
		hint := st.LastSelectHint[me]
		var target, location uint32
		switch link.Code {
		case iceRyzeal:
			if hint == protocol.HintMsgSpSummon && st.Turn == 1 && st.TurnPlayer == me && st.ActivatedThisTurn[swordRyzeal] == 0 {
				target, location = swordRyzeal, protocol.LocationDeck
			}
		case 26236560, 31588572, 53624265, 53417695, 54807656: // Unchained Twins, Escape, Wailing
			// Summon from the deck, preserving the hand. Sharvara can set
			// an Unchained spell/trap when it later goes to the graveyard.
			if hint == protocol.HintMsgSpSummon {
				target, location = sharvara, protocol.LocationDeck
			}
		case 80801743: // Abominable Chamber
			if hint == protocol.HintMsgSpSummon {
				target, location = sharvara, protocol.LocationGrave
			}
		case 60394026: // Ryzeal Plugin: choose which Rank 4 gets the material
			target, location = detonator, protocol.LocationMZone
		case 45852939: // Eclipse Twins: revive the interaction
			if hint == protocol.HintMsgSpSummon {
				target, location = detonator, protocol.LocationGrave
			}
		}
		selected := q.Cards[idx]
		// If the same monster is also offered from the deck, keep the
		// hand copy as follow-up. Never do this for a cost or material.
		keepHand := hint == protocol.HintMsgSpSummon && uint32(selected.Loc.Location) == protocol.LocationHand && selected.Code != 0
		if target == 0 && !keepHand {
			return proposed
		}
		pick, copyInDeck := -1, -1
		for i, c := range q.Cards {
			if c.Loc.Controller != me {
				return proposed
			}
			if keepHand && c.Code == selected.Code && uint32(c.Loc.Location) == protocol.LocationDeck && copyInDeck < 0 {
				copyInDeck = i
			}
			if target != 0 && c.Code == target && uint32(c.Loc.Location) == location && pick < 0 {
				pick = i
			}
		}
		if pick >= 0 && (selected.Code != target || uint32(selected.Loc.Location) != location) {
			return protocol.EncodeCardListResponse([]uint32{uint32(pick)})
		}
		if copyInDeck >= 0 {
			return protocol.EncodeCardListResponse([]uint32{uint32(copyInDeck)})
		}
	case *protocol.SelectIdleCmdPrompt:
		if len(proposed) != 4 || st.TurnPlayer != me || (st.Phase != protocol.PhaseMain1 && st.Phase != protocol.PhaseMain2) || len(st.CurrentChain) != 0 {
			return proposed
		}
		cmd := binary.LittleEndian.Uint32(proposed)
		i := int(cmd >> 16)
		if st.Turn == 1 && st.LingeringDrawActive[1-me] == 0 && cmd&0xffff == 1 && i < len(q.SpSummonable) && q.SpSummonable[i].Controller == me {
			chosen := q.SpSummonable[i]
			// Only a normal summon of Ice triggers its summon from the Deck.
			if chosen.Code == iceRyzeal && uint32(chosen.Location) == protocol.LocationHand && st.ActivatedThisTurn[iceRyzeal] == 0 {
				for j, c := range q.Summonable {
					if c.Code == iceRyzeal && c.Controller == me && uint32(c.Location) == protocol.LocationHand {
						return protocol.EncodeCmdResponse(0, uint16(j))
					}
				}
			}
			if chosen.Code == alembertian && uint32(chosen.Location) == protocol.LocationExtra {
				for j, c := range q.SpSummonable {
					if c.Code == detonator && c.Controller == me && uint32(c.Location) == protocol.LocationExtra {
						return protocol.EncodeCmdResponse(1, uint16(j))
					}
				}
			}
		}
		extra := cmd&0xffff == 1 && i < len(q.SpSummonable) && q.SpSummonable[i].Controller == me && uint32(q.SpSummonable[i].Location) == protocol.LocationExtra
		setup := cmd&0xffff == 5 && i < len(q.Activatables) && q.Activatables[i].Controller == me && q.Activatables[i].ClientMode == 0 && (uint32(q.Activatables[i].Location) == protocol.LocationHand || uint32(q.Activatables[i].Location) == protocol.LocationGrave)
		if !extra && !setup {
			return proposed
		}
		// Take a live board effect before spending the monster as material.
		var monster, faceUp, attack bool
		for _, opp := range st.Players[1-me].MZone {
			if opp == nil {
				continue
			}
			monster = true
			faceUp = faceUp || opp.Position&protocol.PosFaceUp != 0
			attack = attack || opp.Position&protocol.PosFaceUpAttack != 0
		}
		fieldEffect := false
		for j, c := range q.Activatables {
			if c.Controller != me || c.ClientMode != 0 || uint32(c.Location) != protocol.LocationMZone || st.ActivatedThisTurn[c.Code] > 0 {
				continue
			}
			fieldEffect = true
			switch {
			case c.Code == cyberdarkChimera && extra,
				c.Code == typhon && monster,
				c.Code == infinityDragon && extra && attack,
				c.Code == 86066372 && monster: // Accesscode Talker
				return protocol.EncodeCmdResponse(5, uint16(j))
			}
		}
		// The alternative Xyz summon locks further summons. Use it to contest
		// an established board only when no normal summon or field play waits.
		if extra && faceUp && !fieldEffect && len(q.Summonable) == 0 && st.LingeringDrawActive[1-me] == 0 {
			switch q.SpSummonable[i].Code {
			case 71607202, 73639099: // Muckraker, Traptrix Sera
				for j, c := range q.SpSummonable {
					if c.Code == typhon && c.Controller == me && uint32(c.Location) == protocol.LocationExtra {
						return protocol.EncodeCmdResponse(1, uint16(j))
					}
				}
			}
		}
	}
	return proposed
}

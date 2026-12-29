package search

import (
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// Headless games can populate Code even for private slots. Use the same
// visibility rules for belief, archetype matching and shadow inventories.
func publicCard(c *state.CardInstance) bool {
	return c != nil && c.Position&protocol.PosFaceDown == 0 && (c.Public || c.Position&protocol.PosFaceUp != 0)
}

func visitPublicCards(ps *state.PlayerState, visit func(uint32)) {
	for _, c := range ps.Hand {
		if c.Public && c.Code != 0 {
			visit(c.Code)
		}
	}
	for _, zone := range [][]*state.CardInstance{ps.MZone[:], ps.SZone[:]} {
		for _, c := range zone {
			if publicCard(c) && c.Code != 0 {
				visit(c.Code)
			}
		}
	}
	for _, c := range ps.Grave {
		if c.Code != 0 {
			visit(c.Code)
		}
	}
	for _, zone := range [][]state.CardInstance{ps.Removed, ps.Extra} {
		for i := range zone {
			if publicCard(&zone[i]) && zone[i].Code != 0 {
				visit(zone[i].Code)
			}
		}
	}
}

// A revealed card can have a known identity but no known slot after a
// shuffle. Pin those copies when sampling, without duplicating public slots.
func opponentHandSlots(st *state.BoardState, opp uint8) (hidden int, pinned []uint32) {
	var visible map[uint32]int
	if len(st.OppKnownHand[opp]) > 0 {
		visible = make(map[uint32]int)
	}
	for _, c := range st.Players[opp].Hand {
		if !c.Public || c.Code == 0 {
			hidden++
		} else if visible != nil {
			visible[c.Code]++
		}
	}
	for _, code := range st.OppKnownHand[opp] {
		if len(pinned) == hidden {
			break
		}
		if code == 0 {
			continue
		}
		if visible[code] > 0 {
			visible[code]--
		} else {
			pinned = append(pinned, code)
		}
	}
	return hidden, pinned
}

// Inferred inventories already exclude revealed copies. Only the generic
// fallback pool needs to be depleted before dealing a hidden hand.
func visibleInventory(ps *state.PlayerState) []uint32 {
	var codes []uint32
	visitPublicCards(ps, func(code uint32) { codes = append(codes, code) })
	return codes
}

package search

import (
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestPlacementAvoidsAnimaEMZColumnsAndOppLinkArrows(t *testing.T) {
	st := state.NewBoardState()
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			900001: {
				ID:         900001,
				Name:       "Opponent Top-Arrow Link",
				Type:       protocol.TypeMonster | protocol.TypeLink,
				LinkMarker: linkMarkerTop | linkMarkerBottom,
			},
		},
	}
	// Opponent controls a Link monster in their EMZ 5 (which sits above our seq=3).
	st.Players[1].MZone[5] = &state.CardInstance{
		Code:     900001,
		Position: protocol.PosFaceUpAttack,
		Public:   true,
	}

	pr := &protocol.SelectPlacePrompt{Type: protocol.MsgSelectPlace, PlayerID: 0, Count: 1}
	safeOuter := scorePlaceSelection(pr, []byte{0, byte(protocol.LocationMZone), 0}, 0, st, lookup)
	animaCol1 := scorePlaceSelection(pr, []byte{0, byte(protocol.LocationMZone), 1}, 0, st, lookup)
	oppArrowCol3 := scorePlaceSelection(pr, []byte{0, byte(protocol.LocationMZone), 3}, 0, st, lookup)

	if !(safeOuter > animaCol1) {
		t.Fatalf("expected outer MMZ (seq=0, %.2f) to beat EMZ-facing column (seq=1, %.2f)", safeOuter, animaCol1)
	}
	if !(animaCol1 > oppArrowCol3) {
		t.Fatalf("expected open EMZ column (seq=1, %.2f) to beat opponent Link-arrow target (seq=3, %.2f)", animaCol1, oppArrowCol3)
	}
}

func TestDisfieldPrioritizesOpponentPendulumAndLinkZones(t *testing.T) {
	st := state.NewBoardState()
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			900002: {
				ID:   900002,
				Name: "Opponent Pendulum Scale",
				Type: protocol.TypeMonster | protocol.TypePendulum,
			},
			900003: {
				ID:         900003,
				Name:       "Opponent Link",
				Type:       protocol.TypeMonster | protocol.TypeLink,
				LinkMarker: linkMarkerBottom,
			},
		},
	}
	st.Players[1].SZone[0] = &state.CardInstance{Code: 900002, Position: protocol.PosFaceUp, Public: true}
	st.Players[1].MZone[5] = &state.CardInstance{Code: 900003, Position: protocol.PosFaceUpAttack, Public: true}

	pr := &protocol.SelectPlacePrompt{Type: protocol.MsgSelectDisfield, PlayerID: 0, Count: 1}
	selfZone := scorePlaceSelection(pr, []byte{0, byte(protocol.LocationMZone), 0}, 0, st, lookup)
	oppPlainSZone := scorePlaceSelection(pr, []byte{1, byte(protocol.LocationSZone), 2}, 0, st, lookup)
	oppPendZone := scorePlaceSelection(pr, []byte{1, byte(protocol.LocationSZone), 4}, 0, st, lookup)
	oppLinkedMMZ := scorePlaceSelection(pr, []byte{1, byte(protocol.LocationMZone), 1}, 0, st, lookup)
	oppUnlinkedMMZ := scorePlaceSelection(pr, []byte{1, byte(protocol.LocationMZone), 0}, 0, st, lookup)

	if !(oppPendZone > oppPlainSZone && oppPlainSZone > selfZone) {
		t.Fatalf("expected opp Pendulum zone (%.2f) > opp plain SZone (%.2f) > self zone (%.2f)", oppPendZone, oppPlainSZone, selfZone)
	}
	if !(oppLinkedMMZ > oppUnlinkedMMZ) {
		t.Fatalf("expected opp linked MMZ (%.2f) > opp unlinked MMZ (%.2f)", oppLinkedMMZ, oppUnlinkedMMZ)
	}
}

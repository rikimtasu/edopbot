package state

import (
	"testing"

	"edopbot/internal/protocol"
)

func buildBenchBoardState() *BoardState {
	bs := NewBoardState()
	bs.Turn = 3
	bs.TurnPlayer = 0
	bs.Phase = protocol.PhaseMain1
	bs.AttackedThisTurn[0] = true
	bs.ActivatedThisTurn[1001] = 1
	bs.ActivatedThisTurn[1002] = 2
	bs.ActivatedEffectsThisTurn[1001<<4] = 1
	bs.SpecialSummonedThisTurn[1001] = 1
	bs.CurrentChain = []ChainLink{
		{Code: 1001, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0, Desc: 1001 << 4},
		{Code: 2001, Controller: 1, Location: uint8(protocol.LocationHand), Sequence: 1, Desc: 2001 << 4},
	}
	for p := 0; p < 2; p++ {
		ps := &bs.Players[p]
		ps.LP = 6500
		ps.DeckCount = 28
		for i := 0; i < 5; i++ {
			c := &CardInstance{
				Code: uint32(1000 + p*100 + i), Type: protocol.TypeMonster | protocol.TypeEffect,
				Level: 8, Attack: 2800, Defense: 2200, BaseAttack: 2800, BaseDefense: 2200,
				Position: protocol.PosFaceUpAttack, Public: true,
			}
			if i == 2 {
				c.Overlays = []uint32{5001, 5002}
				c.OverlayCount = 2
			}
			ps.MZone[i] = c
		}
		for i := 0; i < 3; i++ {
			ps.SZone[i] = &CardInstance{
				Code: uint32(2000 + p*100 + i), Type: protocol.TypeTrap,
				Position: protocol.PosFaceDownDefense,
			}
		}
		for i := 0; i < 5; i++ {
			ps.Hand = append(ps.Hand, CardInstance{Code: uint32(3000 + i), Type: protocol.TypeMonster})
		}
		for i := 0; i < 10; i++ {
			ps.Grave = append(ps.Grave, CardInstance{Code: uint32(4000 + i), Type: protocol.TypeMonster, Public: true})
		}
		for i := 0; i < 15; i++ {
			ps.Extra = append(ps.Extra, CardInstance{Code: uint32(6000 + i), Type: protocol.TypeMonster | protocol.TypeLink})
		}
		bs.OppKnownHand[p] = []uint32{3001, 3002}
	}
	for i := 0; i < 20; i++ {
		bs.RecordAction([]byte{byte(i), 0, 0, 0})
	}
	return bs
}

func BenchmarkBoardStateClone(b *testing.B) {
	bs := buildBenchBoardState()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = bs.Clone()
	}
}

func BenchmarkBoardStateHash(b *testing.B) {
	bs := buildBenchBoardState()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = bs.StateHash()
	}
}

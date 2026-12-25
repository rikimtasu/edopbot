package main

import (
	"testing"

	"edopbot/internal/protocol"
)

func TestParseLuaPuzzleStandard(t *testing.T) {
	sample := `
-- Sample EDOPro Lethal Puzzle
Debug.SetAIName("PuzzleAI")
Debug.ReloadFieldBegin(DUEL_ATTACK_FIRST_TURN+DUEL_SIMPLE_AI)
Debug.SetPlayerInfo(0, 1000, 0, 0)
Debug.SetPlayerInfo(1, 3000, 0, 0)
Debug.AddCard(89631139, 0, 0, LOCATION_MZONE, 2, POS_FACEUP_ATTACK)
Debug.AddCard(14558127, 0, 0, LOCATION_HAND, 0, POS_FACEDOWN)
Debug.AddCard(46986414, 1, 1, LOCATION_MZONE, 2, POS_FACEUP_DEFENSE)
Debug.ReloadFieldEnd()
aux.BeginPuzzle()
`
	p, err := ParseLuaPuzzle("sample.lua", "sample.lua", sample)
	if err != nil {
		t.Fatalf("ParseLuaPuzzle failed: %v", err)
	}
	if p.Skipped {
		t.Fatalf("expected puzzle not to be skipped, got reason=%q", p.SkipReason)
	}
	if (p.StateCfg.Flags & protocol.DuelAttackFirstTurn) == 0 {
		t.Fatalf("expected DuelAttackFirstTurn flag set for DUEL_ATTACK_FIRST_TURN puzzle, got 0x%x", p.StateCfg.Flags)
	}
	if p.StateCfg.LP[0] != 1000 || p.StateCfg.LP[1] != 3000 {
		t.Fatalf("unexpected LP: %+v", p.StateCfg.LP)
	}
	if len(p.StateCfg.Cards) != 3 {
		t.Fatalf("expected 3 cards, got %d", len(p.StateCfg.Cards))
	}
	if p.StateCfg.Cards[0].Code != 89631139 || p.StateCfg.Cards[0].Loc != protocol.LocationMZone || p.StateCfg.Cards[0].Pos != protocol.PosFaceUpAttack {
		t.Fatalf("unexpected card 0: %+v", p.StateCfg.Cards[0])
	}
	if p.StateCfg.Cards[2].Con != 1 || p.StateCfg.Cards[2].Pos != protocol.PosFaceUpDefense {
		t.Fatalf("unexpected card 2: %+v", p.StateCfg.Cards[2])
	}
}

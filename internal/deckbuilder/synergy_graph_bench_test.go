package deckbuilder

import (
	"fmt"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

func buildBenchSynergyLookup(nCards int) *search.CardLookup {
	races := []uint64{0x1, 0x2, 0x4, 0x8, 0x10, 0x20, 0x40, 0x80, 0x100, 0x200}
	attrs := []uint32{0x1, 0x2, 0x4, 0x8, 0x10, 0x20}
	cards := make(map[uint32]*carddb.CardRecord, nCards)
	for i := 0; i < nCards; i++ {
		id := uint32(10000 + i)
		sc := uint16(1 + (i % 80))
		desc := "Once per turn: You can target 1 card on the field; destroy it."
		switch i % 10 {
		case 0:
			desc = "Add 1 Level 4 or lower Warrior monster from your Deck to your hand."
		case 1:
			desc = "Special Summon 1 Level 3 or lower DARK monster from your Deck."
		case 2:
			desc = "Send 1 Dragon monster from your Deck to the GY."
		case 3:
			desc = "If this card is sent to the GY: Add 1 card from your Deck to your hand."
		case 4:
			desc = "If this card is discarded: Draw 1 card."
		case 5:
			desc = "If this card is banished: Special Summon this card."
		case 6:
			desc = "If this card is destroyed by card effect: Special Summon 1 monster from your Deck."
		}
		cd := &carddb.CardRecord{
			ID:        id,
			OT:        3,
			Name:      fmt.Sprintf("SynCard_%04d", i),
			Type:      protocol.TypeMonster | protocol.TypeEffect,
			Race:      races[i%len(races)],
			Attribute: attrs[i%len(attrs)],
			Level:     uint32(1 + (i % 10)),
			Setcodes:  [4]uint16{sc},
			Desc:      desc,
			Analysis: carddb.ScriptAnalysis{
				ListedSeries: []uint16{sc},
			},
		}
		if i%12 == 0 {
			cd.RoleMask = carddb.RoleStarter
			cd.Scores[carddb.IdxStarter] = 0.85
		} else if i%7 == 0 {
			cd.RoleMask = carddb.RoleExtender
			cd.Scores[carddb.IdxExtender] = 0.75
		}
		cd.InitTextCache()
		cards[id] = cd
	}
	return &search.CardLookup{
		Cards:            cards,
		Protections:      map[uint32]search.ProtectionMask{},
		MonsterEffectMap: map[uint32]search.MonsterEffectMask{},
	}
}

func BenchmarkBuildCardInteractionGraph(b *testing.B) {
	lookup := buildBenchSynergyLookup(3000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		g := BuildCardInteractionGraph(lookup, nil)
		if len(g.Out) == 0 {
			b.Fatal("expected non-empty graph")
		}
	}
}

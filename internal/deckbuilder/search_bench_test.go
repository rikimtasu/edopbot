package deckbuilder

import (
	"fmt"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

func buildBenchSearchIndex(nCards int) *SearchIndex {
	races := []uint64{0x1, 0x2, 0x4, 0x8, 0x10, 0x20, 0x40, 0x80}
	attrs := []uint32{0x1, 0x2, 0x4, 0x8, 0x10, 0x20}
	cards := make(map[uint32]*carddb.CardRecord, nCards)
	for i := 0; i < nCards; i++ {
		id := uint32(10000 + i)
		desc := "Target 1 card on the field; destroy it. Add 1 monster from your Deck to your hand."
		if i%3 == 0 {
			desc = "Special Summon 1 Dragon monster from your Deck or GY. You can only use this effect once per turn."
		}
		cd := &carddb.CardRecord{
			ID:        id,
			OT:        3,
			Name:      fmt.Sprintf("Dragon Knight %04d", i),
			Type:      protocol.TypeMonster | protocol.TypeEffect,
			Race:      races[i%len(races)],
			Attribute: attrs[i%len(attrs)],
			Level:     uint32(1 + (i % 10)),
			ATK:       int32(500 + (i%10)*300),
			DEF:       int32(400 + (i%8)*300),
			Desc:      desc,
		}
		if i%5 == 0 {
			cd.RoleMask = carddb.RoleStarter | carddb.RoleExtender
			cd.Scores[carddb.IdxStarter] = 0.85
		}
		if i%11 == 0 {
			cd.RoleMask |= carddb.RoleHandTrap
			cd.Scores[carddb.IdxHandTrap] = 0.90
		}
		cards[id] = cd
	}
	lookup := &search.CardLookup{
		Cards:            cards,
		Protections:      map[uint32]search.ProtectionMask{},
		MonsterEffectMap: map[uint32]search.MonsterEffectMask{},
	}
	return NewSearchIndex(lookup, nil)
}

func BenchmarkSearchCardsIndexed_Broad(b *testing.B) {
	idx := buildBenchSearchIndex(8000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp := SearchCardsIndexed(idx, CardSearchQuery{
			Query: "dragon",
			Mode:  "all",
			Limit: 50,
		})
		if resp.TotalMatches == 0 || len(resp.Results) == 0 {
			b.Fatal("expected matches")
		}
	}
}

func BenchmarkSearchCardsIndexed_Browse(b *testing.B) {
	idx := buildBenchSearchIndex(8000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp := SearchCardsIndexed(idx, CardSearchQuery{
			Query: "",
			Limit: 50,
		})
		if resp.TotalMatches == 0 || len(resp.Results) == 0 {
			b.Fatal("expected matches")
		}
	}
}

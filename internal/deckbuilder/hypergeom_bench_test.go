package deckbuilder

import (
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

func buildBenchDeckAndLookup() (*Deck, *search.CardLookup) {
	cards := make(map[uint32]*carddb.CardRecord, 25)
	for i := 0; i < 15; i++ {
		id := uint32(1000 + i)
		cd := &carddb.CardRecord{
			ID:    id,
			Name:  "Archetype Card",
			Type:  protocol.TypeMonster | protocol.TypeEffect,
			Level: 4,
			ATK:   1800,
			DEF:   1200,
			Desc:  "If this card is Normal Summoned: You can add 1 Archetype monster from your Deck to your hand. You can only use this effect of \"Archetype Card\" once per turn.",
		}
		switch {
		case i < 4:
			cd.RoleMask = carddb.RoleStarter
			cd.Scores[carddb.IdxStarter] = 0.9
		case i < 8:
			cd.RoleMask = carddb.RoleExtender
			cd.Scores[carddb.IdxExtender] = 0.8
		case i < 12:
			cd.RoleMask = carddb.RoleHandTrap
			cd.Scores[carddb.IdxHandTrap] = 0.9
		default:
			cd.RoleMask = carddb.RoleBoardBreaker
			cd.Scores[carddb.IdxBoardBreaker] = 0.8
		}
		cd.InitTextCache()
		cards[id] = cd
	}
	lookup := &search.CardLookup{
		Cards:            cards,
		Protections:      map[uint32]search.ProtectionMask{},
		MonsterEffectMap: map[uint32]search.MonsterEffectMask{},
	}
	d := &Deck{}
	for i := 0; i < 13; i++ {
		id := uint32(1000 + i)
		d.Main = append(d.Main, id, id, id)
	}
	d.Main = append(d.Main, 1013)
	return d, lookup
}

func BenchmarkHypergeomAtLeast(b *testing.B) {
	var sink float64
	for i := 0; i < b.N; i++ {
		sink += HypergeomAtLeast(40, 12, 5, 1)
		sink += HypergeomAtLeast(40, 12, 6, 2)
	}
	_ = sink
}

func BenchmarkHypergeomAtLeastBothExact(b *testing.B) {
	var sink float64
	for i := 0; i < b.N; i++ {
		sink += HypergeomAtLeastBothExact(40, 12, 9, 3, 5)
		sink += HypergeomAtLeastBothExact(40, 12, 9, 3, 6)
	}
	_ = sink
}

func BenchmarkAnalyzeDeck(b *testing.B) {
	d, lookup := buildBenchDeckAndLookup()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = AnalyzeDeck(d, lookup)
	}
}

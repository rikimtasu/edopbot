package deckbuilder

import (
	"fmt"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

func buildBenchSmallWorldDeckAndLookup(nExternal int) (*Deck, *search.CardLookup) {
	races := []uint64{0x1, 0x2, 0x4, 0x8, 0x10, 0x20, 0x40, 0x80, 0x100, 0x200, 0x2000, 0x1000000}
	attrs := []uint32{0x1, 0x2, 0x4, 0x8, 0x10, 0x20}
	cards := make(map[uint32]*carddb.CardRecord, nExternal+16)

	d := &Deck{}
	for i := 0; i < 10; i++ {
		id := uint32(1000 + i)
		cd := &carddb.CardRecord{
			ID:        id,
			OT:        3,
			Name:      fmt.Sprintf("DeckMon_%02d", i),
			Type:      protocol.TypeMonster | protocol.TypeEffect,
			Race:      races[i%len(races)],
			Attribute: attrs[i%len(attrs)],
			Level:     uint32(1 + (i % 8)),
			ATK:       int32(500 + (i%6)*300),
			DEF:       int32(400 + (i%5)*300),
		}
		if i < 3 {
			cd.RoleMask = carddb.RoleStarter
		} else if i < 6 {
			cd.RoleMask = carddb.RoleExtender
		} else {
			cd.RoleMask = carddb.RoleHandTrap
		}
		cards[id] = cd
		d.Main = append(d.Main, id, id, id)
	}

	for i := 0; i < nExternal; i++ {
		id := uint32(100000 + i)
		cd := &carddb.CardRecord{
			ID:        id,
			OT:        3,
			Name:      fmt.Sprintf("ExtMon_%05d", i),
			Type:      protocol.TypeMonster | protocol.TypeEffect,
			Race:      races[(i*7)%len(races)],
			Attribute: attrs[(i*5)%len(attrs)],
			Level:     uint32(1 + ((i * 3) % 10)),
			ATK:       int32(((i * 11) % 15) * 200),
			DEF:       int32(((i * 13) % 15) * 200),
		}
		if i%25 == 0 {
			cd.RoleMask = carddb.RoleHandTrap
		} else if i%17 == 0 {
			cd.RoleMask = carddb.RoleStarter
		}
		cards[id] = cd
	}

	lookup := &search.CardLookup{
		Cards:            cards,
		Protections:      map[uint32]search.ProtectionMask{},
		MonsterEffectMap: map[uint32]search.MonsterEffectMask{},
	}
	return d, lookup
}

func BenchmarkAnalyzeSmallWorld(b *testing.B) {
	d, lookup := buildBenchSmallWorldDeckAndLookup(8000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rep := AnalyzeSmallWorld(d, nil, lookup, nil, 15)
		if len(rep.ExternalBridges) == 0 {
			b.Fatal("expected external bridges")
		}
	}
}

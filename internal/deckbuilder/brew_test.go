package deckbuilder

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

func TestBrewDecksNovelHybridAndSeedCard(t *testing.T) {
	const raceFiend uint64 = 0x8

	cards := make(map[uint32]*carddb.CardRecord)
	// Setcode 0x0101 "Shadow" (DARK Fiend Lv4 + discard enabler)
	cards[2001] = &carddb.CardRecord{ID: 2001, OT: 3, Setcodes: [4]uint16{0x0101}, Type: protocol.TypeMonster | protocol.TypeEffect, Attribute: protocol.AttributeDark, Race: raceFiend, Level: 4, Name: "Shadow Caller", Desc: "You can discard 1 card; add 1 DARK Fiend monster from your Deck to your hand.", RoleMask: carddb.RoleStarter | carddb.RoleExtender}
	cards[2002] = &carddb.CardRecord{ID: 2002, OT: 3, Setcodes: [4]uint16{0x0101}, Type: protocol.TypeMonster | protocol.TypeEffect, Attribute: protocol.AttributeDark, Race: raceFiend, Level: 4, Name: "Shadow Runner", Desc: "Special Summon this card from your hand.", RoleMask: carddb.RoleExtender}
	cards[2003] = &carddb.CardRecord{ID: 2003, OT: 3, Setcodes: [4]uint16{0x0101}, Type: protocol.TypeSpell, Name: "Shadow Pact", Desc: "Add 1 Shadow monster from your Deck to your hand.", RoleMask: carddb.RoleStarter}

	// Setcode 0x0202 "Abyss" (DARK Fiend Lv4 + discard trigger payoff)
	cards[3001] = &carddb.CardRecord{ID: 3001, OT: 3, Setcodes: [4]uint16{0x0202}, Type: protocol.TypeMonster | protocol.TypeEffect, Attribute: protocol.AttributeDark, Race: raceFiend, Level: 4, Name: "Abyss Echo", Desc: "If this card is discarded: Special Summon this card.", RoleMask: carddb.RoleExtender}
	cards[3002] = &carddb.CardRecord{ID: 3002, OT: 3, Setcodes: [4]uint16{0x0202}, Type: protocol.TypeMonster | protocol.TypeEffect, Attribute: protocol.AttributeDark, Race: raceFiend, Level: 4, Name: "Abyss Guide", Desc: "Normal Summon starter.", RoleMask: carddb.RoleStarter}
	cards[3003] = &carddb.CardRecord{ID: 3003, OT: 3, Setcodes: [4]uint16{0x0202}, Type: protocol.TypeSpell, Name: "Abyss Gate", Desc: "Search an Abyss card.", RoleMask: carddb.RoleStarter}

	// Generic legal filler cards so 40-card decks assemble cleanly.
	for i := 0; i < 14; i++ {
		id := uint32(5000 + i)
		cards[id] = &carddb.CardRecord{
			ID:        id,
			OT:        3,
			Type:      protocol.TypeMonster | protocol.TypeEffect,
			Attribute: protocol.AttributeDark,
			Race:      raceFiend,
			Level:     4,
			Name:      "Generic Tech",
			RoleMask:  carddb.RoleHandTrap,
		}
		cards[id].Scores[carddb.IdxHandTrap] = 0.7
	}
	for _, id := range []uint32{2001, 2002, 2003, 3001, 3002, 3003} {
		cards[id].Scores[carddb.IdxStarter] = 0.8
	}

	lookup := &search.CardLookup{Cards: cards}
	outDir := t.TempDir()

	// 1. Novel hybrid discovery mode.
	res, err := BrewDecks(context.Background(), lookup, nil, nil, nil, BrewConfig{
		Count:          2,
		Format:         FormatTCG,
		OutDir:         outDir,
		TargetMainSize: 40,
		TargetSideSize: 0,
		ExcludeMeta:    true,
		Optimize:       false,
		SimHands:       0,
		Seed:           42,
	})
	if err != nil {
		t.Fatalf("BrewDecks(novel_hybrid): %v", err)
	}
	if len(res.Decks) == 0 {
		t.Fatalf("expected at least 1 brewed hybrid deck")
	}
	if res.Decks[0].MainCount != 40 {
		t.Fatalf("expected 40 main cards, got %d", res.Decks[0].MainCount)
	}
	if _, err := os.Stat(res.Decks[0].OutPath); err != nil {
		t.Fatalf("expected .ydk written to %s: %v", res.Decks[0].OutPath, err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "brew_manifest.json")); err != nil {
		t.Fatalf("expected brew_manifest.json: %v", err)
	}

	// 2. Build-around-one-card mode for "Abyss Echo" (3001).
	seedRes, err := BrewDecks(context.Background(), lookup, nil, nil, nil, BrewConfig{
		SeedCard:       "Abyss Echo",
		Count:          2,
		Format:         FormatTCG,
		TargetMainSize: 40,
		TargetSideSize: 0,
		Optimize:       false,
	})
	if err != nil {
		t.Fatalf("BrewDecks(seed_card): %v", err)
	}
	if len(seedRes.Decks) == 0 {
		t.Fatalf("expected at least 1 seed-card brewed deck")
	}
	if countCopiesInDeck(seedRes.Decks[0].Deck, 3001) == 0 {
		t.Fatalf("expected brewed seed-card deck to contain Abyss Echo (3001)")
	}
}

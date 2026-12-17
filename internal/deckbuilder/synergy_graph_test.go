package deckbuilder

import (
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

func TestCardInteractionGraphStatTutorTriggerAndReverseWalk(t *testing.T) {
	const (
		raceReptile uint64 = 0x80000
		raceFiend   uint64 = 0x8
	)

	// Synthetic cards:
	// 1) Generic Rank-4 Reptile searcher (Extra Deck bridge)
	// 2) Off-meta Reptile starter (seed target)
	// 3) Discard enabler spell
	// 4) Fiend monster that triggers when discarded
	cards := map[uint32]*carddb.CardRecord{
		1001: {
			ID:        1001,
			OT:        3,
			Type:      protocol.TypeMonster | protocol.TypeEffect | protocol.TypeXyz,
			Attribute: protocol.AttributeDark,
			Race:      raceReptile,
			Level:     4,
			Name:      "King of the Feral Imps",
			Desc:      "Once per turn: You can detach 1 material from this card; add 1 Reptile monster from your Deck to your hand.",
			RoleMask:  carddb.RoleStarter,
		},
		1002: {
			ID:        1002,
			OT:        3,
			Setcodes:  [4]uint16{0x1234},
			Type:      protocol.TypeMonster | protocol.TypeEffect,
			Attribute: protocol.AttributeLight,
			Race:      raceReptile,
			Level:     4,
			Name:      "Ogdoadic Nauya",
			Desc:      "You can send this card from your hand to the GY; send 1 LIGHT Reptile monster from your Deck to the GY.",
			RoleMask:  carddb.RoleStarter,
		},
		1003: {
			ID:       1003,
			OT:       3,
			Type:     protocol.TypeSpell,
			Name:     "Dark World Dealings",
			Desc:     "Each player draws 1 card, then each player discards 1 card.",
			RoleMask: carddb.RoleDrawPower,
		},
		1004: {
			ID:        1004,
			OT:        3,
			Setcodes:  [4]uint16{0x5678},
			Type:      protocol.TypeMonster | protocol.TypeEffect,
			Attribute: protocol.AttributeDark,
			Race:      raceFiend,
			Level:     4,
			Name:      "Broww, Huntsman of Dark World",
			Desc:      "If this card is discarded to the GY by card effect: Draw 1 card.",
			RoleMask:  carddb.RoleExtender,
		},
		1005: {
			ID:        1005,
			OT:        3,
			Setcodes:  [4]uint16{0x1234},
			Type:      protocol.TypeMonster | protocol.TypeEffect,
			Attribute: protocol.AttributeLight,
			Race:      raceReptile,
			Level:     8,
			Name:      "Ogdoadic Boss",
			Desc:      "Special Summon this card from your GY.",
			RoleMask:  carddb.RoleBossPayoff,
		},
	}
	cards[1002].Scores[carddb.IdxStarter] = 0.9
	cards[1004].Scores[carddb.IdxExtender] = 0.8
	cards[1005].Scores[carddb.IdxBossPayoff] = 0.85

	lookup := &search.CardLookup{Cards: cards}
	g := BuildCardInteractionGraph(lookup, nil)

	// Verify Extra Deck bridge edge 1001 -> 1002.
	foundBridge := false
	for _, e := range g.Out[1001] {
		if e.Dst == 1002 && e.Kind == EdgeExtraBridge {
			foundBridge = true
			break
		}
	}
	if !foundBridge {
		t.Fatalf("expected EdgeExtraBridge 1001 -> 1002, got %+v", g.Out[1001])
	}

	// Verify trigger-to-cost edge 1003 -> 1004 (discard enabler -> discard trigger).
	foundTrigger := false
	for _, e := range g.Out[1003] {
		if e.Dst == 1004 && e.Kind == EdgeTriggerCost {
			foundTrigger = true
			break
		}
	}
	if !foundTrigger {
		t.Fatalf("expected EdgeTriggerCost 1003 -> 1004, got %+v", g.Out[1003])
	}

	// Verify 2-hop reverse enabler walk from 1005 finds 1002 (1-hop mill) and 1001 (2-hop via 1002).
	rev := g.FindReverseEnablers(1005, 2, 10)
	seen := make(map[uint32]bool)
	for _, e := range rev {
		seen[e.Src] = true
	}
	if !seen[1002] || !seen[1001] {
		t.Fatalf("expected 2-hop reverse walk from 1005 to include 1002 and 1001, got %+v", rev)
	}
}

func TestExtractEnginePackagesAndNovelPairings(t *testing.T) {
	const (
		raceFiend   uint64 = 0x8
		raceMachine uint64 = 0x20
	)

	// Build 3 synthetic setcodes:
	// - 0x0101 "Shadow" (DARK Fiend, splashable Lv4 + discard enabler)
	// - 0x0202 "Abyss"  (DARK Fiend, Lv4 + discard trigger payoff)
	// - 0x0303 "Iron"   (EARTH Machine, locked to EARTH monsters -> should NOT pair with DARK Fiends)
	cards := map[uint32]*carddb.CardRecord{
		2001: {ID: 2001, OT: 3, Setcodes: [4]uint16{0x0101}, Type: protocol.TypeMonster | protocol.TypeEffect, Attribute: protocol.AttributeDark, Race: raceFiend, Level: 4, Name: "Shadow Caller", Desc: "You can discard 1 card; add 1 DARK Fiend monster from your Deck to your hand.", RoleMask: carddb.RoleStarter | carddb.RoleExtender},
		2002: {ID: 2002, OT: 3, Setcodes: [4]uint16{0x0101}, Type: protocol.TypeMonster | protocol.TypeEffect, Attribute: protocol.AttributeDark, Race: raceFiend, Level: 4, Name: "Shadow Runner", Desc: "Special Summon this card from your hand.", RoleMask: carddb.RoleExtender},
		2003: {ID: 2003, OT: 3, Setcodes: [4]uint16{0x0101}, Type: protocol.TypeSpell, Name: "Shadow Pact", Desc: "Add 1 Shadow monster from your Deck to your hand.", RoleMask: carddb.RoleStarter},

		3001: {ID: 3001, OT: 3, Setcodes: [4]uint16{0x0202}, Type: protocol.TypeMonster | protocol.TypeEffect, Attribute: protocol.AttributeDark, Race: raceFiend, Level: 4, Name: "Abyss Echo", Desc: "If this card is discarded: Special Summon this card.", RoleMask: carddb.RoleExtender},
		3002: {ID: 3002, OT: 3, Setcodes: [4]uint16{0x0202}, Type: protocol.TypeMonster | protocol.TypeEffect, Attribute: protocol.AttributeDark, Race: raceFiend, Level: 4, Name: "Abyss Guide", Desc: "Normal Summon starter.", RoleMask: carddb.RoleStarter},
		3003: {ID: 3003, OT: 3, Setcodes: [4]uint16{0x0202}, Type: protocol.TypeSpell, Name: "Abyss Gate", Desc: "Search an Abyss card.", RoleMask: carddb.RoleStarter},

		4001: {ID: 4001, OT: 3, Setcodes: [4]uint16{0x0303}, Type: protocol.TypeMonster | protocol.TypeEffect, Attribute: protocol.AttributeEarth, Race: raceMachine, Level: 4, Name: "Iron Gear", Desc: "You cannot Special Summon monsters, except EARTH monsters.", RoleMask: carddb.RoleStarter | carddb.RoleExtender},
		4002: {ID: 4002, OT: 3, Setcodes: [4]uint16{0x0303}, Type: protocol.TypeMonster | protocol.TypeEffect, Attribute: protocol.AttributeEarth, Race: raceMachine, Level: 4, Name: "Iron Piston", Desc: "Special Summon from hand.", RoleMask: carddb.RoleExtender},
		4003: {ID: 4003, OT: 3, Setcodes: [4]uint16{0x0303}, Type: protocol.TypeSpell, Name: "Iron Factory", Desc: "Draw 1 card.", RoleMask: carddb.RoleDrawPower},
	}
	for _, c := range cards {
		c.Scores[carddb.IdxStarter] = 0.7
	}

	lookup := &search.CardLookup{Cards: cards}
	graph := BuildCardInteractionGraph(lookup, nil)
	pkgs := ExtractEnginePackages(lookup, nil, graph)
	if len(pkgs) != 3 {
		t.Fatalf("expected 3 extracted EnginePackages, got %d", len(pkgs))
	}

	pairings := SuggestNovelPairings(pkgs, graph, nil, 10)
	if len(pairings) != 1 {
		t.Fatalf("expected exactly 1 compatible pairing (Shadow + Abyss; Iron is EARTH-locked), got %d: %+v", len(pairings), pairings)
	}
	if pairings[0].BridgeScore <= 1.0 {
		t.Fatalf("expected strong bridge score for Shadow + Abyss, got %.2f", pairings[0].BridgeScore)
	}
}

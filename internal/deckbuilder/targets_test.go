package deckbuilder

import (
	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
	"testing"
)

func TestRequiredTargets(t *testing.T) {
	l := &search.CardLookup{Cards: map[uint32]*carddb.CardRecord{
		1: {ID: 1, Type: protocol.TypeSpell, Name: "Beacon", Desc: `Add 1 "Scout" or 1 "Spark" from your Deck to your hand.`},
		2: {ID: 2, Name: "Spark", Type: protocol.TypeMonster}, 3: {ID: 3, Alias: 2, Name: "Other art"},
	}}
	d := &Deck{Main: []uint32{1}, Side: []uint32{2}}
	if checkBuildTargets(d, l) == nil {
		t.Fatal("accepted side-only target")
	}
	d.Main = append(d.Main, 3)
	if err := checkBuildTargets(d, l); err != nil {
		t.Fatal(err)
	}
	l.Cards[1].Desc = `Special Summon 1 "Spark" from your Extra Deck.`
	if checkBuildTargets(d, l) == nil {
		t.Fatal("accepted wrong section")
	}
	l.Cards[1].Desc = `Add 1 "Beacon" from your Deck to your hand.`
	if checkBuildTargets(d, l) == nil {
		t.Fatal("card counted itself")
	}
	l.Cards[1].Desc = `You can add 1 "Scout" from your Deck to your hand.`
	if err := checkBuildTargets(d, l); err != nil {
		t.Fatal(err)
	}
	l.Cards[1].Desc = `Send 1 card to the GY; Special Summon 1 Level 1 FIRE monster from your hand or Deck.`
	l.Cards[2].Level = 1
	if checkBuildTargets(d, l) == nil {
		t.Fatal("ignored FIRE requirement")
	}
	l.Cards[2].Attribute = protocol.AttributeFire
	if err := checkBuildTargets(d, l); err != nil {
		t.Fatal(err)
	}
}

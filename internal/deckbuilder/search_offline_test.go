package deckbuilder

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
	_ "modernc.org/sqlite"
)

func buildSearchTestLookup() *search.CardLookup {
	cards := map[uint32]*carddb.CardRecord{
		14558127: {
			ID:        14558127,
			Name:      "Ash Blossom & Joyous Spring",
			Desc:      "When a card or effect is activated that includes any of these effects (Quick Effect): You can discard this card; negate that effect. Add a card from the Deck to the hand.",
			Type:      protocol.TypeMonster | protocol.TypeEffect | protocol.TypeTuner,
			ATK:       0,
			DEF:       1800,
			Level:     3,
			Attribute: protocol.AttributeFire,
			Race:      0x10, // Zombie
			OT:        3,
			RoleMask:  carddb.RoleHandTrap | carddb.RoleNegate,
		},
		89631139: {
			ID:        89631139,
			Name:      "Blue-Eyes White Dragon",
			Desc:      "This legendary dragon is a powerful engine of destruction.",
			Type:      protocol.TypeMonster | protocol.TypeNormal,
			ATK:       3000,
			DEF:       2500,
			Level:     8,
			Attribute: protocol.AttributeLight,
			Race:      0x2000, // Dragon
			OT:        3,
			Setcodes:  [4]uint16{0xdd},
		},
		8240199: {
			ID:        8240199,
			Name:      "Sage with Eyes of Blue",
			Desc:      "When this card is Normal Summoned: You can add 1 Level 1 LIGHT Tuner from your Deck to your hand.",
			Type:      protocol.TypeMonster | protocol.TypeEffect | protocol.TypeTuner,
			ATK:       0,
			DEF:       1500,
			Level:     1,
			Attribute: protocol.AttributeLight,
			Race:      0x2, // Spellcaster
			OT:        3,
			Setcodes:  [4]uint16{0xdd},
			RoleMask:  carddb.RoleStarter,
		},
		24382602: {
			ID:        24382602,
			Name:      "Blue-Eyes Spirit Dragon",
			Desc:      "1 Tuner + 1+ non-Tuner \"Blue-Eyes\" monsters. Neither player can Special Summon 2 or more monsters at the same time.",
			Type:      protocol.TypeMonster | protocol.TypeEffect | protocol.TypeSynchro,
			ATK:       2500,
			DEF:       3000,
			Level:     9,
			Attribute: protocol.AttributeLight,
			Race:      0x2000,
			OT:        3,
			Setcodes:  [4]uint16{0xdd},
			RoleMask:  carddb.RoleBossPayoff | carddb.RoleNegate,
		},
		10045474: {
			ID:        10045474,
			Name:      "Infinite Impermanence",
			Desc:      "Target 1 face-up monster your opponent controls; negate its effects.",
			Type:      protocol.TypeTrap,
			OT:        3,
			RoleMask:  carddb.RoleHandTrap | carddb.RoleNegate,
		},
	}
	cards[8240199].Scores[carddb.IdxStarter] = 0.85
	cards[14558127].Scores[carddb.IdxHandTrap] = 0.95
	cards[24382602].Scores[carddb.IdxBossPayoff] = 0.80

	for i := uint32(1); i <= 15; i++ {
		code := 90000000 + i
		rec := &carddb.CardRecord{
			ID:       code,
			Name:     "Blue-Eyes Support " + string(rune('A'+i-1)),
			Desc:     "Special Summon 1 \"Blue-Eyes\" monster from your Deck.",
			Type:     protocol.TypeSpell,
			OT:       3,
			Setcodes: [4]uint16{0xdd},
			RoleMask: carddb.RoleStarter | carddb.RoleExtender,
		}
		rec.Scores[carddb.IdxStarter] = 0.7
		rec.Scores[carddb.IdxExtender] = 0.65
		cards[code] = rec
	}

	syn := map[uint32]map[uint32]float64{
		89631139: {8240199: 1.0, 24382602: 1.0, 90000001: 0.9},
		8240199:  {89631139: 1.0, 24382602: 0.9, 90000001: 0.8},
	}
	return &search.CardLookup{
		Cards:      cards,
		SynergyAdj: syn,
	}
}

func writeTestJACDB(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cards_ja.cdb")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatalf("open temp ja cdb: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE texts (id INTEGER PRIMARY KEY, name TEXT, desc TEXT);`); err != nil {
		t.Fatalf("create texts: %v", err)
	}
	rows := []struct {
		id   uint32
		name string
		desc string
	}{
		{14558127, "灰流うらら", "このカード名の効果は１ターンに１度しか使用できない。このカードを手札から捨てて発動できる。"},
		{89631139, "青眼の白龍", "高い攻撃力を誇る伝説のドラゴン。"},
		{24382602, "青眼の精霊龍", "チューナー＋チューナー以外の「ブルーアイズ」モンスター１体以上"},
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO texts (id, name, desc) VALUES (?, ?, ?);`, r.id, r.name, r.desc); err != nil {
			t.Fatalf("insert ja row: %v", err)
		}
	}
	return p
}

func TestSearchCards_OfflineJapaneseAndCardText(t *testing.T) {
	lookup := buildSearchTestLookup()
	jaPath := writeTestJACDB(t)
	locale := LoadOfflineLocaleData(jaPath, "", "")
	if locale.JACount() != 3 {
		t.Fatalf("expected 3 offline JP cards loaded from SQLite .cdb, got %d", locale.JACount())
	}
	if len(locale.AllArchetypes()) < 100 {
		t.Fatalf("expected embedded official archetypes loaded, got %d", len(locale.AllArchetypes()))
	}

	// 1. Kanji search
	res := SearchCards(lookup, locale, CardSearchQuery{Query: "灰流", Mode: "jp"})
	if len(res.Results) != 1 || res.Results[0].Code != 14558127 {
		t.Fatalf("expected Ash Blossom for Kanji query 灰流, got %+v", res.Results)
	}

	// 2. Katakana/Hiragana folded match (ウララ -> うらら)
	res = SearchCards(lookup, locale, CardSearchQuery{Query: "ウララ", Mode: "jp"})
	if len(res.Results) != 1 || res.Results[0].Code != 14558127 {
		t.Fatalf("expected Ash Blossom for Katakana query ウララ, got %+v", res.Results)
	}

	// 3. Japanese archetype setname match (ぶるーあいず -> ブルーアイズ -> 0xdd Blue-Eyes)
	res = SearchCards(lookup, locale, CardSearchQuery{Query: "ぶるーあいず", Mode: "jp"})
	if len(res.Results) < 2 {
		t.Fatalf("expected Blue-Eyes archetype cards for ぶるーあいず, got %+v", res.Results)
	}

	// 4. English card text search (multi-token)
	res = SearchCards(lookup, locale, CardSearchQuery{Query: "discard negate", Mode: "text"})
	if len(res.Results) != 1 || res.Results[0].Code != 14558127 {
		t.Fatalf("expected Ash Blossom for English text query, got %+v", res.Results)
	}

	// 5. Japanese card text search (from offline cards_ja.cdb)
	res = SearchCards(lookup, locale, CardSearchQuery{Query: "手札から捨てて発動", Mode: "text"})
	if len(res.Results) != 1 || res.Results[0].Code != 14558127 {
		t.Fatalf("expected Ash Blossom for Japanese text query, got %+v", res.Results)
	}

	// 6. Offline Card Detail Inspector
	det, err := BuildOfflineCardDetail(89631139, lookup, locale, nil, FormatTCG, false)
	if err != nil {
		t.Fatalf("BuildOfflineCardDetail: %v", err)
	}
	if det.JapaneseName != "青眼の白龍" || len(det.Archetypes) == 0 || len(det.Synergies) == 0 {
		t.Fatalf("unexpected offline detail: %+v", det)
	}
}

func TestOfflineLocaleData_RealJACDB(t *testing.T) {
	locale := LoadOfflineLocaleData("../../data/cards_ja.cdb", "", "")
	if locale.JACount() == 0 {
		t.Skip("data/cards_ja.cdb not present")
	}
	ja, ok := locale.GetJA(14558127)
	if !ok || !strings.Contains(ja.Name, "灰流うらら") {
		t.Fatalf("expected Ash Blossom (灰流うらら) in offline cards_ja.cdb, got ok=%v %+v", ok, ja)
	}
	t.Logf("Offline Japanese DB verified: %d cards | 14558127 = %s | %d archetypes",
		locale.JACount(), ja.Name, len(locale.AllArchetypes()))
}

func intPtr(v int) *int { return &v }

func TestSearchCards_FullYGOFilters(t *testing.T) {
	lookup := buildSearchTestLookup()
	lookup.Cards[70000001] = &carddb.CardRecord{
		ID:        70000001,
		Name:      "Astrograph Sorcerer",
		Type:      protocol.TypeMonster | protocol.TypeEffect | protocol.TypePendulum,
		ATK:       2500,
		DEF:       2000,
		Level:     7,
		LScale:    1,
		RScale:    1,
		Attribute: protocol.AttributeDark,
		Race:      0x2,
		OT:        3,
	}
	lookup.Cards[70000002] = &carddb.CardRecord{
		ID:         70000002,
		Name:       "I:P Masquerena",
		Type:       protocol.TypeMonster | protocol.TypeEffect | protocol.TypeLink,
		ATK:        800,
		DEF:        0,
		Level:      2,
		LinkMarker: LinkMarkerBottomLeft | LinkMarkerBottomRight,
		Attribute:  protocol.AttributeDark,
		Race:       0x1000000,
		OT:         3,
	}
	lookup.Cards[70000003] = &carddb.CardRecord{
		ID:   70000003,
		Name: "Called by the Grave",
		Type: protocol.TypeSpell | protocol.TypeQuickPlay,
		OT:   3,
	}
	lookup.Cards[70000004] = &carddb.CardRecord{
		ID:   70000004,
		Name: "Solemn Judgment",
		Type: protocol.TypeTrap | protocol.TypeCounter,
		OT:   3,
	}

	res := SearchCards(lookup, nil, CardSearchQuery{CardKind: "extra"})
	if len(res.Results) != 2 {
		t.Fatalf("expected 2 Extra Deck cards, got %d", len(res.Results))
	}
	res = SearchCards(lookup, nil, CardSearchQuery{
		CardSubtypes: []string{"pendulum"},
		ScaleMin:     intPtr(1),
		ScaleMax:     intPtr(2),
	})
	if len(res.Results) != 1 || res.Results[0].Code != 70000001 || res.Results[0].PendulumScale != 1 {
		t.Fatalf("expected Astrograph Sorcerer with scale 1, got %+v", res.Results)
	}
	res = SearchCards(lookup, nil, CardSearchQuery{
		CardKind:        "extra",
		CardSubtypes:    []string{"link"},
		Attribute:       "DARK",
		Race:            "Cyberse",
		LevelMin:        intPtr(2),
		LevelMax:        intPtr(2),
		LinkMarkers:     LinkMarkerBottomLeft | LinkMarkerBottomRight,
		LinkMarkerExact: true,
	})
	if len(res.Results) != 1 || res.Results[0].Code != 70000002 || res.Results[0].LinkArrows != "↙↘" {
		t.Fatalf("expected I:P Masquerena with arrows ↙↘, got %+v", res.Results)
	}
	res = SearchCards(lookup, nil, CardSearchQuery{CardKind: "spell", CardSubtypes: []string{"quick_play"}})
	if len(res.Results) != 1 || res.Results[0].Code != 70000003 {
		t.Fatalf("expected Called by the Grave for Quick-Play Spell, got %+v", res.Results)
	}
	res = SearchCards(lookup, nil, CardSearchQuery{CardKind: "trap", CardSubtypes: []string{"counter"}})
	if len(res.Results) != 1 || res.Results[0].Code != 70000004 {
		t.Fatalf("expected Solemn Judgment for Counter Trap, got %+v", res.Results)
	}
	res = SearchCards(lookup, nil, CardSearchQuery{ATKMin: intPtr(2500), DEFMin: intPtr(2500)})
	if len(res.Results) != 2 {
		t.Fatalf("expected 2 monsters with ATK>=2500 & DEF>=2500, got %d", len(res.Results))
	}
	res = SearchCards(lookup, nil, CardSearchQuery{Race: "Cyberse", DEFMin: intPtr(0)})
	if len(res.Results) != 0 {
		t.Fatalf("expected Link monster excluded when DEF filter is active, got %+v", res.Results)
	}
}

func TestAutoBuildFromSeedDeck_PreservesManualCardsAndLegal(t *testing.T) {
	lookup := buildSearchTestLookup()
	bl := &Banlist{
		Name:   "Test TCG",
		Format: FormatTCG,
		Limits: map[uint32]int{14558127: 2},
	}
	seed := &Deck{
		Name: "my_manual_seed",
		Main: []uint32{89631139, 89631139, 8240199, 24382602},
	}
	res, err := AutoBuildFromSeedDeck(context.Background(), seed, lookup, nil, nil, nil, AutoBuildConfig{
		Format:         FormatTCG,
		Banlist:        bl,
		TargetMainSize: 40,
		TargetSideSize: 0,
		PreserveSeeds:  true,
		Optimize:       true,
		Generations:    10,
		Seed:           42,
	})
	if err != nil {
		t.Fatalf("AutoBuildFromSeedDeck: %v", err)
	}
	if len(res.Deck.Main) != 40 || len(res.ValidationIssues) != 0 {
		t.Fatalf("expected legal 40-card deck, got main=%d issues=%v", len(res.Deck.Main), res.ValidationIssues)
	}
	beCount, sageCount := 0, 0
	for _, c := range res.Deck.Main {
		if c == 89631139 {
			beCount++
		}
		if c == 8240199 {
			sageCount++
		}
	}
	if beCount < 2 || sageCount < 1 {
		t.Fatalf("expected preserved seeds BE>=2 (%d) and Sage>=1 (%d)", beCount, sageCount)
	}
	foundSpirit := false
	for _, c := range res.Deck.Extra {
		if c == 24382602 {
			foundSpirit = true
		}
	}
	if !foundSpirit {
		t.Fatalf("expected Spirit Dragon routed to Extra Deck")
	}
}

func TestAutoBuildDeck_MultiArchetypeCombo(t *testing.T) {
	lookup := buildSearchTestLookup()
	for i := uint32(1); i <= 10; i++ {
		code := 91000000 + i
		rec := &carddb.CardRecord{
			ID:        code,
			Name:      "Fiendsmith Engine " + string(rune('A'+i-1)),
			Desc:      "Special Summon 1 LIGHT Fiend monster.",
			Type:      protocol.TypeMonster | protocol.TypeEffect,
			ATK:       1800,
			DEF:       1200,
			Level:     6,
			Attribute: protocol.AttributeLight,
			Race:      0x8,
			OT:        3,
			Setcodes:  [4]uint16{0x1b0},
			RoleMask:  carddb.RoleStarter | carddb.RoleExtender,
		}
		rec.Scores[carddb.IdxStarter] = 0.75
		rec.Scores[carddb.IdxExtender] = 0.70
		lookup.Cards[code] = rec
	}
	res, err := AutoBuildDeck(context.Background(), lookup, nil, nil, nil, AutoBuildConfig{
		DeckType:       "Blue-Eyes + Fiendsmith",
		Format:         FormatTCG,
		TargetMainSize: 40,
		TargetSideSize: 0,
		Optimize:       true,
		Generations:    10,
		Seed:           42,
	})
	if err != nil {
		t.Fatalf("AutoBuildDeck(combo): %v", err)
	}
	if res.SourceMode != "multi_archetype_combo" || len(res.Deck.Main) != 40 || len(res.ValidationIssues) != 0 {
		t.Fatalf("unexpected combo result: mode=%s main=%d issues=%v", res.SourceMode, len(res.Deck.Main), res.ValidationIssues)
	}
	hasBE, hasFS := false, false
	for _, c := range res.Deck.Main {
		if cd := lookup.Get(c); cd != nil {
			if strings.Contains(cd.Name, "Blue-Eyes") || strings.Contains(cd.Name, "Eyes of Blue") {
				hasBE = true
			}
			if strings.Contains(cd.Name, "Fiendsmith") {
				hasFS = true
			}
		}
	}
	if !hasBE || !hasFS {
		t.Fatalf("expected cards from both engines: BE=%v FS=%v", hasBE, hasFS)
	}
}

func TestSearchCardsIndexedMatchesSearchCards(t *testing.T) {
	lookup := buildSearchTestLookup()
	// Add a Token (should be skipped) and a base-aliased alt art of Blue-Eyes (should be skipped
	// on name/text queries, but still found on exact passcode query).
	lookup.Cards[99990001] = &carddb.CardRecord{
		ID:   99990001,
		Name: "Blue-Eyes Token",
		Type: protocol.TypeMonster | protocol.TypeToken,
	}
	lookup.Cards[89631140] = &carddb.CardRecord{
		ID:        89631140,
		Alias:     89631139,
		Name:      "Blue-Eyes White Dragon",
		Desc:      "This legendary dragon is a powerful engine of destruction.",
		Type:      protocol.TypeMonster | protocol.TypeNormal,
		ATK:       3000,
		DEF:       2500,
		Level:     8,
		Attribute: protocol.AttributeLight,
		Race:      0x2000,
		Setcodes:  [4]uint16{0x00dd},
		OT:        3,
	}

	jaPath := writeTestJACDB(t)
	locale := LoadOfflineLocaleData(jaPath, "", "")
	idx := NewSearchIndex(lookup, locale)

	queries := []struct {
		name string
		q    CardSearchQuery
	}{
		{name: "en-name", q: CardSearchQuery{Query: "Blue-Eyes", Mode: "name"}},
		{name: "jp-kanji", q: CardSearchQuery{Query: "灰流", Mode: "jp"}},
		{name: "jp-katakana-fold", q: CardSearchQuery{Query: "ウララ", Mode: "jp"}},
		{name: "jp-hiragana-fold", q: CardSearchQuery{Query: "ぶるーあいず", Mode: "jp"}},
		{name: "archetype-en", q: CardSearchQuery{Query: "Blue-Eyes", Mode: "all"}},
		{name: "archetype-jp", q: CardSearchQuery{Query: "ブルーアイズ", Mode: "jp"}},
		{name: "passcode-base", q: CardSearchQuery{Query: "89631139", Mode: "code"}},
		{name: "passcode-alt-art", q: CardSearchQuery{Query: "89631140", Mode: "code"}},
		{name: "card-text-en", q: CardSearchQuery{Query: "discard negate", Mode: "text"}},
		{name: "card-text-jp", q: CardSearchQuery{Query: "手札から捨てて発動", Mode: "text"}},
		{name: "browse-empty", q: CardSearchQuery{Query: "", Mode: "all"}},
	}

	for _, tc := range queries {
		gotIdx := SearchCardsIndexed(idx, tc.q)
		gotDirect := SearchCards(lookup, locale, tc.q)
		if !reflect.DeepEqual(gotIdx, gotDirect) {
			t.Fatalf("%s: SearchCardsIndexed != SearchCards:\n idx=%+v\n dir=%+v", tc.name, gotIdx, gotDirect)
		}
		if len(gotIdx.Results) == 0 {
			t.Fatalf("%s: expected >=1 result, got 0", tc.name)
		}
		// Ensure tokens never appear and alt arts only appear on exact passcode match.
		for _, r := range gotIdx.Results {
			if r.Code == 99990001 {
				t.Fatalf("%s: token card 99990001 should never appear in results", tc.name)
			}
			if r.Code == 89631140 && tc.name != "passcode-alt-art" {
				t.Fatalf("%s: base-aliased alt-art 89631140 should be skipped on non-exact-passcode queries", tc.name)
			}
		}
	}
}

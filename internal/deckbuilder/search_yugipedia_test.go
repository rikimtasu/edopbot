package deckbuilder

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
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

	// Add enough extra Blue-Eyes setcode / generic cards so seed auto-build can reach 40 cards.
	for i := uint32(1); i <= 15; i++ {
		code := 90000000 + i
		rec := &carddb.CardRecord{
			ID:        code,
			Name:      "Blue-Eyes Support " + string(rune('A'+i-1)),
			Desc:      "Special Summon 1 \"Blue-Eyes\" monster from your Deck.",
			Type:      protocol.TypeSpell,
			OT:        3,
			Setcodes:  [4]uint16{0xdd},
			RoleMask:  carddb.RoleStarter | carddb.RoleExtender,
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

func TestSearchCards_JapaneseNameAndCardText(t *testing.T) {
	lookup := buildSearchTestLookup()
	cache := LoadYugipediaCache("")
	cache.Upsert(
		YugipediaCardInfo{
			Code:         14558127,
			EnglishName:  "Ash Blossom & Joyous Spring",
			JapaneseName: "灰流うらら",
			JapaneseKana: "はるうらら",
			RomajiName:   "Haru Urara",
			JapaneseLore: "このカード名の効果は１ターンに１度しか使用できない。このカードを手札から捨てて発動できる。",
			URL:          "https://yugipedia.com/wiki/Ash_Blossom_%26_Joyous_Spring",
		},
		YugipediaCardInfo{
			Code:         89631139,
			EnglishName:  "Blue-Eyes White Dragon",
			JapaneseName: "青眼の白龍",
			JapaneseKana: "ブルーアイズ・ホワイト・ドラゴン",
			RomajiName:   "Burūaizu Howaito Doragon",
		},
	)

	// 1. Kanji search
	res := SearchCards(context.Background(), lookup, cache, nil, CardSearchQuery{Query: "灰流", Mode: "jp"})
	if len(res.Results) != 1 || res.Results[0].Code != 14558127 {
		t.Fatalf("expected Ash Blossom for Kanji query 灰流, got %+v", res.Results)
	}

	// 2. Katakana query matches Hiragana JapaneseKana (ハルウララ -> はるうらら)
	res = SearchCards(context.Background(), lookup, cache, nil, CardSearchQuery{Query: "ハルウララ", Mode: "jp"})
	if len(res.Results) != 1 || res.Results[0].Code != 14558127 {
		t.Fatalf("expected Ash Blossom for Katakana query ハルウララ, got %+v", res.Results)
	}

	// 3. Hiragana query matches Katakana JapaneseKana (ぶるーあいず -> ブルーアイズ)
	res = SearchCards(context.Background(), lookup, cache, nil, CardSearchQuery{Query: "ぶるーあいず", Mode: "all"})
	if len(res.Results) != 1 || res.Results[0].Code != 89631139 {
		t.Fatalf("expected Blue-Eyes for Hiragana query ぶるーあいず, got %+v", res.Results)
	}

	// 4. Romaji search
	res = SearchCards(context.Background(), lookup, cache, nil, CardSearchQuery{Query: "haru urara", Mode: "jp"})
	if len(res.Results) != 1 || res.Results[0].Code != 14558127 {
		t.Fatalf("expected Ash Blossom for Romaji query, got %+v", res.Results)
	}

	// 5. English card text search (multi-token)
	res = SearchCards(context.Background(), lookup, cache, nil, CardSearchQuery{Query: "discard negate", Mode: "text"})
	if len(res.Results) != 1 || res.Results[0].Code != 14558127 {
		t.Fatalf("expected Ash Blossom for English text query, got %+v", res.Results)
	}

	// 6. Japanese lore card text search
	res = SearchCards(context.Background(), lookup, cache, nil, CardSearchQuery{Query: "手札から捨てて発動", Mode: "text"})
	if len(res.Results) != 1 || res.Results[0].Code != 14558127 {
		t.Fatalf("expected Ash Blossom for Japanese text query, got %+v", res.Results)
	}

	// 7. Section filter (Extra Deck only)
	res = SearchCards(context.Background(), lookup, cache, nil, CardSearchQuery{Query: "Blue-Eyes", Section: "extra"})
	if len(res.Results) != 1 || res.Results[0].Code != 24382602 {
		t.Fatalf("expected only Blue-Eyes Spirit Dragon in Extra section, got %+v", res.Results)
	}
}

func TestYugipediaClient_LookupSearchAndSyncMock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		action := q.Get("action")
		w.Header().Set("Content-Type", "application/json")
		if action == "query" && q.Get("prop") == "imageinfo" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"query": map[string]any{
					"pages": map[string]any{
						"123": map[string]any{
							"imageinfo": []map[string]string{
								{"url": "https://img.yugipedia.com/test/ash.png"},
							},
						},
					},
				},
			})
			return
		}
		if action == "ask" {
			askQ := q.Get("query")
			if strings.Contains(askQ, "offset=0") && strings.Contains(askQ, "Japanese base name::+") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"query-continue-offset": 1,
					"query": map[string]any{
						"results": map[string]any{
							"Ash Blossom & Joyous Spring": map[string]any{
								"fulltext": "Ash Blossom & Joyous Spring",
								"fullurl":  "https://yugipedia.com/wiki/Ash_Blossom_%26_Joyous_Spring",
								"printouts": map[string]any{
									"English name":       []string{"Ash Blossom & Joyous Spring"},
									"Japanese base name": []string{"灰流うらら"},
									"Japanese kana name": []string{"はるうらら"},
									"Romaji name":        []string{"Haru Urara"},
									"Password":           []string{"14558127"},
								},
							},
						},
					},
				})
				return
			}
			if strings.Contains(askQ, "offset=1") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"query": map[string]any{
						"results": map[string]any{
							"Blue-Eyes White Dragon": map[string]any{
								"fulltext": "Blue-Eyes White Dragon",
								"fullurl":  "https://yugipedia.com/wiki/Blue-Eyes_White_Dragon",
								"printouts": map[string]any{
									"English name":       []string{"Blue-Eyes White Dragon"},
									"Japanese base name": []string{"青眼の白龍"},
									"Japanese kana name": []string{"ブルーアイズ・ホワイト・ドラゴン"},
									"Romaji name":        []string{"Burūaizu Howaito Doragon"},
									"Password":           []string{"89631139"},
								},
							},
						},
					},
				})
				return
			}
			// LookupByPasscode or Search
			_ = json.NewEncoder(w).Encode(map[string]any{
				"query": map[string]any{
					"results": map[string]any{
						"Ash Blossom & Joyous Spring": map[string]any{
							"fulltext": "Ash Blossom & Joyous Spring",
							"fullurl":  "https://yugipedia.com/wiki/Ash_Blossom_%26_Joyous_Spring",
							"printouts": map[string]any{
								"English name":       []string{"Ash Blossom & Joyous Spring"},
								"Japanese base name": []string{"灰流うらら"},
								"Japanese kana name": []string{"はるうらら"},
								"Romaji name":        []string{"Haru Urara"},
								"Lore":               []string{"When a [[card]] is [[activate]]d:<br />[[Negate]] that [[Main Deck|Deck]] effect."},
								"Japanese lore":      []string{"このカードを手札から捨てて発動できる。<br />その効果を無効にする。"},
								"Card image":         []string{"AshBlossom.png"},
								"Database ID":        []int{12950},
								"TCG status":         []map[string]string{{"fulltext": "Unlimited"}},
								"OCG status":         []map[string]string{{"fulltext": "Semi-Limited"}},
								"TCG debut date":     []map[string]string{{"raw": "1/2017/5/4"}},
								"OCG debut date":     []map[string]string{{"raw": "1/2017/1/14"}},
								"Password":           []string{"14558127"},
							},
						},
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	client := NewYugipediaClient(srv.URL, srv.Client())
	cachePath := filepath.Join(t.TempDir(), "yp_cache.json")
	cache := LoadYugipediaCache(cachePath)
	lookup := buildSearchTestLookup()

	// 1. Live Japanese fallback during SearchCards caches result to disk
	sRes := SearchCards(context.Background(), lookup, cache, client, CardSearchQuery{
		Query:        "灰流うらら",
		Mode:         "jp",
		UseYugipedia: true,
	})
	if !sRes.YugipediaQueried || len(sRes.Results) != 1 || sRes.Results[0].Code != 14558127 {
		t.Fatalf("expected live Yugipedia fallback hit for Ash Blossom, got %+v", sRes)
	}
	// Reload cache from disk and confirm offline search now works with nil client!
	reloaded := LoadYugipediaCache(cachePath)
	offRes := SearchCards(context.Background(), lookup, reloaded, nil, CardSearchQuery{
		Query: "灰流",
		Mode:  "jp",
	})
	if len(offRes.Results) != 1 || offRes.Results[0].Code != 14558127 {
		t.Fatalf("expected persisted cache to answer offline JP search, got %+v", offRes)
	}

	// 2. LookupByPasscode parses markup, dates, Konami DB URL, and image URL
	info, fromCache, err := FetchOrGetYugipediaInfo(context.Background(), 14558127, "", lookup, reloaded, client, true)
	if err != nil {
		t.Fatalf("FetchOrGetYugipediaInfo: %v", err)
	}
	if fromCache {
		t.Fatalf("expected fresh fetch when forceRefresh=true")
	}
	if info.JapaneseName != "灰流うらら" || info.TCGDebutDate != "2017-05-04" || info.ImageURL != "https://img.yugipedia.com/test/ash.png" {
		t.Fatalf("unexpected YugipediaCardInfo: %+v", info)
	}
	if !strings.Contains(info.Lore, "Negate that Deck effect.") || strings.Contains(info.Lore, "[[") {
		t.Fatalf("wiki markup not cleaned in Lore: %q", info.Lore)
	}
	if info.KonamiDBURL != "https://www.db.yugioh-card.com/yugiohdb/card_search.action?ope=2&cid=12950" {
		t.Fatalf("unexpected KonamiDBURL: %q", info.KonamiDBURL)
	}

	// 3. SyncCatalog paginates cleanly
	synced, err := client.SyncCatalog(context.Background(), 1, 5, nil)
	if err != nil {
		t.Fatalf("SyncCatalog: %v", err)
	}
	if len(synced) != 2 {
		t.Fatalf("expected 2 synced cards across 2 pages, got %d", len(synced))
	}
}

func TestAutoBuildFromSeedDeck_PreservesManualCardsAndLegal(t *testing.T) {
	lookup := buildSearchTestLookup()
	bl := &Banlist{
		Name:   "Test TCG",
		Format: FormatTCG,
		Limits: map[uint32]int{
			14558127: 2, // Semi-limit Ash for testing cap
		},
	}

	// User manually adds 2x Blue-Eyes White Dragon, 1x Sage, and accidentally puts Spirit Dragon in Main.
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
	if len(res.Deck.Main) != 40 {
		t.Fatalf("expected 40 Main Deck cards, got %d", len(res.Deck.Main))
	}
	if len(res.ValidationIssues) != 0 {
		t.Fatalf("expected 0 banlist issues, got %v", res.ValidationIssues)
	}

	// Verify manually added Blue-Eyes (2x) & Sage (>=1x) were preserved even through GA Optimize!
	beCount := 0
	sageCount := 0
	for _, c := range res.Deck.Main {
		if c == 89631139 {
			beCount++
		}
		if c == 8240199 {
			sageCount++
		}
	}
	if beCount < 2 {
		t.Fatalf("expected preserved >=2 copies of Blue-Eyes White Dragon, got %d", beCount)
	}
	if sageCount < 1 {
		t.Fatalf("expected preserved >=1 copy of Sage with Eyes of Blue, got %d", sageCount)
	}

	// Verify Blue-Eyes Spirit Dragon was routed into Extra Deck automatically
	foundSpirit := false
	for _, c := range res.Deck.Extra {
		if c == 24382602 {
			foundSpirit = true
			break
		}
	}
	if !foundSpirit {
		t.Fatalf("expected Blue-Eyes Spirit Dragon in Extra Deck, got Extra=%v", res.Deck.Extra)
	}
	if !strings.HasPrefix(res.SourceMode, "manual_seed") {
		t.Fatalf("expected manual_seed source mode, got %q", res.SourceMode)
	}
}

func TestAutoBuildFromSeedDeck_RealIndexCatalogDetection(t *testing.T) {
	lookup, err := search.LoadCardLookup("../../data/card_index.db")
	if err != nil {
		t.Skipf("card_index.db not present: %v", err)
	}
	catalog, err := LoadDeckTypeCatalog("../../data/deck_types.json")
	if err != nil {
		t.Fatalf("LoadDeckTypeCatalog: %v", err)
	}
	banlists, err := LoadBanlistCatalog("../../data/lflists")
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}

	// Manually add just 1x Sky Striker Ace - Raye (26077387) + 1x Ash Blossom (14558127)
	seed := &Deck{
		Name: "manual_raye",
		Main: []uint32{26077387, 14558127},
	}
	res, err := AutoBuildFromSeedDeck(context.Background(), seed, lookup, catalog, banlists, nil, AutoBuildConfig{
		Format:         FormatTCG,
		TargetMainSize: 40,
		TargetSideSize: 15,
		PreserveSeeds:  true,
		Optimize:       true,
		Generations:    15,
		Seed:           42,
	})
	if err != nil {
		t.Fatalf("AutoBuildFromSeedDeck(real): %v", err)
	}
	if len(res.Deck.Main) != 40 {
		t.Fatalf("expected 40 Main Deck cards, got %d", len(res.Deck.Main))
	}
	if len(res.ValidationIssues) != 0 {
		t.Fatalf("expected 0 TCG validation issues, got %v", res.ValidationIssues)
	}
	rayeCount := 0
	for _, c := range res.Deck.Main {
		if c == 26077387 {
			rayeCount++
		}
	}
	if rayeCount == 0 {
		t.Fatalf("expected Raye (26077387) preserved in final deck")
	}
	t.Logf("Real Seed Auto-Build: %s (%s) | Main=%d Extra=%d Side=%d | Raye=%dx | >=1Starter=%.1f%% Syn=%.1f%%",
		res.DeckTypeName, res.SourceMode, len(res.Deck.Main), len(res.Deck.Extra), len(res.Deck.Side),
		rayeCount, res.Report.GoingFirst5.AtLeast1Starter*100, res.Report.SynergyDensity*100)
}

func intPtr(v int) *int { return &v }

func TestSearchCards_FullYGOFilters(t *testing.T) {
	lookup := buildSearchTestLookup()
	// Add a Pendulum monster, a Link-2 monster with Bottom-Left + Bottom-Right arrows, a Quick-Play Spell, and a Counter Trap.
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
		Race:      0x2, // Spellcaster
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
		Race:       0x1000000, // Cyberse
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

	// 1. Card Kind: Extra
	res := SearchCards(context.Background(), lookup, nil, nil, CardSearchQuery{CardKind: "extra"})
	if len(res.Results) != 2 {
		t.Fatalf("expected 2 Extra Deck cards (Spirit Dragon + I:P), got %d", len(res.Results))
	}

	// 2. Card Subtype + Pendulum Scale
	res = SearchCards(context.Background(), lookup, nil, nil, CardSearchQuery{
		CardSubtypes: []string{"pendulum"},
		ScaleMin:     intPtr(1),
		ScaleMax:     intPtr(2),
	})
	if len(res.Results) != 1 || res.Results[0].Code != 70000001 || res.Results[0].PendulumScale != 1 {
		t.Fatalf("expected Astrograph Sorcerer with scale 1, got %+v", res.Results)
	}

	// 3. Link Arrows + Link Rating + Race + Attribute
	res = SearchCards(context.Background(), lookup, nil, nil, CardSearchQuery{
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

	// 4. Quick-Play Spell & Counter Trap subtypes
	res = SearchCards(context.Background(), lookup, nil, nil, CardSearchQuery{CardKind: "spell", CardSubtypes: []string{"quick_play"}})
	if len(res.Results) != 1 || res.Results[0].Code != 70000003 {
		t.Fatalf("expected Called by the Grave for Quick-Play Spell, got %+v", res.Results)
	}
	res = SearchCards(context.Background(), lookup, nil, nil, CardSearchQuery{CardKind: "trap", CardSubtypes: []string{"counter"}})
	if len(res.Results) != 1 || res.Results[0].Code != 70000004 {
		t.Fatalf("expected Solemn Judgment for Counter Trap, got %+v", res.Results)
	}

	// 5. ATK / DEF bounds (and Link monster excluded when DEF filter is set)
	res = SearchCards(context.Background(), lookup, nil, nil, CardSearchQuery{
		ATKMin: intPtr(2500),
		DEFMin: intPtr(2500),
	})
	if len(res.Results) != 2 {
		t.Fatalf("expected 2 monsters with ATK>=2500 & DEF>=2500 (Blue-Eyes + Spirit Dragon), got %d", len(res.Results))
	}
	res = SearchCards(context.Background(), lookup, nil, nil, CardSearchQuery{
		Race:   "Cyberse",
		DEFMin: intPtr(0),
	})
	if len(res.Results) != 0 {
		t.Fatalf("expected Link monster I:P excluded when DEF filter is active, got %+v", res.Results)
	}
}

func TestAutoBuildDeck_MultiArchetypeCombo(t *testing.T) {
	// 1. Synthetic 2-engine combination test (runs regardless of data files)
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
			Race:      0x8, // Fiend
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
	if res.SourceMode != "multi_archetype_combo" {
		t.Fatalf("expected multi_archetype_combo, got %q", res.SourceMode)
	}
	if len(res.Deck.Main) != 40 {
		t.Fatalf("expected 40 Main cards, got %d", len(res.Deck.Main))
	}
	if len(res.ValidationIssues) != 0 {
		t.Fatalf("expected 0 validation issues, got %v", res.ValidationIssues)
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
		t.Fatalf("expected cards from BOTH Blue-Eyes (%v) and Fiendsmith (%v) in combined deck", hasBE, hasFS)
	}

	// 2. Real card_index.db multi-archetype integration test
	realLookup, err := search.LoadCardLookup("../../data/card_index.db")
	if err != nil {
		return
	}
	catalog, err := LoadDeckTypeCatalog("../../data/deck_types.json")
	if err != nil {
		t.Fatalf("LoadDeckTypeCatalog: %v", err)
	}
	banlists, err := LoadBanlistCatalog("../../data/lflists")
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}

	realRes, err := AutoBuildDeck(context.Background(), realLookup, catalog, banlists, nil, AutoBuildConfig{
		Archetypes:     []string{"Blue-Eyes", "Primite"},
		Format:         FormatTCG,
		TargetMainSize: 40,
		TargetSideSize: 15,
		Optimize:       true,
		Generations:    15,
		Seed:           42,
	})
	if err != nil {
		t.Fatalf("AutoBuildDeck(real Blue-Eyes+Primite): %v", err)
	}
	if realRes.SourceMode != "multi_archetype_combo" || len(realRes.Deck.Main) != 40 || len(realRes.ValidationIssues) != 0 {
		t.Fatalf("unexpected real combo result: mode=%s main=%d issues=%v", realRes.SourceMode, len(realRes.Deck.Main), realRes.ValidationIssues)
	}
	t.Logf("Real Combo Auto-Build: %s | Main=%d Extra=%d Side=%d | >=1Starter=%.1f%% Syn=%.1f%% | notes=%v",
		realRes.DeckTypeName, len(realRes.Deck.Main), len(realRes.Deck.Extra), len(realRes.Deck.Side),
		realRes.Report.GoingFirst5.AtLeast1Starter*100, realRes.Report.SynergyDensity*100, realRes.BanlistAdjustments)
}

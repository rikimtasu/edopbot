package deckbuilder

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

func TestUpdateMetaDataOfflineMock(t *testing.T) {
	// Fully offline httptest mock verifying atomic file writes, banlist parsing,
	// Master Duel released pool generation, and unified catalog merging.
	lookup := &search.CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			14558127: {ID: 14558127, OT: 3, Name: "Ash Blossom & Joyous Spring"},
			23434538: {ID: 23434538, OT: 3, Name: `Maxx "C"`},
			24224830: {ID: 24224830, OT: 3, Name: "Called by the Grave"},
			10045474: {ID: 10045474, OT: 3, Name: "Infinite Impermanence"},
			84815190: {ID: 84815190, OT: 3, Name: "Baronne de Fleur"},
			29301450: {ID: 29301450, OT: 3, Name: "S:P Little Knight"},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/0TCG.lflist.conf":
			_, _ = w.Write([]byte("#[2099.01 TCG]\n!2099.01 TCG\n23434538 0 --Maxx C\n"))
		case r.URL.Path == "/OCG.lflist.conf":
			_, _ = w.Write([]byte("#[2099.01 OCG]\n!2099.01 OCG\n23434538 2 --Maxx C\n"))
		case r.URL.Path == "/md/api/v1/cards":
			if r.URL.Query().Get("page") == "1" {
				_, _ = w.Write([]byte(`[
					{"_id":"c1","konamiID":"14558127","name":"Ash Blossom & Joyous Spring","release":"2022-01-19T06:00:00.000Z","banStatus":null},
					{"_id":"c2","konamiID":23434538,"name":"Maxx \"C\"","release":"2022-01-19T06:00:00.000Z","banStatus":"Limited 1"},
					{"_id":"c3","konamiID":"24224830","name":"Called by the Grave","release":"2022-01-19T06:00:00.000Z","banStatus":"Forbidden"},
					{"_id":"c4","konamiID":"10045474","name":"Infinite Impermanence","release":"2022-01-19T06:00:00.000Z","banStatus":null},
					{"_id":"c5","konamiID":"84815190","name":"Baronne de Fleur","release":"2022-01-19T06:00:00.000Z","banStatus":null},
					{"_id":"c6","konamiID":"29301450","name":"S:P Little Knight","release":null,"banStatus":null}
				]`))
			} else {
				_, _ = w.Write([]byte(`[]`))
			}
		case r.URL.Path == "/ym/api/v1/deck-types":
			if r.URL.Query().Get("page") == "1" {
				_, _ = w.Write([]byte(`[{
					"name":"MockArchetype",
					"deckBreakdownTCG":{"total":42,"avgMainSize":40,"cards":[
						{"card":"c1","at":3,"totalPer":100},
						{"card":"c2","at":3,"totalPer":90},
						{"card":"c3","at":1,"totalPer":80},
						{"card":"c4","at":3,"totalPer":70},
						{"card":"c5","at":1,"totalPer":60}
					]},
					"deckBreakdownOCG":{"total":30,"avgMainSize":40,"cards":[
						{"card":"c1","at":3,"totalPer":100},
						{"card":"c2","at":2,"totalPer":95},
						{"card":"c3","at":1,"totalPer":80},
						{"card":"c4","at":3,"totalPer":70},
						{"card":"c5","at":1,"totalPer":60}
					]}
				}]`))
			} else {
				_, _ = w.Write([]byte(`[]`))
			}
		case r.URL.Path == "/md/api/v1/deck-types":
			if r.URL.Query().Get("page") == "1" {
				_, _ = w.Write([]byte(`[{
					"name":"MockArchetype",
					"tournamentPower":8.5,
					"deckBreakdown":{"total":55,"avgMainSize":40,"cards":[
						{"card":"c1","at":3,"totalPer":100},
						{"card":"c2","at":1,"totalPer":99},
						{"card":"c4","at":3,"totalPer":85},
						{"card":"c5","at":1,"totalPer":75},
						{"card":"c6","at":1,"totalPer":65}
					]}
				}]`))
			} else {
				_, _ = w.Write([]byte(`[]`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmp := t.TempDir()
	lfDir := filepath.Join(tmp, "lflists")
	dtPath := filepath.Join(tmp, "deck_types.json")
	mdRelPath := filepath.Join(tmp, "md_released.json")

	res, err := UpdateMetaData(context.Background(), UpdateMetaConfig{
		Lookup:         lookup,
		LFListsDir:     lfDir,
		DeckTypesPath:  dtPath,
		MDReleasedPath: mdRelPath,
		HTTPClient:     srv.Client(),
		TCGListURL:     srv.URL + "/0TCG.lflist.conf",
		OCGListURL:     srv.URL + "/OCG.lflist.conf",
		YugiohMetaBase: srv.URL + "/ym",
		MasterDuelBase: srv.URL + "/md",
	})
	if err != nil {
		t.Fatalf("UpdateMetaData: %v", err)
	}
	if res.TCGBanlist != "2099.01 TCG" || res.OCGBanlist != "2099.01 OCG" {
		t.Fatalf("unexpected banlist headers: %+v", res)
	}
	if res.MDForbidden != 1 || res.MDLimited != 1 || res.MDReleased != 5 || res.DeckTypesCount != 1 {
		t.Fatalf("unexpected MD/catalog summary: %+v", res)
	}

	// Verify reloading from disk picks up all updated files cleanly
	blCat, err := LoadBanlistCatalog(lfDir)
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}
	if blCat.Get(FormatTCG).Name != "2099.01 TCG" {
		t.Fatalf("expected reloaded TCG banlist 2099.01 TCG, got %s", blCat.Get(FormatTCG).Name)
	}
	mdBL := blCat.Get(FormatMD)
	if !strings.Contains(mdBL.Name, "Master Duel") {
		t.Fatalf("expected reloaded MD banlist, got %s", mdBL.Name)
	}
	if mdBL.MaxCopies(lookup.Get(23434538)) != 1 || mdBL.MaxCopies(lookup.Get(24224830)) != 0 {
		t.Fatalf("unexpected reloaded MD limits")
	}
	if mdBL.IsFormatLegal(lookup.Get(29301450)) {
		t.Fatalf("card with release=null should not be legal in reloaded MD pool")
	}

	dtCat, err := LoadDeckTypeCatalog(dtPath)
	if err != nil {
		t.Fatalf("LoadDeckTypeCatalog: %v", err)
	}
	dt := dtCat.Find("MockArchetype")
	if dt == nil || dt.TCGTops != 42 || dt.OCGTops != 30 || dt.MDTops != 55 || dt.MDPower != 8.5 {
		t.Fatalf("unexpected reloaded deck type: %+v", dt)
	}
}

func TestUpdateMetaDataYGOPRODeckAndMyCardMock(t *testing.T) {
	lookup := &search.CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			14558127: {ID: 14558127, OT: 3, Type: protocol.TypeMonster | protocol.TypeEffect, Name: "Ash Blossom & Joyous Spring"},
			42141493: {ID: 42141493, OT: 3, Type: protocol.TypeMonster | protocol.TypeEffect, Name: "Mulcharmy Fuwalos"},
			23434538: {ID: 23434538, OT: 3, Type: protocol.TypeMonster | protocol.TypeEffect, Name: `Maxx "C"`},
			24224830: {ID: 24224830, OT: 3, Type: protocol.TypeSpell, Name: "Called by the Grave"},
			10045474: {ID: 10045474, OT: 3, Type: protocol.TypeTrap, Name: "Infinite Impermanence"},
			2729965:  {ID: 2729965, OT: 3, Type: protocol.TypeSpell, Name: "Cosmic Cyclone"},
			29301450: {ID: 29301450, OT: 3, Type: protocol.TypeMonster | protocol.TypeLink, Name: "S:P Little Knight"},
			45536531: {ID: 45536531, OT: 3, Type: protocol.TypeMonster | protocol.TypeEffect, Name: "Tri-Brigade Fraktall"},
			72921536: {ID: 72921536, OT: 3, Type: protocol.TypeSpell, Name: "Toon Kingdom"},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/0TCG.lflist.conf":
			_, _ = w.Write([]byte("#[2099.01 TCG]\n!2099.01 TCG\n23434538 0 --Maxx C\n"))
		case r.URL.Path == "/OCG.lflist.conf":
			_, _ = w.Write([]byte("#[2099.01 OCG]\n!2099.01 OCG\n23434538 2 --Maxx C\n"))
		case r.URL.Path == "/md/api/v1/cards":
			if r.URL.Query().Get("page") == "1" {
				_, _ = w.Write([]byte(`[
					{"_id":"c1","konamiID":"14558127","name":"Ash Blossom & Joyous Spring","release":"2022-01-19T06:00:00.000Z","banStatus":null},
					{"_id":"c2","konamiID":"24224830","name":"Called by the Grave","release":"2022-01-19T06:00:00.000Z","banStatus":null},
					{"_id":"c3","konamiID":"10045474","name":"Infinite Impermanence","release":"2022-01-19T06:00:00.000Z","banStatus":null},
					{"_id":"c4","konamiID":"45536531","name":"Tri-Brigade Fraktall","release":"2022-01-19T06:00:00.000Z","banStatus":null},
					{"_id":"c5","konamiID":"72921536","name":"Toon Kingdom","release":"2022-01-19T06:00:00.000Z","banStatus":null}
				]`))
			} else {
				_, _ = w.Write([]byte(`[]`))
			}
		case r.URL.Path == "/ym/api/v1/deck-types":
			if r.URL.Query().Get("page") == "1" {
				_, _ = w.Write([]byte(`[{
					"name":"MockArchetype",
					"deckBreakdownTCG":{"total":10,"avgMainSize":40,"cards":[
						{"card":"c1","at":3,"totalPer":100},
						{"card":"c2","at":1,"totalPer":80},
						{"card":"c3","at":3,"totalPer":70},
						{"card":"c4","at":3,"totalPer":60},
						{"card":"c5","at":1,"totalPer":50}
					]}
				}]`))
			} else {
				_, _ = w.Write([]byte(`[]`))
			}
		case r.URL.Path == "/md/api/v1/deck-types":
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/ygp/api/decks/getDecks.php":
			if r.URL.Query().Get("offset") != "0" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			if r.URL.Query().Get("format") == "Tournament Meta Decks" {
				_, _ = w.Write([]byte(`[
					{
						"deck_name":"Tri-Brigade Toon",
						"format":"Tournament Meta Decks",
						"tournamentPlacement":"Winner",
						"main_deck":"[\"45536531\",\"45536531\",\"45536531\",\"72921536\",\"72921536\",\"14558127\",\"14558127\",\"14558127\",\"10045474\",\"24224830\"]",
						"extra_deck":"[\"29301450\"]",
						"side_deck":"[\"2729965\",\"2729965\"]"
					},
					{
						"deck_name":"MockArchetype",
						"format":"Tournament Meta Decks",
						"tournamentPlacement":"Top 4",
						"main_deck":"[\"42141493\",\"42141493\",\"42141493\",\"14558127\",\"14558127\",\"10045474\",\"24224830\"]",
						"extra_deck":"[\"29301450\"]",
						"side_deck":"[\"2729965\"]"
					}
				]`))
			} else {
				_, _ = w.Write([]byte(`[
					{
						"deck_name":"MockArchetype",
						"format":"Tournament Meta Decks OCG",
						"tournamentPlacement":"Winner",
						"main_deck":"[\"42141493\",\"42141493\",\"14558127\",\"14558127\",\"23434538\",\"23434538\",\"10045474\"]",
						"extra_deck":"[\"29301450\"]",
						"side_deck":"[\"2729965\"]"
					}
				]`))
			}
		case r.URL.Path == "/mc/ygopro/analytics/single/type":
			_, _ = w.Write([]byte(`{
				"monster":[
					{"id":42141493,"category":"monster","frequency":"415615","numbers":"153494","putone":"8334","puttwo":"28199","putthree":"116961"},
					{"id":14558127,"category":"monster","frequency":"369197","numbers":"185745","putone":"2293","puttwo":"183452","putthree":"0"}
				],
				"spell":[{"id":24224830,"category":"spell","frequency":"90000","numbers":"90000","putone":"90000","puttwo":"0","putthree":"0"}],
				"trap":[{"id":10045474,"category":"trap","frequency":"240524","numbers":"91938","putone":"7925","puttwo":"19440","putthree":"64573"}],
				"side":[{"id":2729965,"category":"side","frequency":"587621","numbers":"297112","putone":"55368","puttwo":"192979","putthree":"48765"}],
				"ex":[{"id":29301450,"category":"ex","frequency":"95678","numbers":"95678","putone":"95678","puttwo":"0","putthree":"0"}]
			}`))
		case r.URL.Path == "/mc/ygopro/analytics/deck/type":
			_, _ = w.Write([]byte(`[
				{"name":"MockOCG","count":"33451","matchup":{"first":{"win":"600","draw":"0","lose":"400"},"second":{"win":"450","draw":"0","lose":"550"}}}
			]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmp := t.TempDir()
	dtPath := filepath.Join(tmp, "deck_types.json")
	res, err := UpdateMetaData(context.Background(), UpdateMetaConfig{
		Lookup:              lookup,
		LFListsDir:          filepath.Join(tmp, "lflists"),
		DeckTypesPath:       dtPath,
		MDReleasedPath:      filepath.Join(tmp, "md_released.json"),
		HTTPClient:          srv.Client(),
		TCGListURL:          srv.URL + "/0TCG.lflist.conf",
		OCGListURL:          srv.URL + "/OCG.lflist.conf",
		YugiohMetaBase:      srv.URL + "/ym",
		MasterDuelBase:      srv.URL + "/md",
		YGOPRODeckBase:      srv.URL + "/ygp",
		YGOPRODeckPages:     1,
		MyCardAnalyticsBase: srv.URL + "/mc",
	})
	if err != nil {
		t.Fatalf("UpdateMetaData: %v", err)
	}
	if res.YGOPRODeckTCGDecks != 2 || res.YGOPRODeckOCGDecks != 1 {
		t.Fatalf("expected 2 TCG + 1 OCG YGOPRODeck decks, got %+v", res)
	}
	if res.MyCardCards != 6 || res.MyCardArchetypes != 1 {
		t.Fatalf("expected 6 MyCard cards and 1 archetype, got %+v", res)
	}

	cat, err := LoadDeckTypeCatalog(dtPath)
	if err != nil {
		t.Fatalf("LoadDeckTypeCatalog: %v", err)
	}
	// Brand-new tournament-only archetype added
	tbt := cat.Find("Tri-Brigade Toon")
	if tbt == nil || tbt.TCGTops != 1 || len(tbt.TCGCards) < 5 {
		t.Fatalf("expected new Tri-Brigade Toon tournament archetype, got %+v", tbt)
	}
	// Existing archetype merged with YGOPRODeck TCG + OCG counts
	ma := cat.Find("MockArchetype")
	if ma == nil || ma.TCGTops != 11 || ma.OCGTops != 1 {
		t.Fatalf("expected MockArchetype merged tops (11 TCG, 1 OCG), got %+v", ma)
	}
	// MyCard OCG modal copy counts & Going-1st/2nd win rates
	if cat.MetaStaples == nil || len(cat.MetaStaples.OCGMain) == 0 {
		t.Fatalf("expected MyCard OCGMain staples in catalog")
	}
	foundAsh2x := false
	for _, cw := range cat.MetaStaples.OCGMain {
		if cw.Code == 14558127 && cw.Copies == 2 {
			foundAsh2x = true
		}
	}
	if !foundAsh2x {
		t.Fatalf("expected Ash Blossom modal copy count 2 from MyCard puttwo, got %+v", cat.MetaStaples.OCGMain)
	}
	if len(cat.MyCardArchetypes) != 1 || cat.MyCardArchetypes[0].FirstWR != 60.0 || cat.MyCardArchetypes[0].SecondWR != 45.0 {
		t.Fatalf("unexpected MyCardArchetypes stats: %+v", cat.MyCardArchetypes)
	}
	// Sparse tournament profile backfilled with format staples (e.g. Mulcharmy Fuwalos 42141493)
	profs := cat.BuildOppDeckProfiles(lookup, FormatOCG)
	if len(profs["Tri-Brigade Toon"]) == 0 {
		t.Fatalf("expected OppDeckProfile for Tri-Brigade Toon")
	}
	hasFuwalos := false
	for _, c := range profs["Tri-Brigade Toon"] {
		if c == 42141493 {
			hasFuwalos = true
			break
		}
	}
	if !hasFuwalos {
		t.Fatalf("expected sparse Tri-Brigade Toon profile to backfill Mulcharmy Fuwalos from OCG MetaStaples, got %v", profs["Tri-Brigade Toon"])
	}
}

func TestCleanYGOPRODeckName(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"[TCG] Maliss (Top 8)", "Maliss"},
		{"1st Place YCS Bologna - Ryzeal Mitsurugi", "Ryzeal Mitsurugi"},
		{"Blue-Eyes Primite - 2nd Place Regional", "Blue-Eyes Primite"},
		{"2026 OCG Elfnote (Winner)", "Elfnote"},
		{"Sky Striker", "Sky Striker"},
		{"[OCG]", "[OCG]"}, // never strip to empty
	}
	for _, tc := range cases {
		if got := cleanYGOPRODeckName(tc.in); got != tc.want {
			t.Errorf("cleanYGOPRODeckName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestResolveCatalogSlugAndFind(t *testing.T) {
	cat := &DeckTypeCatalog{
		DeckTypes: []DeckTypeEntry{
			{ID: "harpie-amazoness", Name: "Harpie/Amazoness", OCGTops: 30},
			{ID: "dark-magician-chaos-ritual", Name: "Dark Magician Chaos Ritual", OCGTops: 15},
			{ID: "kewl-tune", Name: "Kewl Tune", OCGTops: 10},
			{ID: "power-patron", Name: "Power Patron", OCGTops: 12},
		},
	}
	cat.byID = make(map[string]*DeckTypeEntry, len(cat.DeckTypes))
	cat.byName = make(map[string]*DeckTypeEntry, len(cat.DeckTypes))
	for i := range cat.DeckTypes {
		dt := &cat.DeckTypes[i]
		cat.byID[dt.ID] = dt
		cat.byName[strings.ToLower(dt.Name)] = dt
	}

	if got := cat.Find("Amazoness Harpie"); got == nil || got.ID != "harpie-amazoness" {
		t.Fatalf("expected order-invariant match for Amazoness Harpie, got %+v", got)
	}
	if got := cat.Find("Light and Darkness Ritual"); got == nil || got.ID != "dark-magician-chaos-ritual" {
		t.Fatalf("expected alias match for Light and Darkness Ritual, got %+v", got)
	}
	if got := cat.Find("Killer Tune"); got == nil || got.ID != "kewl-tune" {
		t.Fatalf("expected alias match for Killer Tune, got %+v", got)
	}
	if got := cat.Find("Ars Magna Power Patron"); got == nil || got.ID != "power-patron" {
		t.Fatalf("expected alias/subset match for Ars Magna Power Patron, got %+v", got)
	}
}

func TestAggregateMDMetaStaplesAndPool(t *testing.T) {
	mdResolved := map[string]uint32{
		"c_ash":  14558127,
		"c_maxx": 23434538,
		"c_sp":   29301450,
	}
	byType := map[uint32]uint32{
		14558127: protocol.TypeMonster | protocol.TypeEffect,
		23434538: protocol.TypeMonster | protocol.TypeEffect,
		29301450: protocol.TypeMonster | protocol.TypeLink,
	}
	activeMD := []updMDDeckType{
		{
			Name:            "DeckA",
			TournamentPower: 10,
			DeckBreakdown: updBreakdown{
				Total: 40,
				Cards: []updCardEntry{
					{Card: "c_ash", At: 3, TotalPer: 95},
					{Card: "c_maxx", At: 2, TotalPer: 100},
					{Card: "c_sp", At: 1, TotalPer: 80},
				},
			},
		},
		{
			Name:            "DeckB",
			TournamentPower: 5,
			DeckBreakdown: updBreakdown{
				Total: 20,
				Cards: []updCardEntry{
					{Card: "c_ash", At: 3, TotalPer: 90},
					{Card: "c_maxx", At: 2, TotalPer: 100},
					{Card: "c_sp", At: 1, TotalPer: 60},
				},
			},
		},
	}
	mdMain, mdExtra := aggregateMDMetaStaples(activeMD, mdResolved, byType)
	if len(mdMain) != 2 || len(mdExtra) != 1 || mdExtra[0].Code != 29301450 {
		t.Fatalf("unexpected MD staple split: main=%+v extra=%+v", mdMain, mdExtra)
	}
	cat := &DeckTypeCatalog{
		MetaStaples: &MetaStaples{
			TCGMain: []CardWeight{{Code: 14558127, Copies: 3, Rate: 90}},
			MDMain:  mdMain,
			MDExtra: mdExtra,
		},
	}
	pool := cat.MetaStaplePool(FormatMD)
	if len(pool) != 2 || pool[0].Code != 23434538 {
		t.Fatalf("expected FormatMD MetaStaplePool to return MDMain (Maxx C #1), got %+v", pool)
	}
}

func TestMergeYGOPRODeckAndMyCardEnrichment(t *testing.T) {
	bySlug := map[string]*DeckTypeEntry{
		"harpie-amazoness": {
			ID:         "harpie-amazoness",
			Name:       "Harpie/Amazoness",
			TCGTops:    10,
			AvgMainTCG: 40,
			TCGCards:   []CardWeight{{Code: 14558127, Copies: 3, Rate: 90}},
		},
	}
	order := []string{"harpie-amazoness"}

	mergeYGOPRODeckIntoCatalog(bySlug, &order, []ygpTournamentAgg{
		{
			Slug:        "amazoness-harpie",
			Name:        "Amazoness Harpie",
			DeckCount:   10,
			WeightSum:   10,
			MainSizeSum: 440, // avg 44
			MainCards:   []CardWeight{{Code: 14558127, Copies: 3, Rate: 100}, {Code: 42141493, Copies: 3, Rate: 80}},
		},
	}, false, 15.0)

	if len(bySlug) != 1 {
		t.Fatalf("expected Amazoness Harpie to merge into harpie-amazoness without duplicating, got %d entries", len(bySlug))
	}
	e := bySlug["harpie-amazoness"]
	if e.TCGTops != 20 || e.AvgMainTCG != 42 {
		t.Fatalf("expected blended TCGTops=20 and AvgMainTCG=42, got tops=%d avg=%d", e.TCGTops, e.AvgMainTCG)
	}

	matched := mergeMyCardIntoCatalog(bySlug, []MyCardDeckStat{
		{Name: "Amazoness Harpie", Count: 12345, FirstWR: 58.4, SecondWR: 44.2},
	})
	if matched != 1 || e.MyCardCount != 12345 || e.MyCardFirstWR != 58.4 || e.MyCardSecondWR != 44.2 {
		t.Fatalf("expected MyCard enrichment on harpie-amazoness, matched=%d entry=%+v", matched, e)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFetchURLRetryPolicy(t *testing.T) {
	var attempts atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			n := attempts.Add(1)
			if r.URL.Path == "/not-found" {
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Body:       io.NopCloser(strings.NewReader("missing")),
					Header:     make(http.Header),
				}, nil
			}
			if n == 1 {
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Body:       io.NopCloser(strings.NewReader("busy")),
					Header:     make(http.Header),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("ok")),
				Header:     make(http.Header),
			}, nil
		}),
	}

	// Transient 503 should retry and succeed on attempt 2.
	body, err := fetchURL(context.Background(), client, "http://mock.local/flaky")
	if err != nil || string(body) != "ok" || attempts.Load() != 2 {
		t.Fatalf("expected retry success on 2nd attempt, body=%q err=%v attempts=%d", string(body), err, attempts.Load())
	}

	// 404 should NOT retry.
	attempts.Store(0)
	if _, err := fetchURL(context.Background(), client, "http://mock.local/not-found"); err == nil || attempts.Load() != 1 {
		t.Fatalf("expected immediate fail on 404 without retry, err=%v attempts=%d", err, attempts.Load())
	}
}

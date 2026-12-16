package deckbuilder

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"edopbot/internal/carddb"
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

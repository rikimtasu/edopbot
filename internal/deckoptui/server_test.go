package deckoptui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/deckbuilder"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

func TestOfflineDeckOptUIHandler(t *testing.T) {
	lookup := &search.CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			14558127: {
				ID:        14558127,
				Name:      "Ash Blossom & Joyous Spring",
				Desc:      "Discard this card; negate that effect.",
				Type:      protocol.TypeMonster | protocol.TypeEffect | protocol.TypeTuner,
				ATK:       0,
				DEF:       1800,
				Level:     3,
				Attribute: protocol.AttributeFire,
				Race:      0x10,
				OT:        3,
				RoleMask:  carddb.RoleHandTrap,
			},
		},
	}
	locale := deckbuilder.LoadOfflineLocaleData("", "", "")
	locale.JA[14558127] = deckbuilder.OfflineCardText{
		Code: 14558127,
		Name: "灰流うらら",
		Desc: "このカードを手札から捨てて発動できる。",
	}
	cat := &deckbuilder.DeckTypeCatalog{Source: "offline"}
	blCat, err := deckbuilder.LoadBanlistCatalog("")
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}

	h := NewHandler(Config{
		DefaultFormat: deckbuilder.FormatTCG,
		Lookup:        lookup,
		Catalog:       cat,
		Banlists:      blCat,
		Locale:        locale,
		NativeDesktop: true,
	})

	// 1. Index HTML
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("100% Offline")) {
		t.Fatalf("unexpected index response: code=%d", rec.Code)
	}

	// 2. Meta endpoint
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/meta?format=tcg", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/meta failed: %d", rec.Code)
	}
	var meta map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatalf("decode meta: %v", err)
	}
	if meta["native_desktop"] != true {
		t.Fatalf("expected native_desktop=true, got %v", meta["native_desktop"])
	}

	// 3. Offline Japanese search
	body := bytes.NewBufferString(`{"query":"灰流","mode":"jp","format":"tcg"}`)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/cards/search", body))
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/cards/search failed: %d", rec.Code)
	}
	var sr deckbuilder.CardSearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &sr); err != nil {
		t.Fatalf("decode search: %v", err)
	}
	if len(sr.Results) != 1 || sr.Results[0].Code != 14558127 {
		t.Fatalf("expected Ash Blossom match, got %+v", sr.Results)
	}

	// 4. Offline card info modal endpoint
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cards/info?code=14558127&format=tcg", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/cards/info failed: %d", rec.Code)
	}
	var det deckbuilder.OfflineCardDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &det); err != nil {
		t.Fatalf("decode info: %v", err)
	}
	if det.JapaneseName != "灰流うらら" || det.JapaneseDesc == "" {
		t.Fatalf("expected offline JP detail, got %+v", det)
	}
}

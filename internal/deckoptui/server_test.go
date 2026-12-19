package deckoptui

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"edopbot/internal/botrunner"
	"edopbot/internal/carddb"
	"edopbot/internal/deckbuilder"
	"edopbot/internal/ocgcore"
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
	for _, needle := range []string{"analyzerTabFlowchart", "exportFlowchartSVG", "openTurn1Flowchart"} {
		if !bytes.Contains(rec.Body.Bytes(), []byte(needle)) {
			t.Fatalf("index.html missing expected UI marker %q", needle)
		}
	}

	for _, fontPath := range []string{
		"/fonts/KatagamiSans.woff2",
		"/fonts/KatagamiMono.woff2",
		"/fonts/PlusJakartaSans-Regular.woff2",
		"/fonts/JetBrainsMono-Regular.woff2",
	} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fontPath, nil))
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "font/woff2" || rec.Body.Len() == 0 {
			t.Fatalf("font serve failed for %s: code=%d content-type=%q size=%d", fontPath, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
		}
		if got := rec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
			t.Fatalf("unexpected font cache header for %s: %q", fontPath, got)
		}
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

func TestOfflineArtStoreAndHTTPCaching(t *testing.T) {
	tmp := t.TempDir()
	picsDir := filepath.Join(tmp, "pics")
	if err := os.MkdirAll(picsDir, 0o755); err != nil {
		t.Fatalf("mkdir pics: %v", err)
	}
	// Minimal JPEG/PNG magic headers
	jpgBytes := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01}
	pngBytes := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d}
	zipJpgBytes := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'Z', 'I', 'P', '!', 0x00, 0x02}

	// 1. Place card 14558127 in indexed pics/ directory
	if err := os.WriteFile(filepath.Join(picsDir, "14558127.jpg"), jpgBytes, 0o644); err != nil {
		t.Fatalf("write pic: %v", err)
	}
	// 2. Place card 89631139 inside a .ypk zip archive in pics/
	ypkPath := filepath.Join(picsDir, "extra.ypk")
	zf, err := os.Create(ypkPath)
	if err != nil {
		t.Fatalf("create ypk: %v", err)
	}
	zw := zip.NewWriter(zf)
	w, err := zw.Create("pics/89631139.jpg")
	if err != nil {
		t.Fatalf("zip create: %v", err)
	}
	_, _ = w.Write(zipJpgBytes)
	_ = zw.Close()
	_ = zf.Close()

	// 3. Open SQLite card_art.db and insert card 23434538 directly as a SQLite blob
	artDBPath := filepath.Join(tmp, "card_art.db")
	store, err := NewOfflineArtStore(artDBPath, picsDir)
	if err != nil {
		t.Fatalf("NewOfflineArtStore: %v", err)
	}
	defer store.Close()

	if err := store.Put(23434538, "image/png", pngBytes); err != nil {
		t.Fatalf("store.Put: %v", err)
	}
	if store.Count() != 3 {
		t.Fatalf("expected 3 unique offline art entries (dir + ypk + sqlite), got %d", store.Count())
	}

	// Mock YGOProDeck image server for user-triggered /api/art/sync-deck test
	mockImgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/10045474.jpg" {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(jpgBytes)
			return
		}
		http.NotFound(w, r)
	}))
	defer mockImgSrv.Close()
	store.syncBaseURL = mockImgSrv.URL
	store.syncDelay = 0

	lookup := &search.CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			14558127: {ID: 14558127, Name: "Ash Blossom & Joyous Spring", Type: protocol.TypeMonster | protocol.TypeEffect},
			23434538: {ID: 23434538, Name: `Maxx "C"`, Type: protocol.TypeMonster | protocol.TypeEffect},
			89631139: {ID: 89631139, Name: "Blue-Eyes White Dragon", Type: protocol.TypeMonster | protocol.TypeNormal},
		},
	}
	blCat, _ := deckbuilder.LoadBanlistCatalog("")
	h := NewHandler(Config{
		DefaultFormat: deckbuilder.FormatTCG,
		PicsDir:       picsDir,
		ArtStore:      store,
		Lookup:        lookup,
		Catalog:       &deckbuilder.DeckTypeCatalog{Source: "offline"},
		Banlists:      blCat,
		Locale:        deckbuilder.LoadOfflineLocaleData("", "", ""),
	})

	// Serve from indexed pics/ dir + verify Cache-Control and ETag + 304
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cards/art?code=14558127", nil))
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), jpgBytes) {
		t.Fatalf("pics/ serve failed: code=%d len=%d", rec.Code, rec.Body.Len())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=86400" {
		t.Fatalf("unexpected Cache-Control: %q", cc)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("expected non-empty ETag header")
	}
	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodGet, "/api/cards/art?code=14558127", nil)
	req304.Header.Set("If-None-Match", etag)
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified on matching ETag, got %d", rec304.Code)
	}

	// Serve from .ypk archive (verifies cached *zip.ReadCloser and repeated O(1) reads)
	if len(store.zipReaders) != 1 {
		t.Fatalf("expected 1 cached *zip.ReadCloser in store.zipReaders, got %d", len(store.zipReaders))
	}
	for attempt := 0; attempt < 2; attempt++ {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cards/art?code=89631139", nil))
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), zipJpgBytes) {
			t.Fatalf(".ypk cached serve attempt %d failed: code=%d len=%d", attempt, rec.Code, rec.Body.Len())
		}
	}

	// Serve from SQLite card_art.db blob
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cards/art?code=23434538", nil))
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), pngBytes) || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("sqlite blob serve failed: code=%d ct=%q len=%d", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
	}

	// Absent card returns 404 cleanly
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cards/art?code=99999999", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for absent art, got %d", rec.Code)
	}

	// /api/meta exposes offline_art_count
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/meta", nil))
	var meta map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &meta)
	if int(meta["offline_art_count"].(float64)) != 3 {
		t.Fatalf("expected offline_art_count=3 in /api/meta, got %v", meta["offline_art_count"])
	}

	// POST /api/art/import-dir packs picsDir into card_art.db
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/art/import-dir", strings.NewReader(fmt.Sprintf(`{"dir":%q}`, picsDir))))
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/art/import-dir failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var impResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &impResp)
	if int(impResp["imported"].(float64)) != 2 {
		t.Fatalf("expected 2 imported images (dir + ypk), got %v", impResp)
	}

	// POST /api/art/sync-deck fetches missing code 10045474 into card_art.db and skips existing 14558127
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/art/sync-deck", strings.NewReader(`{"codes":[14558127,10045474]}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/art/sync-deck failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var syncResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &syncResp)
	if int(syncResp["synced"].(float64)) != 1 || int(syncResp["skipped"].(float64)) != 1 {
		t.Fatalf("unexpected sync response: %v", syncResp)
	}
	if !store.Has(10045474) {
		t.Fatalf("expected synced card 10045474 to now be cached in card_art.db")
	}

	// Clean Close() releases all cached *zip.ReadCloser handles and SQLite DB without error.
	if err := store.Close(); err != nil {
		t.Fatalf("store.Close(): %v", err)
	}
	if len(store.zipReaders) != 0 || store.db != nil {
		t.Fatalf("expected zipReaders and db cleared after Close(), got readers=%d db=%v", len(store.zipReaders), store.db)
	}
}

func TestHeavyEndpointHardeningAndThrottling(t *testing.T) {
	// Build a 40-card synthetic deck with 16 unique cards for GA optimize tests.
	cards := make(map[uint32]*carddb.CardRecord, 20)
	var ydkLines []string
	ydkLines = append(ydkLines, "#main")
	for i := 0; i < 16; i++ {
		code := uint32(50000000 + i)
		role := carddb.RoleExtender
		if i < 5 {
			role = carddb.RoleStarter
		} else if i >= 12 {
			role = carddb.RoleHandTrap
		}
		rec := &carddb.CardRecord{
			ID:        code,
			Name:      fmt.Sprintf("Test Card %d", i),
			Type:      protocol.TypeMonster | protocol.TypeEffect,
			ATK:       1800,
			DEF:       1200,
			Level:     4,
			Attribute: protocol.AttributeDark,
			Race:      0x1,
			OT:        3,
			RoleMask:  role,
		}
		rec.Scores[carddb.IdxStarter] = 0.6
		cards[code] = rec
		copies := 3
		if i >= 10 {
			copies = 2
		}
		for c := 0; c < copies && len(ydkLines)-1 < 40; c++ {
			ydkLines = append(ydkLines, fmt.Sprintf("%d", code))
		}
	}
	ydk := strings.Join(ydkLines, "\n") + "\n#extra\n!side\n"

	lookup := &search.CardLookup{Cards: cards}
	blCat, _ := deckbuilder.LoadBanlistCatalog("")
	store, _ := NewOfflineArtStore("")
	h := NewHandler(Config{
		DefaultFormat: deckbuilder.FormatTCG,
		Lookup:        lookup,
		Catalog:       &deckbuilder.DeckTypeCatalog{Source: "offline"},
		Banlists:      blCat,
		Locale:        deckbuilder.LoadOfflineLocaleData("", "", ""),
		ArtStore:      store,
	})

	// 1. All heavy endpoints reject non-POST methods with 405 Method Not Allowed.
	for _, ep := range []string{"/api/autobuild", "/api/autobuild-from-cards", "/api/repair", "/api/analyze", "/api/optimize"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, ep, nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s: expected 405, got %d", ep, rec.Code)
		}
	}

	// 2. clampAPIGenerations clamps > 120 and defaults <= 0.
	if got := clampAPIGenerations(0); got != 35 {
		t.Fatalf("clampAPIGenerations(0) = %d, want 35", got)
	}
	if got := clampAPIGenerations(-5); got != 35 {
		t.Fatalf("clampAPIGenerations(-5) = %d, want 35", got)
	}
	if got := clampAPIGenerations(9999); got != 120 {
		t.Fatalf("clampAPIGenerations(9999) = %d, want 120", got)
	}

	// 3. /api/optimize clamps requested Generations > 120 down to 120.
	payload, _ := json.Marshal(map[string]any{
		"ydk":                 ydk,
		"format":              "tcg",
		"target_main_size":    40,
		"generations":         500,
		"allow_synergy_swaps": false,
		"seed":                1,
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/optimize", bytes.NewReader(payload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/optimize (generations=500) failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var optResp struct {
		Result deckbuilder.OptResult `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &optResp); err != nil {
		t.Fatalf("decode optResp: %v", err)
	}
	// History has initial baseline + 1 entry per generation (<= 121).
	if len(optResp.Result.History) == 0 || len(optResp.Result.History) > 121 {
		t.Fatalf("expected Generations clamped to <=120 (history <=121), got len(History)=%d", len(optResp.Result.History))
	}

	// 4. Oversized (> 2 MiB) request body is rejected cleanly.
	huge := `{"ydk":"` + strings.Repeat("A", (2<<20)+1024) + `"}`
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/repair", strings.NewReader(huge)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on >2MiB body, got %d", rec.Code)
	}

	// 5. Concurrent overlapping /api/optimize runs are rejected with 409 Conflict (no stacked GA runs).
	const concurrentN = 6
	startCh := make(chan struct{})
	codes := make([]int, concurrentN)
	var wg sync.WaitGroup
	for i := 0; i < concurrentN; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startCh
			r := httptest.NewRecorder()
			h.ServeHTTP(r, httptest.NewRequest(http.MethodPost, "/api/optimize", bytes.NewReader(payload)))
			codes[idx] = r.Code
		}(i)
	}
	close(startCh)
	wg.Wait()

	okCount, conflictCount := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusOK:
			okCount++
		case http.StatusConflict:
			conflictCount++
		default:
			t.Fatalf("unexpected concurrent /api/optimize status: %d (all=%v)", c, codes)
		}
	}
	if okCount == 0 || conflictCount == 0 {
		t.Fatalf("expected concurrent /api/optimize to allow 1+ and reject overlapping with 409, got codes=%v", codes)
	}
}

func TestBotEndpointsAndTestHandTraceHandler(t *testing.T) {
	lookup, err := search.LoadCardLookup("../../data/card_index.db")
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}
	blCat, err := deckbuilder.LoadBanlistCatalog("../../data/lflists")
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}
	env, err := ocgcore.NewEnv("../../data/cards.cdb", "../../third_party/scripts")
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	defer env.Close()
	pool, err := ocgcore.NewWorkerPool(env, 2)
	if err != nil {
		t.Fatalf("NewWorkerPool: %v", err)
	}
	defer pool.Close()

	runner := botrunner.NewRunner()
	defer runner.Stop()
	store, _ := NewOfflineArtStore("")

	h := NewHandler(Config{
		DefaultFormat: deckbuilder.FormatTCG,
		Lookup:        lookup,
		Catalog:       &deckbuilder.DeckTypeCatalog{Source: "offline"},
		Banlists:      blCat,
		Locale:        deckbuilder.LoadOfflineLocaleData("", "", ""),
		Pool:          pool,
		ArtStore:      store,
		BotRunner:     runner,
	})

	// 1. GET /api/bot/status returns idle status JSON
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/bot/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/bot/status failed: %d", rec.Code)
	}
	var st botrunner.StatusSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode bot status: %v", err)
	}
	if st.Running || st.Connected || st.SelfLP != 8000 || st.OppLP != 8000 {
		t.Fatalf("unexpected initial bot status: %+v", st)
	}

	// 2. Non-POST on /api/bot/start, /api/bot/stop, /api/testhand returns 405
	for _, ep := range []string{"/api/bot/start", "/api/bot/stop", "/api/testhand"} {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest(http.MethodGet, ep, nil))
		if r.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s: expected 405, got %d", ep, r.Code)
		}
	}

	// 3. POST /api/bot/stop succeeds cleanly when idle
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bot/stop", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/bot/stop failed: %d", rec.Code)
	}

	// 4. POST /api/testhand: Draw 5 (Going 1st), Draw 6 (Going 2nd), and Play Out Turn 1 in ocgcore
	ydkRaw, err := os.ReadFile("../../decks/starter_warrior.ydk")
	if err != nil {
		t.Fatalf("read starter_warrior.ydk: %v", err)
	}

	// 3b. POST /api/bot/start rejects unknown protocol and wires classic ygopro protocol + pro_ver
	badProtoBody, _ := json.Marshal(map[string]any{
		"ydk":      string(ydkRaw),
		"protocol": "neos-ws",
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bot/start", bytes.NewReader(badProtoBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported protocol, got %d", rec.Code)
	}

	classicBody, _ := json.Marshal(map[string]any{
		"ydk":      string(ydkRaw),
		"host":     "127.0.0.1",
		"port":     1,
		"protocol": "ygopro",
		"pro_ver":  0x1360,
		"pass":     "M#room",
		"name":     "ClassicGUIBot",
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bot/start", bytes.NewReader(classicBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/bot/start (ygopro) failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var classicSt botrunner.StatusSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &classicSt); err != nil {
		t.Fatalf("decode classic bot status: %v", err)
	}
	if classicSt.Protocol != "ygopro" {
		t.Fatalf("expected protocol=ygopro in /api/bot/start response, got %q", classicSt.Protocol)
	}
	// Verify GET /api/bot/status also exposes protocol=ygopro, then stop cleanly.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/bot/status", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &classicSt); err != nil || classicSt.Protocol != "ygopro" {
		t.Fatalf("GET /api/bot/status protocol=%q err=%v, want ygopro", classicSt.Protocol, err)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bot/stop", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/bot/stop after ygopro start failed: %d", rec.Code)
	}

	// 3c. POST /api/bot/start validates online testing fields (lobby_timeout_sec, replay_dir, trace_dir)
	badTimeoutBody, _ := json.Marshal(map[string]any{
		"ydk":               string(ydkRaw),
		"lobby_timeout_sec": -10,
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bot/start", bytes.NewReader(badTimeoutBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for negative lobby_timeout_sec, got %d", rec.Code)
	}

	badReplayDirBody, _ := json.Marshal(map[string]any{
		"ydk":        string(ydkRaw),
		"replay_dir": "../../outside_replays",
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bot/start", bytes.NewReader(badReplayDirBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for out-of-workspace replay_dir, got %d", rec.Code)
	}

	onlineBody, _ := json.Marshal(map[string]any{
		"ydk":               string(ydkRaw),
		"host":              "127.0.0.1",
		"port":              1,
		"mode":              "create",
		"room_name":         "Test Bo3 Room",
		"match":             true,
		"loop":              true,
		"chat":              true,
		"greeting":          "[AI] Casual test",
		"lobby_timeout_sec": 600,
		"replay_dir":        "replay/online",
		"trace_dir":         "replay/traces",
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bot/start", bytes.NewReader(onlineBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/bot/start (online testing) failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bot/stop", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/bot/stop after online testing start failed: %d", rec.Code)
	}

	// 3d. POST /api/bot/probe tests TCP connectivity for both edopro and ygopro servers
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for probe test: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			_ = c.Close()
		}
	}()
	probePort := ln.Addr().(*net.TCPAddr).Port
	for _, proto := range []string{"edopro", "ygopro"} {
		probeBody, _ := json.Marshal(map[string]any{
			"host":     "127.0.0.1",
			"port":     probePort,
			"protocol": proto,
		})
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bot/probe", bytes.NewReader(probeBody)))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/bot/probe (%s) failed: %d %s", proto, rec.Code, rec.Body.String())
		}
		var pr protocol.ProbeResult
		if err := json.Unmarshal(rec.Body.Bytes(), &pr); err != nil || !pr.Reachable || string(pr.Protocol) != proto {
			t.Fatalf("unexpected probe response for %s: %+v err=%v", proto, pr, err)
		}
	}
	badProbeBody, _ := json.Marshal(map[string]any{
		"host":     "127.0.0.1",
		"port":     7911,
		"protocol": "invalid",
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bot/probe", bytes.NewReader(badProbeBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid probe protocol, got %d", rec.Code)
	}

	// Draw 5 (no playout)
	bodyDraw5, _ := json.Marshal(map[string]any{
		"ydk":          string(ydkRaw),
		"going_second": false,
		"seed":         123,
		"play_out":     false,
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/testhand", bytes.NewReader(bodyDraw5)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/testhand draw5 failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var draw5Resp struct {
		Trace deckbuilder.HandTraceResult `json:"trace"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &draw5Resp); err != nil {
		t.Fatalf("decode draw5Resp: %v", err)
	}
	if len(draw5Resp.Trace.OpeningHand) != 5 || draw5Resp.Trace.PlayedOut {
		t.Fatalf("unexpected draw5 trace: hand=%d playedOut=%v", len(draw5Resp.Trace.OpeningHand), draw5Resp.Trace.PlayedOut)
	}

	// Play Out Turn 1 (Going 2nd -> 6 cards + ocgcore steps + EndBoard)
	bodyPlay, _ := json.Marshal(map[string]any{
		"ydk":          string(ydkRaw),
		"going_second": true,
		"seed":         42,
		"play_out":     true,
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/testhand", bytes.NewReader(bodyPlay)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/testhand play_out failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var playResp struct {
		Trace deckbuilder.HandTraceResult `json:"trace"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &playResp); err != nil {
		t.Fatalf("decode playResp: %v", err)
	}
	if len(playResp.Trace.OpeningHand) != 6 || !playResp.Trace.PlayedOut || playResp.Trace.EndBoard == nil || len(playResp.Trace.Steps) == 0 {
		t.Fatalf("unexpected play_out trace: hand=%d playedOut=%v steps=%d endBoard=%v",
			len(playResp.Trace.OpeningHand), playResp.Trace.PlayedOut, len(playResp.Trace.Steps), playResp.Trace.EndBoard)
	}
}

func TestRandomizeDeckEndpoint(t *testing.T) {
	lookup, err := search.LoadCardLookup("../../data/card_index.db")
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}
	cat, err := deckbuilder.LoadDeckTypeCatalog("../../data/deck_types.json")
	if err != nil {
		t.Fatalf("LoadDeckTypeCatalog: %v", err)
	}
	blCat, err := deckbuilder.LoadBanlistCatalog("../../data/lflists")
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}
	locale := deckbuilder.LoadOfflineLocaleData("", "", "")
	store, _ := NewOfflineArtStore("")

	h := NewHandler(Config{
		DefaultFormat: deckbuilder.FormatTCG,
		Lookup:        lookup,
		Catalog:       cat,
		Banlists:      blCat,
		Locale:        locale,
		ArtStore:      store,
	})

	// 1. Non-POST returns 405 Method Not Allowed
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/randomize-deck", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/randomize-deck: expected 405, got %d", rec.Code)
	}

	// 2. POST /api/randomize-deck succeeds across modes and returns expected payload
	for _, mode := range []string{"archetype", "hybrid", "freeform", "any"} {
		body, _ := json.Marshal(map[string]any{
			"mode":             mode,
			"format":           deckbuilder.FormatTCG,
			"target_main_size": 40,
			"target_side_size": 15,
			"optimize":         false,
			"sim_hands":        0,
			"seed":             777,
		})
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/randomize-deck", bytes.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/randomize-deck (mode=%s) failed: code=%d body=%s", mode, rec.Code, rec.Body.String())
		}
		var resp struct {
			Result       deckbuilder.AutoBuildResult `json:"result"`
			ModeUsed     string                      `json:"mode_used"`
			ThemeSummary string                      `json:"theme_summary"`
			Suggestions  deckbuilder.DeckSuggestions `json:"suggestions"`
			JPNames      map[uint32]string           `json:"jp_names"`
			Elapsed      string                      `json:"elapsed"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode /api/randomize-deck (mode=%s): %v", mode, err)
		}
		if mode != "any" && resp.ModeUsed != mode {
			t.Errorf("mode=%s: got mode_used=%q", mode, resp.ModeUsed)
		}
		if strings.TrimSpace(resp.ThemeSummary) == "" {
			t.Errorf("mode=%s: empty theme_summary", mode)
		}
		if resp.Elapsed == "" {
			t.Errorf("mode=%s: empty elapsed", mode)
		}
		if resp.Result.Deck == nil || len(resp.Result.Deck.Main) < 40 {
			t.Fatalf("mode=%s: expected >=40 Main cards, got %+v", mode, resp.Result.Deck)
		}
		if len(resp.Result.ValidationIssues) != 0 {
			t.Errorf("mode=%s (%s): banlist validation issues: %v", mode, resp.ThemeSummary, resp.Result.ValidationIssues)
		}
		if len(resp.Suggestions.Additions) == 0 {
			t.Errorf("mode=%s (%s): expected non-empty suggestions.additions", mode, resp.ThemeSummary)
		}
	}

	// 3. POST /api/suggest-cards returns valid suggestions for a YDK deck
	ydkRaw, err := os.ReadFile("../../decks/starter_warrior.ydk")
	if err == nil {
		body, _ := json.Marshal(map[string]any{
			"ydk":    string(ydkRaw),
			"format": deckbuilder.FormatTCG,
			"limit":  8,
		})
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/suggest-cards", bytes.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/suggest-cards failed: code=%d body=%s", rec.Code, rec.Body.String())
		}
		var sugResp struct {
			Suggestions deckbuilder.DeckSuggestions `json:"suggestions"`
			Elapsed     string                      `json:"elapsed"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &sugResp); err != nil {
			t.Fatalf("decode /api/suggest-cards: %v", err)
		}
		if len(sugResp.Suggestions.Additions) == 0 {
			t.Errorf("expected non-empty suggestions from /api/suggest-cards")
		}
	}
}

func TestFreeformBuildEndpoint(t *testing.T) {
	lookup, err := search.LoadCardLookup("../../data/card_index.db")
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}
	blCat, err := deckbuilder.LoadBanlistCatalog("../../data/lflists")
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}
	locale := deckbuilder.LoadOfflineLocaleData("", "", "")
	h := NewHandler(Config{
		DefaultFormat: deckbuilder.FormatTCG,
		Lookup:        lookup,
		Banlists:      blCat,
		Locale:        locale,
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/freeform-build", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/freeform-build: expected 405, got %d", rec.Code)
	}

	body, err := json.Marshal(map[string]any{
		"attribute":        "DARK",
		"race":             "Dragon",
		"mechanic":         "Synchro",
		"playstyle":        "Combo",
		"format":           deckbuilder.FormatTCG,
		"target_main_size": 40,
		"target_side_size": 15,
		"optimize":         false,
		"sim_hands":        0,
		"seed":             11,
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/freeform-build", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/freeform-build failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Result      deckbuilder.AutoBuildResult `json:"result"`
		Suggestions deckbuilder.DeckSuggestions `json:"suggestions"`
		JPNames     map[uint32]string           `json:"jp_names"`
		Elapsed     string                      `json:"elapsed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode /api/freeform-build: %v", err)
	}
	if resp.Result.Deck == nil || len(resp.Result.Deck.Main) < 40 {
		t.Fatalf("expected a deck with at least 40 Main cards, got %+v", resp.Result.Deck)
	}
	if issues := deckbuilder.ValidateWithBanlist(resp.Result.Deck, lookup, blCat.Get(deckbuilder.FormatTCG)); len(issues) != 0 {
		t.Errorf("freeform deck is not banlist legal: %v", issues)
	}
	if len(resp.Result.ValidationIssues) != 0 {
		t.Errorf("builder reported banlist issues: %v", resp.Result.ValidationIssues)
	}
	if len(resp.Suggestions.Additions) == 0 {
		t.Errorf("expected non-empty suggestions from /api/freeform-build")
	}
	if resp.Elapsed == "" {
		t.Errorf("expected elapsed time in /api/freeform-build response")
	}
}

func TestComboOddsSmallWorldAndSplashEndpoints(t *testing.T) {
	lookup, err := search.LoadCardLookup("../../data/card_index.db")
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}
	cat, err := deckbuilder.LoadDeckTypeCatalog("../../data/deck_types.json")
	if err != nil {
		t.Fatalf("LoadDeckTypeCatalog: %v", err)
	}
	blCat, err := deckbuilder.LoadBanlistCatalog("../../data/lflists")
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}
	locale := deckbuilder.LoadOfflineLocaleData("", "", "")
	store, _ := NewOfflineArtStore("")

	h := NewHandler(Config{
		DefaultFormat: deckbuilder.FormatTCG,
		Lookup:        lookup,
		Catalog:       cat,
		Banlists:      blCat,
		Locale:        locale,
		ArtStore:      store,
	})

	// 1. Non-POST returns 405 on all three endpoints
	for _, ep := range []string{"/api/combo-odds", "/api/small-world", "/api/splash/preview"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, ep, nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s: expected 405, got %d", ep, rec.Code)
		}
	}

	// Build a real legal deck via /api/autobuild to feed into all three endpoints.
	abBody, _ := json.Marshal(map[string]any{
		"deck_type":        "Sky Striker",
		"format":           deckbuilder.FormatTCG,
		"target_main_size": 40,
		"target_side_size": 15,
		"optimize":         false,
		"seed":             42,
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/autobuild", bytes.NewReader(abBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/autobuild failed: %d %s", rec.Code, rec.Body.String())
	}
	var abResp struct {
		Result deckbuilder.AutoBuildResult `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &abResp); err != nil {
		t.Fatalf("decode autobuild: %v", err)
	}
	ydk := abResp.Result.YDK

	// 2. POST /api/combo-odds (first get suggested_groups, then evaluate a rule)
	coReq1, _ := json.Marshal(map[string]any{"ydk": ydk, "groups": []any{}, "rules": []any{}})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/combo-odds", bytes.NewReader(coReq1)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/combo-odds (auto-fill) failed: %d %s", rec.Code, rec.Body.String())
	}
	var coResp1 deckbuilder.ComboOddsResult
	if err := json.Unmarshal(rec.Body.Bytes(), &coResp1); err != nil {
		t.Fatalf("decode combo-odds 1: %v", err)
	}
	if coResp1.DeckSize != 40 || len(coResp1.SuggestedGroups) == 0 {
		t.Fatalf("expected 40-card deck and suggested groups, got size=%d groups=%d", coResp1.DeckSize, len(coResp1.SuggestedGroups))
	}

	coReq2, _ := json.Marshal(map[string]any{
		"ydk":    ydk,
		"groups": coResp1.SuggestedGroups,
		"rules": []deckbuilder.ComboRule{
			{
				Name: "Open Primary Group",
				Conditions: []deckbuilder.GroupCondition{
					{GroupID: coResp1.SuggestedGroups[0].ID, Min: 1},
				},
			},
		},
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/combo-odds", bytes.NewReader(coReq2)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/combo-odds (eval) failed: %d %s", rec.Code, rec.Body.String())
	}
	var coResp2 deckbuilder.ComboOddsResult
	if err := json.Unmarshal(rec.Body.Bytes(), &coResp2); err != nil {
		t.Fatalf("decode combo-odds 2: %v", err)
	}
	if len(coResp2.PerRule) != 1 || coResp2.AnyRule5 <= 0 || coResp2.AnyRule6 < coResp2.AnyRule5 {
		t.Fatalf("unexpected combo-odds result: %+v", coResp2)
	}

	// 3. POST /api/small-world
	swReq, _ := json.Marshal(map[string]any{
		"ydk":    ydk,
		"format": deckbuilder.FormatTCG,
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/small-world", bytes.NewReader(swReq)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/small-world failed: %d %s", rec.Code, rec.Body.String())
	}
	var swResp deckbuilder.SmallWorldReport
	if err := json.Unmarshal(rec.Body.Bytes(), &swResp); err != nil {
		t.Fatalf("decode small-world: %v", err)
	}
	if swResp.TotalMainMonsters == 0 || len(swResp.Targets) == 0 || len(swResp.ExternalBridges) == 0 {
		t.Fatalf("expected populated SmallWorldReport, got monsters=%d targets=%d ext=%d",
			swResp.TotalMainMonsters, len(swResp.Targets), len(swResp.ExternalBridges))
	}

	// 4. POST /api/splash/preview
	spReq, _ := json.Marshal(map[string]any{
		"ydk":    ydk,
		"engine": "Fiendsmith",
		"format": deckbuilder.FormatTCG,
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/splash/preview", bytes.NewReader(spReq)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/splash/preview failed: %d %s", rec.Code, rec.Body.String())
	}
	var spResp deckbuilder.SplashPreview
	if err := json.Unmarshal(rec.Body.Bytes(), &spResp); err != nil {
		t.Fatalf("decode splash preview: %v", err)
	}
	if len(spResp.MainAdded) == 0 || strings.TrimSpace(spResp.PreviewYDK) == "" {
		t.Fatalf("expected MainAdded and PreviewYDK, got main=%d ydkLen=%d", len(spResp.MainAdded), len(spResp.PreviewYDK))
	}
	if len(spResp.ValidationIssues) != 0 {
		t.Errorf("expected 0 validation issues on splash preview, got: %v", spResp.ValidationIssues)
	}
}

func TestDeckBuilderDefaultVisualGridAndCardThumbs(t *testing.T) {
	h := NewHandler(Config{DefaultFormat: deckbuilder.FormatTCG})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / failed: %d", rec.Code)
	}
	html := rec.Body.String()
	for _, want := range []string{
		`localStorage.getItem('mygo-deck-view') || 'grid'`,
		`<div id="deckVisualGrid" class="deck-visual-grid"></div>`,
		`function renderCardThumb(code, title, typeLabel, size)`,
		`loading="lazy" decoding="async"`,
		`replaceVisualArtWithFallback(this)`,
		`replaceThumbWithFallback(this)`,
		`/api/cards/art?code=`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing expected card-art markup %q", want)
		}
	}
	if strings.Contains(html, `art-placeholder&quot;>No Art`) {
		t.Errorf("index.html still contains legacy plain 'No Art' fallback")
	}
}

func TestBrowserModeOriginAndPathHardening(t *testing.T) {
	h := NewHandler(Config{DefaultFormat: deckbuilder.FormatTCG})
	scheme := "http://"

	// 1. Cross-port loopback Origin is rejected in browser mode.
	req := httptest.NewRequest(http.MethodGet, "/api/meta", nil)
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Origin", scheme+"localhost:3000")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-port Origin, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 2. Exact same-origin Host is allowed.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Origin", scheme+"127.0.0.1:8080")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for same-origin request, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 3. Cross-site Sec-Fetch-Site on POST is rejected.
	req = httptest.NewRequest(http.MethodPost, "/api/cancel", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site POST, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 4. POST /api/cancel returns 200 {"canceled":false} when idle; GET returns 405.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cancel", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET /api/cancel, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/cancel", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for POST /api/cancel, got %d (%s)", rec.Code, rec.Body.String())
	}
	var cancelResp map[string]bool
	if err := json.Unmarshal(rec.Body.Bytes(), &cancelResp); err != nil {
		t.Fatalf("decode /api/cancel: %v", err)
	}
	if cancelResp["canceled"] {
		t.Fatalf("expected canceled=false when idle, got true")
	}

	// 5. Out-of-workspace paths are rejected in browser mode across filesystem endpoints.
	outsideDir := t.TempDir()
	outsideYDK := filepath.Join(outsideDir, "escape.ydk")

	cases := []struct {
		endpoint string
		body     string
	}{
		{"/api/batch-build", fmt.Sprintf(`{"deck_types":["Blue-Eyes"],"out_dir":%q}`, outsideDir)},
		{"/api/brew", fmt.Sprintf(`{"count":1,"out_dir":%q}`, outsideDir)},
		{"/api/batch-load", fmt.Sprintf(`{"path":%q}`, outsideYDK)},
		{"/api/art/import-dir", fmt.Sprintf(`{"dir":%q}`, outsideDir)},
	}
	for _, tc := range cases {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, tc.endpoint, strings.NewReader(tc.body)))
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s with outside path: expected 403, got %d (%s)", tc.endpoint, rec.Code, rec.Body.String())
		}
	}
}

func TestConfinePathToRootsRejectsSymlinkEscape(t *testing.T) {
	rootDir := t.TempDir()
	outsideDir := t.TempDir()

	// Non-existent path inside rootDir must still be allowed.
	insideNew := filepath.Join(rootDir, "newdir", "deck.ydk")
	if _, err := confinePathToRoots(insideNew, []string{rootDir}); err != nil {
		t.Fatalf("expected new path inside rootDir to be allowed, got: %v", err)
	}

	// Create a symlink (or NTFS directory junction on Windows) pointing outside rootDir.
	linkPath := filepath.Join(rootDir, "escape_link")
	if err := os.Symlink(outsideDir, linkPath); err != nil {
		if runtime.GOOS == "windows" {
			if jErr := exec.Command("cmd", "/c", "mklink", "/J", linkPath, outsideDir).Run(); jErr != nil {
				t.Skipf("cannot create symlink or junction on this environment: %v / %v", err, jErr)
			}
		} else {
			t.Skipf("cannot create symlink on this environment: %v", err)
		}
	}

	// Both existing and non-existent targets through the link must be rejected.
	for _, candidate := range []string{linkPath, filepath.Join(linkPath, "secret.ydk")} {
		if got, err := confinePathToRoots(candidate, []string{rootDir}); err == nil {
			t.Fatalf("expected symlink/junction escape %q to be rejected, got allowed path %q", candidate, got)
		}
	}
}

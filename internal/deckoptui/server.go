package deckoptui

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"edopbot/internal/botrunner"
	"edopbot/internal/deckbuilder"
	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

//go:embed ui/index.html
var uiHTML []byte

//go:embed ui/fonts/*.woff2 ui/fonts/OFL-*.txt
var uiFonts embed.FS

const (
	maxAPIRequestBytes = 2 << 20 // 2 MiB max JSON request payload
	maxAPIGenerations  = 120
)

func clampAPIGenerations(g int) int {
	if g <= 0 {
		return 35
	}
	if g > maxAPIGenerations {
		return maxAPIGenerations
	}
	return g
}

// Config configures the 100% offline Deck Builder & Optimizer UI handler and MyGo desktop host.
type Config struct {
	DefaultDeckPath string
	DefaultFormat   string
	CDBPath         string
	JACDBPath       string
	StringsENPath   string
	StringsJAPath   string
	PicsDir         string
	ArtDBPath       string
	LFListsDir      string
	DeckTypesPath   string

	Lookup    *search.CardLookup
	Catalog   *deckbuilder.DeckTypeCatalog
	Banlists  *deckbuilder.BanlistCatalog
	Locale    *deckbuilder.OfflineLocaleData
	Pool      *ocgcore.WorkerPool
	ArtStore  *OfflineArtStore
	BotRunner *botrunner.Runner

	NativeDesktop bool
	OpenYDKDialog func() (path string, content string, err error)
	SaveYDKDialog func(defaultName, content string) (path string, err error)
}

// NewHandler creates the HTTP handler powering both the MyGo desktop GUI (edopbot://localhost/)
// and optional browser mode (-serve). All card search, Japanese names/texts, banlists, meta decks,
// and Turn-1 simulation run 100% offline.
func NewHandler(cfg Config) http.Handler {
	mux := http.NewServeMux()
	var dataMu sync.RWMutex
	var updating atomic.Bool
	var artSyncing atomic.Bool

	var (
		heavyJobMu   sync.Mutex
		activeCancel context.CancelFunc
	)
	beginHeavyJob := func(parent context.Context) (context.Context, func(), bool) {
		heavyJobMu.Lock()
		if activeCancel != nil {
			heavyJobMu.Unlock()
			return nil, nil, false
		}
		jobCtx, cancel := context.WithCancel(parent)
		activeCancel = cancel
		heavyJobMu.Unlock()
		var doneOnce sync.Once
		done := func() {
			doneOnce.Do(func() {
				cancel()
				heavyJobMu.Lock()
				activeCancel = nil
				heavyJobMu.Unlock()
			})
		}
		return jobCtx, done, true
	}
	cancelHeavyJob := func() bool {
		heavyJobMu.Lock()
		cancel := activeCancel
		heavyJobMu.Unlock()
		if cancel == nil {
			return false
		}
		cancel()
		return true
	}

	workDir, _ := os.Getwd()
	var deckAllowedRoots []string
	if workDir != "" {
		deckAllowedRoots = append(deckAllowedRoots, workDir)
	}
	artAllowedRoots := append([]string(nil), deckAllowedRoots...)
	artAllowedRoots = append(artAllowedRoots, DefaultLocalPicsDirs(cfg.PicsDir, cfg.CDBPath)...)

	catalog := cfg.Catalog
	banlists := cfg.Banlists
	locale := cfg.Locale
	if locale == nil {
		locale = deckbuilder.LoadOfflineLocaleData(cfg.JACDBPath, cfg.StringsENPath, cfg.StringsJAPath)
	}
	searchIdx := deckbuilder.NewSearchIndex(cfg.Lookup, locale)

	artStore := cfg.ArtStore
	if artStore == nil {
		picsDirs := DefaultLocalPicsDirs(cfg.PicsDir, cfg.CDBPath)
		var err error
		artStore, err = NewOfflineArtStore(cfg.ArtDBPath, picsDirs...)
		if err != nil {
			log.Printf("Warning: offline art DB unavailable (%v); using indexed pics/ only", err)
			artStore, _ = NewOfflineArtStore("", picsDirs...)
		}
	}
	botRunner := cfg.BotRunner
	if botRunner == nil {
		botRunner = botrunner.NewRunner()
	}

	defaultFormat := cfg.DefaultFormat
	if defaultFormat == "" {
		defaultFormat = deckbuilder.FormatTCG
	}

	getData := func() (*deckbuilder.DeckTypeCatalog, *deckbuilder.BanlistCatalog, *deckbuilder.OfflineLocaleData, *deckbuilder.SearchIndex) {
		dataMu.RLock()
		defer dataMu.RUnlock()
		return catalog, banlists, locale, searchIdx
	}

	collectJPNames := func(rep deckbuilder.DeckReport, loc *deckbuilder.OfflineLocaleData) map[uint32]string {
		if loc == nil || loc.JACount() == 0 {
			return nil
		}
		out := make(map[uint32]string, len(rep.Cards))
		for _, c := range rep.Cards {
			if ja, ok := loc.GetJA(c.Code); ok && ja.Name != "" {
				out[c.Code] = ja.Name
			}
		}
		return out
	}

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "/index.html" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(uiHTML)
	})

	mux.HandleFunc("/fonts/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/fonts/")
		if name == "" || path.Base(name) != name {
			http.NotFound(w, r)
			return
		}
		contentType := ""
		switch {
		case strings.HasSuffix(name, ".woff2"):
			contentType = "font/woff2"
		case strings.HasPrefix(name, "OFL-") && strings.HasSuffix(name, ".txt"):
			contentType = "text/plain; charset=utf-8"
		default:
			http.NotFound(w, r)
			return
		}
		font, err := uiFonts.ReadFile("ui/fonts/" + name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		_, _ = w.Write(font)
	})

	mux.HandleFunc("/api/default", func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(cfg.DefaultDeckPath) == "" {
			http.Error(w, "no default deck configured", http.StatusNotFound)
			return
		}
		raw, err := os.ReadFile(cfg.DefaultDeckPath)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(raw)
	})

	mux.HandleFunc("/api/meta", func(w http.ResponseWriter, r *http.Request) {
		curCat, curBL, curLoc, _ := getData()
		fmtParam := r.URL.Query().Get("format")
		if fmtParam == "" {
			fmtParam = defaultFormat
		}
		bl := curBL.Get(fmtParam)
		writeJSON(w, map[string]any{
			"default_format":     deckbuilder.NormalizeFormat(defaultFormat),
			"active_banlist":     bl.Summary(),
			"banlists":           curBL.Summaries(),
			"deck_types":         curCat.Summaries(fmtParam),
			"splash_engines":     deckbuilder.PopularSplashEngines(),
			"setcode_archetypes": curLoc.AllArchetypes(),
			"generated_at":       curCat.GeneratedAt,
			"source":             curCat.Source,
			"offline_ja_count":   curLoc.JACount(),
			"offline_ja_path":    curLoc.JACDBPath,
			"offline_art_count":  artStore.Count(),
			"offline_art_db":     artStore.DBPath(),
			"native_desktop":     cfg.NativeDesktop,
		})
	})

	mux.HandleFunc("/api/dialog/open-ydk", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		if cfg.OpenYDKDialog == nil {
			writeJSONErr(w, http.StatusNotImplemented, fmt.Errorf("native open dialog unavailable in browser mode"))
			return
		}
		path, content, err := cfg.OpenYDKDialog()
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err)
			return
		}
		if path == "" {
			writeJSON(w, map[string]any{"canceled": true})
			return
		}
		writeJSON(w, map[string]any{
			"canceled": false,
			"path":     path,
			"name":     strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)),
			"ydk":      content,
		})
	})

	mux.HandleFunc("/api/dialog/save-ydk", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		if cfg.SaveYDKDialog == nil {
			writeJSONErr(w, http.StatusNotImplemented, fmt.Errorf("native save dialog unavailable in browser mode"))
			return
		}
		var req struct {
			Name string `json:"name"`
			YDK  string `json:"ydk"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		path, err := cfg.SaveYDKDialog(req.Name, req.YDK)
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err)
			return
		}
		if path == "" {
			writeJSON(w, map[string]any{"canceled": true})
			return
		}
		writeJSON(w, map[string]any{
			"canceled": false,
			"path":     path,
		})
	})

	mux.HandleFunc("/api/cards/search", func(w http.ResponseWriter, r *http.Request) {
		_, curBL, _, curSearchIdx := getData()
		var req struct {
			Query           string   `json:"query"`
			Mode            string   `json:"mode"`
			Section         string   `json:"section"`
			CardKind        string   `json:"card_kind"`
			CardType        string   `json:"card_type"`
			CardSubtypes    []string `json:"card_subtypes"`
			Race            string   `json:"race"`
			Attribute       string   `json:"attribute"`
			LevelMin        *int     `json:"level_min"`
			LevelMax        *int     `json:"level_max"`
			ScaleMin        *int     `json:"scale_min"`
			ScaleMax        *int     `json:"scale_max"`
			ATKMin          *int     `json:"atk_min"`
			ATKMax          *int     `json:"atk_max"`
			DEFMin          *int     `json:"def_min"`
			DEFMax          *int     `json:"def_max"`
			LinkMarkers     uint32   `json:"link_markers"`
			LinkMarkerExact bool     `json:"link_marker_exact"`
			Role            string   `json:"role"`
			Format          string   `json:"format"`
			OnlyLegal       bool     `json:"only_legal"`
			Limit           int      `json:"limit"`
		}
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONErr(w, http.StatusBadRequest, err)
				return
			}
		} else {
			qp := r.URL.Query()
			parseOptInt := func(k string) *int {
				s := strings.TrimSpace(qp.Get(k))
				if s == "" {
					return nil
				}
				if v, err := strconv.Atoi(s); err == nil {
					return &v
				}
				return nil
			}
			req.Query = qp.Get("q")
			req.Mode = qp.Get("mode")
			req.Section = qp.Get("section")
			req.CardKind = qp.Get("card_kind")
			req.CardType = qp.Get("card_type")
			if subs := strings.TrimSpace(qp.Get("card_subtypes")); subs != "" {
				req.CardSubtypes = strings.Split(subs, ",")
			}
			req.Race = qp.Get("race")
			req.Attribute = qp.Get("attribute")
			req.LevelMin = parseOptInt("level_min")
			req.LevelMax = parseOptInt("level_max")
			req.ScaleMin = parseOptInt("scale_min")
			req.ScaleMax = parseOptInt("scale_max")
			req.ATKMin = parseOptInt("atk_min")
			req.ATKMax = parseOptInt("atk_max")
			req.DEFMin = parseOptInt("def_min")
			req.DEFMax = parseOptInt("def_max")
			if lm, err := strconv.ParseUint(strings.TrimSpace(qp.Get("link_markers")), 10, 32); err == nil {
				req.LinkMarkers = uint32(lm)
			}
			req.LinkMarkerExact = qp.Get("link_marker_exact") == "1" || qp.Get("link_marker_exact") == "true"
			req.Role = qp.Get("role")
			req.Format = qp.Get("format")
			req.OnlyLegal = qp.Get("only_legal") == "1" || qp.Get("only_legal") == "true"
			if v, err := strconv.Atoi(qp.Get("limit")); err == nil {
				req.Limit = v
			}
		}
		if req.Format == "" {
			req.Format = defaultFormat
		}
		bl := curBL.Get(req.Format)
		res := deckbuilder.SearchCardsIndexed(curSearchIdx, deckbuilder.CardSearchQuery{
			Query:           req.Query,
			Mode:            req.Mode,
			Section:         req.Section,
			CardKind:        req.CardKind,
			CardType:        req.CardType,
			CardSubtypes:    req.CardSubtypes,
			Race:            req.Race,
			Attribute:       req.Attribute,
			LevelMin:        req.LevelMin,
			LevelMax:        req.LevelMax,
			ScaleMin:        req.ScaleMin,
			ScaleMax:        req.ScaleMax,
			ATKMin:          req.ATKMin,
			ATKMax:          req.ATKMax,
			DEFMin:          req.DEFMin,
			DEFMax:          req.DEFMax,
			LinkMarkers:     req.LinkMarkers,
			LinkMarkerExact: req.LinkMarkerExact,
			Role:            req.Role,
			Banlist:         bl,
			OnlyLegal:       req.OnlyLegal,
			Limit:           req.Limit,
		})
		writeJSON(w, res)
	})

	mux.HandleFunc("/api/cards/info", func(w http.ResponseWriter, r *http.Request) {
		_, curBL, curLoc, _ := getData()
		qp := r.URL.Query()
		v, err := strconv.ParseUint(strings.TrimSpace(qp.Get("code")), 10, 32)
		if err != nil || v == 0 {
			writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("invalid card code"))
			return
		}
		fmtParam := qp.Get("format")
		if fmtParam == "" {
			fmtParam = defaultFormat
		}
		code := uint32(v)
		det, err := deckbuilder.BuildOfflineCardDetail(code, cfg.Lookup, curLoc, curBL, fmtParam, artStore.Has(code))
		if err != nil {
			writeJSONErr(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, det)
	})

	mux.HandleFunc("/api/cards/art", func(w http.ResponseWriter, r *http.Request) {
		v, err := strconv.ParseUint(strings.TrimSpace(r.URL.Query().Get("code")), 10, 32)
		if err != nil || v == 0 {
			http.NotFound(w, r)
			return
		}
		data, mime, etag, ok := artStore.Get(uint32(v))
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", mime)
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "public, max-age=86400")
		if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && inm == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(data)
	})

	mux.HandleFunc("/api/art/import-dir", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		if !artSyncing.CompareAndSwap(false, true) {
			writeJSONErr(w, http.StatusConflict, fmt.Errorf("an artwork import or sync is already in progress"))
			return
		}
		defer artSyncing.Store(false)

		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			Dir string `json:"dir"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		dir := strings.TrimSpace(req.Dir)
		if dir == "" {
			dir = strings.TrimSpace(cfg.PicsDir)
		}
		if dir == "" {
			dir = "./pics"
		}
		if !cfg.NativeDesktop {
			var verr error
			dir, verr = confinePathToRoots(dir, artAllowedRoots)
			if verr != nil {
				writeJSONErr(w, http.StatusForbidden, verr)
				return
			}
		}
		imported, skipped, err := artStore.ImportDir(dir)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, map[string]any{
			"imported":          imported,
			"skipped":           skipped,
			"offline_art_count": artStore.Count(),
			"db_path":           artStore.DBPath(),
		})
	})

	mux.HandleFunc("/api/art/sync-deck", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		if !artSyncing.CompareAndSwap(false, true) {
			writeJSONErr(w, http.StatusConflict, fmt.Errorf("an artwork import or sync is already in progress"))
			return
		}
		defer artSyncing.Store(false)

		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			YDK   string   `json:"ydk"`
			Codes []uint32 `json:"codes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		codes := append([]uint32(nil), req.Codes...)
		if strings.TrimSpace(req.YDK) != "" {
			deck, err := deckbuilder.ParseYDK(strings.NewReader(req.YDK))
			if err != nil {
				writeJSONErr(w, http.StatusBadRequest, err)
				return
			}
			codes = append(codes, deck.Main...)
			codes = append(codes, deck.Extra...)
			codes = append(codes, deck.Side...)
		}
		if len(codes) == 0 {
			writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("no card codes provided to sync"))
			return
		}
		syncCtx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		synced, skipped, failed, err := artStore.SyncDeckArt(syncCtx, codes)
		if err != nil {
			writeJSONErr(w, http.StatusBadGateway, err)
			return
		}
		writeJSON(w, map[string]any{
			"synced":            synced,
			"skipped":           skipped,
			"failed":            failed,
			"offline_art_count": artStore.Count(),
			"db_path":           artStore.DBPath(),
		})
	})

	mux.HandleFunc("/api/update-meta", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		if !updating.CompareAndSwap(false, true) {
			writeJSONErr(w, http.StatusConflict, fmt.Errorf("an update is already in progress"))
			return
		}
		defer updating.Store(false)

		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()

		res, err := deckbuilder.UpdateMetaData(ctx, deckbuilder.UpdateMetaConfig{
			CDBPath:       cfg.CDBPath,
			JACDBPath:     cfg.JACDBPath,
			Lookup:        cfg.Lookup,
			LFListsDir:    cfg.LFListsDir,
			DeckTypesPath: cfg.DeckTypesPath,
		})
		if err != nil {
			writeJSONErr(w, http.StatusBadGateway, err)
			return
		}
		newBL, err := deckbuilder.LoadBanlistCatalog(cfg.LFListsDir)
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err)
			return
		}
		newCat, err := deckbuilder.LoadDeckTypeCatalog(cfg.DeckTypesPath)
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err)
			return
		}
		newLoc := deckbuilder.LoadOfflineLocaleData(cfg.JACDBPath, cfg.StringsENPath, cfg.StringsJAPath)
		newSearchIdx := deckbuilder.NewSearchIndex(cfg.Lookup, newLoc)
		dataMu.Lock()
		banlists = newBL
		catalog = newCat
		locale = newLoc
		searchIdx = newSearchIdx
		dataMu.Unlock()

		log.Printf("Hot-reloaded offline data: TCG=%s OCG=%s MD=%s (%d released) | %d deck-types | %d JP cards (%s)",
			res.TCGBanlist, res.OCGBanlist, res.MDBanlist, res.MDReleased, res.DeckTypesCount, newLoc.JACount(), res.Elapsed)
		writeJSON(w, res)
	})

	mux.HandleFunc("/api/autobuild", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		curCat, curBL, curLoc, _ := getData()
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			DeckType        string   `json:"deck_type"`
			Archetypes      []string `json:"archetypes"`
			Format          string   `json:"format"`
			TargetMainSize  int      `json:"target_main_size"`
			TargetSideSize  int      `json:"target_side_size"`
			Optimize        bool     `json:"optimize"`
			Generations     int      `json:"generations"`
			SimHands        int      `json:"sim_hands"`
			OppHandTrapRate float64  `json:"opp_ht_rate"`
			Seed            uint64   `json:"seed"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		jobCtx, finishJob, ok := beginHeavyJob(r.Context())
		if !ok {
			writeJSONErr(w, http.StatusConflict, fmt.Errorf("another build or optimization job is already running"))
			return
		}
		defer finishJob()

		if req.Format == "" {
			req.Format = defaultFormat
		}
		req.Generations = clampAPIGenerations(req.Generations)
		if req.SimHands > 256 {
			req.SimHands = 256
		}
		if deckbuilder.NormalizeFormat(req.Format) == deckbuilder.FormatMD {
			req.TargetSideSize = 0
		} else if req.TargetSideSize <= 0 {
			req.TargetSideSize = 15
		}
		start := time.Now()
		res, err := deckbuilder.AutoBuildDeck(jobCtx, cfg.Lookup, curCat, curBL, cfg.Pool, deckbuilder.AutoBuildConfig{
			DeckType:        req.DeckType,
			Archetypes:      req.Archetypes,
			Format:          req.Format,
			TargetMainSize:  req.TargetMainSize,
			TargetSideSize:  req.TargetSideSize,
			Optimize:        req.Optimize,
			Generations:     req.Generations,
			SimHands:        req.SimHands,
			OppHandTrapRate: req.OppHandTrapRate,
			Seed:            req.Seed,
		})
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, map[string]any{
			"result":   res,
			"jp_names": collectJPNames(res.Report, curLoc),
			"elapsed":  time.Since(start).Round(time.Millisecond).String(),
		})
	})

	mux.HandleFunc("/api/batch-build", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		curCat, curBL, _, _ := getData()
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			DeckTypes       []string `json:"deck_types"`
			TopMeta         int      `json:"top_meta"`
			Format          string   `json:"format"`
			OutDir          string   `json:"out_dir"`
			TargetMainSize  int      `json:"target_main_size"`
			TargetSideSize  int      `json:"target_side_size"`
			Optimize        bool     `json:"optimize"`
			Generations     int      `json:"generations"`
			SimHands        int      `json:"sim_hands"`
			OppHandTrapRate float64  `json:"opp_ht_rate"`
			Seed            uint64   `json:"seed"`
			SkipExisting    bool     `json:"skip_existing"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		jobCtx, finishJob, ok := beginHeavyJob(r.Context())
		if !ok {
			writeJSONErr(w, http.StatusConflict, fmt.Errorf("another build or optimization job is already running"))
			return
		}
		defer finishJob()

		if req.Format == "" {
			req.Format = defaultFormat
		}
		if req.TopMeta > 40 {
			req.TopMeta = 40
		}
		if len(req.DeckTypes) > 40 {
			req.DeckTypes = req.DeckTypes[:40]
		}
		if strings.TrimSpace(req.OutDir) == "" {
			req.OutDir = "./decks/batch"
		}
		if !cfg.NativeDesktop {
			var verr error
			req.OutDir, verr = confinePathToRoots(req.OutDir, deckAllowedRoots)
			if verr != nil {
				writeJSONErr(w, http.StatusForbidden, verr)
				return
			}
		}
		req.Generations = clampAPIGenerations(req.Generations)
		if req.SimHands > 64 {
			req.SimHands = 64
		}
		if deckbuilder.NormalizeFormat(req.Format) == deckbuilder.FormatMD {
			req.TargetSideSize = 0
		} else if req.TargetSideSize <= 0 {
			req.TargetSideSize = 15
		}
		res, err := deckbuilder.BatchBuildDecks(jobCtx, cfg.Lookup, curCat, curBL, cfg.Pool, deckbuilder.BatchBuildConfig{
			DeckTypes:       req.DeckTypes,
			TopMeta:         req.TopMeta,
			Format:          req.Format,
			OutDir:          req.OutDir,
			TargetMainSize:  req.TargetMainSize,
			TargetSideSize:  req.TargetSideSize,
			Optimize:        req.Optimize,
			Generations:     req.Generations,
			SimHands:        req.SimHands,
			OppHandTrapRate: req.OppHandTrapRate,
			Seed:            req.Seed,
			SkipExisting:    req.SkipExisting,
		})
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, res)
	})

	mux.HandleFunc("/api/batch-load", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		_, curBL, curLoc, _ := getData()
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			Path   string `json:"path"`
			Format string `json:"format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		p := strings.TrimSpace(req.Path)
		if p == "" || !strings.HasSuffix(strings.ToLower(p), ".ydk") {
			writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("expected a .ydk file path"))
			return
		}
		if !cfg.NativeDesktop {
			var verr error
			p, verr = confinePathToRoots(p, deckAllowedRoots)
			if verr != nil {
				writeJSONErr(w, http.StatusForbidden, verr)
				return
			}
		}
		d, err := deckbuilder.LoadYDK(p)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		fmtName := req.Format
		if fmtName == "" {
			fmtName = defaultFormat
		}
		bl := curBL.Get(fmtName)
		rep := deckbuilder.AnalyzeDeck(d, cfg.Lookup)
		issues := deckbuilder.ValidateWithBanlist(d, cfg.Lookup, bl)
		writeJSON(w, map[string]any{
			"ydk":               deckbuilder.FormatYDK(d),
			"deck_name":         d.Name,
			"report":            rep,
			"banlist":           bl.Summary(),
			"validation_issues": issues,
			"jp_names":          collectJPNames(rep, curLoc),
		})
	})

	mux.HandleFunc("/api/brew", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		curCat, curBL, _, _ := getData()
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			SeedCard        string  `json:"seed_card"`
			Count           int     `json:"count"`
			Format          string  `json:"format"`
			OutDir          string  `json:"out_dir"`
			TargetMainSize  int     `json:"target_main_size"`
			TargetSideSize  int     `json:"target_side_size"`
			ExcludeMeta     bool    `json:"exclude_meta"`
			Optimize        bool    `json:"optimize"`
			Generations     int     `json:"generations"`
			SimHands        int     `json:"sim_hands"`
			OppHandTrapRate float64 `json:"opp_ht_rate"`
			Seed            uint64  `json:"seed"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		jobCtx, finishJob, ok := beginHeavyJob(r.Context())
		if !ok {
			writeJSONErr(w, http.StatusConflict, fmt.Errorf("another build or optimization job is already running"))
			return
		}
		defer finishJob()

		if req.Format == "" {
			req.Format = defaultFormat
		}
		if req.Count <= 0 {
			req.Count = 5
		}
		if req.Count > 15 {
			req.Count = 15
		}
		if strings.TrimSpace(req.OutDir) == "" {
			req.OutDir = "./decks/brewed"
		}
		if !cfg.NativeDesktop {
			var verr error
			req.OutDir, verr = confinePathToRoots(req.OutDir, deckAllowedRoots)
			if verr != nil {
				writeJSONErr(w, http.StatusForbidden, verr)
				return
			}
		}
		req.Generations = clampAPIGenerations(req.Generations)
		if req.SimHands < 0 {
			req.SimHands = 0
		}
		if req.SimHands > 48 {
			req.SimHands = 48
		}
		if deckbuilder.NormalizeFormat(req.Format) == deckbuilder.FormatMD {
			req.TargetSideSize = 0
		} else if req.TargetSideSize <= 0 {
			req.TargetSideSize = 15
		}
		res, err := deckbuilder.BrewDecks(jobCtx, cfg.Lookup, curCat, curBL, cfg.Pool, deckbuilder.BrewConfig{
			SeedCard:        strings.TrimSpace(req.SeedCard),
			Count:           req.Count,
			Format:          req.Format,
			OutDir:          req.OutDir,
			TargetMainSize:  req.TargetMainSize,
			TargetSideSize:  req.TargetSideSize,
			ExcludeMeta:     req.ExcludeMeta,
			Optimize:        req.Optimize,
			Generations:     req.Generations,
			SimHands:        req.SimHands,
			OppHandTrapRate: req.OppHandTrapRate,
			Seed:            req.Seed,
		})
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, res)
	})

	mux.HandleFunc("/api/freeform-build", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		_, curBL, curLoc, _ := getData()
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			Attribute       string  `json:"attribute"`
			Race            string  `json:"race"`
			Mechanic        string  `json:"mechanic"`
			Playstyle       string  `json:"playstyle"`
			Format          string  `json:"format"`
			TargetMainSize  int     `json:"target_main_size"`
			TargetSideSize  int     `json:"target_side_size"`
			Optimize        bool    `json:"optimize"`
			Generations     int     `json:"generations"`
			SimHands        int     `json:"sim_hands"`
			OppHandTrapRate float64 `json:"opp_ht_rate"`
			Seed            uint64  `json:"seed"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		jobCtx, finishJob, ok := beginHeavyJob(r.Context())
		if !ok {
			writeJSONErr(w, http.StatusConflict, fmt.Errorf("another build or optimization job is already running"))
			return
		}
		defer finishJob()

		if req.Format == "" {
			req.Format = defaultFormat
		}
		req.Generations = clampAPIGenerations(req.Generations)
		if req.SimHands > 256 {
			req.SimHands = 256
		}
		if deckbuilder.NormalizeFormat(req.Format) == deckbuilder.FormatMD {
			req.TargetSideSize = 0
		} else if req.TargetSideSize <= 0 {
			req.TargetSideSize = 15
		}

		start := time.Now()
		res, err := deckbuilder.BuildFreeformDeck(jobCtx, cfg.Lookup, curBL, cfg.Pool, deckbuilder.FreeformDeckConfig{
			Attribute:       req.Attribute,
			Race:            req.Race,
			Mechanic:        req.Mechanic,
			Playstyle:       req.Playstyle,
			Format:          req.Format,
			TargetMainSize:  req.TargetMainSize,
			TargetExtraSize: 15,
			TargetSideSize:  req.TargetSideSize,
			Optimize:        req.Optimize,
			Generations:     req.Generations,
			SimHands:        req.SimHands,
			OppHandTrapRate: req.OppHandTrapRate,
			Seed:            req.Seed,
		})
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		suggestions := deckbuilder.SuggestCardsForDeck(res.Deck, cfg.Lookup, curBL.Get(req.Format), curLoc, 10)
		jpNames := collectJPNames(res.Report, curLoc)
		if curLoc != nil && curLoc.JACount() > 0 {
			if jpNames == nil {
				jpNames = make(map[uint32]string)
			}
			addJPName := func(code uint32) {
				if ja, ok := curLoc.GetJA(code); ok && ja.Name != "" {
					jpNames[code] = ja.Name
				}
			}
			for _, suggestion := range suggestions.Additions {
				if suggestion.JapaneseName != "" {
					jpNames[suggestion.Code] = suggestion.JapaneseName
				} else {
					addJPName(suggestion.Code)
				}
			}
			for _, swap := range suggestions.Swaps {
				addJPName(swap.OutCode)
				addJPName(swap.InCode)
			}
		}
		writeJSON(w, map[string]any{
			"result":      res,
			"suggestions": suggestions,
			"jp_names":    jpNames,
			"elapsed":     time.Since(start).Round(time.Millisecond).String(),
		})
	})

	mux.HandleFunc("/api/randomize-deck", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		curCat, curBL, curLoc, _ := getData()
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			Mode            string  `json:"mode"`
			Format          string  `json:"format"`
			TargetMainSize  int     `json:"target_main_size"`
			TargetExtraSize int     `json:"target_extra_size"`
			TargetSideSize  int     `json:"target_side_size"`
			Optimize        bool    `json:"optimize"`
			Generations     int     `json:"generations"`
			SimHands        int     `json:"sim_hands"`
			OppHandTrapRate float64 `json:"opp_ht_rate"`
			Seed            uint64  `json:"seed"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		jobCtx, finishJob, ok := beginHeavyJob(r.Context())
		if !ok {
			writeJSONErr(w, http.StatusConflict, fmt.Errorf("another build or optimization job is already running"))
			return
		}
		defer finishJob()

		if req.Format == "" {
			req.Format = defaultFormat
		}
		req.Generations = clampAPIGenerations(req.Generations)
		if req.SimHands > 256 {
			req.SimHands = 256
		}
		if deckbuilder.NormalizeFormat(req.Format) == deckbuilder.FormatMD {
			req.TargetSideSize = 0
		} else if req.TargetSideSize <= 0 {
			req.TargetSideSize = 15
		}
		start := time.Now()
		randRes, err := deckbuilder.RandomizeNewDeck(jobCtx, cfg.Lookup, curCat, curBL, cfg.Pool, deckbuilder.RandomizeDeckConfig{
			Mode:            req.Mode,
			Format:          req.Format,
			Locale:          curLoc,
			TargetMainSize:  req.TargetMainSize,
			TargetExtraSize: req.TargetExtraSize,
			TargetSideSize:  req.TargetSideSize,
			Optimize:        req.Optimize,
			Generations:     req.Generations,
			SimHands:        req.SimHands,
			OppHandTrapRate: req.OppHandTrapRate,
			Seed:            req.Seed,
		})
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		jpNames := collectJPNames(randRes.Result.Report, curLoc)
		if curLoc != nil && curLoc.JACount() > 0 {
			if jpNames == nil {
				jpNames = make(map[uint32]string)
			}
			for _, a := range randRes.Suggestions.Additions {
				if a.JapaneseName != "" {
					jpNames[a.Code] = a.JapaneseName
				} else if ja, ok := curLoc.GetJA(a.Code); ok && ja.Name != "" {
					jpNames[a.Code] = ja.Name
				}
			}
			for _, sw := range randRes.Suggestions.Swaps {
				if ja, ok := curLoc.GetJA(sw.OutCode); ok && ja.Name != "" {
					jpNames[sw.OutCode] = ja.Name
				}
				if ja, ok := curLoc.GetJA(sw.InCode); ok && ja.Name != "" {
					jpNames[sw.InCode] = ja.Name
				}
			}
		}
		writeJSON(w, map[string]any{
			"result":        randRes.Result,
			"mode_used":     randRes.ModeUsed,
			"theme_summary": randRes.ThemeSummary,
			"suggestions":   randRes.Suggestions,
			"jp_names":      jpNames,
			"elapsed":       time.Since(start).Round(time.Millisecond).String(),
		})
	})

	mux.HandleFunc("/api/suggest-cards", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		_, curBL, curLoc, _ := getData()
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			YDK    string `json:"ydk"`
			Format string `json:"format"`
			Limit  int    `json:"limit"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		deck, err := deckbuilder.ParseYDK(strings.NewReader(req.YDK))
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		if req.Format == "" {
			req.Format = defaultFormat
		}
		start := time.Now()
		bl := curBL.Get(req.Format)
		sugs := deckbuilder.SuggestCardsForDeck(deck, cfg.Lookup, bl, curLoc, req.Limit)
		var jpNames map[uint32]string
		if curLoc != nil && curLoc.JACount() > 0 {
			jpNames = make(map[uint32]string)
			for _, a := range sugs.Additions {
				if a.JapaneseName != "" {
					jpNames[a.Code] = a.JapaneseName
				} else if ja, ok := curLoc.GetJA(a.Code); ok && ja.Name != "" {
					jpNames[a.Code] = ja.Name
				}
			}
			for _, sw := range sugs.Swaps {
				if ja, ok := curLoc.GetJA(sw.OutCode); ok && ja.Name != "" {
					jpNames[sw.OutCode] = ja.Name
				}
				if ja, ok := curLoc.GetJA(sw.InCode); ok && ja.Name != "" {
					jpNames[sw.InCode] = ja.Name
				}
			}
		}
		writeJSON(w, map[string]any{
			"suggestions": sugs,
			"jp_names":    jpNames,
			"elapsed":     time.Since(start).Round(time.Millisecond).String(),
		})
	})

	mux.HandleFunc("/api/combo-odds", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			YDK    string                   `json:"ydk"`
			Groups []deckbuilder.ComboGroup `json:"groups"`
			Rules  []deckbuilder.ComboRule  `json:"rules"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		deck := &deckbuilder.Deck{}
		if strings.TrimSpace(req.YDK) != "" {
			parsed, err := deckbuilder.ParseYDK(strings.NewReader(req.YDK))
			if err != nil {
				writeJSONErr(w, http.StatusBadRequest, err)
				return
			}
			deck = parsed
		}
		res := deckbuilder.CalculateComboOdds(deck, req.Groups, req.Rules, cfg.Lookup)
		writeJSON(w, res)
	})

	mux.HandleFunc("/api/small-world", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		_, curBL, _, _ := getData()
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			YDK         string   `json:"ydk"`
			Format      string   `json:"format"`
			TargetCodes []uint32 `json:"target_codes"`
			TopExternal int      `json:"top_external"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		deck, err := deckbuilder.ParseYDK(strings.NewReader(req.YDK))
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		if req.Format == "" {
			req.Format = defaultFormat
		}
		bl := curBL.Get(req.Format)
		rep := deckbuilder.AnalyzeSmallWorld(deck, req.TargetCodes, cfg.Lookup, bl, req.TopExternal)
		writeJSON(w, rep)
	})

	mux.HandleFunc("/api/splash/preview", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		curCat, curBL, _, _ := getData()
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			YDK    string `json:"ydk"`
			Engine string `json:"engine"`
			Format string `json:"format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		if strings.TrimSpace(req.Engine) == "" {
			writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("engine is required"))
			return
		}
		deck, err := deckbuilder.ParseYDK(strings.NewReader(req.YDK))
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		if req.Format == "" {
			req.Format = defaultFormat
		}
		bl := curBL.Get(req.Format)
		prev := deckbuilder.PreviewSplashEngine(deck, req.Engine, cfg.Lookup, curCat, bl)
		writeJSON(w, prev)
	})

	mux.HandleFunc("/api/autobuild-from-cards", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		curCat, curBL, curLoc, _ := getData()
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			YDK             string  `json:"ydk"`
			Format          string  `json:"format"`
			TargetMainSize  int     `json:"target_main_size"`
			TargetSideSize  int     `json:"target_side_size"`
			PreserveSeeds   *bool   `json:"preserve_seeds"`
			Optimize        bool    `json:"optimize"`
			Generations     int     `json:"generations"`
			SimHands        int     `json:"sim_hands"`
			OppHandTrapRate float64 `json:"opp_ht_rate"`
			Seed            uint64  `json:"seed"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		seedDeck, err := deckbuilder.ParseYDK(strings.NewReader(req.YDK))
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		if len(seedDeck.Main)+len(seedDeck.Extra)+len(seedDeck.Side) == 0 {
			writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("add at least one card to build from"))
			return
		}
		jobCtx, finishJob, ok := beginHeavyJob(r.Context())
		if !ok {
			writeJSONErr(w, http.StatusConflict, fmt.Errorf("another build or optimization job is already running"))
			return
		}
		defer finishJob()

		if req.Format == "" {
			req.Format = defaultFormat
		}
		req.Generations = clampAPIGenerations(req.Generations)
		if req.SimHands > 256 {
			req.SimHands = 256
		}
		if deckbuilder.NormalizeFormat(req.Format) == deckbuilder.FormatMD {
			req.TargetSideSize = 0
		} else if req.TargetSideSize <= 0 {
			req.TargetSideSize = 15
		}
		preserve := true
		if req.PreserveSeeds != nil {
			preserve = *req.PreserveSeeds
		}
		start := time.Now()
		res, err := deckbuilder.AutoBuildFromSeedDeck(jobCtx, seedDeck, cfg.Lookup, curCat, curBL, cfg.Pool, deckbuilder.AutoBuildConfig{
			Format:          req.Format,
			TargetMainSize:  req.TargetMainSize,
			TargetSideSize:  req.TargetSideSize,
			PreserveSeeds:   preserve,
			Optimize:        req.Optimize,
			Generations:     req.Generations,
			SimHands:        req.SimHands,
			OppHandTrapRate: req.OppHandTrapRate,
			Seed:            req.Seed,
		})
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, map[string]any{
			"result":   res,
			"jp_names": collectJPNames(res.Report, curLoc),
			"elapsed":  time.Since(start).Round(time.Millisecond).String(),
		})
	})

	mux.HandleFunc("/api/repair", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		_, curBL, curLoc, _ := getData()
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			YDK    string `json:"ydk"`
			Format string `json:"format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		deck, err := deckbuilder.ParseYDK(strings.NewReader(req.YDK))
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		if req.Format == "" {
			req.Format = defaultFormat
		}
		bl := curBL.Get(req.Format)
		repaired, notes := deckbuilder.RepairDeckForBanlist(deck, cfg.Lookup, bl)
		rep := deckbuilder.AnalyzeDeck(repaired, cfg.Lookup)
		issues := deckbuilder.ValidateWithBanlist(repaired, cfg.Lookup, bl)
		writeJSON(w, map[string]any{
			"ydk":               deckbuilder.FormatYDK(repaired),
			"notes":             notes,
			"report":            rep,
			"jp_names":          collectJPNames(rep, curLoc),
			"banlist":           bl.Summary(),
			"validation_issues": issues,
		})
	})

	mux.HandleFunc("/api/analyze", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		_, curBL, curLoc, _ := getData()
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			YDK             string  `json:"ydk"`
			Format          string  `json:"format"`
			SimHands        int     `json:"sim_hands"`
			OppHandTrapRate float64 `json:"opp_ht_rate"`
			Seed            uint64  `json:"seed"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		start := time.Now()
		deck, err := deckbuilder.ParseYDK(strings.NewReader(req.YDK))
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		if req.Format == "" {
			req.Format = defaultFormat
		}
		bl := curBL.Get(req.Format)
		rep := deckbuilder.AnalyzeDeck(deck, cfg.Lookup)
		issues := deckbuilder.ValidateWithBanlist(deck, cfg.Lookup, bl)
		var simRep *deckbuilder.Turn1Report
		if req.SimHands > 0 && cfg.Pool != nil {
			jobCtx, finishJob, ok := beginHeavyJob(r.Context())
			if !ok {
				writeJSONErr(w, http.StatusConflict, fmt.Errorf("another build or simulation job is already running"))
				return
			}
			defer finishJob()

			if req.SimHands > 512 {
				req.SimHands = 512
			}
			s, err := deckbuilder.SimulateTurn1(jobCtx, deck, cfg.Pool, cfg.Lookup, deckbuilder.Turn1Config{
				Hands:           req.SimHands,
				Seed:            req.Seed,
				OppHandTrapRate: req.OppHandTrapRate,
			})
			if err != nil {
				writeJSONErr(w, http.StatusInternalServerError, err)
				return
			}
			simRep = &s
		}
		writeJSON(w, map[string]any{
			"report":            rep,
			"jp_names":          collectJPNames(rep, curLoc),
			"sim":               simRep,
			"banlist":           bl.Summary(),
			"validation_issues": issues,
			"elapsed":           time.Since(start).Round(time.Millisecond).String(),
		})
	})

	mux.HandleFunc("/api/optimize", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		_, curBL, curLoc, _ := getData()
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			YDK               string  `json:"ydk"`
			Format            string  `json:"format"`
			TargetMainSize    int     `json:"target_main_size"`
			Generations       int     `json:"generations"`
			SimHands          int     `json:"sim_hands"`
			OppHandTrapRate   float64 `json:"opp_ht_rate"`
			AllowSynergySwaps *bool   `json:"allow_synergy_swaps"`
			Seed              uint64  `json:"seed"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		start := time.Now()
		deck, err := deckbuilder.ParseYDK(strings.NewReader(req.YDK))
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		jobCtx, finishJob, ok := beginHeavyJob(r.Context())
		if !ok {
			writeJSONErr(w, http.StatusConflict, fmt.Errorf("another build or optimization job is already running"))
			return
		}
		defer finishJob()

		req.Generations = clampAPIGenerations(req.Generations)
		if req.SimHands > 256 {
			req.SimHands = 256
		}
		allowSwaps := true
		if req.AllowSynergySwaps != nil {
			allowSwaps = *req.AllowSynergySwaps
		}
		if req.Format == "" {
			req.Format = defaultFormat
		}
		bl := curBL.Get(req.Format)
		res, err := deckbuilder.OptimizeRatios(jobCtx, deck, cfg.Pool, cfg.Lookup, deckbuilder.OptConfig{
			TargetMainSize:    req.TargetMainSize,
			Generations:       req.Generations,
			SimHands:          req.SimHands,
			OppHandTrapRate:   req.OppHandTrapRate,
			AllowSynergySwaps: allowSwaps,
			Seed:              req.Seed,
			Banlist:           bl,
		})
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err)
			return
		}
		issues := deckbuilder.ValidateWithBanlist(res.AfterDeck, cfg.Lookup, bl)
		writeJSON(w, map[string]any{
			"result":            res,
			"jp_names":          collectJPNames(res.AfterReport, curLoc),
			"optimized_ydk":     deckbuilder.FormatYDK(res.AfterDeck),
			"banlist":           bl.Summary(),
			"validation_issues": issues,
			"elapsed":           time.Since(start).Round(time.Millisecond).String(),
		})
	})

	mux.HandleFunc("/api/bot/start", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		curCat, _, _, _ := getData()
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			YDK             string `json:"ydk"`
			Host            string `json:"host"`
			Port            int    `json:"port"`
			Protocol        string `json:"protocol"`
			ProVer          uint16 `json:"pro_ver"`
			Pass            string `json:"pass"`
			RoomName        string `json:"room_name"`
			Mode            string `json:"mode"`
			Name            string `json:"name"`
			ThinkMS         *int   `json:"think_ms"`
			GoFirst         *bool  `json:"go_first"`
			Rematch         *bool  `json:"rematch"`
			Match           bool   `json:"match"`
			Loop            bool   `json:"loop"`
			EnableChat      bool   `json:"chat"`
			Greeting        string `json:"greeting"`
			LobbyTimeoutSec int    `json:"lobby_timeout_sec"`
			ReplayDir       string `json:"replay_dir"`
			TraceDir        string `json:"trace_dir"`
			Format          string `json:"format"`
			Verbose         bool   `json:"verbose"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		deck, err := deckbuilder.ParseYDK(strings.NewReader(req.YDK))
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		if len(deck.Main) < 40 {
			writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("main deck must have at least 40 cards (got %d)", len(deck.Main)))
			return
		}
		if strings.TrimSpace(req.Host) == "" {
			req.Host = "127.0.0.1"
		}
		if req.Port <= 0 {
			req.Port = 7911
		}
		if req.Port > 65535 {
			writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("invalid port %d (must be 1-65535)", req.Port))
			return
		}
		if strings.TrimSpace(req.Mode) == "" {
			req.Mode = "join"
		}
		if req.Mode == "create" && strings.TrimSpace(req.RoomName) == "" {
			req.RoomName = "EDOPBot Room"
		}
		protocolName := strings.ToLower(strings.TrimSpace(req.Protocol))
		if protocolName == "" {
			protocolName = string(protocol.DialectEDOPro)
		}
		if protocolName != string(protocol.DialectEDOPro) && protocolName != string(protocol.DialectYGOPro) {
			writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("unsupported protocol %q (choose edopro or ygopro)", req.Protocol))
			return
		}
		if strings.TrimSpace(req.Name) == "" {
			req.Name = "EDOPBot"
		}
		thinkMS := 400
		pool := cfg.Pool
		if req.ThinkMS != nil && *req.ThinkMS >= 0 {
			thinkMS = min(*req.ThinkMS, 5000)
			if thinkMS == 0 {
				pool = nil // Explicit zero selects the same tactical mode as bot -think 0.
			}
		}
		if req.LobbyTimeoutSec < 0 || req.LobbyTimeoutSec > 86400 {
			writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("invalid lobby_timeout_sec %d (must be 0-86400)", req.LobbyTimeoutSec))
			return
		}
		goFirst := true
		if req.GoFirst != nil {
			goFirst = *req.GoFirst
		}
		rematch := true
		if req.Rematch != nil {
			rematch = *req.Rematch
		}
		chatGreet := ""
		chatEnd := ""
		if req.EnableChat {
			chatGreet = strings.TrimSpace(req.Greeting)
			if chatGreet == "" {
				chatGreet = "[AI] EDOPBot (offline Go AI) — casual testing, GLHF!"
			}
			chatEnd = "GG!"
		}
		replayDir := strings.TrimSpace(req.ReplayDir)
		if replayDir != "" {
			var verr error
			replayDir, verr = confinePathToRoots(replayDir, deckAllowedRoots)
			if verr != nil {
				writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("invalid replay_dir: %w", verr))
				return
			}
		}
		traceDir := strings.TrimSpace(req.TraceDir)
		if traceDir != "" {
			var verr error
			traceDir, verr = confinePathToRoots(traceDir, deckAllowedRoots)
			if verr != nil {
				writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("invalid trace_dir: %w", verr))
				return
			}
		}
		fmtChoice := req.Format
		if fmtChoice == "" {
			fmtChoice = defaultFormat
		}

		err = botRunner.Start(context.Background(), botrunner.RunConfig{
			Client: protocol.ClientConfig{
				Protocol:     protocol.ProtocolDialect(protocolName),
				ProVersion:   req.ProVer,
				Verbose:      req.Verbose,
				Host:         req.Host,
				Port:         req.Port,
				Name:         req.Name,
				Pass:         req.Pass,
				RoomName:     req.RoomName,
				Mode:         req.Mode,
				MainDeck:     deck.Main,
				ExtraDeck:    deck.Extra,
				SideDeck:     deck.Side,
				HandChoice:   2,
				PreferFirst:  goFirst,
				AutoRematch:  rematch,
				Match:        req.Match,
				ChatGreeting: chatGreet,
				ChatDuelEnd:  chatEnd,
				LobbyTimeout: time.Duration(req.LobbyTimeoutSec) * time.Second,
				WaitForHost:  true,
			},
			Pool:        pool,
			Lookup:      cfg.Lookup,
			Catalog:     curCat,
			Format:      fmtChoice,
			ReplayDir:   replayDir,
			TraceDir:    traceDir,
			ThinkBudget: time.Duration(thinkMS) * time.Millisecond,
			Verbose:     req.Verbose,
			Loop:        req.Loop,
		})
		if err != nil {
			if strings.Contains(err.Error(), "already running") {
				writeJSONErr(w, http.StatusConflict, err)
				return
			}
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, botRunner.Status())
	})

	mux.HandleFunc("/api/bot/stop", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		botRunner.Stop()
		writeJSON(w, botRunner.Status())
	})

	mux.HandleFunc("/api/bot/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, botRunner.Status())
	})

	mux.HandleFunc("/api/bot/probe", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			Host     string `json:"host"`
			Port     int    `json:"port"`
			Protocol string `json:"protocol"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		if strings.TrimSpace(req.Host) == "" {
			req.Host = "127.0.0.1"
		}
		if req.Port <= 0 {
			req.Port = 7911
		}
		if req.Port > 65535 {
			writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("invalid port %d (must be 1-65535)", req.Port))
			return
		}
		protocolName := strings.ToLower(strings.TrimSpace(req.Protocol))
		if protocolName == "" {
			protocolName = string(protocol.DialectEDOPro)
		}
		if protocolName != string(protocol.DialectEDOPro) && protocolName != string(protocol.DialectYGOPro) {
			writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("unsupported protocol %q (choose edopro or ygopro)", req.Protocol))
			return
		}
		res := protocol.ProbeServer(r.Context(), protocol.ProtocolDialect(protocolName), req.Host, req.Port, 4*time.Second)
		writeJSON(w, res)
	})

	mux.HandleFunc("/api/testhand", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		_, _, curLoc, _ := getData()
		r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
		var req struct {
			YDK          string   `json:"ydk"`
			GoingSecond  bool     `json:"going_second"`
			Seed         uint64   `json:"seed"`
			PlayOut      bool     `json:"play_out"`
			HandOverride []uint32 `json:"hand_override"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		deck, err := deckbuilder.ParseYDK(strings.NewReader(req.YDK))
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err)
			return
		}
		if len(deck.Main) < 5 {
			writeJSONErr(w, http.StatusBadRequest, fmt.Errorf("main deck must have at least 5 cards to draw a test hand"))
			return
		}
		jobCtx, finishJob, ok := beginHeavyJob(r.Context())
		if !ok {
			writeJSONErr(w, http.StatusConflict, fmt.Errorf("another build, optimization, or test-hand job is already running"))
			return
		}
		defer finishJob()

		start := time.Now()
		trace, err := deckbuilder.SimulateSingleHandTrace(jobCtx, deck, cfg.Pool, cfg.Lookup, deckbuilder.HandTraceConfig{
			GoingSecond:  req.GoingSecond,
			Seed:         req.Seed,
			PlayOut:      req.PlayOut,
			HandOverride: req.HandOverride,
		})
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err)
			return
		}
		jpNames := make(map[uint32]string)
		addJP := func(code uint32) {
			if curLoc != nil && code != 0 {
				if ja, ok := curLoc.GetJA(code); ok && ja.Name != "" {
					jpNames[code] = ja.Name
				}
			}
		}
		for _, c := range trace.OpeningHand {
			addJP(c.Code)
		}
		if trace.EndBoard != nil {
			for _, c := range trace.EndBoard.MZone {
				addJP(c.Code)
			}
			for _, c := range trace.EndBoard.SZone {
				addJP(c.Code)
			}
			for _, c := range trace.EndBoard.Hand {
				addJP(c.Code)
			}
			for _, c := range trace.EndBoard.Grave {
				addJP(c.Code)
			}
		}
		writeJSON(w, map[string]any{
			"trace":    trace,
			"jp_names": jpNames,
			"elapsed":  time.Since(start).Round(time.Millisecond).String(),
		})
	})

	mux.HandleFunc("/api/cancel", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		writeJSON(w, map[string]any{"canceled": cancelHeavyJob()})
	})

	if cfg.NativeDesktop {
		return mux
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || !isSameOriginHost(u.Host, r.Host) {
				writeJSONErr(w, http.StatusForbidden, fmt.Errorf("cross-origin request blocked"))
				return
			}
		}
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete {
			if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" && sfs != "same-origin" && sfs != "none" {
				writeJSONErr(w, http.StatusForbidden, fmt.Errorf("cross-site request blocked"))
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func isSameOriginHost(originHost, reqHost string) bool {
	if originHost == "" || reqHost == "" {
		return false
	}
	return strings.EqualFold(originHost, reqHost)
}

func resolvePathForConfinement(p string) (string, error) {
	abs, err := filepath.Abs(filepath.Clean(p))
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved), nil
	}
	// Target may not exist yet (e.g. a new output file/directory): resolve the
	// deepest existing ancestor so symlinks/junctions along the prefix cannot escape.
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, 1+len(tail))
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}

func confinePathToRoots(raw string, allowedRoots []string) (string, error) {
	absTarget, err := resolvePathForConfinement(raw)
	if err != nil {
		return "", fmt.Errorf("invalid path: %w", err)
	}
	for _, root := range allowedRoots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		absRoot, err := resolvePathForConfinement(root)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(absRoot, absTarget)
		if err != nil {
			continue
		}
		if rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".." && !filepath.IsAbs(rel)) {
			return absTarget, nil
		}
	}
	return "", fmt.Errorf("path %q is outside allowed workspace directories in browser mode", raw)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

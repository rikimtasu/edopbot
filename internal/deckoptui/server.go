package deckoptui

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"edopbot/internal/deckbuilder"
	"edopbot/internal/ocgcore"
	"edopbot/internal/search"
)

//go:embed ui/index.html
var uiHTML []byte

// Config configures the 100% offline Deck Builder & Optimizer UI handler and MyGo desktop host.
type Config struct {
	DefaultDeckPath string
	DefaultFormat   string
	CDBPath         string
	JACDBPath       string
	StringsENPath   string
	StringsJAPath   string
	PicsDir         string
	LFListsDir      string
	DeckTypesPath   string

	Lookup   *search.CardLookup
	Catalog  *deckbuilder.DeckTypeCatalog
	Banlists *deckbuilder.BanlistCatalog
	Locale   *deckbuilder.OfflineLocaleData
	Pool     *ocgcore.WorkerPool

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

	catalog := cfg.Catalog
	banlists := cfg.Banlists
	locale := cfg.Locale
	if locale == nil {
		locale = deckbuilder.LoadOfflineLocaleData(cfg.JACDBPath, cfg.StringsENPath, cfg.StringsJAPath)
	}
	defaultFormat := cfg.DefaultFormat
	if defaultFormat == "" {
		defaultFormat = deckbuilder.FormatTCG
	}

	getData := func() (*deckbuilder.DeckTypeCatalog, *deckbuilder.BanlistCatalog, *deckbuilder.OfflineLocaleData) {
		dataMu.RLock()
		defer dataMu.RUnlock()
		return catalog, banlists, locale
	}

	findLocalArt := func(code uint32) string {
		if code == 0 {
			return ""
		}
		dirs := []string{}
		if strings.TrimSpace(cfg.PicsDir) != "" {
			dirs = append(dirs, cfg.PicsDir)
		}
		dirs = append(dirs, "./pics", "./data/pics")
		exts := []string{".jpg", ".png", ".jpeg", ".webp"}
		name := strconv.FormatUint(uint64(code), 10)
		for _, dir := range dirs {
			for _, ext := range exts {
				p := filepath.Join(dir, name+ext)
				if st, err := os.Stat(p); err == nil && !st.IsDir() {
					return p
				}
			}
		}
		return ""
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
		curCat, curBL, curLoc := getData()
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
		_, curBL, curLoc := getData()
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
		res := deckbuilder.SearchCards(cfg.Lookup, curLoc, deckbuilder.CardSearchQuery{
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
		_, curBL, curLoc := getData()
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
		det, err := deckbuilder.BuildOfflineCardDetail(code, cfg.Lookup, curLoc, curBL, fmtParam, findLocalArt(code) != "")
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
		p := findLocalArt(uint32(v))
		if p == "" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, p)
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
		dataMu.Lock()
		banlists = newBL
		catalog = newCat
		locale = newLoc
		dataMu.Unlock()

		log.Printf("Hot-reloaded offline data: TCG=%s OCG=%s MD=%s (%d released) | %d deck-types | %d JP cards (%s)",
			res.TCGBanlist, res.OCGBanlist, res.MDBanlist, res.MDReleased, res.DeckTypesCount, newLoc.JACount(), res.Elapsed)
		writeJSON(w, res)
	})

	mux.HandleFunc("/api/autobuild", func(w http.ResponseWriter, r *http.Request) {
		curCat, curBL, curLoc := getData()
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
		if req.Format == "" {
			req.Format = defaultFormat
		}
		if req.SimHands > 256 {
			req.SimHands = 256
		}
		if deckbuilder.NormalizeFormat(req.Format) == deckbuilder.FormatMD {
			req.TargetSideSize = 0
		} else if req.TargetSideSize <= 0 {
			req.TargetSideSize = 15
		}
		start := time.Now()
		res, err := deckbuilder.AutoBuildDeck(r.Context(), cfg.Lookup, curCat, curBL, cfg.Pool, deckbuilder.AutoBuildConfig{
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

	mux.HandleFunc("/api/autobuild-from-cards", func(w http.ResponseWriter, r *http.Request) {
		curCat, curBL, curLoc := getData()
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
		if req.Format == "" {
			req.Format = defaultFormat
		}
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
		res, err := deckbuilder.AutoBuildFromSeedDeck(r.Context(), seedDeck, cfg.Lookup, curCat, curBL, cfg.Pool, deckbuilder.AutoBuildConfig{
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
		_, curBL, curLoc := getData()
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
		_, curBL, curLoc := getData()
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
		bl := curBL.Get(req.Format)
		rep := deckbuilder.AnalyzeDeck(deck, cfg.Lookup)
		issues := deckbuilder.ValidateWithBanlist(deck, cfg.Lookup, bl)
		var simRep *deckbuilder.Turn1Report
		if req.SimHands > 0 && cfg.Pool != nil {
			if req.SimHands > 512 {
				req.SimHands = 512
			}
			s, err := deckbuilder.SimulateTurn1(r.Context(), deck, cfg.Pool, cfg.Lookup, deckbuilder.Turn1Config{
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
		_, curBL, curLoc := getData()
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
		if req.SimHands > 256 {
			req.SimHands = 256
		}
		allowSwaps := true
		if req.AllowSynergySwaps != nil {
			allowSwaps = *req.AllowSynergySwaps
		}
		bl := curBL.Get(req.Format)
		res, err := deckbuilder.OptimizeRatios(r.Context(), deck, cfg.Pool, cfg.Lookup, deckbuilder.OptConfig{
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

	return mux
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

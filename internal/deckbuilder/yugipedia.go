package deckbuilder

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultYugipediaAPI       = "https://yugipedia.com/api.php"
	DefaultYugipediaUserAgent = "EDOPBot/1.0 (https://github.com/rikimtasu/edopbot; Yu-Gi-Oh deckbuilder)"
)

// YugipediaCardInfo holds rich card metadata retrieved from Yugipedia's MediaWiki/SMW API
// and optionally cached locally for offline Japanese search and card inspection.
type YugipediaCardInfo struct {
	Code               uint32   `json:"code"`
	PageTitle          string   `json:"page_title,omitempty"`
	URL                string   `json:"url,omitempty"`
	EnglishName        string   `json:"english_name,omitempty"`
	JapaneseName       string   `json:"japanese_name,omitempty"`
	JapaneseKana       string   `json:"japanese_kana,omitempty"`
	JapaneseRuby       string   `json:"japanese_ruby,omitempty"`
	RomajiName         string   `json:"romaji_name,omitempty"`
	Lore               string   `json:"lore,omitempty"`
	JapaneseLore       string   `json:"japanese_lore,omitempty"`
	CardImage          string   `json:"card_image,omitempty"`
	ImageURL           string   `json:"image_url,omitempty"`
	DatabaseID         int      `json:"database_id,omitempty"`
	KonamiDBURL        string   `json:"konami_db_url,omitempty"`
	Archetypes         []string `json:"archetypes,omitempty"`
	Supports           []string `json:"supports,omitempty"`
	SupportsArchetypes []string `json:"supports_archetypes,omitempty"`
	AntiSupports       []string `json:"anti_supports,omitempty"`
	TCGStatus          string   `json:"tcg_status,omitempty"`
	OCGStatus          string   `json:"ocg_status,omitempty"`
	MDStatus           string   `json:"md_status,omitempty"`
	TCGDebutDate       string   `json:"tcg_debut_date,omitempty"`
	OCGDebutDate       string   `json:"ocg_debut_date,omitempty"`
	DetailFetched      bool     `json:"detail_fetched,omitempty"`
	FetchedAt          string   `json:"fetched_at,omitempty"`
}

type yugipediaCacheFile struct {
	UpdatedAt string               `json:"updated_at"`
	Source    string               `json:"source"`
	Cards     []*YugipediaCardInfo `json:"cards"`
}

// YugipediaCache persists Japanese names and rich Yugipedia card info locally so repeated
// lookups and Japanese card searches stay fast and work offline.
type YugipediaCache struct {
	mu        sync.RWMutex
	path      string
	updatedAt string
	cards     map[uint32]*YugipediaCardInfo
}

// LoadYugipediaCache loads an existing cache JSON from disk, or initializes an empty cache
// if the file does not exist yet.
func LoadYugipediaCache(path string) *YugipediaCache {
	c := &YugipediaCache{
		path:  path,
		cards: make(map[uint32]*YugipediaCardInfo),
	}
	if strings.TrimSpace(path) == "" {
		return c
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return c
	}
	var cf yugipediaCacheFile
	if err := json.Unmarshal(raw, &cf); err != nil {
		return c
	}
	c.updatedAt = cf.UpdatedAt
	for _, info := range cf.Cards {
		if info == nil || info.Code == 0 {
			continue
		}
		cp := *info
		c.cards[info.Code] = &cp
	}
	return c
}

// Len returns the number of cached card entries.
func (c *YugipediaCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.cards)
}

// UpdatedAt returns the timestamp of the last cache update.
func (c *YugipediaCache) UpdatedAt() string {
	if c == nil {
		return ""
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.updatedAt
}

// Get returns a copy of the cached info for passcode, or nil if absent.
func (c *YugipediaCache) Get(code uint32) *YugipediaCardInfo {
	if c == nil || code == 0 {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	info, ok := c.cards[code]
	if !ok || info == nil {
		return nil
	}
	cp := *info
	return &cp
}

// Upsert merges non-empty fields from each item into the cache and returns the count updated.
func (c *YugipediaCache) Upsert(items ...YugipediaCardInfo) int {
	if c == nil || len(items) == 0 {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	updated := 0
	for _, item := range items {
		if item.Code == 0 {
			continue
		}
		existing, ok := c.cards[item.Code]
		if !ok || existing == nil {
			cp := item
			c.cards[item.Code] = &cp
			updated++
			continue
		}
		mergeYugipediaInfo(existing, &item)
		updated++
	}
	if updated > 0 {
		c.updatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	return updated
}

// Save writes the cache atomically to disk when a file path is configured.
func (c *YugipediaCache) Save() error {
	if c == nil || strings.TrimSpace(c.path) == "" {
		return nil
	}
	c.mu.RLock()
	list := make([]*YugipediaCardInfo, 0, len(c.cards))
	for _, info := range c.cards {
		cp := *info
		list = append(list, &cp)
	}
	upd := c.updatedAt
	path := c.path
	c.mu.RUnlock()

	sort.Slice(list, func(i, j int) bool { return list[i].Code < list[j].Code })
	if upd == "" {
		upd = time.Now().UTC().Format(time.RFC3339)
	}
	payload, err := json.Marshal(yugipediaCacheFile{
		UpdatedAt: upd,
		Source:    DefaultYugipediaAPI,
		Cards:     list,
	})
	if err != nil {
		return err
	}
	return writeFileAtomic(path, payload)
}

func mergeYugipediaInfo(dst, src *YugipediaCardInfo) {
	if src.PageTitle != "" {
		dst.PageTitle = src.PageTitle
	}
	if src.URL != "" {
		dst.URL = src.URL
	}
	if src.EnglishName != "" {
		dst.EnglishName = src.EnglishName
	}
	if src.JapaneseName != "" {
		dst.JapaneseName = src.JapaneseName
	}
	if src.JapaneseKana != "" {
		dst.JapaneseKana = src.JapaneseKana
	}
	if src.JapaneseRuby != "" {
		dst.JapaneseRuby = src.JapaneseRuby
	}
	if src.RomajiName != "" {
		dst.RomajiName = src.RomajiName
	}
	if src.Lore != "" {
		dst.Lore = src.Lore
	}
	if src.JapaneseLore != "" {
		dst.JapaneseLore = src.JapaneseLore
	}
	if src.CardImage != "" {
		dst.CardImage = src.CardImage
	}
	if src.ImageURL != "" {
		dst.ImageURL = src.ImageURL
	}
	if src.DatabaseID > 0 {
		dst.DatabaseID = src.DatabaseID
	}
	if src.KonamiDBURL != "" {
		dst.KonamiDBURL = src.KonamiDBURL
	}
	if len(src.Archetypes) > 0 {
		dst.Archetypes = append([]string(nil), src.Archetypes...)
	}
	if len(src.Supports) > 0 {
		dst.Supports = append([]string(nil), src.Supports...)
	}
	if len(src.SupportsArchetypes) > 0 {
		dst.SupportsArchetypes = append([]string(nil), src.SupportsArchetypes...)
	}
	if len(src.AntiSupports) > 0 {
		dst.AntiSupports = append([]string(nil), src.AntiSupports...)
	}
	if src.TCGStatus != "" {
		dst.TCGStatus = src.TCGStatus
	}
	if src.OCGStatus != "" {
		dst.OCGStatus = src.OCGStatus
	}
	if src.MDStatus != "" {
		dst.MDStatus = src.MDStatus
	}
	if src.TCGDebutDate != "" {
		dst.TCGDebutDate = src.TCGDebutDate
	}
	if src.OCGDebutDate != "" {
		dst.OCGDebutDate = src.OCGDebutDate
	}
	if src.DetailFetched {
		dst.DetailFetched = true
	}
	if src.FetchedAt != "" {
		dst.FetchedAt = src.FetchedAt
	}
}

// YugipediaClient queries Yugipedia's official MediaWiki + Semantic MediaWiki API.
type YugipediaClient struct {
	BaseURL    string
	HTTPClient *http.Client
	UserAgent  string
}

// NewYugipediaClient returns a ready-to-use client targeting Yugipedia's api.php.
func NewYugipediaClient(baseURL string, hc *http.Client) *YugipediaClient {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = DefaultYugipediaAPI
	}
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	return &YugipediaClient{
		BaseURL:    baseURL,
		HTTPClient: hc,
		UserAgent:  DefaultYugipediaUserAgent,
	}
}

const yugipediaDetailPrintouts = "|?English name|?Japanese base name|?Japanese kana name|?Japanese name|?Romaji name" +
	"|?Lore|?Japanese lore|?Card image|?Database ID|?Archetype and series|?Supports|?Supports archetypes|?Anti-supports" +
	"|?TCG status|?OCG status|?Master Duel status|?TCG debut date|?OCG debut date|?Password"

const yugipediaSearchPrintouts = "|?English name|?Japanese base name|?Japanese kana name|?Romaji name|?Lore|?Japanese lore|?Password"

const yugipediaSyncPrintouts = "|?English name|?Japanese base name|?Japanese kana name|?Romaji name|?Password"

// LookupByPasscode fetches detailed card info from Yugipedia for an 8-digit passcode.
func (cl *YugipediaClient) LookupByPasscode(ctx context.Context, code uint32) (*YugipediaCardInfo, error) {
	if code == 0 {
		return nil, fmt.Errorf("yugipedia: invalid passcode 0")
	}
	padded := fmt.Sprintf("%08d", code)
	unpadded := strconv.FormatUint(uint64(code), 10)
	pwCond := fmt.Sprintf("[[Password::%s]]", padded)
	if padded != unpadded {
		pwCond = fmt.Sprintf("[[Password::%s||%s]]", padded, unpadded)
	}
	askQ := fmt.Sprintf("[[Category:TCG cards||OCG cards]]%s%s|limit=5", pwCond, yugipediaDetailPrintouts)
	items, _, err := cl.ask(ctx, askQ, true)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		// Fallback without category constraint for promo/new cards not yet categorized.
		askQ = fmt.Sprintf("%s%s|limit=5", pwCond, yugipediaDetailPrintouts)
		items, _, err = cl.ask(ctx, askQ, true)
		if err != nil {
			return nil, err
		}
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("yugipedia: passcode %d not found", code)
	}
	best := pickBestYugipediaEntry(items, code, "")
	if best.Code == 0 {
		best.Code = code
	}
	if best.CardImage != "" && best.ImageURL == "" {
		if imgURL, err := cl.resolveImageURL(ctx, best.CardImage); err == nil && imgURL != "" {
			best.ImageURL = imgURL
		}
	}
	return &best, nil
}

// LookupByName fetches detailed card info from Yugipedia by English card name.
func (cl *YugipediaClient) LookupByName(ctx context.Context, name string) (*YugipediaCardInfo, error) {
	clean := sanitizeSMWValue(name)
	if clean == "" {
		return nil, fmt.Errorf("yugipedia: empty card name")
	}
	askQ := fmt.Sprintf("[[Category:TCG cards||OCG cards]][[English name::%s]]%s|limit=5", clean, yugipediaDetailPrintouts)
	items, _, err := cl.ask(ctx, askQ, true)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		askQ = fmt.Sprintf("[[Category:TCG cards||OCG cards]][[Password::+]][[English name::~*%s*]]%s|limit=5", clean, yugipediaDetailPrintouts)
		items, _, err = cl.ask(ctx, askQ, true)
		if err != nil {
			return nil, err
		}
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("yugipedia: card %q not found", name)
	}
	best := pickBestYugipediaEntry(items, 0, name)
	if best.CardImage != "" && best.ImageURL == "" {
		if imgURL, err := cl.resolveImageURL(ctx, best.CardImage); err == nil && imgURL != "" {
			best.ImageURL = imgURL
		}
	}
	return &best, nil
}

// Search queries Yugipedia's SMW API by Japanese name (Kanji/Kana), Japanese lore,
// English name, Romaji name, or English lore.
func (cl *YugipediaClient) Search(ctx context.Context, query string, mode string, limit int) ([]YugipediaCardInfo, error) {
	q := sanitizeSMWValue(query)
	if q == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 25
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	isJP := ContainsJapanese(q)

	var queries []string
	switch {
	case mode == "text" && isJP:
		queries = append(queries, fmt.Sprintf("[[Category:TCG cards||OCG cards]][[Password::+]][[Japanese lore::~*%s*]]%s|limit=%d", q, yugipediaSearchPrintouts, limit))
	case mode == "text":
		queries = append(queries, fmt.Sprintf("[[Category:TCG cards||OCG cards]][[Password::+]][[Lore::~*%s*]]%s|limit=%d", q, yugipediaSearchPrintouts, limit))
	case isJP || mode == "jp":
		queries = append(queries, fmt.Sprintf("[[Category:TCG cards||OCG cards]][[Password::+]][[Japanese base name::~*%s*]]%s|limit=%d", q, yugipediaSearchPrintouts, limit))
		hira := KatakanaToHiragana(q)
		if hira != "" {
			queries = append(queries, fmt.Sprintf("[[Category:TCG cards||OCG cards]][[Password::+]][[Japanese kana name::~*%s*]]%s|limit=%d", hira, yugipediaSearchPrintouts, limit))
		}
		kata := HiraganaToKatakana(q)
		if kata != "" && kata != q {
			queries = append(queries, fmt.Sprintf("[[Category:TCG cards||OCG cards]][[Password::+]][[Japanese base name::~*%s*]]%s|limit=%d", kata, yugipediaSearchPrintouts, limit))
		}
		if !isJP {
			// Romaji query in JP mode (e.g. "Haru Urara", "Blue-Eyes")
			queries = append(queries, fmt.Sprintf("[[Category:TCG cards||OCG cards]][[Password::+]][[Romaji name::~*%s*]]%s|limit=%d", q, yugipediaSearchPrintouts, limit))
		}
	default:
		queries = append(queries, fmt.Sprintf("[[Category:TCG cards||OCG cards]][[Password::+]][[English name::~*%s*]]%s|limit=%d", q, yugipediaSearchPrintouts, limit))
		queries = append(queries, fmt.Sprintf("[[Category:TCG cards||OCG cards]][[Password::+]][[Romaji name::~*%s*]]%s|limit=%d", q, yugipediaSearchPrintouts, limit))
	}

	seen := make(map[uint32]bool)
	var out []YugipediaCardInfo
	var firstErr error
	for _, askQ := range queries {
		if len(out) >= limit {
			break
		}
		items, _, err := cl.ask(ctx, askQ, false)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, item := range items {
			if item.Code == 0 || seen[item.Code] {
				continue
			}
			seen[item.Code] = true
			out = append(out, item)
			if len(out) >= limit {
				break
			}
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// SyncCatalog paginates official TCG/OCG card names (English, Japanese Kanji/Kana, Romaji, Passcode)
// from Yugipedia's SMW API into a slice suitable for saving into YugipediaCache.
func (cl *YugipediaClient) SyncCatalog(ctx context.Context, pageSize, maxPages int, onProgress func(fetched int)) ([]YugipediaCardInfo, error) {
	if pageSize <= 0 || pageSize > 500 {
		pageSize = 500
	}
	if maxPages <= 0 {
		maxPages = 60 // ~30,000 cards upper bound
	}
	byCode := make(map[uint32]YugipediaCardInfo, 14000)
	offset := 0
	for page := 0; page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		askQ := fmt.Sprintf("[[Category:TCG cards||OCG cards]][[Password::+]][[Japanese base name::+]]%s|limit=%d|offset=%d",
			yugipediaSyncPrintouts, pageSize, offset)
		items, nextOffset, err := cl.ask(ctx, askQ, false)
		if err != nil {
			return nil, fmt.Errorf("yugipedia sync page %d (offset=%d): %w", page, offset, err)
		}
		for _, it := range items {
			if it.Code == 0 {
				continue
			}
			if prev, ok := byCode[it.Code]; ok {
				mergeYugipediaInfo(&prev, &it)
				byCode[it.Code] = prev
			} else {
				byCode[it.Code] = it
			}
		}
		if onProgress != nil {
			onProgress(len(byCode))
		}
		if nextOffset <= offset || len(items) == 0 {
			break
		}
		offset = nextOffset
	}
	out := make([]YugipediaCardInfo, 0, len(byCode))
	for _, v := range byCode {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, nil
}

type smwAskResponse struct {
	ContinueOffset int `json:"query-continue-offset"`
	Error          any `json:"error"`
	Query          struct {
		Results json.RawMessage `json:"results"`
	} `json:"query"`
}

type smwResultEntry struct {
	Fulltext  string                     `json:"fulltext"`
	FullURL   string                     `json:"fullurl"`
	Printouts map[string]json.RawMessage `json:"printouts"`
}

func (cl *YugipediaClient) ask(ctx context.Context, askQuery string, detail bool) ([]YugipediaCardInfo, int, error) {
	u, err := url.Parse(cl.BaseURL)
	if err != nil {
		return nil, 0, err
	}
	q := u.Query()
	q.Set("action", "ask")
	q.Set("query", askQuery)
	q.Set("format", "json")
	u.RawQuery = q.Encode()

	body, err := cl.doGet(ctx, u.String())
	if err != nil {
		return nil, 0, err
	}
	var resp smwAskResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, 0, fmt.Errorf("yugipedia decode: %w", err)
	}
	if resp.Error != nil {
		return nil, 0, fmt.Errorf("yugipedia api error: %v", resp.Error)
	}
	// SMW serializes empty results as `[]` instead of `{}`!
	rawRes := strings.TrimSpace(string(resp.Query.Results))
	if rawRes == "" || rawRes == "[]" || rawRes == "null" {
		return nil, 0, nil
	}
	var resMap map[string]smwResultEntry
	if err := json.Unmarshal(resp.Query.Results, &resMap); err != nil {
		return nil, 0, fmt.Errorf("yugipedia results decode: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	keys := make([]string, 0, len(resMap))
	for k := range resMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]YugipediaCardInfo, 0, len(keys))
	for _, k := range keys {
		entry := resMap[k]
		info := parseSMWEntry(entry, detail, now)
		out = append(out, info)
	}
	return out, resp.ContinueOffset, nil
}

func (cl *YugipediaClient) resolveImageURL(ctx context.Context, filename string) (string, error) {
	filename = strings.TrimSpace(filename)
	if filename == "" {
		return "", nil
	}
	if !strings.HasPrefix(filename, "File:") {
		filename = "File:" + filename
	}
	u, err := url.Parse(cl.BaseURL)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("action", "query")
	q.Set("titles", filename)
	q.Set("prop", "imageinfo")
	q.Set("iiprop", "url")
	q.Set("format", "json")
	u.RawQuery = q.Encode()

	body, err := cl.doGet(ctx, u.String())
	if err != nil {
		return "", err
	}
	var resp struct {
		Query struct {
			Pages map[string]struct {
				ImageInfo []struct {
					URL string `json:"url"`
				} `json:"imageinfo"`
			} `json:"pages"`
		} `json:"query"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", err
	}
	for _, pg := range resp.Query.Pages {
		if len(pg.ImageInfo) > 0 && pg.ImageInfo[0].URL != "" {
			return pg.ImageInfo[0].URL, nil
		}
	}
	return "", nil
}

func (cl *YugipediaClient) doGet(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	ua := cl.UserAgent
	if ua == "" {
		ua = DefaultYugipediaUserAgent
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "application/json")

	hc := cl.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return nil, fmt.Errorf("yugipedia HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
}

func parseSMWEntry(entry smwResultEntry, detail bool, now string) YugipediaCardInfo {
	po := entry.Printouts
	info := YugipediaCardInfo{
		PageTitle:          entry.Fulltext,
		URL:                entry.FullURL,
		EnglishName:        firstSMWString(po, "English name"),
		JapaneseName:       firstSMWString(po, "Japanese base name"),
		JapaneseKana:       firstSMWString(po, "Japanese kana name"),
		JapaneseRuby:       firstSMWString(po, "Japanese name"),
		RomajiName:         firstSMWString(po, "Romaji name"),
		Lore:               cleanYugipediaMarkup(firstSMWString(po, "Lore")),
		JapaneseLore:       cleanYugipediaMarkup(firstSMWString(po, "Japanese lore")),
		CardImage:          firstSMWString(po, "Card image"),
		DatabaseID:         firstSMWInt(po, "Database ID"),
		Archetypes:         allSMWStrings(po, "Archetype and series"),
		Supports:           allSMWStrings(po, "Support", "Supports"),
		SupportsArchetypes: allSMWStrings(po, "Supports archetypes"),
		AntiSupports:       allSMWStrings(po, "Anti-supports"),
		TCGStatus:          firstSMWString(po, "TCG status"),
		OCGStatus:          firstSMWString(po, "OCG status"),
		MDStatus:           firstSMWString(po, "Master Duel status"),
		TCGDebutDate:       firstSMWDate(po, "TCG debut date"),
		OCGDebutDate:       firstSMWDate(po, "OCG debut date"),
		DetailFetched:      detail,
		FetchedAt:          now,
	}
	if info.EnglishName == "" {
		info.EnglishName = entry.Fulltext
	}
	if info.DatabaseID > 0 {
		info.KonamiDBURL = fmt.Sprintf("https://www.db.yugioh-card.com/yugiohdb/card_search.action?ope=2&cid=%d", info.DatabaseID)
	}
	for _, pw := range allSMWStrings(po, "Password", "Passcode") {
		digits := strings.TrimSpace(pw)
		if v, err := strconv.ParseUint(digits, 10, 32); err == nil && v > 0 {
			info.Code = uint32(v)
			break
		}
	}
	return info
}

func pickBestYugipediaEntry(items []YugipediaCardInfo, wantCode uint32, wantName string) YugipediaCardInfo {
	best := items[0]
	bestScore := -1
	wantLow := strings.ToLower(strings.TrimSpace(wantName))
	for _, it := range items {
		sc := 0
		if wantCode > 0 && it.Code == wantCode {
			sc += 20
		}
		if wantLow != "" && strings.ToLower(it.EnglishName) == wantLow {
			sc += 20
		}
		if !strings.Contains(it.PageTitle, "(") && !strings.Contains(it.PageTitle, "#") {
			sc += 10
		}
		if it.JapaneseName != "" {
			sc += 4
		}
		if it.Lore != "" {
			sc += 3
		}
		if it.DatabaseID > 0 {
			sc += 3
		}
		if sc > bestScore {
			bestScore = sc
			best = it
		}
	}
	return best
}

func firstSMWString(po map[string]json.RawMessage, keys ...string) string {
	all := allSMWStrings(po, keys...)
	if len(all) == 0 {
		return ""
	}
	return all[0]
}

func allSMWStrings(po map[string]json.RawMessage, keys ...string) []string {
	for _, k := range keys {
		raw, ok := po[k]
		if !ok || len(raw) == 0 {
			continue
		}
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err != nil || len(arr) == 0 {
			continue
		}
		var out []string
		for _, elem := range arr {
			var s string
			if err := json.Unmarshal(elem, &s); err == nil {
				s = strings.TrimSpace(s)
				if s != "" {
					out = append(out, s)
				}
				continue
			}
			var obj struct {
				Fulltext string `json:"fulltext"`
				Raw      string `json:"raw"`
			}
			if err := json.Unmarshal(elem, &obj); err == nil {
				if v := strings.TrimSpace(obj.Fulltext); v != "" {
					out = append(out, v)
				} else if v := strings.TrimSpace(obj.Raw); v != "" {
					out = append(out, v)
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func firstSMWInt(po map[string]json.RawMessage, key string) int {
	raw, ok := po[key]
	if !ok || len(raw) == 0 {
		return 0
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil || len(arr) == 0 {
		return 0
	}
	var n int
	if err := json.Unmarshal(arr[0], &n); err == nil {
		return n
	}
	var s string
	if err := json.Unmarshal(arr[0], &s); err == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return v
		}
	}
	return 0
}

func firstSMWDate(po map[string]json.RawMessage, key string) string {
	raw, ok := po[key]
	if !ok || len(raw) == 0 {
		return ""
	}
	var arr []struct {
		Timestamp string `json:"timestamp"`
		Raw       string `json:"raw"`
	}
	if err := json.Unmarshal(raw, &arr); err != nil || len(arr) == 0 {
		return ""
	}
	// SMW raw date looks like "1/2017/5/4" (calendar/year/month/day)
	parts := strings.Split(arr[0].Raw, "/")
	if len(parts) >= 4 {
		y, err1 := strconv.Atoi(parts[1])
		m, err2 := strconv.Atoi(parts[2])
		d, err3 := strconv.Atoi(parts[3])
		if err1 == nil && err2 == nil && err3 == nil {
			return fmt.Sprintf("%04d-%02d-%02d", y, m, d)
		}
	}
	if ts, err := strconv.ParseInt(arr[0].Timestamp, 10, 64); err == nil && ts > 0 {
		return time.Unix(ts, 0).UTC().Format("2006-01-02")
	}
	return arr[0].Raw
}

var (
	reWikiPipeLink = regexp.MustCompile(`\[\[[^\[\]|]+\|([^\[\]]+)\]\]`)
	reWikiLink     = regexp.MustCompile(`\[\[([^\[\]]+)\]\]`)
	reBreakTag     = regexp.MustCompile(`(?i)<br\s*/?>`)
	reHTMLTag      = regexp.MustCompile(`<[^>]+>`)
)

func cleanYugipediaMarkup(s string) string {
	if s == "" {
		return ""
	}
	s = reBreakTag.ReplaceAllString(s, "\n")
	s = reWikiPipeLink.ReplaceAllString(s, "$1")
	s = reWikiLink.ReplaceAllString(s, "$1")
	s = reHTMLTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.TrimSpace(s)
}

func sanitizeSMWValue(s string) string {
	s = strings.TrimSpace(s)
	replacer := strings.NewReplacer(
		"[", "", "]", "", "|", "", "{", "", "}", "", "*", "", "?", "", "::", "",
	)
	return strings.TrimSpace(replacer.Replace(s))
}

// ContainsJapanese returns true if s contains any Hiragana, Katakana, or CJK Unified Ideographs.
func ContainsJapanese(s string) bool {
	for _, r := range s {
		if (r >= 0x3040 && r <= 0x309F) || // Hiragana
			(r >= 0x30A0 && r <= 0x30FF) || // Katakana
			(r >= 0x4E00 && r <= 0x9FFF) || // CJK Unified Ideographs
			(r >= 0x3400 && r <= 0x4DBF) || // CJK Ext A
			(r >= 0xFF66 && r <= 0xFF9F) { // Half-width Katakana
			return true
		}
	}
	return false
}

// KatakanaToHiragana converts full-width Katakana (ァ..ヶ) to Hiragana (ぁ..ゖ).
func KatakanaToHiragana(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= 0x30A1 && r <= 0x30F6 {
			b.WriteRune(r - 0x60)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// HiraganaToKatakana converts Hiragana (ぁ..ゖ) to full-width Katakana (ァ..ヶ).
func HiraganaToKatakana(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= 0x3041 && r <= 0x3096 {
			b.WriteRune(r + 0x60)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NormalizeSearchText folds full-width ASCII/spaces to half-width lowercase and Katakana to Hiragana
// so English, Romaji, Hiragana, and Katakana queries match consistently.
func NormalizeSearchText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == 0x3000: // Ideographic space
			b.WriteByte(' ')
		case r >= 0xFF01 && r <= 0xFF5E: // Full-width ASCII
			r = r - 0xFEE0
			if r >= 'A' && r <= 'Z' {
				r = r - 'A' + 'a'
			}
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r - 'A' + 'a')
		case r >= 0x30A1 && r <= 0x30F6: // Katakana -> Hiragana
			b.WriteRune(r - 0x60)
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

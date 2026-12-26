package deckbuilder

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"edopbot/internal/search"

	_ "modernc.org/sqlite"
)

// UpdateMetaConfig configures an explicit, user-triggered refresh of local offline
// banlists (TCG, OCG, Master Duel), Master Duel released cards, and TCG/OCG/MD
// meta deck-type breakdowns. Never invoked automatically during offline runtime.
type UpdateMetaConfig struct {
	CDBPath             string             // Path to cards.cdb (optional if Lookup is provided)
	Lookup              *search.CardLookup // Optional already-loaded card index fallback
	LFListsDir          string             // Output directory for *.lflist.conf (default "./data/lflists")
	DeckTypesPath       string             // Output path for deck_types.json (default "./data/deck_types.json")
	MDReleasedPath      string             // Output path for md_released.json (default "<dir of DeckTypesPath>/md_released.json")
	ExtraAssetRoot      string             // Optional second mirror root (e.g. "./internal/deckbuilder/assets")
	MaxYMDecks          int                // Default 160
	MaxMDDecks          int                // Default 120
	MinPlayRate         float64            // Default 15.0 (%)
	HTTPClient          *http.Client       // Optional custom HTTP client
	TCGListURL          string             // Optional override (default ProjectIgnis/LFLists 0TCG)
	OCGListURL          string             // Optional override (default ProjectIgnis/LFLists OCG)
	YugiohMetaBase      string             // Optional override (default "https://www.yugiohmeta.com")
	MasterDuelBase      string             // Optional override (default "https://www.masterduelmeta.com")
	YGOPRODeckBase      string             // Optional override (default "https://ygoprodeck.com" when live)
	YGOPRODeckPages     int                // Pages of 20 tournament decks per format (default 5 = up to 100 TCG + 100 OCG)
	MyCardAnalyticsBase string             // Optional override (default "https://sapi.moecube.com:444" when live)
	ROTKBase            string             // Optional override (default "https://roadoftheking.com" when live)
	ROTKReportURLs      []string           // Optional explicit Road of the King report/tag URL(s) or local saved .html path(s)
	ROTKMaxReports      int                // Max recent OCG Metagame Weekly posts to fetch (default 1 = latest post only)
	JACDBPath           string             // Optional output path for offline Japanese cards.cdb (default "<dir of DeckTypesPath>/cards_ja.cdb")
	JACDBURL            string             // Optional override for Japanese cards.cdb
	StringsENURL        string             // Optional override for English strings.conf
	StringsJAURL        string             // Optional override for Japanese strings.conf
}

// UpdateMetaResult summarizes what was updated on disk.
type UpdateMetaResult struct {
	UpdatedAt          string   `json:"updated_at"`
	TCGBanlist         string   `json:"tcg_banlist"`
	OCGBanlist         string   `json:"ocg_banlist"`
	MDBanlist          string   `json:"md_banlist"`
	MDForbidden        int      `json:"md_forbidden"`
	MDLimited          int      `json:"md_limited"`
	MDSemiLimited      int      `json:"md_semi_limited"`
	MDReleased         int      `json:"md_released"`
	DeckTypesCount     int      `json:"deck_types_count"`
	YGOPRODeckTCGDecks int      `json:"ygoprodeck_tcg_decks,omitempty"`
	YGOPRODeckOCGDecks int      `json:"ygoprodeck_ocg_decks,omitempty"`
	MyCardCards        int      `json:"mycard_cards,omitempty"`
	MyCardArchetypes   int      `json:"mycard_archetypes,omitempty"`
	MyCardMatched      int      `json:"mycard_matched,omitempty"`
	ROTKReports        int      `json:"rotk_reports,omitempty"`
	ROTKDecks          int      `json:"rotk_decks,omitempty"`
	ROTKMatched        int      `json:"rotk_matched,omitempty"`
	Sources            []string `json:"sources,omitempty"`
	Warnings           []string `json:"warnings,omitempty"`
	Elapsed            string   `json:"elapsed"`
}

type updCardEntry struct {
	Card        string  `json:"card"`
	At          int     `json:"at"`
	AvgAt       float64 `json:"avgAt"`
	TotalPer    float64 `json:"totalPer"`
	AboveThresh bool    `json:"aboveThresh"`
}

type updBreakdown struct {
	Total       int            `json:"total"`
	AvgMainSize int            `json:"avgMainSize"`
	Cards       []updCardEntry `json:"cards"`
	SideCards   []updCardEntry `json:"sideCards"`
}

type updYMDeckType struct {
	Name             string       `json:"name"`
	DeckBreakdownTCG updBreakdown `json:"deckBreakdownTCG"`
	DeckBreakdownOCG updBreakdown `json:"deckBreakdownOCG"`
	T3Breakdown      updBreakdown `json:"t3Breakdown"`
}

type updMDDeckType struct {
	Name            string       `json:"name"`
	TournamentPower float64      `json:"tournamentPower"`
	MasterPopRank   float64      `json:"masterPopRank"`
	DeckBreakdown   updBreakdown `json:"deckBreakdown"`
}

type updCardMeta struct {
	ID        string          `json:"_id"`
	KonamiID  json.RawMessage `json:"konamiID"`
	Name      string          `json:"name"`
	Release   *string         `json:"release"`
	BanStatus *string         `json:"banStatus"`
}

// UpdateMetaData fetches the latest TCG/OCG/Master Duel banlists, Master Duel released
// card pool, and TCG/OCG/MD meta deck-type breakdowns, verifies all card passcodes against
// local cards.cdb (or CardLookup), and writes updated offline files atomically.
func UpdateMetaData(ctx context.Context, cfg UpdateMetaConfig) (UpdateMetaResult, error) {
	start := time.Now()
	if cfg.LFListsDir == "" {
		cfg.LFListsDir = "./data/lflists"
	}
	if cfg.DeckTypesPath == "" {
		cfg.DeckTypesPath = "./data/deck_types.json"
	}
	if cfg.MDReleasedPath == "" {
		cfg.MDReleasedPath = filepath.Join(filepath.Dir(cfg.DeckTypesPath), "md_released.json")
	}
	if cfg.MaxYMDecks <= 0 {
		cfg.MaxYMDecks = 160
	}
	if cfg.MaxMDDecks <= 0 {
		cfg.MaxMDDecks = 120
	}
	if cfg.MinPlayRate <= 0 {
		cfg.MinPlayRate = 15.0
	}
	if cfg.TCGListURL == "" {
		cfg.TCGListURL = "https://raw.githubusercontent.com/ProjectIgnis/LFLists/master/0TCG.lflist.conf"
	}
	if cfg.OCGListURL == "" {
		cfg.OCGListURL = "https://raw.githubusercontent.com/ProjectIgnis/LFLists/master/OCG.lflist.conf"
	}
	if cfg.YugiohMetaBase == "" {
		cfg.YugiohMetaBase = "https://www.yugiohmeta.com"
	}
	if cfg.MasterDuelBase == "" {
		cfg.MasterDuelBase = "https://www.masterduelmeta.com"
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 45 * time.Second}
	}

	byID, byName, byType, err := loadCardVerificationMaps(cfg.CDBPath, cfg.Lookup)
	if err != nil {
		return UpdateMetaResult{}, fmt.Errorf("update-meta: load card map: %w", err)
	}

	// 1. Download latest official ProjectIgnis TCG & OCG banlists concurrently.
	var (
		tcgRaw, ocgRaw []byte
		tcgErr, ocgErr error
		banWG          sync.WaitGroup
	)
	banWG.Add(2)
	go func() {
		defer banWG.Done()
		tcgRaw, tcgErr = fetchURL(ctx, client, cfg.TCGListURL)
	}()
	go func() {
		defer banWG.Done()
		ocgRaw, ocgErr = fetchURL(ctx, client, cfg.OCGListURL)
	}()
	banWG.Wait()
	if tcgErr != nil {
		return UpdateMetaResult{}, fmt.Errorf("update-meta: fetch TCG banlist: %w", tcgErr)
	}
	if ocgErr != nil {
		return UpdateMetaResult{}, fmt.Errorf("update-meta: fetch OCG banlist: %w", ocgErr)
	}
	tcgName := parseFirstListHeader(tcgRaw, "TCG")
	ocgName := parseFirstListHeader(ocgRaw, "OCG")

	if err := writeFileAtomic(filepath.Join(cfg.LFListsDir, "0TCG.lflist.conf"), tcgRaw); err != nil {
		return UpdateMetaResult{}, err
	}
	if err := writeFileAtomic(filepath.Join(cfg.LFListsDir, "OCG.lflist.conf"), ocgRaw); err != nil {
		return UpdateMetaResult{}, err
	}
	if cfg.ExtraAssetRoot != "" {
		if err := writeFileAtomic(filepath.Join(cfg.ExtraAssetRoot, "lflists", "0TCG.lflist.conf"), tcgRaw); err != nil {
			return UpdateMetaResult{}, fmt.Errorf("update-meta: write mirrored TCG banlist: %w", err)
		}
		if err := writeFileAtomic(filepath.Join(cfg.ExtraAssetRoot, "lflists", "OCG.lflist.conf"), ocgRaw); err != nil {
			return UpdateMetaResult{}, fmt.Errorf("update-meta: write mirrored OCG banlist: %w", err)
		}
	}

	// 2. Fetch Master Duel card pool + banlist from masterduelmeta.com.
	today := time.Now().UTC()
	mdResolved := make(map[string]uint32, 16000)
	mdReleasedSet := make(map[uint32]bool, 14000)
	mdBan := make(map[uint32]int, 300)
	var mdMu sync.Mutex

	const mdPageSize = 2000
	for batchStart := 1; batchStart <= 12; batchStart += 4 {
		if err := ctx.Err(); err != nil {
			return UpdateMetaResult{}, err
		}
		var wg sync.WaitGroup
		var batchErr error
		emptyPages := 0
		for p := batchStart; p < batchStart+4; p++ {
			wg.Add(1)
			go func(page int) {
				defer wg.Done()
				u := fmt.Sprintf("%s/api/v1/cards?limit=%d&page=%d", strings.TrimRight(cfg.MasterDuelBase, "/"), mdPageSize, page)
				body, ferr := fetchURL(ctx, client, u)
				if ferr != nil {
					mdMu.Lock()
					if batchErr == nil {
						batchErr = ferr
					}
					mdMu.Unlock()
					return
				}
				var cards []updCardMeta
				if uerr := json.Unmarshal(body, &cards); uerr != nil {
					mdMu.Lock()
					if batchErr == nil {
						batchErr = uerr
					}
					mdMu.Unlock()
					return
				}
				mdMu.Lock()
				defer mdMu.Unlock()
				if len(cards) == 0 {
					emptyPages++
					return
				}
				for _, c := range cards {
					code := resolveUpdCardCode(c, byID, byName)
					if code == 0 {
						continue
					}
					mdResolved[c.ID] = code
					if c.Release != nil && *c.Release != "" {
						if relTime, terr := time.Parse(time.RFC3339, *c.Release); terr != nil || !relTime.After(today.Add(24*time.Hour)) {
							mdReleasedSet[code] = true
						}
					}
					if c.BanStatus != nil {
						switch strings.TrimSpace(*c.BanStatus) {
						case "Forbidden":
							mdBan[code] = 0
						case "Limited 1":
							mdBan[code] = 1
						case "Limited 2":
							mdBan[code] = 2
						}
					}
				}
			}(p)
		}
		wg.Wait()
		if batchErr != nil {
			return UpdateMetaResult{}, fmt.Errorf("update-meta: fetch MD cards: %w", batchErr)
		}
		if emptyPages > 0 {
			break
		}
	}

	var mdForb, mdLim1, mdLim2 []uint32
	for code, lim := range mdBan {
		switch lim {
		case 0:
			mdForb = append(mdForb, code)
		case 1:
			mdLim1 = append(mdLim1, code)
		case 2:
			mdLim2 = append(mdLim2, code)
		}
	}
	sort.Slice(mdForb, func(i, j int) bool { return mdForb[i] < mdForb[j] })
	sort.Slice(mdLim1, func(i, j int) bool { return mdLim1[i] < mdLim1[j] })
	sort.Slice(mdLim2, func(i, j int) bool { return mdLim2[i] < mdLim2[j] })

	mdTag := fmt.Sprintf("%04d.%02d Master Duel", today.Year(), int(today.Month()))
	var lfBuf strings.Builder
	lfBuf.WriteString(fmt.Sprintf("#[%s]\n!%s\n#Forbidden\n", mdTag, mdTag))
	for _, code := range mdForb {
		lfBuf.WriteString(fmt.Sprintf("%d 0 --%s\n", code, byID[code]))
	}
	lfBuf.WriteString("#Limited\n")
	for _, code := range mdLim1 {
		lfBuf.WriteString(fmt.Sprintf("%d 1 --%s\n", code, byID[code]))
	}
	lfBuf.WriteString("#Semi-Limited\n")
	for _, code := range mdLim2 {
		lfBuf.WriteString(fmt.Sprintf("%d 2 --%s\n", code, byID[code]))
	}
	mdLFRaw := []byte(lfBuf.String())
	if err := writeFileAtomic(filepath.Join(cfg.LFListsDir, "MasterDuel.lflist.conf"), mdLFRaw); err != nil {
		return UpdateMetaResult{}, err
	}

	mdReleasedList := make([]uint32, 0, len(mdReleasedSet))
	for code := range mdReleasedSet {
		mdReleasedList = append(mdReleasedList, code)
	}
	sort.Slice(mdReleasedList, func(i, j int) bool { return mdReleasedList[i] < mdReleasedList[j] })
	mdRelBytes, err := json.Marshal(struct {
		GeneratedAt string   `json:"generated_at"`
		Source      string   `json:"source"`
		Cards       []uint32 `json:"cards"`
	}{
		GeneratedAt: today.Format("2006-01-02"),
		Source:      cfg.MasterDuelBase,
		Cards:       mdReleasedList,
	})
	if err != nil {
		return UpdateMetaResult{}, err
	}
	if err := writeFileAtomic(cfg.MDReleasedPath, mdRelBytes); err != nil {
		return UpdateMetaResult{}, err
	}
	if cfg.ExtraAssetRoot != "" {
		if err := writeFileAtomic(filepath.Join(cfg.ExtraAssetRoot, "lflists", "MasterDuel.lflist.conf"), mdLFRaw); err != nil {
			return UpdateMetaResult{}, fmt.Errorf("update-meta: write mirrored Master Duel banlist: %w", err)
		}
		if err := writeFileAtomic(filepath.Join(cfg.ExtraAssetRoot, "md_released.json"), mdRelBytes); err != nil {
			return UpdateMetaResult{}, fmt.Errorf("update-meta: write mirrored Master Duel released-card list: %w", err)
		}
	}

	// 3 & 4. Fetch TCG/OCG deck types (yugiohmeta.com) and Master Duel deck types (masterduelmeta.com) concurrently.
	var (
		allYM []updYMDeckType
		allMD []updMDDeckType
		ymErr error
		mdErr error
		dtWG  sync.WaitGroup
	)
	dtWG.Add(2)
	go func() {
		defer dtWG.Done()
		for page := 1; page <= 5; page++ {
			u := fmt.Sprintf("%s/api/v1/deck-types?limit=600&page=%d", strings.TrimRight(cfg.YugiohMetaBase, "/"), page)
			body, ferr := fetchURL(ctx, client, u)
			if ferr != nil {
				ymErr = fmt.Errorf("update-meta: fetch yugiohmeta deck-types: %w", ferr)
				return
			}
			var batch []updYMDeckType
			if uerr := json.Unmarshal(body, &batch); uerr != nil {
				ymErr = fmt.Errorf("update-meta: decode yugiohmeta deck-types: %w", uerr)
				return
			}
			if len(batch) == 0 {
				break
			}
			allYM = append(allYM, batch...)
			if len(batch) < 600 {
				break
			}
		}
	}()
	go func() {
		defer dtWG.Done()
		for page := 1; page <= 4; page++ {
			u := fmt.Sprintf("%s/api/v1/deck-types?limit=600&page=%d", strings.TrimRight(cfg.MasterDuelBase, "/"), page)
			body, ferr := fetchURL(ctx, client, u)
			if ferr != nil {
				mdErr = fmt.Errorf("update-meta: fetch masterduelmeta deck-types: %w", ferr)
				return
			}
			var batch []updMDDeckType
			if uerr := json.Unmarshal(body, &batch); uerr != nil {
				mdErr = fmt.Errorf("update-meta: decode masterduelmeta deck-types: %w", uerr)
				return
			}
			if len(batch) == 0 {
				break
			}
			allMD = append(allMD, batch...)
			if len(batch) < 600 {
				break
			}
		}
	}()
	dtWG.Wait()
	if ymErr != nil {
		return UpdateMetaResult{}, ymErr
	}
	if mdErr != nil {
		return UpdateMetaResult{}, mdErr
	}

	var activeYM []updYMDeckType
	for _, dt := range allYM {
		if dt.Name == "" {
			continue
		}
		if (dt.DeckBreakdownTCG.Total > 0 && len(dt.DeckBreakdownTCG.Cards) > 0) ||
			(dt.DeckBreakdownOCG.Total > 0 && len(dt.DeckBreakdownOCG.Cards) > 0) {
			activeYM = append(activeYM, dt)
		}
	}
	sort.Slice(activeYM, func(i, j int) bool {
		si := activeYM[i].DeckBreakdownTCG.Total + activeYM[i].DeckBreakdownOCG.Total
		sj := activeYM[j].DeckBreakdownTCG.Total + activeYM[j].DeckBreakdownOCG.Total
		if si != sj {
			return si > sj
		}
		if activeYM[i].T3Breakdown.Total != activeYM[j].T3Breakdown.Total {
			return activeYM[i].T3Breakdown.Total > activeYM[j].T3Breakdown.Total
		}
		return activeYM[i].Name < activeYM[j].Name
	})
	if len(activeYM) > cfg.MaxYMDecks {
		activeYM = activeYM[:cfg.MaxYMDecks]
	}

	// Resolve any TCG/OCG card ObjectIDs not already resolved from MasterDuelMeta
	ymCardIDSet := make(map[string]struct{}, 512)
	collect := func(entries []updCardEntry, side bool) {
		limit := 65
		if side {
			limit = 22
		}
		n := 0
		for _, e := range entries {
			if e.Card == "" || e.TotalPer < cfg.MinPlayRate {
				continue
			}
			if _, ok := mdResolved[e.Card]; !ok {
				ymCardIDSet[e.Card] = struct{}{}
			}
			n++
			if n >= limit {
				break
			}
		}
	}
	for _, dt := range activeYM {
		collect(dt.DeckBreakdownTCG.Cards, false)
		collect(dt.DeckBreakdownOCG.Cards, false)
		collect(dt.DeckBreakdownTCG.SideCards, true)
		collect(dt.DeckBreakdownOCG.SideCards, true)
	}

	ymResolved := make(map[string]uint32, len(mdResolved)+len(ymCardIDSet))
	for k, v := range mdResolved {
		ymResolved[k] = v
	}
	if len(ymCardIDSet) > 0 {
		uniqueOIDs := make([]string, 0, len(ymCardIDSet))
		for id := range ymCardIDSet {
			uniqueOIDs = append(uniqueOIDs, id)
		}
		sort.Strings(uniqueOIDs)
		const batchSize = 50
		jobs := make(chan []string, (len(uniqueOIDs)+batchSize-1)/batchSize)
		for i := 0; i < len(uniqueOIDs); i += batchSize {
			end := i + batchSize
			if end > len(uniqueOIDs) {
				end = len(uniqueOIDs)
			}
			jobs <- uniqueOIDs[i:end]
		}
		close(jobs)

		var mu sync.Mutex
		var wg sync.WaitGroup
		for w := 0; w < 6; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for b := range jobs {
					q := url.Values{}
					q.Set("_id[$in]", strings.Join(b, ","))
					q.Set("limit", strconv.Itoa(len(b)))
					u := fmt.Sprintf("%s/api/v1/cards?%s", strings.TrimRight(cfg.YugiohMetaBase, "/"), q.Encode())
					body, ferr := fetchURL(ctx, client, u)
					if ferr != nil {
						continue
					}
					var cards []updCardMeta
					if json.Unmarshal(body, &cards) != nil {
						continue
					}
					mu.Lock()
					for _, c := range cards {
						if code := resolveUpdCardCode(c, byID, byName); code != 0 {
							ymResolved[c.ID] = code
						}
					}
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
	}

	var activeMD []updMDDeckType
	for _, dt := range allMD {
		if dt.Name == "" || len(dt.DeckBreakdown.Cards) == 0 {
			continue
		}
		if dt.TournamentPower > 0 || dt.DeckBreakdown.Total > 0 {
			activeMD = append(activeMD, dt)
		}
	}
	sort.Slice(activeMD, func(i, j int) bool {
		if activeMD[i].TournamentPower != activeMD[j].TournamentPower {
			return activeMD[i].TournamentPower > activeMD[j].TournamentPower
		}
		if activeMD[i].DeckBreakdown.Total != activeMD[j].DeckBreakdown.Total {
			return activeMD[i].DeckBreakdown.Total > activeMD[j].DeckBreakdown.Total
		}
		return activeMD[i].Name < activeMD[j].Name
	})
	if len(activeMD) > cfg.MaxMDDecks {
		activeMD = activeMD[:cfg.MaxMDDecks]
	}

	// 5. Merge unified catalog and write atomically.
	bySlug := make(map[string]*DeckTypeEntry, len(activeYM)+len(activeMD))
	var order []string

	for _, dt := range activeYM {
		tcgCards := convertUpdEntries(dt.DeckBreakdownTCG.Cards, ymResolved, cfg.MinPlayRate, 65)
		ocgCards := convertUpdEntries(dt.DeckBreakdownOCG.Cards, ymResolved, cfg.MinPlayRate, 65)
		if len(tcgCards) < 5 && len(ocgCards) < 5 {
			continue
		}
		slug := slugifyDeckType(dt.Name)
		if slug == "" || bySlug[slug] != nil {
			continue
		}
		bySlug[slug] = &DeckTypeEntry{
			ID:         slug,
			Name:       dt.Name,
			TCGTops:    dt.DeckBreakdownTCG.Total,
			OCGTops:    dt.DeckBreakdownOCG.Total,
			T3Tops:     dt.T3Breakdown.Total,
			AvgMainTCG: dt.DeckBreakdownTCG.AvgMainSize,
			AvgMainOCG: dt.DeckBreakdownOCG.AvgMainSize,
			TCGCards:   tcgCards,
			OCGCards:   ocgCards,
			TCGSide:    convertUpdEntries(dt.DeckBreakdownTCG.SideCards, ymResolved, cfg.MinPlayRate, 20),
			OCGSide:    convertUpdEntries(dt.DeckBreakdownOCG.SideCards, ymResolved, cfg.MinPlayRate, 20),
		}
		order = append(order, slug)
	}

	for _, dt := range activeMD {
		mdCards := convertUpdEntries(dt.DeckBreakdown.Cards, mdResolved, cfg.MinPlayRate, 65)
		if len(mdCards) < 5 {
			continue
		}
		slug := slugifyDeckType(dt.Name)
		if slug == "" {
			continue
		}
		if existing := bySlug[slug]; existing != nil {
			existing.MDTops = dt.DeckBreakdown.Total
			existing.MDPower = math.Round(dt.TournamentPower*10) / 10
			existing.AvgMainMD = dt.DeckBreakdown.AvgMainSize
			existing.MDCards = mdCards
		} else {
			bySlug[slug] = &DeckTypeEntry{
				ID:        slug,
				Name:      dt.Name,
				MDTops:    dt.DeckBreakdown.Total,
				MDPower:   math.Round(dt.TournamentPower*10) / 10,
				AvgMainMD: dt.DeckBreakdown.AvgMainSize,
				MDCards:   mdCards,
			}
			order = append(order, slug)
		}
	}

	// 5b. Best-effort concurrent ingestion of YGOPRODeck Tournament Meta Decks (TCG & OCG),
	// MyCard Arena OCG ranked ladder analytics, and Road of the King OCG Metagame Weekly reports.
	isDefaultLive := cfg.YugiohMetaBase == "https://www.yugiohmeta.com"
	ygpBase := cfg.YGOPRODeckBase
	if ygpBase == "" && isDefaultLive {
		ygpBase = "https://ygoprodeck.com"
	}
	myCardBase := cfg.MyCardAnalyticsBase
	if myCardBase == "" && isDefaultLive {
		myCardBase = "https://sapi.moecube.com:444"
	}
	rotkBase := cfg.ROTKBase
	if rotkBase == "" && isDefaultLive {
		rotkBase = "https://roadoftheking.com"
	}

	var (
		ygpTCGDecks   int
		ygpOCGDecks   int
		metaStaples   *MetaStaples
		myCardArchs   []MyCardDeckStat
		myCardCards   int
		myCardMatched int
		rotkReports   []ROTKReportSummary
		rotkDecks     int
		rotkMatched   int
		sources       = []string{"yugiohmeta.com", "masterduelmeta.com"}
		warnings      []string
	)

	// Derive Master Duel format-wide Main/Extra staples directly from active Master Duel Meta breakdowns.
	if mdMain, mdExtra := aggregateMDMetaStaples(activeMD, mdResolved, byType); len(mdMain) > 0 || len(mdExtra) > 0 {
		if metaStaples == nil {
			metaStaples = &MetaStaples{}
		}
		metaStaples.MDMain = mdMain
		metaStaples.MDExtra = mdExtra
	}

	var (
		ygpTCGRes *ygpFetchResult
		ygpTCGErr error
		ygpOCGRes *ygpFetchResult
		ygpOCGErr error
		mcRes     *myCardAnalyticsData
		mcErr     error
		rotkReps  []ROTKReportSummary
		rotkErr   error
		extWG     sync.WaitGroup
	)

	if ygpBase != "" {
		ygpPages := cfg.YGOPRODeckPages
		if ygpPages <= 0 {
			ygpPages = 5
		}
		extWG.Add(2)
		go func() {
			defer extWG.Done()
			ygpTCGRes, ygpTCGErr = fetchYGOPRODeckTournaments(
				ctx, client, ygpBase, "Tournament Meta Decks", ygpPages, cfg.MinPlayRate, byID,
			)
		}()
		go func() {
			defer extWG.Done()
			ygpOCGRes, ygpOCGErr = fetchYGOPRODeckTournaments(
				ctx, client, ygpBase, "Tournament Meta Decks OCG", ygpPages, cfg.MinPlayRate, byID,
			)
		}()
	}
	if myCardBase != "" {
		extWG.Add(1)
		go func() {
			defer extWG.Done()
			mcRes, mcErr = fetchMyCardAnalytics(ctx, client, myCardBase, byID)
		}()
	}
	if rotkBase != "" || len(cfg.ROTKReportURLs) > 0 {
		extWG.Add(1)
		go func() {
			defer extWG.Done()
			rotkReps, rotkErr = fetchROTKReports(ctx, client, rotkBase, cfg.ROTKReportURLs, cfg.ROTKMaxReports)
		}()
	}
	extWG.Wait()

	// Merge external sources in deterministic order: YGOPRODeck TCG -> YGOPRODeck OCG -> MyCard -> ROTK.
	if ygpBase != "" {
		if ygpTCGErr != nil {
			warnings = append(warnings, fmt.Sprintf("ygoprodeck TCG: %v", ygpTCGErr))
		} else if ygpTCGRes != nil && ygpTCGRes.TotalDecks > 0 {
			mergeYGOPRODeckIntoCatalog(bySlug, &order, ygpTCGRes.Aggs, false, cfg.MinPlayRate)
			ygpTCGDecks = ygpTCGRes.TotalDecks
			if metaStaples == nil {
				metaStaples = &MetaStaples{}
			}
			metaStaples.TCGMain = ygpTCGRes.StapleMain
			metaStaples.TCGExtra = ygpTCGRes.StapleExtra
			metaStaples.TCGSide = ygpTCGRes.StapleSide
		}
		if ygpOCGErr != nil {
			warnings = append(warnings, fmt.Sprintf("ygoprodeck OCG: %v", ygpOCGErr))
		} else if ygpOCGRes != nil && ygpOCGRes.TotalDecks > 0 {
			mergeYGOPRODeckIntoCatalog(bySlug, &order, ygpOCGRes.Aggs, true, cfg.MinPlayRate)
			ygpOCGDecks = ygpOCGRes.TotalDecks
			if metaStaples == nil {
				metaStaples = &MetaStaples{}
			}
			if len(metaStaples.OCGMain) == 0 {
				metaStaples.OCGMain = ygpOCGRes.StapleMain
			}
			if len(metaStaples.OCGExtra) == 0 {
				metaStaples.OCGExtra = ygpOCGRes.StapleExtra
			}
			if len(metaStaples.OCGSide) == 0 {
				metaStaples.OCGSide = ygpOCGRes.StapleSide
			}
		}
		if ygpTCGDecks > 0 || ygpOCGDecks > 0 {
			sources = append(sources, "ygoprodeck.com")
		}
	}

	if myCardBase != "" {
		if mcErr != nil {
			warnings = append(warnings, fmt.Sprintf("mycard.world: %v", mcErr))
		} else if mcRes != nil {
			if metaStaples == nil {
				metaStaples = &MetaStaples{}
			}
			if len(mcRes.OCGMain) > 0 {
				metaStaples.OCGMain = mcRes.OCGMain
			}
			if len(mcRes.OCGExtra) > 0 {
				metaStaples.OCGExtra = mcRes.OCGExtra
			}
			if len(mcRes.OCGSide) > 0 {
				metaStaples.OCGSide = mcRes.OCGSide
			}
			myCardArchs = mcRes.Archetypes
			myCardCards = mcRes.CardCount
			myCardMatched = mergeMyCardIntoCatalog(bySlug, myCardArchs)
			sources = append(sources, "mycard.world")
		}
	}

	if rotkBase != "" || len(cfg.ROTKReportURLs) > 0 {
		if rotkErr != nil {
			warnings = append(warnings, fmt.Sprintf("roadoftheking.com: %v", rotkErr))
		} else if len(rotkReps) > 0 {
			rotkReports = rotkReps
			rotkMatched, rotkDecks = mergeROTKIntoCatalog(bySlug, &order, rotkReps)
			sources = append(sources, "roadoftheking.com")
		}
	}

	catOut := struct {
		GeneratedAt      string              `json:"generated_at"`
		Source           string              `json:"source"`
		DeckTypes        []DeckTypeEntry     `json:"deck_types"`
		MetaStaples      *MetaStaples        `json:"meta_staples,omitempty"`
		MyCardArchetypes []MyCardDeckStat    `json:"mycard_archetypes,omitempty"`
		ROTKReports      []ROTKReportSummary `json:"rotk_reports,omitempty"`
	}{
		GeneratedAt:      today.Format("2006-01-02"),
		Source:           strings.Join(sources, ", "),
		DeckTypes:        make([]DeckTypeEntry, 0, len(order)),
		MetaStaples:      metaStaples,
		MyCardArchetypes: myCardArchs,
		ROTKReports:      rotkReports,
	}
	for _, slug := range order {
		catOut.DeckTypes = append(catOut.DeckTypes, *bySlug[slug])
	}
	// Deterministic final ordering by total competitive volume, then MD power, then slug ID.
	sort.SliceStable(catOut.DeckTypes, func(i, j int) bool {
		ti := catOut.DeckTypes[i].TCGTops + catOut.DeckTypes[i].OCGTops + catOut.DeckTypes[i].MDTops
		tj := catOut.DeckTypes[j].TCGTops + catOut.DeckTypes[j].OCGTops + catOut.DeckTypes[j].MDTops
		if ti != tj {
			return ti > tj
		}
		if catOut.DeckTypes[i].MDPower != catOut.DeckTypes[j].MDPower {
			return catOut.DeckTypes[i].MDPower > catOut.DeckTypes[j].MDPower
		}
		return catOut.DeckTypes[i].ID < catOut.DeckTypes[j].ID
	})
	catBytes, err := json.Marshal(catOut)
	if err != nil {
		return UpdateMetaResult{}, err
	}
	if err := writeFileAtomic(cfg.DeckTypesPath, catBytes); err != nil {
		return UpdateMetaResult{}, err
	}
	if cfg.ExtraAssetRoot != "" {
		if err := writeFileAtomic(filepath.Join(cfg.ExtraAssetRoot, "deck_types.json"), catBytes); err != nil {
			return UpdateMetaResult{}, fmt.Errorf("update-meta: write mirrored deck-type catalog: %w", err)
		}
	}

	// 6. Optionally refresh offline Japanese SQLite card DB + EN/JA setcode strings.conf
	// concurrently when running against live defaults (or explicit overrides). Best-effort so
	// banlist/meta updates still succeed even if the mirror is unreachable.
	dataDir := filepath.Dir(cfg.DeckTypesPath)
	jaCDBURL := cfg.JACDBURL
	if jaCDBURL == "" && isDefaultLive {
		jaCDBURL = "https://raw.githubusercontent.com/mycard/ygopro-database/master/locales/ja-JP/cards.cdb"
	}
	strENURL := cfg.StringsENURL
	if strENURL == "" && isDefaultLive {
		strENURL = "https://raw.githubusercontent.com/mycard/ygopro-database/master/locales/en-US/strings.conf"
	}
	strJAURL := cfg.StringsJAURL
	if strJAURL == "" && isDefaultLive {
		strJAURL = "https://raw.githubusercontent.com/mycard/ygopro-database/master/locales/ja-JP/strings.conf"
	}

	var optWG sync.WaitGroup
	if jaCDBURL != "" {
		optWG.Add(1)
		go func() {
			defer optWG.Done()
			jaOut := cfg.JACDBPath
			if jaOut == "" {
				jaOut = filepath.Join(dataDir, "cards_ja.cdb")
			}
			if rawJA, jerr := fetchURL(ctx, client, jaCDBURL); jerr == nil && len(rawJA) > 1024 {
				_ = writeFileAtomic(jaOut, rawJA)
			}
		}()
	}
	if strENURL != "" {
		optWG.Add(1)
		go func() {
			defer optWG.Done()
			if rawEN, serr := fetchURL(ctx, client, strENURL); serr == nil && len(rawEN) > 256 {
				_ = writeFileAtomic(filepath.Join(dataDir, "strings_en.conf"), rawEN)
				if cfg.ExtraAssetRoot != "" {
					_ = writeFileAtomic(filepath.Join(cfg.ExtraAssetRoot, "strings_en.conf"), rawEN)
				}
			}
		}()
	}
	if strJAURL != "" {
		optWG.Add(1)
		go func() {
			defer optWG.Done()
			if rawSJ, serr := fetchURL(ctx, client, strJAURL); serr == nil && len(rawSJ) > 256 {
				_ = writeFileAtomic(filepath.Join(dataDir, "strings_ja.conf"), rawSJ)
				if cfg.ExtraAssetRoot != "" {
					_ = writeFileAtomic(filepath.Join(cfg.ExtraAssetRoot, "strings_ja.conf"), rawSJ)
				}
			}
		}()
	}
	optWG.Wait()

	return UpdateMetaResult{
		UpdatedAt:          today.Format("2006-01-02"),
		TCGBanlist:         tcgName,
		OCGBanlist:         ocgName,
		MDBanlist:          mdTag,
		MDForbidden:        len(mdForb),
		MDLimited:          len(mdLim1),
		MDSemiLimited:      len(mdLim2),
		MDReleased:         len(mdReleasedList),
		DeckTypesCount:     len(catOut.DeckTypes),
		YGOPRODeckTCGDecks: ygpTCGDecks,
		YGOPRODeckOCGDecks: ygpOCGDecks,
		MyCardCards:        myCardCards,
		MyCardArchetypes:   len(myCardArchs),
		MyCardMatched:      myCardMatched,
		ROTKReports:        len(rotkReports),
		ROTKDecks:          rotkDecks,
		ROTKMatched:        rotkMatched,
		Sources:            sources,
		Warnings:           warnings,
		Elapsed:            time.Since(start).Round(time.Millisecond).String(),
	}, nil
}

func loadCardVerificationMaps(cdbPath string, lookup *search.CardLookup) (map[uint32]string, map[string]uint32, map[uint32]uint32, error) {
	if lookup != nil && len(lookup.Cards) > 0 {
		byID := make(map[uint32]string, len(lookup.Cards))
		byName := make(map[string]uint32, len(lookup.Cards))
		byType := make(map[uint32]uint32, len(lookup.Cards))
		for id, cd := range lookup.Cards {
			if cd.OT == 0 || cd.OT > 3 {
				continue
			}
			byID[id] = cd.Name
			byType[id] = cd.Type
			low := strings.ToLower(strings.TrimSpace(cd.Name))
			if _, ok := byName[low]; !ok {
				byName[low] = id
			}
		}
		return byID, byName, byType, nil
	}
	if cdbPath == "" {
		cdbPath = "./data/cards.cdb"
	}
	db, err := sql.Open("sqlite", cdbPath+"?_pragma=query_only(ON)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, nil, nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT d.id, d.type, t.name FROM datas d JOIN texts t ON d.id = t.id WHERE d.ot <= 3 AND d.ot > 0`)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()

	byID := make(map[uint32]string, 15000)
	byName := make(map[string]uint32, 15000)
	byType := make(map[uint32]uint32, 15000)
	for rows.Next() {
		var id uint32
		var typ uint32
		var name string
		if err := rows.Scan(&id, &typ, &name); err != nil {
			return nil, nil, nil, err
		}
		byID[id] = name
		byType[id] = typ
		low := strings.ToLower(strings.TrimSpace(name))
		if _, ok := byName[low]; !ok {
			byName[low] = id
		}
	}
	return byID, byName, byType, rows.Err()
}

const maxFetchURLBytes = 128 << 20 // 128 MiB cap for external HTTP responses

func isRetryableStatus(code int) bool {
	return code == http.StatusTooManyRequests || (code >= 500 && code <= 599)
}

func parseRetryAfter(header string, fallback time.Duration) time.Duration {
	if s := strings.TrimSpace(header); s != "" {
		if secs, err := strconv.Atoi(s); err == nil && secs > 0 {
			d := time.Duration(secs) * time.Second
			if d > 5*time.Second {
				d = 5 * time.Second
			}
			return d
		}
	}
	return fallback
}

func fetchURL(ctx context.Context, client *http.Client, rawURL string) ([]byte, error) {
	const maxAttempts = 3
	var lastErr error
	backoff := 300 * time.Millisecond

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "edopbot-meta-updater/1.0")
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil || attempt == maxAttempts {
				return nil, lastErr
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoff):
				backoff *= 3
			}
			continue
		}

		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxFetchURLBytes+1))
		resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("HTTP %d for %s", resp.StatusCode, rawURL)
			if !isRetryableStatus(resp.StatusCode) || attempt == maxAttempts {
				return nil, lastErr
			}
			wait := parseRetryAfter(resp.Header.Get("Retry-After"), backoff)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
				backoff *= 3
			}
			continue
		}
		if readErr != nil {
			lastErr = readErr
			if ctx.Err() != nil || attempt == maxAttempts {
				return nil, lastErr
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoff):
				backoff *= 3
			}
			continue
		}
		if len(data) > maxFetchURLBytes {
			return nil, fmt.Errorf("response from %s exceeded %d bytes", rawURL, maxFetchURLBytes)
		}
		return data, nil
	}
	return nil, lastErr
}

func writeFileAtomic(dst string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		// On Windows, Rename over existing file can occasionally fail if briefly held; fall back to direct write.
		_ = os.Remove(tmp)
		return os.WriteFile(dst, data, 0o644)
	}
	return nil
}

func parseFirstListHeader(raw []byte, fallback string) string {
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "!") {
			return strings.TrimSpace(line[1:])
		}
	}
	return fallback
}

func resolveUpdCardCode(c updCardMeta, byID map[uint32]string, byName map[string]uint32) uint32 {
	rawKID := strings.Trim(strings.TrimSpace(string(c.KonamiID)), `"`)
	if rawKID != "" && rawKID != "null" {
		if parsed, err := strconv.ParseUint(rawKID, 10, 32); err == nil {
			if _, ok := byID[uint32(parsed)]; ok {
				return uint32(parsed)
			}
		}
	}
	if c.Name != "" {
		if mapped, ok := byName[strings.ToLower(strings.TrimSpace(c.Name))]; ok {
			return mapped
		}
	}
	return 0
}

func convertUpdEntries(entries []updCardEntry, resolved map[string]uint32, minRate float64, maxItems int) []CardWeight {
	seen := make(map[uint32]bool)
	out := make([]CardWeight, 0, maxItems)
	for _, e := range entries {
		if e.TotalPer < minRate {
			continue
		}
		code, ok := resolved[e.Card]
		if !ok || seen[code] {
			continue
		}
		copies := e.At
		if copies <= 0 {
			copies = int(math.Round(e.AvgAt))
		}
		if copies < 1 {
			copies = 1
		}
		if copies > 3 {
			copies = 3
		}
		seen[code] = true
		out = append(out, CardWeight{
			Code:   code,
			Copies: copies,
			Rate:   math.Round(e.TotalPer*10) / 10,
		})
		if len(out) >= maxItems {
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Rate != out[j].Rate {
			return out[i].Rate > out[j].Rate
		}
		if out[i].Copies != out[j].Copies {
			return out[i].Copies > out[j].Copies
		}
		return out[i].Code < out[j].Code
	})
	return out
}

package deckbuilder

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"edopbot/internal/carddb"
	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

// AutoBuildConfig controls offline auto-deck construction.
type AutoBuildConfig struct {
	DeckType        string   // Catalog ID/name (e.g. "Elfnote", "Sky Striker") or any custom archetype keyword
	Format          string   // "tcg", "ocg", or "none"
	Banlist         *Banlist // Optional explicit banlist (overrides Format lookup if non-nil)
	TargetMainSize  int      // 0 = use deck-type meta average (default 40); otherwise clamped to [40..60]
	TargetExtraSize int      // default 15 (clamped to [0..15])
	TargetSideSize  int      // default 15 (clamped to [0..15])
	Optimize        bool     // Run banlist-aware GA ratio optimization after assembly
	Generations     int      // GA generations when Optimize is true (default 30)
	SimHands        int      // Optional headless Turn-1 simulation hands (0 to skip)
	OppHandTrapRate float64  // Optional opponent hand-trap disruption rate (0.0..1.0)
	Seed            uint64   // Deterministic seed
}

// AutoBuildResult contains the constructed banlist-legal deck and full diagnostics.
type AutoBuildResult struct {
	Deck               *Deck          `json:"deck"`
	YDK                string         `json:"ydk"`
	DeckTypeName       string         `json:"deck_type_name"`
	SourceMode         string         `json:"source_mode"` // "meta_catalog" or "dynamic_archetype"
	Banlist            BanlistSummary `json:"banlist"`
	Report             DeckReport     `json:"report"`
	Sim                *Turn1Report   `json:"sim,omitempty"`
	OptResult          *OptResult     `json:"opt_result,omitempty"`
	ValidationIssues   []string       `json:"validation_issues"`
	BanlistAdjustments []string       `json:"banlist_adjustments,omitempty"`
}

func isExtraCard(cd *carddb.CardRecord) bool {
	if cd == nil {
		return false
	}
	return (cd.Type & (protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink)) != 0
}

// formatMainStaples returns verified Konami passcodes for universal format staples.
// Every candidate is still gated by bl.MaxCopies(cd) at runtime.
func formatMainStaples(bl *Banlist) []uint32 {
	if bl != nil && (bl.Format == FormatOCG || bl.Format == FormatMD) {
		return []uint32{
			23434538, // Maxx "C"
			14558127, // Ash Blossom & Joyous Spring
			42141493, // Mulcharmy Fuwalos
			10045474, // Infinite Impermanence
			97268402, // Effect Veiler
			65681983, // Crossout Designator
			24224830, // Called by the Grave
			94145021, // Droll & Lock Bird
			27204311, // Nibiru, the Primal Being
			40366667, // Dominus Impulse
			24299458, // Forbidden Droplet
			25311006, // Triple Tactics Talent
			59438930, // Ghost Ogre & Snow Rabbit
			73642296, // Ghost Belle & Haunted Mansion
			84192580, // Mulcharmy Purulia
			18144506, // Harpie's Feather Duster
			14532163, // Lightning Storm
			8267140,  // Cosmic Cyclone
			48130397, // Super Polymerization
		}
	}
	// TCG & Unlimited staple priority
	return []uint32{
		14558127, // Ash Blossom & Joyous Spring
		42141493, // Mulcharmy Fuwalos
		10045474, // Infinite Impermanence
		94145021, // Droll & Lock Bird
		97268402, // Effect Veiler
		27204311, // Nibiru, the Primal Being
		84192580, // Mulcharmy Purulia
		40366667, // Dominus Impulse
		24299458, // Forbidden Droplet
		25311006, // Triple Tactics Talent
		59438930, // Ghost Ogre & Snow Rabbit
		73642296, // Ghost Belle & Haunted Mansion
		97045737, // Dominus Purge
		18144506, // Harpie's Feather Duster
		14532163, // Lightning Storm
		8267140,  // Cosmic Cyclone
		48130397, // Super Polymerization
		41420027, // Solemn Judgment
	}
}

func formatExtraStaples(bl *Banlist) []uint32 {
	return []uint32{
		29301450, // S:P Little Knight
		65741786, // I:P Masquerena
		93039339, // Super Starslayer TY-PHON - Sky Crisis
		2857636,  // Knightmare Phoenix
		38342335, // Knightmare Unicorn
		86066372, // Accesscode Talker
		98127546, // Underworld Goddess of the Closed World
		90448279, // Divine Arsenal AA-ZEUS - Sky Thunder
		8264361,  // Dharc the Dark Charmer, Gloomy
		48815792, // Hiita the Fire Charmer, Ablaze
		22850702, // Chaos Angel
	}
}

func formatSideStaples(bl *Banlist) []uint32 {
	return []uint32{
		34267821, // Artifact Lancea
		94145021, // Droll & Lock Bird
		27204311, // Nibiru, the Primal Being
		18144506, // Harpie's Feather Duster
		14532163, // Lightning Storm
		8267140,  // Cosmic Cyclone
		15693423, // Evenly Matched
		54693926, // Dark Ruler No More
		24299458, // Forbidden Droplet
		41420027, // Solemn Judgment
		48130397, // Super Polymerization
		73642296, // Ghost Belle & Haunted Mansion
		59438930, // Ghost Ogre & Snow Rabbit
		84192580, // Mulcharmy Purulia
	}
}

// AutoBuildDeck constructs a complete, banlist-legal deck 100% offline for the selected
// deck-type and TCG/OCG/Unlimited banlist, using the Yu-Gi-Oh Meta catalog when available
// and falling back to card_index.db setcode/synergy-graph mining for any custom archetype.
func AutoBuildDeck(
	ctx context.Context,
	lookup *search.CardLookup,
	catalog *DeckTypeCatalog,
	banlists *BanlistCatalog,
	pool *ocgcore.WorkerPool,
	cfg AutoBuildConfig,
) (AutoBuildResult, error) {
	if lookup == nil {
		return AutoBuildResult{}, fmt.Errorf("autobuild: CardLookup is required")
	}

	bl := cfg.Banlist
	if bl == nil {
		if banlists != nil {
			bl = banlists.Get(cfg.Format)
		} else {
			bl = UnlimitedBanlist()
		}
	}
	if cfg.TargetExtraSize <= 0 || cfg.TargetExtraSize > 15 {
		cfg.TargetExtraSize = 15
	}
	if bl.Format == FormatMD {
		// Master Duel is Best-of-1 with no Side Deck.
		cfg.TargetSideSize = 0
	} else if cfg.TargetSideSize < 0 || cfg.TargetSideSize > 15 {
		cfg.TargetSideSize = 15
	}
	if cfg.Seed == 0 {
		cfg.Seed = 42
	}

	query := strings.TrimSpace(cfg.DeckType)
	var dt *DeckTypeEntry
	if catalog != nil && query != "" {
		dt = catalog.Find(query)
	}
	// If no deck type specified, default to the #1 deck type for the selected format.
	if dt == nil && query == "" && catalog != nil {
		sums := catalog.Summaries(bl.Format)
		if len(sums) > 0 {
			dt = catalog.Find(sums[0].ID)
		}
	}

	targetMain := cfg.TargetMainSize
	if targetMain == 0 {
		if dt != nil {
			if bl.Format == FormatMD && dt.AvgMainMD >= 40 && dt.AvgMainMD <= 60 {
				targetMain = dt.AvgMainMD
			} else if bl.Format == FormatOCG && dt.AvgMainOCG >= 40 && dt.AvgMainOCG <= 60 {
				targetMain = dt.AvgMainOCG
			} else if dt.AvgMainTCG >= 40 && dt.AvgMainTCG <= 60 {
				targetMain = dt.AvgMainTCG
			}
		}
		if targetMain < 40 || targetMain > 60 {
			targetMain = 40
		}
	} else {
		if targetMain < 40 {
			targetMain = 40
		}
		if targetMain > 60 {
			targetMain = 60
		}
	}

	var deck *Deck
	var adjustments []string
	sourceMode := "meta_catalog"
	deckTypeName := query

	if dt != nil {
		deckTypeName = dt.Name
		deck, adjustments = buildFromCatalogEntry(dt, bl, lookup, targetMain, cfg.TargetExtraSize, cfg.TargetSideSize)
	} else {
		sourceMode = "dynamic_archetype"
		if deckTypeName == "" {
			deckTypeName = "Custom Midrange"
		}
		var err error
		deck, adjustments, err = buildFromDynamicArchetype(deckTypeName, bl, lookup, targetMain, cfg.TargetExtraSize, cfg.TargetSideSize)
		if err != nil {
			return AutoBuildResult{}, err
		}
	}

	// Optional banlist-aware GA + hill-climbing ratio optimization (with synergy swaps & two-stage Turn-1 sim)
	var optRes *OptResult
	if cfg.Optimize {
		gens := cfg.Generations
		if gens < 5 {
			gens = 30
		}
		res, err := OptimizeRatios(ctx, deck, pool, lookup, OptConfig{
			TargetMainSize:    targetMain,
			Generations:       gens,
			SimHands:          cfg.SimHands,
			OppHandTrapRate:   cfg.OppHandTrapRate,
			AllowSynergySwaps: true,
			Seed:              cfg.Seed,
			Banlist:           bl,
		})
		if err != nil {
			return AutoBuildResult{}, err
		}
		deck = res.AfterDeck
		optRes = &res
	}

	sortDeckSections(deck, lookup)

	issues := ValidateWithBanlist(deck, lookup, bl)
	rep := AnalyzeDeck(deck, lookup)

	var simRep *Turn1Report
	if optRes != nil && optRes.AfterSim != nil {
		// Reuse OptimizeRatios's Turn-1 simulation instead of running SimulateTurn1 twice.
		simRep = optRes.AfterSim
	} else if cfg.SimHands > 0 && pool != nil {
		s, err := SimulateTurn1(ctx, deck, pool, lookup, Turn1Config{
			Hands:           cfg.SimHands,
			Seed:            cfg.Seed,
			OppHandTrapRate: cfg.OppHandTrapRate,
		})
		if err != nil {
			return AutoBuildResult{}, err
		}
		simRep = &s
	}

	return AutoBuildResult{
		Deck:               deck,
		YDK:                FormatYDK(deck),
		DeckTypeName:       deckTypeName,
		SourceMode:         sourceMode,
		Banlist:            bl.Summary(),
		Report:             rep,
		Sim:                simRep,
		OptResult:          optRes,
		ValidationIssues:   issues,
		BanlistAdjustments: adjustments,
	}, nil
}

func buildFromCatalogEntry(
	dt *DeckTypeEntry,
	bl *Banlist,
	lookup *search.CardLookup,
	targetMain, targetExtra, targetSide int,
) (*Deck, []string) {
	// Pick primary format breakdown, falling back to alternate formats if exclusive.
	var primaryCards, fallbackCards, fallbackCards2 []CardWeight
	var primarySide, fallbackSide []CardWeight

	switch bl.Format {
	case FormatMD:
		primaryCards, fallbackCards, fallbackCards2 = dt.MDCards, dt.OCGCards, dt.TCGCards
	case FormatOCG:
		primaryCards, fallbackCards, fallbackCards2 = dt.OCGCards, dt.TCGCards, dt.MDCards
		primarySide, fallbackSide = dt.OCGSide, dt.TCGSide
	default:
		primaryCards, fallbackCards, fallbackCards2 = dt.TCGCards, dt.OCGCards, dt.MDCards
		primarySide, fallbackSide = dt.TCGSide, dt.OCGSide
	}

	var adjustments []string
	if len(primaryCards) == 0 {
		if len(fallbackCards) > 0 {
			primaryCards = fallbackCards
		} else if len(fallbackCards2) > 0 {
			primaryCards = fallbackCards2
		}
		if len(primaryCards) > 0 {
			adjustments = append(adjustments, fmt.Sprintf("%s has no %s tournament data; adapted from alternate format list and enforced %s rules",
				dt.Name, strings.ToUpper(bl.Format), bl.Name))
		}
	}
	if len(primarySide) == 0 && len(fallbackSide) > 0 {
		primarySide = fallbackSide
	}

	deck := &Deck{
		Name:  fmt.Sprintf("%s_%s", slugifyDeckType(dt.Name), bl.Format),
		Main:  make([]uint32, 0, targetMain),
		Extra: make([]uint32, 0, targetExtra),
		Side:  make([]uint32, 0, targetSide),
	}
	used := make(map[uint32]int)
	aliasCap := make(map[uint32]int)

	addCard := func(dst *[]uint32, limitLen int, code uint32, want int, logAdjust bool) int {
		if len(*dst) >= limitLen || want <= 0 {
			return 0
		}
		cd := lookup.Get(code)
		if cd == nil {
			return 0
		}
		maxLim := bl.MaxCopies(cd)
		key := cardAliasKey(cd)
		if maxLim == 0 {
			if logAdjust {
				reason := "Forbidden"
				if !bl.IsFormatLegal(cd) {
					if bl.Format == FormatMD {
						reason = "not released in Master Duel"
					} else {
						reason = fmt.Sprintf("not released in %s", strings.ToUpper(bl.Format))
					}
				}
				adjustments = append(adjustments, fmt.Sprintf("Skipped %s (%s on %s)", cd.Name, reason, bl.Name))
			}
			return 0
		}
		effCap := maxLim
		if prevCap, ok := aliasCap[key]; ok && prevCap < effCap {
			effCap = prevCap
		}
		remAllowed := effCap - used[key]
		if remAllowed <= 0 {
			return 0
		}
		if want > remAllowed {
			if logAdjust && used[key] == 0 {
				adjustments = append(adjustments, fmt.Sprintf("Capped %s from %d to %d (%s)", cd.Name, want, remAllowed, bl.Name))
			}
			want = remAllowed
		}
		room := limitLen - len(*dst)
		if want > room {
			want = room
		}
		if want > 0 {
			aliasCap[key] = effCap
		}
		for k := 0; k < want; k++ {
			*dst = append(*dst, code)
			used[key]++
		}
		return want
	}

	// Split catalog cards into Main vs Extra preserving play-rate ordering
	var mainCands, extraCands []CardWeight
	for _, cw := range primaryCards {
		cd := lookup.Get(cw.Code)
		if cd == nil {
			continue
		}
		if isExtraCard(cd) {
			extraCands = append(extraCands, cw)
		} else {
			mainCands = append(mainCands, cw)
		}
	}

	// 1. Assemble Main Deck from meta breakdown
	for _, cw := range mainCands {
		if len(deck.Main) >= targetMain {
			break
		}
		addCard(&deck.Main, targetMain, cw.Code, cw.Copies, true)
	}

	// 2. If bans/format exclusions left Main short of targetMain, expand via card_index.db synergy neighbors
	if len(deck.Main) < targetMain {
		synergyMain, _ := mineSynergyCandidates(deck.Main, lookup, bl)
		for _, code := range synergyMain {
			if len(deck.Main) >= targetMain {
				break
			}
			addCard(&deck.Main, targetMain, code, 2, false)
		}
	}
	// 3. Top up remaining Main slots with format-legal universal staples
	if len(deck.Main) < targetMain {
		for _, code := range formatMainStaples(bl) {
			if len(deck.Main) >= targetMain {
				break
			}
			addCard(&deck.Main, targetMain, code, 3, false)
		}
	}

	// 4. Assemble Extra Deck from meta breakdown
	for _, cw := range extraCands {
		if len(deck.Extra) >= targetExtra {
			break
		}
		addCard(&deck.Extra, targetExtra, cw.Code, cw.Copies, true)
	}
	// Top up Extra Deck with synergy Extra cards then format-legal generic Extra staples
	if len(deck.Extra) < targetExtra {
		_, synergyExtra := mineSynergyCandidates(deck.Main, lookup, bl)
		for _, code := range synergyExtra {
			if len(deck.Extra) >= targetExtra {
				break
			}
			addCard(&deck.Extra, targetExtra, code, 1, false)
		}
	}
	if len(deck.Extra) < targetExtra {
		ac := buildMainDeckAuditContext(deck.Main, lookup)
		for _, code := range formatExtraStaples(bl) {
			if len(deck.Extra) >= targetExtra {
				break
			}
			cd := lookup.Get(code)
			if cd == nil {
				continue
			}
			if ok, _ := canSummonExtraCard(cd, &ac, deck.Extra, lookup); !ok {
				continue
			}
			if ac.lockExtraCount >= 3 && !ac.sharesArchetypeOrSynergy(cd, lookup) {
				continue
			}
			addCard(&deck.Extra, targetExtra, code, 1, false)
		}
	}

	// 5. Assemble Side Deck from meta side breakdown + format-legal side staples
	if targetSide > 0 {
		for _, cw := range primarySide {
			if len(deck.Side) >= targetSide {
				break
			}
			addCard(&deck.Side, targetSide, cw.Code, cw.Copies, false)
		}
		for _, code := range formatSideStaples(bl) {
			if len(deck.Side) >= targetSide {
				break
			}
			addCard(&deck.Side, targetSide, code, 3, false)
		}
	}

	return deck, adjustments
}

func buildFromDynamicArchetype(
	query string,
	bl *Banlist,
	lookup *search.CardLookup,
	targetMain, targetExtra, targetSide int,
) (*Deck, []string, error) {
	qLow := strings.ToLower(strings.TrimSpace(query))
	tokens := strings.Fields(qLow)
	if len(tokens) == 0 {
		return nil, nil, fmt.Errorf("autobuild: empty deck type")
	}

	// 1. Find direct name matches in cards.cdb and discover dominant archetype setcodes.
	setcodeFreq := make(map[uint16]int)
	matchedSet := make(map[uint32]bool)
	for code, cd := range lookup.Cards {
		if bl.MaxCopies(cd) == 0 {
			continue
		}
		nameLow := strings.ToLower(cd.Name)
		allMatch := true
		for _, tok := range tokens {
			if !strings.Contains(nameLow, tok) {
				allMatch = false
				break
			}
		}
		if allMatch {
			matchedSet[code] = true
			for _, sc := range cd.Setcodes {
				if sc != 0 {
					setcodeFreq[sc&0x0fff]++
				}
			}
		}
	}

	// Identify top 2 setcodes associated with this query (if >= 3 matching cards share one).
	type scPair struct {
		sc   uint16
		freq int
	}
	var scList []scPair
	for sc, f := range setcodeFreq {
		if f >= 3 {
			scList = append(scList, scPair{sc, f})
		}
	}
	sort.Slice(scList, func(i, j int) bool { return scList[i].freq > scList[j].freq })
	dominantSC := make(map[uint16]bool)
	for i := 0; i < len(scList) && i < 2; i++ {
		dominantSC[scList[i].sc] = true
	}

	// Expand candidate pool with all legal cards sharing a dominant setcode.
	if len(dominantSC) > 0 {
		for code, cd := range lookup.Cards {
			if bl.MaxCopies(cd) == 0 {
				continue
			}
			for _, sc := range cd.Setcodes {
				if sc != 0 && dominantSC[sc&0x0fff] {
					matchedSet[code] = true
					break
				}
			}
		}
	}

	// Expand 1 hop via direct_name / archetype_series synergy edges.
	directNamed := make(map[uint32]bool)
	for src := range matchedSet {
		for dst, w := range lookup.SynergyAdj[src] {
			if w >= 0.99 {
				directNamed[dst] = true
			}
			if cd := lookup.Get(dst); cd != nil && bl.MaxCopies(cd) > 0 && w >= 0.6 {
				matchedSet[dst] = true
			}
		}
	}

	type scoredCard struct {
		code  uint32
		score float64
		want  int
	}
	var mainPool, extraPool []scoredCard
	for code := range matchedSet {
		cd := lookup.Get(code)
		if cd == nil || bl.MaxCopies(cd) == 0 {
			continue
		}
		// Skip alt-art duplicates when base card is already in pool
		if cd.Alias != 0 && matchedSet[cd.Alias] {
			continue
		}
		// Skip vanilla Normal Monsters unless explicitly referenced by a direct_name edge
		if (cd.Type&protocol.TypeNormal) != 0 && !directNamed[code] {
			continue
		}
		synCount := 0.0
		for dst, w := range lookup.SynergyAdj[code] {
			if matchedSet[dst] {
				synCount += w
			}
		}
		if synCount > 8.0 {
			synCount = 8.0
		}

		if isExtraCard(cd) {
			sc := cd.Scores[carddb.IdxOmniNegate]*4.0 +
				cd.Scores[carddb.IdxNegate]*3.0 +
				cd.Scores[carddb.IdxQuickDisruption]*2.8 +
				cd.Scores[carddb.IdxBossPayoff]*2.4 +
				cd.Scores[carddb.IdxStarter]*2.5 +
				cd.Scores[carddb.IdxExtender]*2.0 +
				synCount*0.5 + float64(cd.ATK)/2500.0
			want := 1
			if cd.Scores[carddb.IdxStarter] >= 0.5 || cd.Scores[carddb.IdxBossPayoff] >= 0.6 {
				want = 2
			}
			extraPool = append(extraPool, scoredCard{code: code, score: sc, want: want})
		} else {
			sc := cd.Scores[carddb.IdxStarter]*3.6 +
				cd.Scores[carddb.IdxExtender]*2.6 +
				cd.Scores[carddb.IdxOmniNegate]*2.5 +
				cd.Scores[carddb.IdxNegate]*2.2 +
				cd.Scores[carddb.IdxQuickDisruption]*2.0 +
				cd.Scores[carddb.IdxDrawPower]*1.8 +
				cd.Scores[carddb.IdxGYResource]*1.4 +
				cd.Scores[carddb.IdxFloodgate]*1.4 +
				cd.Scores[carddb.IdxBoardBreaker]*1.2 +
				synCount*0.55
			if directNamed[code] {
				sc += 2.2
			}
			want := 1
			if cd.Scores[carddb.IdxStarter] >= 0.5 || cd.Scores[carddb.IdxExtender] >= 0.55 {
				want = 3
			} else if sc >= 3.2 {
				want = 2
			}
			if (cd.Type&protocol.TypeMonster) != 0 && cd.Level >= 7 && cd.Scores[carddb.IdxExtender] < 0.4 && cd.Scores[carddb.IdxStarter] < 0.4 {
				// Avoid clogging hand with high-level bricks
				want = 1
			}
			mainPool = append(mainPool, scoredCard{code: code, score: sc, want: want})
		}
	}

	sort.Slice(mainPool, func(i, j int) bool {
		if mainPool[i].score != mainPool[j].score {
			return mainPool[i].score > mainPool[j].score
		}
		return mainPool[i].code < mainPool[j].code
	})
	sort.Slice(extraPool, func(i, j int) bool {
		if extraPool[i].score != extraPool[j].score {
			return extraPool[i].score > extraPool[j].score
		}
		return extraPool[i].code < extraPool[j].code
	})

	deck := &Deck{
		Name:  fmt.Sprintf("%s_%s", slugifyDeckType(query), bl.Format),
		Main:  make([]uint32, 0, targetMain),
		Extra: make([]uint32, 0, targetExtra),
		Side:  make([]uint32, 0, targetSide),
	}
	used := make(map[uint32]int)

	add := func(dst *[]uint32, limLen int, code uint32, want int) {
		if len(*dst) >= limLen || want <= 0 {
			return
		}
		cd := lookup.Get(code)
		if cd == nil {
			return
		}
		maxLim := bl.MaxCopies(cd)
		key := cardAliasKey(cd)
		rem := maxLim - used[key]
		if rem <= 0 {
			return
		}
		if want > rem {
			want = rem
		}
		if room := limLen - len(*dst); want > room {
			want = room
		}
		for k := 0; k < want; k++ {
			*dst = append(*dst, code)
			used[key]++
		}
	}

	// Reserve ~12 slots for format-legal Hand Traps / non-engine staples, ~28 for archetype engine.
	engineTarget := targetMain - 12
	if engineTarget < 24 {
		engineTarget = 24
	}
	for _, sc := range mainPool {
		if len(deck.Main) >= engineTarget {
			break
		}
		add(&deck.Main, engineTarget, sc.code, sc.want)
	}
	// Fill remaining Main Deck slots with format-legal staples (then more engine if needed).
	for _, code := range formatMainStaples(bl) {
		if len(deck.Main) >= targetMain {
			break
		}
		add(&deck.Main, targetMain, code, 3)
	}
	for _, sc := range mainPool {
		if len(deck.Main) >= targetMain {
			break
		}
		add(&deck.Main, targetMain, sc.code, 3)
	}

	// Extra Deck: archetype Extra monsters + generic format staples
	for _, sc := range extraPool {
		if len(deck.Extra) >= targetExtra {
			break
		}
		add(&deck.Extra, targetExtra, sc.code, sc.want)
	}
	ac := buildMainDeckAuditContext(deck.Main, lookup)
	for _, code := range formatExtraStaples(bl) {
		if len(deck.Extra) >= targetExtra {
			break
		}
		cd := lookup.Get(code)
		if cd == nil {
			continue
		}
		if ok, _ := canSummonExtraCard(cd, &ac, deck.Extra, lookup); !ok {
			continue
		}
		if ac.lockExtraCount >= 3 && !ac.sharesArchetypeOrSynergy(cd, lookup) {
			continue
		}
		add(&deck.Extra, targetExtra, code, 1)
	}

	// Side Deck: format-legal side staples
	for _, code := range formatSideStaples(bl) {
		if len(deck.Side) >= targetSide {
			break
		}
		add(&deck.Side, targetSide, code, 3)
	}

	var notes []string
	if len(mainPool) == 0 {
		notes = append(notes, fmt.Sprintf("No archetype cards matched %q in %s; built generic format-legal staple deck", query, bl.Name))
	} else {
		notes = append(notes, fmt.Sprintf("Dynamically mined %d Main / %d Extra legal cards for %q on %s",
			len(mainPool), len(extraPool), query, bl.Name))
	}
	return deck, notes, nil
}

// mineSynergyCandidates ranks 1-hop synergy neighbors of seedCards in card_index.db.
func mineSynergyCandidates(seedCards []uint32, lookup *search.CardLookup, bl *Banlist) (mainCands []uint32, extraCands []uint32) {
	inSeed := make(map[uint32]bool, len(seedCards))
	for _, c := range seedCards {
		inSeed[c] = true
	}
	scores := make(map[uint32]float64)
	for src := range inSeed {
		for dst, w := range lookup.SynergyAdj[src] {
			if inSeed[dst] {
				continue
			}
			cd := lookup.Get(dst)
			if cd == nil || bl.MaxCopies(cd) == 0 {
				continue
			}
			if (cd.Type&protocol.TypeNormal) != 0 && w < 0.99 {
				continue
			}
			scores[dst] += w
		}
	}
	type pair struct {
		code uint32
		sc   float64
	}
	var mList, eList []pair
	for code, w := range scores {
		cd := lookup.Get(code)
		val := w + cd.Scores[carddb.IdxStarter]*2.0 + cd.Scores[carddb.IdxExtender]*1.5 +
			cd.Scores[carddb.IdxOmniNegate]*2.0 + cd.Scores[carddb.IdxNegate]*1.5 + cd.Scores[carddb.IdxQuickDisruption]*1.4
		if isExtraCard(cd) {
			eList = append(eList, pair{code, val})
		} else {
			mList = append(mList, pair{code, val})
		}
	}
	sort.Slice(mList, func(i, j int) bool {
		if mList[i].sc != mList[j].sc {
			return mList[i].sc > mList[j].sc
		}
		return mList[i].code < mList[j].code
	})
	sort.Slice(eList, func(i, j int) bool {
		if eList[i].sc != eList[j].sc {
			return eList[i].sc > eList[j].sc
		}
		return eList[i].code < eList[j].code
	})
	for _, p := range mList {
		mainCands = append(mainCands, p.code)
	}
	for _, p := range eList {
		extraCands = append(extraCands, p.code)
	}
	return mainCands, extraCands
}

func sortDeckSections(d *Deck, lookup *search.CardLookup) {
	typeRank := func(code uint32) int {
		cd := lookup.Get(code)
		if cd == nil {
			return 9
		}
		switch {
		case (cd.Type & protocol.TypeMonster) != 0:
			return 0
		case (cd.Type & protocol.TypeSpell) != 0:
			return 1
		case (cd.Type & protocol.TypeTrap) != 0:
			return 2
		default:
			return 3
		}
	}
	sortSlice := func(s []uint32) {
		sort.SliceStable(s, func(i, j int) bool {
			ri, rj := typeRank(s[i]), typeRank(s[j])
			if ri != rj {
				return ri < rj
			}
			return s[i] < s[j]
		})
	}
	sortSlice(d.Main)
	sortSlice(d.Extra)
	sortSlice(d.Side)
}

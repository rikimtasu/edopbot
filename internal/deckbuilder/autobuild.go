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
	DeckType        string   // Catalog ID/name (e.g. "Elfnote", "Sky Striker"), "A + B" combo, or any custom archetype keyword
	Archetypes      []string // Optional 2+ archetypes/engines to combine (e.g. ["Blue-Eyes", "Primite"] or ["Sky Striker", "Fiendsmith"])
	SeedDeck        *Deck    // Optional manually added seed cards; when non-empty, builds a legal deck around these cards
	PreserveSeeds   bool     // When SeedDeck is set, keep manually added legal cards in the final deck (default true via AutoBuildFromSeedDeck)
	Format          string   // "tcg", "ocg", "md", or "none"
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

const (
	codeDominusImpulse  uint32 = 40366667 // Locks LIGHT, EARTH, WIND monster effects
	codeDominusPurge    uint32 = 97045737 // Locks DARK, WATER, FIRE monster effects
	codeSuperPoly       uint32 = 48130397 // Requires Fusion target in Extra Deck
	codeGozenMatch      uint32 = 53334471 // Attribute floodgate: only 1 Attribute per player
	codeRivalryWarlords uint32 = 90846359 // Type floodgate: only 1 Monster Type per player
	codeTCBOO           uint32 = 24207889 // Type floodgate: max 1 monster of each Type
)

var universalStapleCodes = map[uint32]bool{
	23434538: true, // Maxx "C"
	14558127: true, // Ash Blossom & Joyous Spring
	42141493: true, // Mulcharmy Fuwalos
	10045474: true, // Infinite Impermanence
	97268402: true, // Effect Veiler
	65681983: true, // Crossout Designator
	24224830: true, // Called by the Grave
	94145021: true, // Droll & Lock Bird
	27204311: true, // Nibiru, the Primal Being
	40366667: true, // Dominus Impulse
	24299458: true, // Forbidden Droplet
	25311006: true, // Triple Tactics Talent
	59438930: true, // Ghost Ogre & Snow Rabbit
	73642296: true, // Ghost Belle & Haunted Mansion
	84192580: true, // Mulcharmy Purulia
	97045737: true, // Dominus Purge
	18144506: true, // Harpie's Feather Duster
	14532163: true, // Lightning Storm
	8267140:  true, // Cosmic Cyclone
	48130397: true, // Super Polymerization
	41420027: true, // Solemn Judgment
}

type deckStapleProfile struct {
	seededMain     map[uint32]bool
	effAttrs       uint32
	allMonAttrs    uint32
	allMonRaces    uint64
	coreMonAttrs   uint32
	coreMonRaces   uint64
	hasExtraFusion bool
	hasSideFusion  bool
	extraCount     int
}

func isSingleBitU32(v uint32) bool { return v != 0 && (v&(v-1)) == 0 }
func isSingleBitU64(v uint64) bool { return v != 0 && (v&(v-1)) == 0 }

func buildDeckStapleProfile(deck *Deck, lookup *search.CardLookup) deckStapleProfile {
	p := deckStapleProfile{
		seededMain: make(map[uint32]bool, len(deck.Main)),
		extraCount: len(deck.Extra),
	}
	inspectMon := func(code uint32) {
		cd := lookup.Get(code)
		if cd == nil || (cd.Type&protocol.TypeMonster) == 0 {
			return
		}
		p.allMonAttrs |= cd.Attribute
		p.allMonRaces |= cd.Race
		if (cd.Type & protocol.TypeEffect) != 0 {
			p.effAttrs |= cd.Attribute
		}
		if !universalStapleCodes[code] {
			p.coreMonAttrs |= cd.Attribute
			p.coreMonRaces |= cd.Race
		}
	}
	for _, code := range deck.Main {
		p.seededMain[code] = true
		inspectMon(code)
	}
	for _, code := range deck.Extra {
		if cd := lookup.Get(code); cd != nil && (cd.Type&protocol.TypeFusion) != 0 {
			p.hasExtraFusion = true
		}
		inspectMon(code)
	}
	for _, code := range deck.Side {
		if cd := lookup.Get(code); cd != nil && (cd.Type&protocol.TypeFusion) != 0 {
			p.hasSideFusion = true
		}
	}
	return p
}

func (p *deckStapleProfile) compatible(code uint32) bool {
	// Respect staples explicitly seeded by the user in Main Deck.
	if p.seededMain[code] {
		return true
	}
	switch code {
	case codeDominusImpulse:
		const impulseLocked = protocol.AttributeLight | protocol.AttributeEarth | protocol.AttributeWind
		if (p.effAttrs & impulseLocked) != 0 {
			return false
		}
		if isSingleBitU32(p.coreMonAttrs) && (p.coreMonAttrs&impulseLocked) != 0 {
			return false
		}
		return true

	case codeDominusPurge:
		const purgeLocked = protocol.AttributeDark | protocol.AttributeWater | protocol.AttributeFire
		if (p.effAttrs & purgeLocked) != 0 {
			return false
		}
		if isSingleBitU32(p.coreMonAttrs) && (p.coreMonAttrs&purgeLocked) != 0 {
			return false
		}
		return true

	case codeSuperPoly:
		if p.hasExtraFusion {
			return true
		}
		return p.extraCount < 15 && p.hasSideFusion

	case codeGozenMatch:
		return p.allMonAttrs == 0 || isSingleBitU32(p.allMonAttrs)

	case codeRivalryWarlords:
		return p.allMonRaces == 0 || isSingleBitU64(p.allMonRaces)

	case codeTCBOO:
		return !isSingleBitU64(p.coreMonRaces)

	default:
		return true
	}
}

// StapleCompatibleWithDeck reports whether injecting staple code into deck avoids attribute-lock,
// type-xenolock, and missing-Extra-Deck-target conflicts (e.g. Dominus Impulse/Purge, Super Poly).
func StapleCompatibleWithDeck(code uint32, deck *Deck, lookup *search.CardLookup) bool {
	if deck == nil || lookup == nil {
		return true
	}
	prof := buildDeckStapleProfile(deck, lookup)
	return prof.compatible(code)
}

// FilterCompatibleStaples filters candidate staple codes against deck's existing Main + Extra
// monsters so attribute-locking traps, conflicting floodgates, and unsupported Fusion staples
// are not blindly injected.
func FilterCompatibleStaples(staples []uint32, deck *Deck, lookup *search.CardLookup) []uint32 {
	if len(staples) == 0 {
		return nil
	}
	if deck == nil || lookup == nil {
		out := make([]uint32, len(staples))
		copy(out, staples)
		return out
	}
	prof := buildDeckStapleProfile(deck, lookup)
	out := make([]uint32, 0, len(staples))
	for _, code := range staples {
		if prof.compatible(code) {
			out = append(out, code)
		}
	}
	return out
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
			54693926, // Dark Ruler No More
			15693423, // Evenly Matched
			35480699, // Book of Eclipse
			14087893, // Book of Moon
			40605147, // Solemn Strike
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
		54693926, // Dark Ruler No More
		15693423, // Evenly Matched
		35480699, // Book of Eclipse
		14087893, // Book of Moon
		40605147, // Solemn Strike
	}
}

func formatExtraStaples(bl *Banlist) []uint32 {
	return []uint32{
		29301450, // S:P Little Knight (quick banish disruption + board break)
		65741786, // I:P Masquerena (protects Link boss from effect destruction + quick Link)
		84815190, // Baronne de Fleur (omni-negate + board-break pop + 3000 ATK OTK; OCG/MD/Unlimited)
		27548199, // Borreload Savage Dragon (omni-negate + ATK boost OTK; OCG/MD/Unlimited)
		86066372, // Accesscode Talker (non-respondable board-break pops + 5300 ATK OTK)
		85289965, // Borrelsword Dragon (battle-indestructible + double-attack ATK-steal OTK + board break)
		21887175, // Mekk-Knight Crusadia Avramax (untargetable protection + battle OTK + non-targeting spin)
		31833038, // Borreload Dragon (untargetable by monster effects + non-targeting steal + 3000 ATK)
		60465049, // Psychic End Punisher (unaffected by opponent activated effects + banish board break + OTK)
		43202238, // Yazi, Evil of the Yang Zing (untargetable by opponent card effects + pop + floater)
		37818794, // Red-Eyes Dark Dragoon (untargetable + indestructible + omni-negate + pop/burn OTK; TCG/MD)
		63767246, // Number 38: Hope Harbinger Dragon Titanic Galaxy (Spell negate vs board wipes + 3000 ATK)
		93854893, // Dingirsu, the Orcust of the Evening Star (board destruction shield + non-targeting send)
		44508094, // Stardust Dragon (negates & destroys any card/effect that would destroy card(s) on field)
		70636044, // Varudras, the Final Bringer of the End Times (omni-negate + non-targeting pop + 3000 ATK)
		21044178, // Abyss Dweller (Quick Effect disallows opponent from activating any GY card effects)
		90590303, // Number 41: Bagooska the Terribly Tired Tapir (locks & negates activated monster effects)
		65330383, // Knightmare Gryphon (disallows unlinked Special Summoned monsters from activating effects; OCG/MD/Unlimited)
		90448279, // Divine Arsenal AA-ZEUS - Sky Thunder (quick non-destruction board wipe + 3000 ATK)
		22850702, // Chaos Angel (battle/activated-effect protection + banish board break + 3500 ATK)
		93039339, // Super Starslayer TY-PHON - Sky Crisis (disallows 3000+ ATK activations + bounce + 2900 ATK)
		38342335, // Knightmare Unicorn (spin board break + Link climb into Accesscode/Borrelsword)
		2857636,  // Knightmare Phoenix (S/T board break)
		98127546, // Underworld Goddess of the Closed World (towers removal + negate + 3000 ATK)
		4280258,  // Apollousa, Bow of the Goddess (multi-monster negate; Unlimited)
		8264361,  // Dharc the Dark Charmer, Gloomy
		48815792, // Hiita the Fire Charmer, Ablaze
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
		9822220,  // Lord of the Heavenly Prison (prevents destruction of Set cards + 3000 ATK)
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

	hasSeeds := cfg.SeedDeck != nil && (len(cfg.SeedDeck.Main)+len(cfg.SeedDeck.Extra)+len(cfg.SeedDeck.Side)) > 0

	// Normalize multi-archetype / engine combination list.
	var comboList []string
	if !hasSeeds {
		seenCombo := make(map[string]bool)
		addCombo := func(s string) {
			s = strings.TrimSpace(s)
			if s == "" {
				return
			}
			low := strings.ToLower(s)
			if !seenCombo[low] {
				seenCombo[low] = true
				comboList = append(comboList, s)
			}
		}
		for _, a := range cfg.Archetypes {
			addCombo(a)
		}
		query := strings.TrimSpace(cfg.DeckType)
		if len(comboList) == 0 && query != "" {
			// Explicit "A + B" requests always use multi-archetype combination building.
			if strings.Contains(query, "+") {
				for _, part := range strings.Split(query, "+") {
					addCombo(part)
				}
			} else if strings.Contains(query, "/") && catalog != nil {
				// For ROTK-style "A/B" hybrid catalog entries with sparse format card data,
				// fall back to multi-archetype combination building so both engines are included.
				if dtHit := catalog.Find(query); dtHit == nil || len(dtHit.OCGCards)+len(dtHit.TCGCards)+len(dtHit.MDCards) < 16 {
					for _, part := range strings.Split(query, "/") {
						addCombo(part)
					}
				}
			}
		}
	}

	isCombo := !hasSeeds && len(comboList) >= 2
	query := strings.TrimSpace(cfg.DeckType)
	if !isCombo && len(comboList) == 1 && query == "" {
		query = comboList[0]
	}

	var dt *DeckTypeEntry
	if !hasSeeds && !isCombo && catalog != nil && query != "" {
		dt = catalog.Find(query)
		// If a slash-hybrid catalog entry (e.g. "Harpie/Amazoness" from ROTK) has sparse
		// archetype engine cards for the selected format, build it as a proper hybrid combo.
		if dt != nil && strings.Contains(dt.Name, "/") {
			var fmtCards []CardWeight
			switch bl.Format {
			case FormatMD:
				fmtCards = dt.MDCards
			case FormatOCG:
				fmtCards = dt.OCGCards
			default:
				fmtCards = dt.TCGCards
			}
			if len(fmtCards) < 16 {
				parts := strings.Split(dt.Name, "/")
				if len(parts) >= 2 {
					comboList = comboList[:0]
					for _, p := range parts {
						if p = strings.TrimSpace(p); p != "" {
							comboList = append(comboList, p)
						}
					}
					if len(comboList) >= 2 {
						isCombo = true
						dt = nil
					}
				}
			}
		}
	}
	// If no deck type, combo, or seed deck specified, default to the #1 deck type for the selected format.
	if !hasSeeds && !isCombo && dt == nil && query == "" && catalog != nil {
		sums := catalog.Summaries(bl.Format)
		if len(sums) > 0 {
			dt = catalog.Find(sums[0].ID)
		}
	}

	targetMain := cfg.TargetMainSize
	if targetMain == 0 {
		if hasSeeds && len(cfg.SeedDeck.Main) >= 40 && len(cfg.SeedDeck.Main) <= 60 {
			targetMain = len(cfg.SeedDeck.Main)
		} else if dt != nil {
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

	var (
		deck          *Deck
		adjustments   []string
		sourceMode    = "meta_catalog"
		deckTypeName  = query
		seedMinCopies map[uint32]int
	)

	if hasSeeds {
		if targetMain < 40 {
			targetMain = 40
		}
		deck, deckTypeName, sourceMode, seedMinCopies, adjustments = buildFromSeedDeck(
			cfg.SeedDeck, catalog, bl, lookup, targetMain, cfg.TargetExtraSize, cfg.TargetSideSize, cfg.PreserveSeeds,
		)
	} else if isCombo {
		deck, deckTypeName, sourceMode, seedMinCopies, adjustments = buildFromArchetypeCombination(
			comboList, catalog, bl, lookup, targetMain, cfg.TargetExtraSize, cfg.TargetSideSize,
		)
	} else if dt != nil {
		deckTypeName = dt.Name
		deck, adjustments = buildFromCatalogEntry(dt, catalog, bl, lookup, targetMain, cfg.TargetExtraSize, cfg.TargetSideSize)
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
			MinCopies:         seedMinCopies,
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
	if err := checkBuildTargets(deck, lookup); err != nil {
		return AutoBuildResult{}, err
	}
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

// catalogMainStaples prepends live format-appropriate YGOPRODeck/MyCard meta staples
// ahead of the static fallback list (deduplicated).
func catalogMainStaples(catalog *DeckTypeCatalog, bl *Banlist) []uint32 {
	base := formatMainStaples(bl)
	if catalog == nil || catalog.MetaStaples == nil {
		return base
	}
	fmtName := FormatTCG
	if bl != nil && bl.Format != "" {
		fmtName = bl.Format
	}
	dyn := catalog.MetaStaplePool(fmtName)
	if len(dyn) == 0 {
		return base
	}
	seen := make(map[uint32]bool, len(dyn)+len(base))
	out := make([]uint32, 0, len(dyn)+len(base))
	for _, cw := range dyn {
		if cw.Code != 0 && !seen[cw.Code] {
			seen[cw.Code] = true
			out = append(out, cw.Code)
		}
	}
	for _, code := range base {
		if code != 0 && !seen[code] {
			seen[code] = true
			out = append(out, code)
		}
	}
	return out
}

// catalogExtraStaples prepends live format-appropriate Extra Deck meta staples
// (YGOPRODeck TCG, MyCard OCG, or Master Duel Meta) ahead of the static fallback list.
func catalogExtraStaples(catalog *DeckTypeCatalog, bl *Banlist) []uint32 {
	base := formatExtraStaples(bl)
	if catalog == nil || catalog.MetaStaples == nil {
		return base
	}
	fmtName := FormatTCG
	if bl != nil && bl.Format != "" {
		fmtName = bl.Format
	}
	dyn := catalog.MetaExtraStaplePool(fmtName)
	if len(dyn) == 0 {
		return base
	}
	seen := make(map[uint32]bool, len(dyn)+len(base))
	out := make([]uint32, 0, len(dyn)+len(base))
	for _, cw := range dyn {
		if cw.Code != 0 && !seen[cw.Code] {
			seen[cw.Code] = true
			out = append(out, cw.Code)
		}
	}
	for _, code := range base {
		if code != 0 && !seen[code] {
			seen[code] = true
			out = append(out, code)
		}
	}
	return out
}

// catalogSideStaples prepends live format-appropriate YGOPRODeck/MyCard side staples
// ahead of the static fallback list (deduplicated).
func catalogSideStaples(catalog *DeckTypeCatalog, bl *Banlist) []uint32 {
	base := formatSideStaples(bl)
	if catalog == nil || catalog.MetaStaples == nil {
		return base
	}
	fmtName := FormatTCG
	if bl != nil && bl.Format != "" {
		fmtName = bl.Format
	}
	dyn := catalog.MetaSideStaplePool(fmtName)
	if len(dyn) == 0 {
		return base
	}
	seen := make(map[uint32]bool, len(dyn)+len(base))
	out := make([]uint32, 0, len(dyn)+len(base))
	for _, cw := range dyn {
		if cw.Code != 0 && !seen[cw.Code] {
			seen[cw.Code] = true
			out = append(out, cw.Code)
		}
	}
	for _, code := range base {
		if code != 0 && !seen[code] {
			seen[code] = true
			out = append(out, code)
		}
	}
	return out
}

// catalogStapleCopies builds a code -> modal copy-count map from the catalog's
// format-appropriate MetaStaples section ("main", "extra", or "side").
func catalogStapleCopies(catalog *DeckTypeCatalog, bl *Banlist, section string) map[uint32]int {
	if catalog == nil || catalog.MetaStaples == nil {
		return nil
	}
	fmtName := FormatTCG
	if bl != nil && bl.Format != "" {
		fmtName = bl.Format
	}
	var pool []CardWeight
	switch section {
	case "extra":
		pool = catalog.MetaExtraStaplePool(fmtName)
	case "side":
		pool = catalog.MetaSideStaplePool(fmtName)
	default:
		pool = catalog.MetaStaplePool(fmtName)
	}
	if len(pool) == 0 {
		return nil
	}
	m := make(map[uint32]int, len(pool))
	for _, cw := range pool {
		if cw.Code != 0 && cw.Copies >= 1 && cw.Copies <= 3 {
			m[cw.Code] = cw.Copies
		}
	}
	return m
}

func stapleWantCopies(copiesMap map[uint32]int, code uint32, fallback int) int {
	if n, ok := copiesMap[code]; ok && n >= 1 && n <= 3 {
		return n
	}
	return fallback
}

func buildFromCatalogEntry(
	dt *DeckTypeEntry,
	catalog *DeckTypeCatalog,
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
	// 3. Top up remaining Main slots with format-legal attribute/lock-compatible universal staples
	if len(deck.Main) < targetMain {
		plannedExtra := make([]uint32, 0, len(deck.Extra)+len(extraCands))
		plannedExtra = append(plannedExtra, deck.Extra...)
		for _, cw := range extraCands {
			plannedExtra = append(plannedExtra, cw.Code)
		}
		mainCopies := catalogStapleCopies(catalog, bl, "main")
		compatDeck := &Deck{Main: deck.Main, Extra: plannedExtra, Side: deck.Side}
		for _, code := range FilterCompatibleStaples(catalogMainStaples(catalog, bl), compatDeck, lookup) {
			if len(deck.Main) >= targetMain {
				break
			}
			compatDeck.Main = deck.Main
			if !StapleCompatibleWithDeck(code, compatDeck, lookup) {
				continue
			}
			addCard(&deck.Main, targetMain, code, stapleWantCopies(mainCopies, code, 3), false)
		}
	}

	// 4. Assemble Extra Deck from meta breakdown
	for _, cw := range extraCands {
		if len(deck.Extra) >= targetExtra {
			break
		}
		addCard(&deck.Extra, targetExtra, cw.Code, cw.Copies, true)
	}
	// Top up Extra Deck with synergy Extra cards then format-legal meta Extra staples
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
		extraCopies := catalogStapleCopies(catalog, bl, "extra")
		ac := buildMainDeckAuditContext(deck.Main, lookup)
		for _, code := range catalogExtraStaples(catalog, bl) {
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
			addCard(&deck.Extra, targetExtra, code, stapleWantCopies(extraCopies, code, 1), false)
		}
	}

	// 5. Assemble Side Deck from meta side breakdown + format-legal side staples
	if targetSide > 0 {
		sideCopies := catalogStapleCopies(catalog, bl, "side")
		for _, cw := range primarySide {
			if len(deck.Side) >= targetSide {
				break
			}
			addCard(&deck.Side, targetSide, cw.Code, cw.Copies, false)
		}
		for _, code := range catalogSideStaples(catalog, bl) {
			if len(deck.Side) >= targetSide {
				break
			}
			addCard(&deck.Side, targetSide, code, stapleWantCopies(sideCopies, code, 3), false)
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
	seedCodes := make([]uint32, 0, len(matchedSet))
	for src := range matchedSet {
		seedCodes = append(seedCodes, src)
	}
	for _, src := range seedCodes {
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
	// Fill remaining Main Deck slots with format-legal attribute/lock-compatible staples (then more engine if needed).
	plannedExtra := make([]uint32, 0, len(deck.Extra)+len(extraPool))
	plannedExtra = append(plannedExtra, deck.Extra...)
	for _, sc := range extraPool {
		plannedExtra = append(plannedExtra, sc.code)
	}
	compatDeck := &Deck{Main: deck.Main, Extra: plannedExtra, Side: deck.Side}
	for _, code := range FilterCompatibleStaples(formatMainStaples(bl), compatDeck, lookup) {
		if len(deck.Main) >= targetMain {
			break
		}
		compatDeck.Main = deck.Main
		if !StapleCompatibleWithDeck(code, compatDeck, lookup) {
			continue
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

// AutoBuildFromSeedDeck builds a complete, banlist-legal deck around manually added seed cards,
// automatically discovering matching archetypes, setcodes, and synergy neighbors from card_index.db
// and the offline meta catalog while preserving legal seed cards.
func AutoBuildFromSeedDeck(
	ctx context.Context,
	seed *Deck,
	lookup *search.CardLookup,
	catalog *DeckTypeCatalog,
	banlists *BanlistCatalog,
	pool *ocgcore.WorkerPool,
	cfg AutoBuildConfig,
) (AutoBuildResult, error) {
	if seed == nil || (len(seed.Main)+len(seed.Extra)+len(seed.Side)) == 0 {
		return AutoBuildResult{}, fmt.Errorf("autobuild: add at least one card to build from")
	}
	cfg.SeedDeck = seed
	return AutoBuildDeck(ctx, lookup, catalog, banlists, pool, cfg)
}

func buildFromSeedDeck(
	seed *Deck,
	catalog *DeckTypeCatalog,
	bl *Banlist,
	lookup *search.CardLookup,
	targetMain, targetExtra, targetSide int,
	preserveSeeds bool,
) (*Deck, string, string, map[uint32]int, []string) {
	var adjustments []string
	deck := &Deck{
		Name:  fmt.Sprintf("custom_seed_%s", bl.Format),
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
				adjustments = append(adjustments, fmt.Sprintf("Skipped seed %s (%s on %s)", cd.Name, reason, bl.Name))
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
			if logAdjust {
				adjustments = append(adjustments, fmt.Sprintf("Capped seed %s to %d (%s)", cd.Name, effCap, bl.Name))
			}
			want = remAllowed
		}
		if room := limitLen - len(*dst); want > room {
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

	// 1. Ingest manually added seed cards into their proper section (Main/Extra/Side),
	// enforcing banlist legality and recording minimum copy counts for GA preservation.
	var seedMinCopies map[uint32]int
	if preserveSeeds {
		seedMinCopies = make(map[uint32]int)
	}
	seedOrder := make([]uint32, 0, len(seed.Main)+len(seed.Extra))
	seenSeed := make(map[uint32]bool)
	countSlice := func(cards []uint32) ([]uint32, map[uint32]int) {
		var order []uint32
		cnt := make(map[uint32]int)
		for _, c := range cards {
			if cnt[c] == 0 {
				order = append(order, c)
			}
			cnt[c]++
		}
		return order, cnt
	}

	mainOrder, mainCounts := countSlice(seed.Main)
	for _, code := range mainOrder {
		cd := lookup.Get(code)
		if cd == nil {
			continue
		}
		if isExtraCard(cd) {
			added := addCard(&deck.Extra, targetExtra, code, mainCounts[code], true)
			if added > 0 && !seenSeed[code] {
				seenSeed[code] = true
				seedOrder = append(seedOrder, code)
			}
		} else {
			added := addCard(&deck.Main, targetMain, code, mainCounts[code], true)
			if added > 0 {
				if preserveSeeds {
					seedMinCopies[code] += added
				}
				if !seenSeed[code] {
					seenSeed[code] = true
					seedOrder = append(seedOrder, code)
				}
			}
		}
	}

	extraOrder, extraCounts := countSlice(seed.Extra)
	for _, code := range extraOrder {
		cd := lookup.Get(code)
		if cd == nil {
			continue
		}
		if isExtraCard(cd) {
			added := addCard(&deck.Extra, targetExtra, code, extraCounts[code], true)
			if added > 0 && !seenSeed[code] {
				seenSeed[code] = true
				seedOrder = append(seedOrder, code)
			}
		} else {
			added := addCard(&deck.Main, targetMain, code, extraCounts[code], true)
			if added > 0 {
				if preserveSeeds {
					seedMinCopies[code] += added
				}
				if !seenSeed[code] {
					seenSeed[code] = true
					seedOrder = append(seedOrder, code)
				}
			}
		}
	}

	if targetSide > 0 {
		sideOrder, sideCounts := countSlice(seed.Side)
		for _, code := range sideOrder {
			addCard(&deck.Side, targetSide, code, sideCounts[code], true)
		}
	}

	// Separate archetype-defining core seeds from generic format staples so adding e.g.
	// Ash Blossom + Raye detects Sky Striker rather than every deck that plays Ash.
	stapleSet := make(map[uint32]bool)
	for _, c := range formatMainStaples(bl) {
		stapleSet[c] = true
	}
	for _, c := range formatExtraStaples(bl) {
		stapleSet[c] = true
	}
	for _, c := range formatSideStaples(bl) {
		stapleSet[c] = true
	}

	var coreSeeds []uint32
	for _, code := range seedOrder {
		if !stapleSet[code] {
			coreSeeds = append(coreSeeds, code)
		}
	}
	if len(coreSeeds) == 0 {
		coreSeeds = seedOrder
	}

	// 2. Check if the manually added core seeds clearly match an offline meta deck-type.
	matchedDT := matchCatalogFromSeeds(coreSeeds, catalog, bl)

	// 3. Mine setcode + synergy-graph neighborhood around coreSeeds.
	coreSet := make(map[uint32]bool, len(coreSeeds))
	setcodeFreq := make(map[uint16]int)
	for _, code := range coreSeeds {
		coreSet[code] = true
		if cd := lookup.Get(code); cd != nil {
			for _, sc := range cd.Setcodes {
				if sc != 0 {
					setcodeFreq[sc&0x0fff]++
				}
			}
		}
	}

	candidateSet := make(map[uint32]bool)
	directFromSeed := make(map[uint32]float64)
	directNamed := make(map[uint32]bool)

	// Direct 1-hop synergy neighbors of core seeds (both Main and Extra).
	for _, src := range coreSeeds {
		for dst, w := range lookup.SynergyAdj[src] {
			if w >= 0.99 {
				directNamed[dst] = true
			}
			if cd := lookup.Get(dst); cd != nil && bl.MaxCopies(cd) > 0 && w >= 0.45 {
				candidateSet[dst] = true
				directFromSeed[dst] += w
			}
		}
	}
	// All legal cards sharing any setcode with core seeds.
	if len(setcodeFreq) > 0 {
		for code, cd := range lookup.Cards {
			if bl.MaxCopies(cd) == 0 {
				continue
			}
			for _, sc := range cd.Setcodes {
				if sc != 0 && setcodeFreq[sc&0x0fff] > 0 {
					candidateSet[code] = true
					break
				}
			}
		}
	}
	// Expand 1 more hop for cards directly referencing our seed pool (e.g. archetype support spells).
	seedPlusSC := make([]uint32, 0, len(candidateSet))
	for c := range candidateSet {
		seedPlusSC = append(seedPlusSC, c)
	}
	for _, src := range seedPlusSC {
		for dst, w := range lookup.SynergyAdj[src] {
			if w >= 0.85 {
				if cd := lookup.Get(dst); cd != nil && bl.MaxCopies(cd) > 0 {
					candidateSet[dst] = true
					if w >= 0.99 {
						directNamed[dst] = true
					}
				}
			}
		}
	}

	type scoredCand struct {
		code  uint32
		score float64
		want  int
	}
	var mainPool, extraPool []scoredCand
	for code := range candidateSet {
		cd := lookup.Get(code)
		if cd == nil || bl.MaxCopies(cd) == 0 {
			continue
		}
		if cd.Alias != 0 && (candidateSet[cd.Alias] || coreSet[cd.Alias]) {
			continue
		}
		if (cd.Type&protocol.TypeNormal) != 0 && !directNamed[code] && !coreSet[code] {
			continue
		}
		synScore := directFromSeed[code] * 2.2
		for dst, w := range lookup.SynergyAdj[code] {
			if candidateSet[dst] || coreSet[dst] {
				synScore += w * 0.45
			}
		}
		if synScore > 12.0 {
			synScore = 12.0
		}
		scMatch := 0.0
		for _, sc := range cd.Setcodes {
			if sc != 0 && setcodeFreq[sc&0x0fff] > 0 {
				scMatch += 1.6
				break
			}
		}

		if isExtraCard(cd) {
			sc := scMatch + synScore*0.6 +
				cd.Scores[carddb.IdxOmniNegate]*3.8 +
				cd.Scores[carddb.IdxNegate]*2.8 +
				cd.Scores[carddb.IdxQuickDisruption]*2.6 +
				cd.Scores[carddb.IdxBossPayoff]*2.4 +
				cd.Scores[carddb.IdxStarter]*2.5 +
				cd.Scores[carddb.IdxExtender]*2.0 +
				float64(cd.ATK)/2800.0
			want := 1
			if cd.Scores[carddb.IdxStarter] >= 0.5 || cd.Scores[carddb.IdxBossPayoff] >= 0.65 {
				want = 2
			}
			extraPool = append(extraPool, scoredCand{code: code, score: sc, want: want})
		} else {
			sc := scMatch + synScore*0.65 +
				cd.Scores[carddb.IdxStarter]*3.6 +
				cd.Scores[carddb.IdxExtender]*2.6 +
				cd.Scores[carddb.IdxOmniNegate]*2.4 +
				cd.Scores[carddb.IdxNegate]*2.0 +
				cd.Scores[carddb.IdxQuickDisruption]*1.9 +
				cd.Scores[carddb.IdxDrawPower]*1.8 +
				cd.Scores[carddb.IdxGYResource]*1.4 +
				cd.Scores[carddb.IdxFloodgate]*1.2 +
				cd.Scores[carddb.IdxBoardBreaker]*1.1
			if directNamed[code] {
				sc += 2.2
			}
			want := 1
			if cd.Scores[carddb.IdxStarter] >= 0.5 || cd.Scores[carddb.IdxExtender] >= 0.55 {
				want = 3
			} else if sc >= 4.0 {
				want = 2
			}
			if (cd.Type&protocol.TypeMonster) != 0 && cd.Level >= 7 && cd.Scores[carddb.IdxExtender] < 0.4 && cd.Scores[carddb.IdxStarter] < 0.4 {
				want = 1
			}
			mainPool = append(mainPool, scoredCand{code: code, score: sc, want: want})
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

	// 4. Assemble Main Deck: reserve ~10-12 slots for non-engine format staples (counting those already seeded).
	seededStaples := 0
	for _, c := range deck.Main {
		if stapleSet[c] {
			seededStaples++
		}
	}
	reserveStaples := 11 - seededStaples
	if reserveStaples < 0 {
		reserveStaples = 0
	}
	engineTarget := targetMain - reserveStaples
	if engineTarget < len(deck.Main) {
		engineTarget = len(deck.Main)
	}

	var catalogMain, catalogExtra, catalogSide []CardWeight
	if matchedDT != nil {
		switch bl.Format {
		case FormatMD:
			catalogMain, catalogSide = splitCatalogFormat(matchedDT.MDCards, matchedDT.OCGCards, matchedDT.TCGCards, nil, nil)
		case FormatOCG:
			catalogMain, catalogSide = splitCatalogFormat(matchedDT.OCGCards, matchedDT.TCGCards, matchedDT.MDCards, matchedDT.OCGSide, matchedDT.TCGSide)
		default:
			catalogMain, catalogSide = splitCatalogFormat(matchedDT.TCGCards, matchedDT.OCGCards, matchedDT.MDCards, matchedDT.TCGSide, matchedDT.OCGSide)
		}
		var onlyMain []CardWeight
		for _, cw := range catalogMain {
			cd := lookup.Get(cw.Code)
			if cd == nil {
				continue
			}
			if isExtraCard(cd) {
				catalogExtra = append(catalogExtra, cw)
			} else {
				onlyMain = append(onlyMain, cw)
			}
		}
		catalogMain = onlyMain
		// Fill engine cards from matched meta catalog first (preserving user's seed cards).
		for _, cw := range catalogMain {
			if len(deck.Main) >= engineTarget {
				break
			}
			if stapleSet[cw.Code] {
				continue
			}
			addCard(&deck.Main, engineTarget, cw.Code, cw.Copies, false)
		}
	}

	// Fill remaining engine slots from mined setcode + synergy pool.
	for _, sc := range mainPool {
		if len(deck.Main) >= engineTarget {
			break
		}
		if stapleSet[sc.code] {
			continue
		}
		addCard(&deck.Main, engineTarget, sc.code, sc.want, false)
	}

	// Fill remaining Main Deck slots from catalog staples, format staples, then overflow engine cards.
	for _, cw := range catalogMain {
		if len(deck.Main) >= targetMain {
			break
		}
		addCard(&deck.Main, targetMain, cw.Code, cw.Copies, false)
	}
	plannedExtra := make([]uint32, 0, len(deck.Extra)+len(catalogExtra)+len(extraPool))
	plannedExtra = append(plannedExtra, deck.Extra...)
	for _, cw := range catalogExtra {
		plannedExtra = append(plannedExtra, cw.Code)
	}
	for _, sc := range extraPool {
		plannedExtra = append(plannedExtra, sc.code)
	}
	compatDeck := &Deck{Main: deck.Main, Extra: plannedExtra, Side: deck.Side}
	for _, code := range FilterCompatibleStaples(formatMainStaples(bl), compatDeck, lookup) {
		if len(deck.Main) >= targetMain {
			break
		}
		compatDeck.Main = deck.Main
		if !StapleCompatibleWithDeck(code, compatDeck, lookup) {
			continue
		}
		addCard(&deck.Main, targetMain, code, 3, false)
	}
	for _, sc := range mainPool {
		if len(deck.Main) >= targetMain {
			break
		}
		addCard(&deck.Main, targetMain, sc.code, 3, false)
	}

	// 5. Assemble Extra Deck: keep user's seed Extra cards, then catalog + synergy Extra + summonable staples.
	ac := buildMainDeckAuditContext(deck.Main, lookup)
	for _, cw := range catalogExtra {
		if len(deck.Extra) >= targetExtra {
			break
		}
		addCard(&deck.Extra, targetExtra, cw.Code, cw.Copies, false)
	}
	for _, sc := range extraPool {
		if len(deck.Extra) >= targetExtra {
			break
		}
		cd := lookup.Get(sc.code)
		if cd == nil {
			continue
		}
		// Allow archetype-setcode Extra cards even if they use custom Fusion/Synchro spells;
		// check summonability for off-setcode Extra cards.
		sharesSeedSC := false
		for _, s := range cd.Setcodes {
			if s != 0 && setcodeFreq[s&0x0fff] > 0 {
				sharesSeedSC = true
				break
			}
		}
		if !sharesSeedSC {
			if ok, _ := canSummonExtraCard(cd, &ac, deck.Extra, lookup); !ok {
				continue
			}
		}
		addCard(&deck.Extra, targetExtra, sc.code, sc.want, false)
	}
	extraCopies := catalogStapleCopies(catalog, bl, "extra")
	for _, code := range catalogExtraStaples(catalog, bl) {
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
		addCard(&deck.Extra, targetExtra, code, stapleWantCopies(extraCopies, code, 1), false)
	}

	// 6. Assemble Side Deck (for Bo3 formats).
	if targetSide > 0 {
		for _, cw := range catalogSide {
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

	// Build readable label & source mode.
	sourceMode := "manual_seed"
	var seedNames []string
	for i := 0; i < len(coreSeeds) && i < 2; i++ {
		if cd := lookup.Get(coreSeeds[i]); cd != nil {
			seedNames = append(seedNames, cd.Name)
		}
	}
	deckTypeName := "Seed: Custom"
	if matchedDT != nil {
		sourceMode = "manual_seed+catalog"
		deckTypeName = fmt.Sprintf("Seed: %s", matchedDT.Name)
		deck.Name = fmt.Sprintf("seed_%s_%s", slugifyDeckType(matchedDT.Name), bl.Format)
		adjustments = append(adjustments, fmt.Sprintf("Detected archetype %q from %d manual seed card(s) and built around them",
			matchedDT.Name, len(seedOrder)))
	} else if len(seedNames) > 0 {
		deckTypeName = fmt.Sprintf("Seed: %s", strings.Join(seedNames, " + "))
		deck.Name = fmt.Sprintf("seed_%s_%s", slugifyDeckType(seedNames[0]), bl.Format)
		adjustments = append(adjustments, fmt.Sprintf("Built around %d manual seed card(s) (%s) using %d synergy/setcode candidates",
			len(seedOrder), strings.Join(seedNames, ", "), len(mainPool)+len(extraPool)))
	}

	return deck, deckTypeName, sourceMode, seedMinCopies, adjustments
}

func splitCatalogFormat(p, f1, f2, ps, fs []CardWeight) ([]CardWeight, []CardWeight) {
	cards := p
	if len(cards) == 0 {
		cards = f1
	}
	if len(cards) == 0 {
		cards = f2
	}
	side := ps
	if len(side) == 0 {
		side = fs
	}
	return cards, side
}

func matchCatalogFromSeeds(coreSeeds []uint32, catalog *DeckTypeCatalog, bl *Banlist) *DeckTypeEntry {
	if catalog == nil || len(coreSeeds) == 0 {
		return nil
	}
	seedSet := make(map[uint32]bool, len(coreSeeds))
	for _, c := range coreSeeds {
		seedSet[c] = true
	}

	var best *DeckTypeEntry
	bestScore := 0.0
	for i := range catalog.DeckTypes {
		dt := &catalog.DeckTypes[i]
		var list []CardWeight
		switch bl.Format {
		case FormatMD:
			list, _ = splitCatalogFormat(dt.MDCards, dt.OCGCards, dt.TCGCards, nil, nil)
		case FormatOCG:
			list, _ = splitCatalogFormat(dt.OCGCards, dt.TCGCards, dt.MDCards, nil, nil)
		default:
			list, _ = splitCatalogFormat(dt.TCGCards, dt.OCGCards, dt.MDCards, nil, nil)
		}
		if len(list) == 0 {
			continue
		}
		hits := 0
		score := 0.0
		for _, cw := range list {
			if seedSet[cw.Code] {
				hits++
				pr := cw.Rate
				if pr <= 0 {
					pr = 50.0
				}
				score += 1.0 + pr/50.0 + float64(cw.Copies)*0.25
			}
		}
		// Require strong signal: at least 2 seed matches, or 1 seed match with >= 40% play rate in the archetype.
		if hits >= 2 || (hits == 1 && score >= 2.0) {
			// Tie-break slightly toward higher popularity in the selected format.
			pop := float64(dt.TCGTops+dt.OCGTops+dt.MDTops) * 0.002
			if score+pop > bestScore {
				bestScore = score + pop
				best = dt
			}
		}
	}
	return best
}

// PopularSplashEngines lists commonly splashed competitive Yu-Gi-Oh engines for quick multi-archetype combo building.
func PopularSplashEngines() []string {
	return []string{
		"Fiendsmith",
		"Primite",
		"Bystial",
		"Horus",
		"Azamina",
		"Kashtira",
		"Millennium",
		"Mitsurugi",
		"K9",
		"Adventure",
		"Toy",
		"Sky Striker",
		"Dogmatika",
		"Runick",
		"Diabellstar",
		"White Forest",
		"Branded",
		"Spright",
	}
}

type comboCardCand struct {
	code  uint32
	score float64
	want  int
}

type enginePackage struct {
	name       string
	fromCat    bool
	mainCands  []comboCardCand
	extraCands []comboCardCand
	sideCands  []CardWeight
	cardSet    map[uint32]bool
	setcodes   map[uint16]bool
}

func resolveEnginePackage(
	query string,
	catalog *DeckTypeCatalog,
	bl *Banlist,
	lookup *search.CardLookup,
	stapleSet map[uint32]bool,
) enginePackage {
	pkg := enginePackage{
		name:     strings.TrimSpace(query),
		cardSet:  make(map[uint32]bool),
		setcodes: make(map[uint16]bool),
	}

	// 1. Try matching offline meta catalog first.
	var dt *DeckTypeEntry
	if catalog != nil {
		dt = catalog.Find(query)
	}
	if dt != nil {
		pkg.name = dt.Name
		pkg.fromCat = true
		var catCards, catSide []CardWeight
		switch bl.Format {
		case FormatMD:
			catCards, catSide = splitCatalogFormat(dt.MDCards, dt.OCGCards, dt.TCGCards, nil, nil)
		case FormatOCG:
			catCards, catSide = splitCatalogFormat(dt.OCGCards, dt.TCGCards, dt.MDCards, dt.OCGSide, dt.TCGSide)
		default:
			catCards, catSide = splitCatalogFormat(dt.TCGCards, dt.OCGCards, dt.MDCards, dt.TCGSide, dt.OCGSide)
		}
		pkg.sideCands = catSide
		for idx, cw := range catCards {
			cd := lookup.Get(cw.Code)
			if cd == nil || bl.MaxCopies(cd) == 0 {
				continue
			}
			// Exclude generic format staples so each engine only contributes its own archetype/engine cards.
			if stapleSet[cw.Code] {
				continue
			}
			rate := cw.Rate
			if rate <= 0 {
				rate = 50.0 - float64(idx)*0.8
			}
			sc := rate/10.0 + float64(cw.Copies)*0.6 +
				cd.Scores[carddb.IdxStarter]*2.4 + cd.Scores[carddb.IdxExtender]*1.8 +
				cd.Scores[carddb.IdxBossPayoff]*1.5
			pkg.cardSet[cw.Code] = true
			for _, scode := range cd.Setcodes {
				if scode != 0 {
					pkg.setcodes[scode&0x0fff] = true
				}
			}
			if isExtraCard(cd) {
				pkg.extraCands = append(pkg.extraCands, comboCardCand{code: cw.Code, score: sc, want: cw.Copies})
			} else {
				pkg.mainCands = append(pkg.mainCands, comboCardCand{code: cw.Code, score: sc, want: cw.Copies})
			}
		}
		if len(pkg.mainCands) >= 4 {
			return pkg
		}
	}

	// 2. Dynamic archetype / splashable engine mining from card_index.db.
	qLow := strings.ToLower(strings.TrimSpace(query))
	tokens := strings.Fields(qLow)
	if len(tokens) == 0 {
		return pkg
	}
	setcodeFreq := make(map[uint16]int)
	matchedSet := make(map[uint32]bool)
	for code := range pkg.cardSet {
		matchedSet[code] = true
	}
	for code, cd := range lookup.Cards {
		if bl.MaxCopies(cd) == 0 || stapleSet[code] {
			continue
		}
		nameLow := strings.ToLower(cd.Name)
		ok := true
		for _, tok := range tokens {
			if !strings.Contains(nameLow, tok) {
				ok = false
				break
			}
		}
		if ok {
			matchedSet[code] = true
			for _, sc := range cd.Setcodes {
				if sc != 0 {
					setcodeFreq[sc&0x0fff]++
				}
			}
		}
	}
	type scPair struct {
		sc   uint16
		freq int
	}
	var scList []scPair
	for sc, f := range setcodeFreq {
		if f >= 2 {
			scList = append(scList, scPair{sc, f})
		}
	}
	sort.Slice(scList, func(i, j int) bool { return scList[i].freq > scList[j].freq })
	dominantSC := make(map[uint16]bool)
	for i := 0; i < len(scList) && i < 2; i++ {
		dominantSC[scList[i].sc] = true
		pkg.setcodes[scList[i].sc] = true
	}
	if len(dominantSC) > 0 {
		for code, cd := range lookup.Cards {
			if bl.MaxCopies(cd) == 0 || stapleSet[code] {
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
	directNamed := make(map[uint32]bool)
	engSeeds := make([]uint32, 0, len(matchedSet))
	for src := range matchedSet {
		engSeeds = append(engSeeds, src)
	}
	for _, src := range engSeeds {
		for dst, w := range lookup.SynergyAdj[src] {
			if w >= 0.99 {
				directNamed[dst] = true
			}
			if cd := lookup.Get(dst); cd != nil && bl.MaxCopies(cd) > 0 && !stapleSet[dst] && w >= 0.6 {
				matchedSet[dst] = true
			}
		}
	}

	alreadyMain := make(map[uint32]bool)
	for _, c := range pkg.mainCands {
		alreadyMain[c.code] = true
	}
	alreadyExtra := make(map[uint32]bool)
	for _, c := range pkg.extraCands {
		alreadyExtra[c.code] = true
	}

	for code := range matchedSet {
		cd := lookup.Get(code)
		if cd == nil || bl.MaxCopies(cd) == 0 || stapleSet[code] {
			continue
		}
		if cd.Alias != 0 && matchedSet[cd.Alias] {
			continue
		}
		if (cd.Type&protocol.TypeNormal) != 0 && !directNamed[code] {
			continue
		}
		pkg.cardSet[code] = true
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
			if alreadyExtra[code] {
				continue
			}
			sc := cd.Scores[carddb.IdxOmniNegate]*3.8 + cd.Scores[carddb.IdxNegate]*2.8 +
				cd.Scores[carddb.IdxQuickDisruption]*2.6 + cd.Scores[carddb.IdxBossPayoff]*2.4 +
				cd.Scores[carddb.IdxStarter]*2.5 + cd.Scores[carddb.IdxExtender]*2.0 +
				synCount*0.5 + float64(cd.ATK)/2800.0
			want := 1
			if cd.Scores[carddb.IdxStarter] >= 0.5 || cd.Scores[carddb.IdxBossPayoff] >= 0.65 {
				want = 2
			}
			pkg.extraCands = append(pkg.extraCands, comboCardCand{code: code, score: sc, want: want})
		} else {
			if alreadyMain[code] {
				continue
			}
			sc := cd.Scores[carddb.IdxStarter]*3.6 + cd.Scores[carddb.IdxExtender]*2.6 +
				cd.Scores[carddb.IdxOmniNegate]*2.4 + cd.Scores[carddb.IdxNegate]*2.0 +
				cd.Scores[carddb.IdxQuickDisruption]*1.9 + cd.Scores[carddb.IdxDrawPower]*1.8 +
				cd.Scores[carddb.IdxGYResource]*1.4 + cd.Scores[carddb.IdxFloodgate]*1.2 +
				cd.Scores[carddb.IdxBoardBreaker]*1.1 + synCount*0.55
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
				want = 1
			}
			pkg.mainCands = append(pkg.mainCands, comboCardCand{code: code, score: sc, want: want})
		}
	}
	return pkg
}

func buildFromArchetypeCombination(
	queries []string,
	catalog *DeckTypeCatalog,
	bl *Banlist,
	lookup *search.CardLookup,
	targetMain, targetExtra, targetSide int,
) (*Deck, string, string, map[uint32]int, []string) {
	stapleSet := make(map[uint32]bool)
	for _, c := range formatMainStaples(bl) {
		stapleSet[c] = true
	}
	for _, c := range formatExtraStaples(bl) {
		stapleSet[c] = true
	}
	for _, c := range formatSideStaples(bl) {
		stapleSet[c] = true
	}

	pkgs := make([]enginePackage, 0, len(queries))
	for _, q := range queries {
		pkgs = append(pkgs, resolveEnginePackage(q, catalog, bl, lookup, stapleSet))
	}

	// Cross-engine synergy boost: prioritize cards that bridge Engine i with Engine j (synergy edges, shared Attribute/Race/Level).
	for i := range pkgs {
		otherCards := make(map[uint32]bool)
		otherAttrs := make(map[uint32]int)
		otherRaces := make(map[uint64]int)
		otherLevels := make(map[uint32]int)
		for j := range pkgs {
			if i == j {
				continue
			}
			for code := range pkgs[j].cardSet {
				otherCards[code] = true
				if cd := lookup.Get(code); cd != nil && (cd.Type&protocol.TypeMonster) != 0 {
					if cd.Attribute != 0 {
						otherAttrs[cd.Attribute]++
					}
					if cd.Race != 0 {
						otherRaces[cd.Race]++
					}
					if lv := cd.Level & 0xff; lv > 0 && !isExtraCard(cd) {
						otherLevels[lv]++
					}
				}
			}
		}
		boostSlice := func(cands []comboCardCand) {
			for k := range cands {
				code := cands[k].code
				crossSyn := 0.0
				for dst, w := range lookup.SynergyAdj[code] {
					if otherCards[dst] {
						crossSyn += w * 1.5
					}
				}
				if crossSyn > 4.0 {
					crossSyn = 4.0
				}
				if cd := lookup.Get(code); cd != nil && (cd.Type&protocol.TypeMonster) != 0 {
					if otherAttrs[cd.Attribute] >= 2 {
						crossSyn += 0.35
					}
					if otherRaces[cd.Race] >= 2 {
						crossSyn += 0.35
					}
					if lv := cd.Level & 0xff; lv > 0 && !isExtraCard(cd) && otherLevels[lv] >= 2 {
						crossSyn += 0.35
					}
				}
				cands[k].score += crossSyn
			}
			sort.Slice(cands, func(a, b int) bool {
				if cands[a].score != cands[b].score {
					return cands[a].score > cands[b].score
				}
				return cands[a].code < cands[b].code
			})
		}
		boostSlice(pkgs[i].mainCands)
		boostSlice(pkgs[i].extraCands)
	}

	names := make([]string, 0, len(pkgs))
	for _, p := range pkgs {
		names = append(names, p.name)
	}
	deckTypeName := strings.Join(names, " + ")
	deck := &Deck{
		Name:  fmt.Sprintf("%s_%s", slugifyDeckType(strings.Join(names, "_")), bl.Format),
		Main:  make([]uint32, 0, targetMain),
		Extra: make([]uint32, 0, targetExtra),
		Side:  make([]uint32, 0, targetSide),
	}

	used := make(map[uint32]int)
	aliasCap := make(map[uint32]int)
	addCard := func(dst *[]uint32, limitLen int, code uint32, want int) int {
		if len(*dst) >= limitLen || want <= 0 {
			return 0
		}
		cd := lookup.Get(code)
		if cd == nil {
			return 0
		}
		maxLim := bl.MaxCopies(cd)
		if maxLim == 0 {
			return 0
		}
		key := cardAliasKey(cd)
		effCap := maxLim
		if prevCap, ok := aliasCap[key]; ok && prevCap < effCap {
			effCap = prevCap
		}
		rem := effCap - used[key]
		if rem <= 0 {
			return 0
		}
		if want > rem {
			want = rem
		}
		if room := limitLen - len(*dst); want > room {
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

	// Reserve balanced non-engine staple budget so combined engines fit cleanly into targetMain.
	stapleBudget := 10
	if len(pkgs) >= 3 {
		stapleBudget = 8
	}
	if targetMain >= 50 {
		stapleBudget += 2
	}
	engineTotal := targetMain - stapleBudget
	if engineTotal < 24 {
		engineTotal = 24
	}

	// Front-loaded engine share weights: primary archetype gets core share, secondary engines get splash shares.
	n := len(pkgs)
	weights := make([]float64, n)
	switch n {
	case 2:
		weights[0], weights[1] = 0.58, 0.42
	case 3:
		weights[0], weights[1], weights[2] = 0.44, 0.30, 0.26
	default:
		weights[0] = 0.36
		rem := (1.0 - weights[0]) / float64(n-1)
		for i := 1; i < n; i++ {
			weights[i] = rem
		}
	}

	// Pass 1: allocate each engine's core Main Deck share and pin its top starter/core card(s)
	// so optional GA optimization preserves the multi-archetype identity.
	comboMinCopies := make(map[uint32]int)
	engineMainAdded := make([]int, n)
	for i, pkg := range pkgs {
		budget := int(float64(engineTotal)*weights[i] + 0.5)
		if budget < 6 {
			budget = 6
		}
		capLen := len(deck.Main) + budget
		if capLen > engineTotal {
			capLen = engineTotal
		}
		pinned := 0
		for _, cand := range pkg.mainCands {
			if len(deck.Main) >= capLen {
				break
			}
			added := addCard(&deck.Main, capLen, cand.code, cand.want)
			engineMainAdded[i] += added
			if added > 0 && pinned < 2 {
				if comboMinCopies[cand.code] < 1 {
					comboMinCopies[cand.code] = 1
				}
				pinned++
			}
		}
	}

	// Pass 2: redistribute any leftover engine slots (when a compact splash engine needed fewer cards)
	// back to the primary archetype first, then remaining engines.
	for i, pkg := range pkgs {
		for _, cand := range pkg.mainCands {
			if len(deck.Main) >= engineTotal {
				break
			}
			added := addCard(&deck.Main, engineTotal, cand.code, cand.want)
			engineMainAdded[i] += added
		}
	}

	// Pass 3: top up Main Deck to targetMain with format-legal attribute/lock-compatible staples, then overflow engine cards.
	plannedExtra := make([]uint32, 0, len(deck.Extra)+15)
	plannedExtra = append(plannedExtra, deck.Extra...)
	for _, pkg := range pkgs {
		for _, cand := range pkg.extraCands {
			plannedExtra = append(plannedExtra, cand.code)
		}
	}
	compatDeck := &Deck{Main: deck.Main, Extra: plannedExtra, Side: deck.Side}
	for _, code := range FilterCompatibleStaples(formatMainStaples(bl), compatDeck, lookup) {
		if len(deck.Main) >= targetMain {
			break
		}
		compatDeck.Main = deck.Main
		if !StapleCompatibleWithDeck(code, compatDeck, lookup) {
			continue
		}
		addCard(&deck.Main, targetMain, code, 3)
	}
	for i, pkg := range pkgs {
		for _, cand := range pkg.mainCands {
			if len(deck.Main) >= targetMain {
				break
			}
			added := addCard(&deck.Main, targetMain, cand.code, 3)
			engineMainAdded[i] += added
		}
	}

	// Extra Deck: split proportionally across engines, then top up with remaining engine Extra & summonable staples.
	engineExtraAdded := make([]int, n)
	for i, pkg := range pkgs {
		eBudget := int(float64(targetExtra)*weights[i] + 0.5)
		if eBudget < 2 {
			eBudget = 2
		}
		capLen := len(deck.Extra) + eBudget
		if capLen > targetExtra {
			capLen = targetExtra
		}
		for _, cand := range pkg.extraCands {
			if len(deck.Extra) >= capLen {
				break
			}
			engineExtraAdded[i] += addCard(&deck.Extra, capLen, cand.code, cand.want)
		}
	}
	for i, pkg := range pkgs {
		for _, cand := range pkg.extraCands {
			if len(deck.Extra) >= targetExtra {
				break
			}
			engineExtraAdded[i] += addCard(&deck.Extra, targetExtra, cand.code, cand.want)
		}
	}
	extraCopies := catalogStapleCopies(catalog, bl, "extra")
	ac := buildMainDeckAuditContext(deck.Main, lookup)
	for _, code := range catalogExtraStaples(catalog, bl) {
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
		addCard(&deck.Extra, targetExtra, code, stapleWantCopies(extraCopies, code, 1))
	}

	// Side Deck: combine side cards from matched engines + format side staples.
	if targetSide > 0 {
		sideCopies := catalogStapleCopies(catalog, bl, "side")
		for _, pkg := range pkgs {
			for _, cw := range pkg.sideCands {
				if len(deck.Side) >= targetSide {
					break
				}
				addCard(&deck.Side, targetSide, cw.Code, cw.Copies)
			}
		}
		for _, code := range catalogSideStaples(catalog, bl) {
			if len(deck.Side) >= targetSide {
				break
			}
			addCard(&deck.Side, targetSide, code, stapleWantCopies(sideCopies, code, 3))
		}
	}

	var adjustments []string
	var parts []string
	for i, pkg := range pkgs {
		srcTag := "dynamic"
		if pkg.fromCat {
			srcTag = "meta"
		}
		parts = append(parts, fmt.Sprintf("%s (%dM/%dE, %s)", pkg.name, engineMainAdded[i], engineExtraAdded[i], srcTag))
		if engineMainAdded[i] == 0 && engineExtraAdded[i] == 0 {
			adjustments = append(adjustments, fmt.Sprintf("No legal cards matched archetype/engine %q on %s", pkg.name, bl.Name))
		}
	}
	adjustments = append(adjustments, fmt.Sprintf("Combined %d engines: %s + %d non-engine staples",
		len(pkgs), strings.Join(parts, " + "), len(deck.Main)-sumIntSlice(engineMainAdded)))

	return deck, deckTypeName, "multi_archetype_combo", comboMinCopies, adjustments
}

func sumIntSlice(xs []int) int {
	s := 0
	for _, x := range xs {
		s += x
	}
	return s
}

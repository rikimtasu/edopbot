package deckbuilder

import (
	"context"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"time"

	"edopbot/internal/carddb"
	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

// FreeformDeckConfig controls offline freeform theme deck construction built around
// Attribute, Monster Type (Race), Summoning Mechanic, and Playstyle.
type FreeformDeckConfig struct {
	Attribute       string   // e.g. "DARK", "LIGHT", "FIRE", "WATER", "EARTH", "WIND"
	Race            string   // e.g. "Dragon", "Spellcaster", "Warrior", "Fiend", "Machine", ...
	Mechanic        string   // "Synchro", "Xyz", "Fusion", "Link", "Ritual"
	Playstyle       string   // "Combo", "Midrange", "Control", "Going Second"
	Format          string   // "tcg", "ocg", "md", or "none"
	Banlist         *Banlist // Optional explicit banlist (overrides Format lookup if non-nil)
	TargetMainSize  int      // default 40 (clamped to [40..60])
	TargetExtraSize int      // default 15 (clamped to [0..15])
	TargetSideSize  int      // default 15 (0 for Master Duel, clamped to [0..15])
	Optimize        bool     // Run banlist-aware GA ratio optimization after assembly
	Generations     int      // GA generations when Optimize is true (default 25)
	SimHands        int      // Optional headless Turn-1 simulation hands (0 to skip)
	OppHandTrapRate float64  // Optional opponent hand-trap disruption rate (0.0..1.0)
	Seed            uint64   // Deterministic seed (0 defaults to 42)
}

// CardSuggestion represents one smart card addition/upgrade recommendation for a deck.
type CardSuggestion struct {
	Code         uint32   `json:"code"`
	Name         string   `json:"name"`
	JapaneseName string   `json:"japanese_name,omitempty"`
	Section      string   `json:"section"`       // "Main", "Extra", or "Side"
	Category     string   `json:"category"`      // "Synergy", "Starter", "Extender", "HandTrap", "BoardBreaker", "ExtraDeck", "Tech"
	Recommended  int      `json:"recommended"`   // suggested copies to add (1..3)
	CurrentCount int      `json:"current_count"` // current copies in deck
	MaxCopies    int      `json:"max_copies"`    // banlist legal limit (1..3)
	Score        float64  `json:"score"`
	Roles        []string `json:"roles,omitempty"`
	Reason       string   `json:"reason"`
}

// SwapSuggestion recommends a 1-click swap of a weaker/redundant card for a stronger legal card.
type SwapSuggestion struct {
	OutCode    uint32 `json:"out_code"`
	OutName    string `json:"out_name"`
	OutSection string `json:"out_section"`
	InCode     uint32 `json:"in_code"`
	InName     string `json:"in_name"`
	InSection  string `json:"in_section"`
	Reason     string `json:"reason"`
}

// DeckSuggestions holds smart card recommendations, 1-click swap ideas, and deck gap diagnostics.
type DeckSuggestions struct {
	Summary   string           `json:"summary"`
	GapNotes  []string         `json:"gap_notes,omitempty"`
	Additions []CardSuggestion `json:"additions"`
	Swaps     []SwapSuggestion `json:"swaps,omitempty"`
}

// RandomizeDeckConfig controls the offline coherent Deck Randomizer.
type RandomizeDeckConfig struct {
	Mode            string             // "any" (default), "archetype", "hybrid", or "freeform"
	Format          string             // "tcg", "ocg", "md", or "none"
	Banlist         *Banlist           // Optional explicit banlist (overrides Format lookup if non-nil)
	Locale          *OfflineLocaleData // Optional locale data for setcode labels & JP names
	TargetMainSize  int                // default 40 (clamped to [40..60])
	TargetExtraSize int                // default 15 (clamped to [0..15])
	TargetSideSize  int                // default 15 (0 for Master Duel, clamped to [0..15])
	Optimize        bool               // Run banlist-aware GA ratio optimization
	Generations     int                // GA generations when Optimize is true (default 25)
	SimHands        int                // Optional headless Turn-1 simulation hands (0 to skip)
	OppHandTrapRate float64            // Optional opponent hand-trap disruption rate (0.0..1.0)
	Seed            uint64             // Deterministic seed; when 0, seeded from time.Now().UnixNano()
}

// RandomizeDeckResult contains the newly randomized deck, theme summary, and smart suggestions.
type RandomizeDeckResult struct {
	Result       AutoBuildResult `json:"result"`
	ModeUsed     string          `json:"mode_used"`
	ThemeSummary string          `json:"theme_summary"`
	Suggestions  DeckSuggestions `json:"suggestions"`
}

var (
	freeformAttributes = []string{"DARK", "LIGHT", "EARTH", "WATER", "FIRE", "WIND"}
	freeformRaces      = []string{
		"Dragon", "Spellcaster", "Warrior", "Fiend", "Machine", "Cyberse",
		"Zombie", "Fairy", "Beast-Warrior", "Winged Beast", "Psychic", "Wyrm",
		"Plant", "Insect", "Rock", "Thunder", "Aqua", "Pyro", "Dinosaur", "Illusion",
	}
	freeformMechanics  = []string{"Synchro", "Xyz", "Fusion", "Link", "Ritual"}
	freeformPlaystyles = []string{"Combo", "Midrange", "Control", "Going Second"}
)

// Common generic mechanic enabler passcodes (always gated by bl.MaxCopies at runtime).
var (
	genericFusionSpells = []uint32{
		24094653, // Polymerization
		48130397, // Super Polymerization
		6205579,  // Parasite Fusioner / fallback checked in lookup
		45906428, // Miracle Fusion
		74063034, // Invocation
		1845204,  // Instant Fusion
		63845230, // Ready Fusion
		7394770,  // Brilliant Fusion
	}
	genericSuperPolyTargets = []uint32{
		54757758, // Mudragon of the Swamp
		11765832, // Garura, Wings of Resonant Life
		41209827, // Starving Venom Fusion Dragon
		900787,   // Predaplant Dragostapelia
		46986414, // fallback
	}
	genericRitualEnablers = []uint32{
		96729612, // Preparation of Rites
		13048472, // Pre-Preparation of Rites
		92919429, // Diviner of the Herald
		95492061, // Manju of the Ten Thousand Hands
		23401839, // Senju of the Thousand Hands
		79606837, // Herald of the Arc Light (Extra)
	}
)

func resolveBanlist(explicit *Banlist, banlists *BanlistCatalog, format string) *Banlist {
	if explicit != nil {
		return explicit
	}
	if banlists != nil {
		return banlists.Get(format)
	}
	return UnlimitedBanlist()
}

func normalizeDeckTargets(bl *Banlist, mainSz, extraSz, sideSz int) (int, int, int) {
	if mainSz <= 0 {
		mainSz = 40
	}
	if mainSz < 40 {
		mainSz = 40
	}
	if mainSz > 60 {
		mainSz = 60
	}
	if extraSz <= 0 || extraSz > 15 {
		extraSz = 15
	}
	if bl != nil && bl.Format == FormatMD {
		sideSz = 0
	} else if sideSz < 0 || sideSz > 15 {
		sideSz = 15
	}
	return mainSz, extraSz, sideSz
}

func normalizeMechanic(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "synchro":
		return "Synchro"
	case "xyz":
		return "Xyz"
	case "fusion":
		return "Fusion"
	case "link":
		return "Link"
	case "ritual":
		return "Ritual"
	default:
		return "Link"
	}
}

func normalizePlaystyle(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "combo":
		return "Combo"
	case "control", "stun", "trap":
		return "Control"
	case "going second", "going_second", "go2", "aggro", "otk", "breaker":
		return "Going Second"
	default:
		return "Midrange"
	}
}

// BuildFreeformDeck constructs a coherent, 100% banlist-legal deck offline around an
// Attribute + Monster Type (Race) + Summoning Mechanic + Playstyle theme.
func BuildFreeformDeck(
	ctx context.Context,
	lookup *search.CardLookup,
	banlists *BanlistCatalog,
	pool *ocgcore.WorkerPool,
	cfg FreeformDeckConfig,
) (AutoBuildResult, error) {
	if lookup == nil {
		return AutoBuildResult{}, fmt.Errorf("freeform: CardLookup is required")
	}

	bl := resolveBanlist(cfg.Banlist, banlists, cfg.Format)
	targetMain, targetExtra, targetSide := normalizeDeckTargets(bl, cfg.TargetMainSize, cfg.TargetExtraSize, cfg.TargetSideSize)

	seed := cfg.Seed
	if seed == 0 {
		seed = 42
	}
	rng := rand.New(rand.NewSource(int64(seed)))

	attrMask := parseAttributeFilter(cfg.Attribute)
	raceMask := parseRaceFilter(cfg.Race)
	mechanic := normalizeMechanic(cfg.Mechanic)
	playstyle := normalizePlaystyle(cfg.Playstyle)

	attrLabel := FormatAttribute(attrMask)
	if attrLabel == "" && strings.TrimSpace(cfg.Attribute) != "" {
		attrLabel = strings.ToUpper(strings.TrimSpace(cfg.Attribute))
	}
	raceLabel := FormatRace(raceMask)
	if raceLabel == "" && strings.TrimSpace(cfg.Race) != "" {
		raceLabel = strings.TrimSpace(cfg.Race)
	}

	var titleParts []string
	if attrLabel != "" {
		titleParts = append(titleParts, attrLabel)
	}
	if raceLabel != "" {
		titleParts = append(titleParts, raceLabel)
	}
	titleParts = append(titleParts, mechanic)
	themeTitle := fmt.Sprintf("%s (%s)", strings.Join(titleParts, " "), playstyle)

	// Deterministic sorted list of legal, non-alt-art cards in lookup.
	legalCards := make([]*carddb.CardRecord, 0, len(lookup.Cards))
	for _, cd := range lookup.Cards {
		if cd == nil || bl.MaxCopies(cd) == 0 {
			continue
		}
		if cd.Alias != 0 {
			if base := lookup.Get(cd.Alias); base != nil && bl.MaxCopies(base) > 0 {
				continue
			}
		}
		legalCards = append(legalCards, cd)
	}
	sort.Slice(legalCards, func(i, j int) bool { return legalCards[i].ID < legalCards[j].ID })

	attrLow := strings.ToLower(attrLabel)
	raceLow := strings.ToLower(raceLabel)
	mechLow := strings.ToLower(mechanic)

	// For Xyz decks, find the most populated legal Main monster level matching Attr/Race.
	xyzFocalLevel := uint32(4)
	if mechanic == "Xyz" {
		lvCounts := make(map[uint32]int)
		for _, cd := range legalCards {
			if (cd.Type&protocol.TypeMonster) == 0 || isExtraCard(cd) {
				continue
			}
			if (cd.Type & (protocol.TypeNormal | protocol.TypeRitual)) != 0 {
				continue
			}
			lv := cd.Level & 0xff
			if lv < 1 || lv > 10 {
				continue
			}
			w := 0
			if attrMask != 0 && cd.Attribute == attrMask {
				w += 2
			}
			if raceMask != 0 && (cd.Race&raceMask) != 0 {
				w += 2
			}
			if w >= 2 || (attrMask == 0 && raceMask == 0) {
				lvCounts[lv] += w
			}
		}
		bestLv := uint32(4)
		bestCnt := -1
		for lv := uint32(1); lv <= 10; lv++ {
			if c := lvCounts[lv]; c > bestCnt {
				bestCnt = c
				bestLv = lv
			}
		}
		if bestCnt > 0 {
			xyzFocalLevel = bestLv
		}
	}

	// Build a core seed set of monsters matching the theme so we can reward synergy-linked spells/traps.
	themeMonSet := make(map[uint32]bool)
	for _, cd := range legalCards {
		if (cd.Type&protocol.TypeMonster) == 0 || isExtraCard(cd) {
			continue
		}
		attrHit := attrMask == 0 || cd.Attribute == attrMask
		raceHit := raceMask == 0 || (cd.Race&raceMask) != 0
		if attrHit && raceHit {
			themeMonSet[cd.ID] = true
		}
	}
	if len(themeMonSet) < 8 {
		for _, cd := range legalCards {
			if (cd.Type&protocol.TypeMonster) == 0 || isExtraCard(cd) {
				continue
			}
			if (attrMask != 0 && cd.Attribute == attrMask) || (raceMask != 0 && (cd.Race&raceMask) != 0) {
				themeMonSet[cd.ID] = true
			}
		}
	}

	type freeCand struct {
		cd    *carddb.CardRecord
		score float64
		want  int
	}

	roleScore := func(cd *carddb.CardRecord) float64 {
		s := cd.Scores[carddb.IdxStarter]*3.2 +
			cd.Scores[carddb.IdxExtender]*2.5 +
			cd.Scores[carddb.IdxOmniNegate]*2.4 +
			cd.Scores[carddb.IdxNegate]*2.0 +
			cd.Scores[carddb.IdxQuickDisruption]*1.8 +
			cd.Scores[carddb.IdxDrawPower]*1.6 +
			cd.Scores[carddb.IdxGYResource]*1.4 +
			cd.Scores[carddb.IdxBoardBreaker]*1.3 +
			cd.Scores[carddb.IdxBossPayoff]*1.2
		switch playstyle {
		case "Combo":
			s += cd.Scores[carddb.IdxStarter]*1.4 + cd.Scores[carddb.IdxExtender]*1.5 + cd.Scores[carddb.IdxGYResource]*0.8
		case "Control":
			s += cd.Scores[carddb.IdxNegate]*1.3 + cd.Scores[carddb.IdxQuickDisruption]*1.4 + cd.Scores[carddb.IdxFloodgate]*1.5
			if (cd.Type & protocol.TypeTrap) != 0 {
				s += 0.9
			}
		case "Going Second":
			s += cd.Scores[carddb.IdxBoardBreaker]*1.8 + cd.Scores[carddb.IdxHandTrap]*1.0 + cd.Scores[carddb.IdxExtender]*0.8
			if (cd.Type&protocol.TypeMonster) != 0 && cd.ATK >= 2400 {
				s += 0.5
			}
		default: // Midrange
			s += cd.Scores[carddb.IdxStarter]*0.8 + cd.Scores[carddb.IdxQuickDisruption]*0.9 + cd.Scores[carddb.IdxHandTrap]*0.6
		}
		return s
	}

	var (
		mainCands  []freeCand
		tunerCands []freeCand
		fusionSp   []freeCand
		ritMonCand []freeCand
		ritSpCand  []freeCand
		extraCands []freeCand
	)

	for _, cd := range legalCards {
		isMon := (cd.Type & protocol.TypeMonster) != 0
		isSp := (cd.Type & protocol.TypeSpell) != 0
		isTr := (cd.Type & protocol.TypeTrap) != 0
		descLow := strings.ToLower(cd.Desc)

		if isExtraCard(cd) {
			attrHit := attrMask != 0 && cd.Attribute == attrMask
			raceHit := raceMask != 0 && (cd.Race&raceMask) != 0
			mechHit := false
			switch mechanic {
			case "Synchro":
				mechHit = (cd.Type & protocol.TypeSynchro) != 0
			case "Xyz":
				mechHit = (cd.Type & protocol.TypeXyz) != 0
			case "Fusion":
				mechHit = (cd.Type & protocol.TypeFusion) != 0
			case "Link":
				mechHit = (cd.Type & protocol.TypeLink) != 0
			case "Ritual":
				mechHit = (cd.Type & (protocol.TypeLink | protocol.TypeSynchro | protocol.TypeXyz)) != 0
			}
			sc := roleScore(cd) + float64(cd.ATK)/3500.0
			if mechHit {
				sc += 4.5
			}
			if attrHit {
				sc += 2.2
			}
			if raceHit {
				sc += 2.4
			}
			if attrHit && raceHit {
				sc += 1.6
			}
			if mechanic == "Xyz" && (cd.Type&protocol.TypeXyz) != 0 && (cd.Level&0xff) == xyzFocalLevel {
				sc += 2.5
			}
			synW := 0.0
			for dst, w := range lookup.SynergyAdj[cd.ID] {
				if themeMonSet[dst] {
					synW += w
				}
			}
			if synW > 4.0 {
				synW = 4.0
			}
			sc += synW * 0.7
			sc += rng.Float64() * 0.85
			want := 1
			if mechHit && (attrHit || raceHit) && (cd.Scores[carddb.IdxStarter] >= 0.5 || cd.Scores[carddb.IdxBossPayoff] >= 0.6) {
				want = 2
			}
			extraCands = append(extraCands, freeCand{cd: cd, score: sc, want: want})
			continue
		}

		// Main Deck card
		if universalStapleCodes[cd.ID] {
			continue // staples added in dedicated balanced pass
		}
		if isMon && (cd.Type&protocol.TypeNormal) != 0 {
			continue
		}

		attrHit := attrMask != 0 && cd.Attribute == attrMask
		raceHit := raceMask != 0 && (cd.Race&raceMask) != 0

		themeScore := 0.0
		if isMon {
			if attrHit && raceHit {
				themeScore += 5.5
			} else if attrHit {
				themeScore += 2.4
			} else if raceHit {
				themeScore += 2.6
			} else if attrMask == 0 && raceMask == 0 {
				themeScore += 2.0
			}
			lv := cd.Level & 0xff
			if (cd.Type&protocol.TypeRitual) == 0 && lv >= 1 && lv <= 4 {
				themeScore += 0.9
			}
			if mechanic == "Synchro" && (cd.Type&protocol.TypeTuner) != 0 {
				themeScore += 2.2
			}
			if mechanic == "Xyz" && lv == xyzFocalLevel {
				themeScore += 2.4
			}
			if mechanic == "Link" && lv <= 4 && (cd.RoleMask.Has(carddb.RoleStarter) || cd.RoleMask.Has(carddb.RoleExtender)) {
				themeScore += 1.6
			}
			if mechanic == "Ritual" && (cd.Type&protocol.TypeRitual) != 0 {
				themeScore += 3.5
			}
			if mechanic == "Fusion" && strings.Contains(descLow, "fusion") {
				themeScore += 2.2
			}
		} else if isSp || isTr {
			if attrLow != "" && strings.Contains(descLow, attrLow) {
				themeScore += 2.2
			}
			if raceLow != "" && strings.Contains(descLow, raceLow) {
				themeScore += 2.5
			}
			if strings.Contains(descLow, mechLow) {
				themeScore += 2.0
			}
			if mechanic == "Fusion" && strings.Contains(descLow, "fusion summon") {
				themeScore += 3.5
			}
			if mechanic == "Ritual" && (cd.Type&protocol.TypeRitual) != 0 {
				themeScore += 4.0
			}
			if mechanic == "Ritual" && strings.Contains(descLow, "ritual") {
				themeScore += 2.2
			}
		}

		synW := 0.0
		for dst, w := range lookup.SynergyAdj[cd.ID] {
			if themeMonSet[dst] {
				synW += w
			}
		}
		if synW > 6.0 {
			synW = 6.0
		}
		themeScore += synW * 0.65

		if themeScore < 2.0 {
			continue
		}

		totalScore := themeScore + roleScore(cd) + rng.Float64()*1.1
		want := 2
		if cd.RoleMask.Has(carddb.RoleStarter) || cd.Scores[carddb.IdxStarter] >= 0.45 || cd.Scores[carddb.IdxExtender] >= 0.5 {
			want = 3
		} else if isMon && (cd.Level&0xff) >= 7 && !cd.RoleMask.Has(carddb.RoleExtender) && (cd.Type&protocol.TypeRitual) == 0 {
			want = 1
		}
		cand := freeCand{cd: cd, score: totalScore, want: want}
		mainCands = append(mainCands, cand)

		if isMon && (cd.Type&protocol.TypeTuner) != 0 && (attrHit || raceHit || (attrMask == 0 && raceMask == 0)) {
			tunerCands = append(tunerCands, cand)
		}
		if isSp && strings.Contains(descLow, "fusion summon") {
			fusionSp = append(fusionSp, cand)
		}
		if isMon && (cd.Type&protocol.TypeRitual) != 0 {
			ritMonCand = append(ritMonCand, cand)
		}
		if isSp && (cd.Type&protocol.TypeRitual) != 0 {
			ritSpCand = append(ritSpCand, cand)
		}
	}

	sortCands := func(xs []freeCand) {
		sort.Slice(xs, func(i, j int) bool {
			if xs[i].score != xs[j].score {
				return xs[i].score > xs[j].score
			}
			return xs[i].cd.ID < xs[j].cd.ID
		})
	}
	sortCands(mainCands)
	sortCands(tunerCands)
	sortCands(fusionSp)
	sortCands(ritMonCand)
	sortCands(ritSpCand)
	sortCands(extraCands)

	deck := &Deck{
		Name:  fmt.Sprintf("freeform_%s_%s", slugifyDeckType(themeTitle), bl.Format),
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
		for i := 0; i < want; i++ {
			*dst = append(*dst, code)
		}
		used[key] += want
		aliasCap[key] = effCap
		return want
	}

	// Engine budget depends on playstyle (leaving room for compatible handtraps/staples).
	engineBudget := targetMain - 12
	switch playstyle {
	case "Combo":
		engineBudget = targetMain - 10
	case "Control":
		engineBudget = targetMain - 15
	case "Going Second":
		engineBudget = targetMain - 14
	}
	if engineBudget < 20 {
		engineBudget = 20
	}
	if engineBudget > targetMain {
		engineBudget = targetMain
	}

	// 1. Guarantee mechanic-essential cards first so the theme is mechanically playable.
	switch mechanic {
	case "Synchro":
		tunersAdded := 0
		for _, c := range tunerCands {
			if tunersAdded >= 6 {
				break
			}
			n := addCard(&deck.Main, engineBudget, c.cd.ID, min(c.want, 3))
			tunersAdded += n
		}
	case "Fusion":
		fSpAdded := 0
		for _, c := range fusionSp {
			if fSpAdded >= 4 {
				break
			}
			fSpAdded += addCard(&deck.Main, engineBudget, c.cd.ID, min(c.want, 2))
		}
		for _, code := range genericFusionSpells {
			if fSpAdded >= 5 {
				break
			}
			if cd := lookup.Get(code); cd != nil && !isExtraCard(cd) {
				fSpAdded += addCard(&deck.Main, engineBudget, code, 2)
			}
		}
	case "Ritual":
		rMonAdded := 0
		for _, c := range ritMonCand {
			if rMonAdded >= 5 {
				break
			}
			rMonAdded += addCard(&deck.Main, engineBudget, c.cd.ID, 2)
		}
		rSpAdded := 0
		for _, c := range ritSpCand {
			if rSpAdded >= 4 {
				break
			}
			rSpAdded += addCard(&deck.Main, engineBudget, c.cd.ID, 2)
		}
		for _, code := range genericRitualEnablers {
			if cd := lookup.Get(code); cd != nil && !isExtraCard(cd) {
				addCard(&deck.Main, engineBudget, code, 2)
			}
		}
	}

	// 2. Fill main theme engine from top scored theme candidates, pulling in direct synergy partners.
	for _, c := range mainCands {
		if len(deck.Main) >= engineBudget {
			break
		}
		added := addCard(&deck.Main, engineBudget, c.cd.ID, c.want)
		if added > 0 && len(deck.Main) < engineBudget {
			// Pull in 1 strong direct synergy Main card if legal & not yet added.
			bestPartner := uint32(0)
			bestW := 0.85
			for dst, w := range lookup.SynergyAdj[c.cd.ID] {
				if w < bestW {
					continue
				}
				pcd := lookup.Get(dst)
				if pcd == nil || isExtraCard(pcd) || bl.MaxCopies(pcd) == 0 || universalStapleCodes[dst] {
					continue
				}
				if (pcd.Type&protocol.TypeNormal) != 0 && w < 0.99 {
					continue
				}
				if used[cardAliasKey(pcd)] == 0 && (w > bestW || bestPartner == 0 || dst < bestPartner) {
					bestW = w
					bestPartner = dst
				}
			}
			if bestPartner != 0 {
				addCard(&deck.Main, engineBudget, bestPartner, 2)
			}
		}
	}

	// 3. Populate Extra Deck: synergy-mined Extra cards -> themed mechanic Extra -> compatible staples.
	_, synExtra := mineSynergyCandidates(deck.Main, lookup, bl)
	for _, code := range synExtra {
		if len(deck.Extra) >= targetExtra {
			break
		}
		addCard(&deck.Extra, targetExtra, code, 1)
	}
	if mechanic == "Fusion" {
		for _, code := range genericSuperPolyTargets {
			if len(deck.Extra) >= targetExtra {
				break
			}
			if cd := lookup.Get(code); cd != nil && isExtraCard(cd) {
				addCard(&deck.Extra, targetExtra, code, 1)
			}
		}
	}
	if mechanic == "Ritual" {
		if cd := lookup.Get(79606837); cd != nil && isExtraCard(cd) {
			addCard(&deck.Extra, targetExtra, 79606837, 2) // Herald of the Arc Light
		}
	}
	for _, c := range extraCands {
		if len(deck.Extra) >= targetExtra {
			break
		}
		addCard(&deck.Extra, targetExtra, c.cd.ID, c.want)
	}
	for _, code := range FilterCompatibleStaples(formatExtraStaples(bl), deck, lookup) {
		if len(deck.Extra) >= targetExtra {
			break
		}
		addCard(&deck.Extra, targetExtra, code, 1)
	}

	// 4. Fill remaining Main Deck slots with attribute/type-compatible format staples.
	compatStaples := FilterCompatibleStaples(formatMainStaples(bl), deck, lookup)
	for _, code := range compatStaples {
		if len(deck.Main) >= targetMain {
			break
		}
		want := 3
		if playstyle == "Combo" && len(deck.Main) >= targetMain-4 {
			want = 2
		}
		addCard(&deck.Main, targetMain, code, want)
	}

	// 5. Fallback pad if lookup is sparse/synthetic so Main always reaches targetMain legally.
	if len(deck.Main) < targetMain {
		for _, c := range mainCands {
			if len(deck.Main) >= targetMain {
				break
			}
			addCard(&deck.Main, targetMain, c.cd.ID, 3)
		}
	}
	if len(deck.Main) < targetMain {
		for _, cd := range legalCards {
			if len(deck.Main) >= targetMain {
				break
			}
			if isExtraCard(cd) {
				continue
			}
			addCard(&deck.Main, targetMain, cd.ID, 3)
		}
	}

	// Reject unsupported searchers before committing the combination. Use
	// the same ranked pool and alias limits, and recheck cascading losses.
	for {
		i, err := missingBuildTarget(deck, lookup)
		if err == nil {
			break
		}
		if i < 0 {
			return AutoBuildResult{}, err
		}
		used[cardAliasKey(lookup.Get(deck.Main[i]))]--
		deck.Main = append(deck.Main[:i], deck.Main[i+1:]...)
		for _, c := range mainCands {
			if requiredTarget.MatchString(strings.TrimSpace(c.cd.LowerDesc())) {
				continue
			}
			if addCard(&deck.Main, targetMain, c.cd.ID, 1) > 0 {
				break
			}
		}
		if len(deck.Main) < targetMain {
			return AutoBuildResult{}, err
		}
	}

	// 6. Populate Side Deck (skipped when targetSide == 0, e.g. Master Duel).
	if targetSide > 0 {
		for _, code := range FilterCompatibleStaples(formatSideStaples(bl), deck, lookup) {
			if len(deck.Side) >= targetSide {
				break
			}
			addCard(&deck.Side, targetSide, code, 3)
		}
	}

	// Optional banlist-aware GA optimization.
	var optRes *OptResult
	if cfg.Optimize {
		gens := cfg.Generations
		if gens < 5 {
			gens = 25
		}
		res, err := OptimizeRatios(ctx, deck, pool, lookup, OptConfig{
			TargetMainSize:    targetMain,
			Generations:       gens,
			SimHands:          cfg.SimHands,
			OppHandTrapRate:   cfg.OppHandTrapRate,
			AllowSynergySwaps: true,
			Seed:              seed,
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
	var adjustments []string
	if len(issues) > 0 {
		deck, adjustments = RepairDeckForBanlist(deck, lookup, bl)
		sortDeckSections(deck, lookup)
		issues = ValidateWithBanlist(deck, lookup, bl)
	}
	if err := checkBuildTargets(deck, lookup); err != nil {
		return AutoBuildResult{}, err
	}
	rep := AnalyzeDeck(deck, lookup)

	var simRep *Turn1Report
	if optRes != nil && optRes.AfterSim != nil {
		simRep = optRes.AfterSim
	} else if cfg.SimHands > 0 && pool != nil {
		s, err := SimulateTurn1(ctx, deck, pool, lookup, Turn1Config{
			Hands:           cfg.SimHands,
			Seed:            seed,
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
		DeckTypeName:       themeTitle,
		SourceMode:         "freeform_theme",
		Banlist:            bl.Summary(),
		Report:             rep,
		Sim:                simRep,
		OptResult:          optRes,
		ValidationIssues:   issues,
		BanlistAdjustments: adjustments,
	}, nil
}

// SuggestCardsForDeck analyzes a deck offline and returns banlist-legal upgrade/tech/extender
// additions, 1-click swap ideas, and deck gap diagnostics.
func SuggestCardsForDeck(
	deck *Deck,
	lookup *search.CardLookup,
	bl *Banlist,
	locale *OfflineLocaleData,
	limit int,
) DeckSuggestions {
	out := DeckSuggestions{
		Additions: []CardSuggestion{},
	}
	if deck == nil || lookup == nil {
		out.Summary = "No deck or card database available."
		return out
	}
	if bl == nil {
		bl = UnlimitedBanlist()
	}
	if limit <= 0 {
		limit = 12
	}
	if limit > 30 {
		limit = 30
	}

	rep := AnalyzeDeck(deck, lookup)

	// 1. Identify deck gap notes.
	needStarter := rep.GoingFirst5.AtLeast1Starter < 0.78 || rep.RoleCounts["Starter"] < 10
	needExtender := rep.RoleCounts["Extender"] < 6
	needHandTrap := rep.GoingFirst5.AtLeast1HandTrap < 0.60 || rep.RoleCounts["HandTrap"] < 8
	needBreaker := rep.RoleCounts["BoardBreaker"] < 2
	highBrick := rep.GoingFirst5.BrickHand > 0.12

	if needStarter {
		out.GapNotes = append(out.GapNotes, fmt.Sprintf("Starter density is %.0f%% going 1st (%d starters) — consider adding 2-3 more searchers or 1-card starters.", rep.GoingFirst5.AtLeast1Starter*100, rep.RoleCounts["Starter"]))
	}
	if needExtender {
		out.GapNotes = append(out.GapNotes, fmt.Sprintf("Only %d extenders detected — adding Special Summon extenders improves resilience through hand traps.", rep.RoleCounts["Extender"]))
	}
	if needHandTrap {
		out.GapNotes = append(out.GapNotes, fmt.Sprintf("Hand-trap coverage is %.0f%% going 1st (%d cards) — room for more format hand traps.", rep.GoingFirst5.AtLeast1HandTrap*100, rep.RoleCounts["HandTrap"]))
	}
	if needBreaker {
		out.GapNotes = append(out.GapNotes, "Low going-second board-breaker count — consider adding Droplet, Lightning Storm, or Evenly Matched (Main or Side).")
	}
	if highBrick {
		out.GapNotes = append(out.GapNotes, fmt.Sprintf("Opening brick risk is %.1f%% — consider trimming high-level bricks or garnets.", rep.GoingFirst5.BrickHand*100))
	}
	if len(deck.Extra) < 15 {
		out.GapNotes = append(out.GapNotes, fmt.Sprintf("Extra Deck has %d/15 cards — %d open toolbox slot(s) available.", len(deck.Extra), 15-len(deck.Extra)))
	}
	for _, g := range rep.Garnets {
		if g.Copies > 1 {
			out.GapNotes = append(out.GapNotes, fmt.Sprintf("Garnet %s is at %dx — trimming to 1x reduces opening dead draws.", g.Name, g.Copies))
		}
	}
	if len(rep.ExtraAudit.Warnings) > 0 {
		out.GapNotes = append(out.GapNotes, rep.ExtraAudit.Warnings[0])
	}

	// 2. Count current copies (by alias key) and profile dominant setcodes/attributes/races.
	aliasCount := make(map[uint32]int)
	exactCount := make(map[uint32]int)
	setcodeFreq := make(map[uint16]int)
	attrFreq := make(map[uint32]int)
	raceFreq := make(map[uint64]int)
	inDeckMainExtra := make(map[uint32]bool)

	recordCard := func(code uint32, mainOrExtra bool) {
		exactCount[code]++
		cd := lookup.Get(code)
		if cd == nil {
			return
		}
		aliasCount[cardAliasKey(cd)]++
		if !mainOrExtra {
			return
		}
		inDeckMainExtra[code] = true
		if universalStapleCodes[code] {
			return
		}
		for _, sc := range cd.Setcodes {
			if sc != 0 {
				setcodeFreq[sc&0x0fff]++
			}
		}
		if (cd.Type & protocol.TypeMonster) != 0 {
			if cd.Attribute != 0 {
				attrFreq[cd.Attribute]++
			}
			if cd.Race != 0 {
				raceFreq[cd.Race]++
			}
		}
	}
	for _, c := range deck.Main {
		recordCard(c, true)
	}
	for _, c := range deck.Extra {
		recordCard(c, true)
	}
	for _, c := range deck.Side {
		recordCard(c, false)
	}

	dominantSC := make(map[uint16]bool)
	for sc, freq := range setcodeFreq {
		if freq >= 3 {
			dominantSC[sc] = true
		}
	}
	var topAttr uint32
	topAttrCnt := 0
	for a, c := range attrFreq {
		if c > topAttrCnt || (c == topAttrCnt && (topAttr == 0 || a < topAttr)) {
			topAttrCnt = c
			topAttr = a
		}
	}
	var topRace uint64
	topRaceCnt := 0
	for r, c := range raceFreq {
		if c > topRaceCnt || (c == topRaceCnt && (topRace == 0 || r < topRace)) {
			topRaceCnt = c
			topRace = r
		}
	}

	prof := buildDeckStapleProfile(deck, lookup)
	candsByKey := make(map[uint32]CardSuggestion)

	consider := func(cd *carddb.CardRecord, score float64, category, reason, sectionOverride string) {
		if cd == nil || (cd.Type&(protocol.TypeToken|typeSkill)) != 0 {
			return
		}
		maxLim := bl.MaxCopies(cd)
		if maxLim == 0 {
			return
		}
		if !prof.compatible(cd.ID) {
			return
		}
		key := cardAliasKey(cd)
		if cd.Alias != 0 {
			if base := lookup.Get(cd.Alias); base != nil && bl.MaxCopies(base) > 0 {
				cd = base
				maxLim = bl.MaxCopies(cd)
			}
		}
		cur := aliasCount[key]
		rem := maxLim - cur
		if rem <= 0 {
			return
		}
		sec := sectionOverride
		if sec == "" {
			if isExtraCard(cd) {
				sec = "Extra"
			} else {
				sec = "Main"
			}
		}
		recCopies := 1
		if sec == "Main" {
			if cd.RoleMask.Has(carddb.RoleStarter) || cd.RoleMask.Has(carddb.RoleHandTrap) || cd.RoleMask.Has(carddb.RoleExtender) {
				recCopies = min(rem, 3)
			} else {
				recCopies = min(rem, 2)
			}
		}
		jaName := ""
		if locale != nil {
			if ja, ok := locale.GetJA(cd.ID); ok {
				jaName = ja.Name
			}
		}
		sug := CardSuggestion{
			Code:         cd.ID,
			Name:         cd.Name,
			JapaneseName: jaName,
			Section:      sec,
			Category:     category,
			Recommended:  recCopies,
			CurrentCount: cur,
			MaxCopies:    maxLim,
			Score:        score,
			Roles:        cd.RoleMask.Names(),
			Reason:       reason,
		}
		if prev, exists := candsByKey[key]; !exists || sug.Score > prev.Score {
			candsByKey[key] = sug
		}
	}

	// 3A. 1-hop synergy graph neighbors of current Main/Extra cards.
	synAccum := make(map[uint32]float64)
	synBestSrc := make(map[uint32]uint32)
	synBestW := make(map[uint32]float64)
	for src := range inDeckMainExtra {
		for dst, w := range lookup.SynergyAdj[src] {
			if w < 0.45 {
				continue
			}
			synAccum[dst] += w
			if w > synBestW[dst] || (w == synBestW[dst] && (synBestSrc[dst] == 0 || src < synBestSrc[dst])) {
				synBestW[dst] = w
				synBestSrc[dst] = src
			}
		}
	}
	for dst, sumW := range synAccum {
		cd := lookup.Get(dst)
		if cd == nil || (cd.Type&protocol.TypeNormal) != 0 {
			continue
		}
		if sumW > 6.0 {
			sumW = 6.0
		}
		sc := sumW*1.6 +
			cd.Scores[carddb.IdxStarter]*3.0 +
			cd.Scores[carddb.IdxExtender]*2.4 +
			cd.Scores[carddb.IdxOmniNegate]*2.5 +
			cd.Scores[carddb.IdxNegate]*2.0 +
			cd.Scores[carddb.IdxQuickDisruption]*1.8
		cat := "Synergy"
		if isExtraCard(cd) {
			cat = "ExtraDeck"
		} else if needStarter && cd.RoleMask.Has(carddb.RoleStarter) {
			sc += 1.8
			cat = "Starter"
		} else if needExtender && cd.RoleMask.Has(carddb.RoleExtender) {
			sc += 1.5
			cat = "Extender"
		}
		srcName := "deck core"
		if scd := lookup.Get(synBestSrc[dst]); scd != nil {
			srcName = scd.Name
		}
		reason := fmt.Sprintf("Strong offline synergy with %s", srcName)
		if exactCount[cd.ID] > 0 {
			reason = fmt.Sprintf("Bump copy count (currently %dx) — synergy with %s", exactCount[cd.ID], srcName)
		}
		consider(cd, sc, cat, reason, "")
	}

	// 3B. Same dominant archetype setcode cards not maxed out.
	if len(dominantSC) > 0 {
		for _, cd := range lookup.Cards {
			if cd == nil || (cd.Type&protocol.TypeNormal) != 0 {
				continue
			}
			hit := false
			for _, sc := range cd.Setcodes {
				if sc != 0 && dominantSC[sc&0x0fff] {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
			score := 3.5 + cd.Scores[carddb.IdxStarter]*3.2 + cd.Scores[carddb.IdxExtender]*2.5 +
				cd.Scores[carddb.IdxOmniNegate]*2.4 + cd.Scores[carddb.IdxQuickDisruption]*1.8
			cat := "Synergy"
			if isExtraCard(cd) {
				cat = "ExtraDeck"
			} else if cd.RoleMask.Has(carddb.RoleStarter) {
				cat = "Starter"
			} else if cd.RoleMask.Has(carddb.RoleExtender) {
				cat = "Extender"
			}
			consider(cd, score, cat, "In-archetype card matching your deck's setcode", "")
		}
	}

	// 3C. Compatible format staples (Hand Traps, Board Breakers, Extra Deck toolbox).
	for idx, code := range FilterCompatibleStaples(formatMainStaples(bl), deck, lookup) {
		cd := lookup.Get(code)
		if cd == nil {
			continue
		}
		sc := 4.4 - float64(idx)*0.12
		cat := "Tech"
		reason := "Compatible format staple"
		if cd.RoleMask.Has(carddb.RoleHandTrap) {
			cat = "HandTrap"
			reason = "Format hand trap compatible with your deck's attributes"
			if needHandTrap {
				sc += 2.2
			}
		} else if cd.RoleMask.Has(carddb.RoleBoardBreaker) {
			cat = "BoardBreaker"
			reason = "Going-second board breaker"
			if needBreaker {
				sc += 1.8
			}
		}
		consider(cd, sc, cat, reason, "Main")
	}

	for idx, code := range FilterCompatibleStaples(formatExtraStaples(bl), deck, lookup) {
		cd := lookup.Get(code)
		if cd == nil {
			continue
		}
		sc := 4.0 - float64(idx)*0.12
		if len(deck.Extra) < 15 {
			sc += 1.4
		}
		consider(cd, sc, "ExtraDeck", "Generic Extra Deck toolbox staple", "Extra")
	}

	// 3D. Same dominant Attribute + Race high-impact Main/Extra cards if still room.
	if topAttr != 0 || topRace != 0 {
		for _, cd := range lookup.Cards {
			if cd == nil || (cd.Type&protocol.TypeMonster) == 0 || (cd.Type&protocol.TypeNormal) != 0 {
				continue
			}
			if topAttr != 0 && cd.Attribute != topAttr {
				continue
			}
			if topRace != 0 && (cd.Race&topRace) == 0 {
				continue
			}
			rSc := cd.Scores[carddb.IdxStarter]*2.8 + cd.Scores[carddb.IdxExtender]*2.4 +
				cd.Scores[carddb.IdxOmniNegate]*2.4 + cd.Scores[carddb.IdxQuickDisruption]*1.8
			if rSc < 1.2 {
				continue
			}
			cat := "Tech"
			if isExtraCard(cd) {
				cat = "ExtraDeck"
			} else if cd.RoleMask.Has(carddb.RoleStarter) {
				cat = "Starter"
			} else if cd.RoleMask.Has(carddb.RoleExtender) {
				cat = "Extender"
			}
			label := strings.TrimSpace(FormatAttribute(topAttr) + " " + FormatRace(topRace))
			consider(cd, 2.5+rSc, cat, fmt.Sprintf("Matches deck's %s monster synergy", label), "")
		}
	}

	// 3E. Fallback for compact/synthetic lookup DBs so valid legal options are still surfaced.
	if len(candsByKey) < 4 {
		for _, cd := range lookup.Cards {
			if cd == nil || (cd.Type&(protocol.TypeToken|typeSkill)) != 0 {
				continue
			}
			rSc := 1.0 + cd.Scores[carddb.IdxStarter]*2.5 + cd.Scores[carddb.IdxExtender]*2.0 +
				cd.Scores[carddb.IdxHandTrap]*1.8 + cd.Scores[carddb.IdxBoardBreaker]*1.5
			cat := "Tech"
			if isExtraCard(cd) {
				cat = "ExtraDeck"
			}
			consider(cd, rSc, cat, "Format-legal card candidate", "")
		}
	}

	allSugs := make([]CardSuggestion, 0, len(candsByKey))
	for _, s := range candsByKey {
		allSugs = append(allSugs, s)
	}
	sort.Slice(allSugs, func(i, j int) bool {
		if allSugs[i].Score != allSugs[j].Score {
			return allSugs[i].Score > allSugs[j].Score
		}
		return allSugs[i].Code < allSugs[j].Code
	})

	// Diversify top suggestions so we include Main upgrades + Extra upgrades when both exist.
	mainSugs := make([]CardSuggestion, 0, limit)
	extraSugs := make([]CardSuggestion, 0, 4)
	for _, s := range allSugs {
		if s.Section == "Extra" {
			if len(extraSugs) < max(3, limit/3) {
				extraSugs = append(extraSugs, s)
			}
		} else {
			if len(mainSugs) < limit {
				mainSugs = append(mainSugs, s)
			}
		}
	}
	merged := make([]CardSuggestion, 0, limit)
	mainCap := limit - min(len(extraSugs), 3)
	for i := 0; i < len(mainSugs) && len(merged) < mainCap; i++ {
		merged = append(merged, mainSugs[i])
	}
	for i := 0; i < len(extraSugs) && len(merged) < limit; i++ {
		merged = append(merged, extraSugs[i])
	}
	for i := mainCap; i < len(mainSugs) && len(merged) < limit; i++ {
		merged = append(merged, mainSugs[i])
	}
	out.Additions = merged

	// 4. Generate 1-click Swap Suggestions pairing weakest/redundant Main cards with top Main additions.
	type cutCand struct {
		code   uint32
		name   string
		score  float64
		reason string
	}
	garnetSet := make(map[uint32]bool)
	for _, g := range rep.Garnets {
		if g.Copies > 1 {
			garnetSet[g.Code] = true
		}
	}
	var cuts []cutCand
	for _, cb := range rep.Cards {
		if !strings.EqualFold(cb.Section, "main") {
			continue
		}
		if garnetSet[cb.Code] {
			cuts = append(cuts, cutCand{
				code:   cb.Code,
				name:   cb.Name,
				score:  -10.0,
				reason: "extra garnet copy",
			})
			continue
		}
		utility := cb.Starter*4.5 + cb.Extender*3.0 + cb.HandTrap*2.6 + cb.Breaker*1.8 + float64(cb.SynergyHits)*0.65
		r := "flex slot"
		if cb.SynergyHits == 0 && cb.HandTrap == 0 {
			r = "low-synergy flex slot"
		} else if cb.Starter < 0.3 && cb.Extender < 0.3 {
			r = "non-starter tech/flex slot"
		}
		cuts = append(cuts, cutCand{
			code:   cb.Code,
			name:   cb.Name,
			score:  utility,
			reason: r,
		})
	}
	sort.Slice(cuts, func(i, j int) bool {
		if cuts[i].score != cuts[j].score {
			return cuts[i].score < cuts[j].score
		}
		return cuts[i].code < cuts[j].code
	})

	usedCut := make(map[uint32]bool)
	for _, add := range mainSugs {
		if len(out.Swaps) >= 4 {
			break
		}
		if add.CurrentCount > 0 {
			continue // prefer suggesting fresh card swaps first
		}
		for _, cut := range cuts {
			if usedCut[cut.code] || cut.code == add.Code {
				continue
			}
			usedCut[cut.code] = true
			out.Swaps = append(out.Swaps, SwapSuggestion{
				OutCode:    cut.code,
				OutName:    cut.name,
				OutSection: "Main",
				InCode:     add.Code,
				InName:     add.Name,
				InSection:  "Main",
				Reason:     fmt.Sprintf("Replace %s (%s) with %s (%s)", cut.name, cut.reason, add.Name, add.Category),
			})
			break
		}
	}

	if len(out.GapNotes) == 0 {
		out.Summary = fmt.Sprintf("Balanced build (%.0f%% Starter, %.0f%% HandTrap) · %d upgrade/tech ideas.",
			rep.GoingFirst5.AtLeast1Starter*100, rep.GoingFirst5.AtLeast1HandTrap*100, len(out.Additions))
	} else {
		out.Summary = fmt.Sprintf("%d deck note(s) · %d smart card suggestions & %d swap idea(s).",
			len(out.GapNotes), len(out.Additions), len(out.Swaps))
	}
	return out
}

// isCatalogEntryViable checks whether a meta catalog DeckTypeEntry is genuinely playable
// under bl (not dead/unsupported due to Forbidden core starters or format exclusivity).
func isCatalogEntryViable(dt *DeckTypeEntry, lookup *search.CardLookup, bl *Banlist) bool {
	if dt == nil || lookup == nil {
		return false
	}
	var weights []CardWeight
	switch bl.Format {
	case FormatMD:
		weights = dt.MDCards
	case FormatOCG:
		weights = dt.OCGCards
	default:
		weights = dt.TCGCards
	}
	// If format-specific breakdown is missing, fall back only if the cards are actually legal in bl.
	if len(weights) == 0 {
		weights = dt.TCGCards
	}
	if len(weights) == 0 {
		weights = dt.OCGCards
	}
	if len(weights) == 0 {
		weights = dt.MDCards
	}
	if len(weights) == 0 {
		return false
	}

	var (
		legalCoreUnique int
		legalCoreCopies int
		topCoreChecked  int
		topCoreDead     int
		starterChecked  int
		starterLegal    int
	)

	for _, cw := range weights {
		if cw.Code == 0 || universalStapleCodes[cw.Code] {
			continue
		}
		cd := lookup.Get(cw.Code)
		if cd == nil {
			if cw.Rate >= 55 && topCoreChecked < 6 {
				topCoreChecked++
				topCoreDead++
			}
			continue
		}
		lim := bl.MaxCopies(cd)
		isCore := cw.Rate >= 55 || topCoreChecked < 6
		if isCore && topCoreChecked < 6 {
			topCoreChecked++
			if lim == 0 {
				topCoreDead++
			}
		}
		if cd.RoleMask.Has(carddb.RoleStarter) && !isExtraCard(cd) && cw.Rate >= 45 {
			starterChecked++
			if lim > 0 {
				starterLegal++
			}
		}
		if lim > 0 {
			legalCoreUnique++
			copies := cw.Copies
			if copies <= 0 {
				copies = 1
			}
			if copies > lim {
				copies = lim
			}
			legalCoreCopies += copies
		}
	}

	// Reject archetypes whose core starters are Forbidden/unreleased in this format.
	if starterChecked > 0 && starterLegal == 0 {
		return false
	}
	if topCoreChecked >= 3 && topCoreDead*2 >= topCoreChecked {
		return false
	}
	return legalCoreUnique >= 6 && legalCoreCopies >= 12
}

type setcodeCandidate struct {
	setcode uint16
	name    string
	count   int
}

func collectViableSetcodes(lookup *search.CardLookup, bl *Banlist, locale *OfflineLocaleData) []setcodeCandidate {
	if lookup == nil {
		return nil
	}
	if locale == nil {
		locale = LoadOfflineLocaleData("", "", "")
	}
	type scStats struct {
		total   int
		main    int
		starter int
		seen    map[uint32]bool
	}
	stats := make(map[uint16]*scStats)
	for _, cd := range lookup.Cards {
		if cd == nil || bl.MaxCopies(cd) == 0 {
			continue
		}
		if (cd.Type & protocol.TypeNormal) != 0 {
			continue
		}
		key := cardAliasKey(cd)
		for _, rawSC := range cd.Setcodes {
			sc := rawSC & 0x0fff
			if sc == 0 {
				continue
			}
			st := stats[sc]
			if st == nil {
				st = &scStats{seen: make(map[uint32]bool)}
				stats[sc] = st
			}
			if st.seen[key] {
				continue
			}
			st.seen[key] = true
			st.total++
			if !isExtraCard(cd) {
				st.main++
			}
			if cd.RoleMask.Has(carddb.RoleStarter) || cd.RoleMask.Has(carddb.RoleExtender) {
				st.starter++
			}
		}
	}

	var out []setcodeCandidate
	for sc, st := range stats {
		if st.total < 6 || st.main < 4 {
			continue
		}
		if st.starter == 0 && st.total < 10 {
			continue
		}
		name := ""
		if locale != nil {
			name = strings.TrimSpace(locale.SetnamesEN[sc])
		}
		if name == "" {
			continue
		}
		out = append(out, setcodeCandidate{setcode: sc, name: name, count: st.total})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].setcode != out[j].setcode {
			return out[i].setcode < out[j].setcode
		}
		return out[i].name < out[j].name
	})
	return out
}

func isEngineNameViable(query string, catalog *DeckTypeCatalog, bl *Banlist, lookup *search.CardLookup, stapleSet map[uint32]bool) (enginePackage, bool) {
	if catalog != nil {
		if dt := catalog.Find(query); dt != nil {
			if !isCatalogEntryViable(dt, lookup, bl) {
				return enginePackage{}, false
			}
		}
	}
	pkg := resolveEnginePackage(query, catalog, bl, lookup, stapleSet)
	legalMain := 0
	for _, c := range pkg.mainCands {
		if cd := lookup.Get(c.code); cd != nil && bl.MaxCopies(cd) > 0 {
			legalMain++
		}
	}
	return pkg, legalMain >= 3 && (legalMain+len(pkg.extraCands)) >= 4
}

func enginePairCompatibility(a, b enginePackage, lookup *search.CardLookup) float64 {
	if strings.EqualFold(a.name, b.name) {
		return -100
	}
	lowA := strings.ToLower(a.name)
	lowB := strings.ToLower(b.name)
	if strings.Contains(lowA, lowB) || strings.Contains(lowB, lowA) {
		return -100
	}

	score := 1.0
	attrsA := make(map[uint32]int)
	racesA := make(map[uint64]int)
	levelsA := make(map[uint32]int)
	lockA := 0
	for code := range a.cardSet {
		cd := lookup.Get(code)
		if cd == nil {
			continue
		}
		if cd.RoleMask.Has(carddb.RoleLocksExtraDeck) {
			lockA++
		}
		if (cd.Type & protocol.TypeMonster) != 0 {
			if cd.Attribute != 0 {
				attrsA[cd.Attribute]++
			}
			if cd.Race != 0 {
				racesA[cd.Race]++
			}
			if !isExtraCard(cd) && (cd.Level&0xff) > 0 {
				levelsA[cd.Level&0xff]++
			}
		}
	}

	synLinks := 0.0
	sharedAttr := 0
	sharedRace := 0
	sharedLv := 0
	lockB := 0
	for code := range b.cardSet {
		if a.cardSet[code] {
			score -= 0.5 // heavy overlap means near-identical engine
		}
		for dst, w := range lookup.SynergyAdj[code] {
			if a.cardSet[dst] {
				synLinks += w
			}
		}
		cd := lookup.Get(code)
		if cd == nil {
			continue
		}
		if cd.RoleMask.Has(carddb.RoleLocksExtraDeck) {
			lockB++
		}
		if (cd.Type & protocol.TypeMonster) != 0 {
			if attrsA[cd.Attribute] >= 2 {
				sharedAttr++
			}
			if racesA[cd.Race] >= 2 {
				sharedRace++
			}
			if !isExtraCard(cd) && levelsA[cd.Level&0xff] >= 2 {
				sharedLv++
			}
		}
	}

	if synLinks > 5.0 {
		synLinks = 5.0
	}
	score += synLinks * 1.4
	if sharedAttr > 0 {
		score += 1.5
	}
	if sharedRace > 0 {
		score += 1.8
	}
	if sharedLv > 0 {
		score += 1.2
	}
	if lockA >= 3 && lockB >= 3 {
		score -= 3.5 // avoid clashing double-xenolock archetypes
	}
	return score
}

type freeformThemeRoll struct {
	attribute string
	race      string
	mechanic  string
	playstyle string
}

func rollPlayableFreeformTheme(lookup *search.CardLookup, bl *Banlist, rng *rand.Rand) freeformThemeRoll {
	type comboKey struct {
		attr string
		race string
	}
	counts := make(map[comboKey]int)
	tunerCounts := make(map[comboKey]int)
	ritualMonCounts := make(map[comboKey]int)
	extraMechCounts := make(map[string]int)

	hasRitualSpell := false
	hasFusionSpell := false

	for _, cd := range lookup.Cards {
		if cd == nil || bl.MaxCopies(cd) == 0 {
			continue
		}
		if (cd.Type & protocol.TypeSpell) != 0 {
			if (cd.Type & protocol.TypeRitual) != 0 {
				hasRitualSpell = true
			}
			if strings.Contains(strings.ToLower(cd.Desc), "fusion summon") {
				hasFusionSpell = true
			}
			continue
		}
		if (cd.Type & protocol.TypeMonster) == 0 {
			continue
		}
		if isExtraCard(cd) {
			if (cd.Type & protocol.TypeSynchro) != 0 {
				extraMechCounts["Synchro"]++
			}
			if (cd.Type & protocol.TypeXyz) != 0 {
				extraMechCounts["Xyz"]++
			}
			if (cd.Type & protocol.TypeFusion) != 0 {
				extraMechCounts["Fusion"]++
			}
			if (cd.Type & protocol.TypeLink) != 0 {
				extraMechCounts["Link"]++
			}
			continue
		}
		if (cd.Type & protocol.TypeNormal) != 0 {
			continue
		}
		a := FormatAttribute(cd.Attribute)
		r := FormatRace(cd.Race)
		if a == "" || r == "" {
			continue
		}
		k := comboKey{attr: a, race: r}
		counts[k]++
		if (cd.Type & protocol.TypeTuner) != 0 {
			tunerCounts[k]++
		}
		if (cd.Type & protocol.TypeRitual) != 0 {
			ritualMonCounts[k]++
		}
	}

	// Build candidate list of well-supported (Attribute, Race) pairs.
	var viablePairs []comboKey
	for _, a := range freeformAttributes {
		for _, r := range freeformRaces {
			k := comboKey{attr: a, race: r}
			if counts[k] >= 12 {
				viablePairs = append(viablePairs, k)
			}
		}
	}
	if len(viablePairs) == 0 {
		// Relax threshold for small/synthetic card databases.
		for _, a := range freeformAttributes {
			for _, r := range freeformRaces {
				k := comboKey{attr: a, race: r}
				if counts[k] >= 3 {
					viablePairs = append(viablePairs, k)
				}
			}
		}
	}
	if len(viablePairs) == 0 {
		// Ultimate fallback: pick any legal attribute/race present, or DARK Dragon.
		for k, c := range counts {
			if c > 0 {
				viablePairs = append(viablePairs, k)
			}
		}
		sort.Slice(viablePairs, func(i, j int) bool {
			if viablePairs[i].attr != viablePairs[j].attr {
				return viablePairs[i].attr < viablePairs[j].attr
			}
			return viablePairs[i].race < viablePairs[j].race
		})
	}

	chosenPair := comboKey{attr: "DARK", race: "Dragon"}
	if len(viablePairs) > 0 {
		chosenPair = viablePairs[rng.Intn(len(viablePairs))]
	}

	// Pick a playable mechanic supported by the pool.
	var playableMechs []string
	if extraMechCounts["Synchro"] >= 3 && tunerCounts[chosenPair] >= 2 {
		playableMechs = append(playableMechs, "Synchro")
	}
	if extraMechCounts["Xyz"] >= 3 {
		playableMechs = append(playableMechs, "Xyz")
	}
	if extraMechCounts["Fusion"] >= 3 && hasFusionSpell {
		playableMechs = append(playableMechs, "Fusion")
	}
	if extraMechCounts["Link"] >= 3 {
		playableMechs = append(playableMechs, "Link")
	}
	if hasRitualSpell && ritualMonCounts[chosenPair] >= 1 {
		playableMechs = append(playableMechs, "Ritual")
	}
	if len(playableMechs) == 0 {
		playableMechs = freeformMechanics
	}

	mech := playableMechs[rng.Intn(len(playableMechs))]
	style := freeformPlaystyles[rng.Intn(len(freeformPlaystyles))]
	return freeformThemeRoll{
		attribute: chosenPair.attr,
		race:      chosenPair.race,
		mechanic:  mech,
		playstyle: style,
	}
}

// RandomizeNewDeck generates a fresh, coherent, 100% banlist-legal deck offline in one of
// three modes ("archetype", "hybrid", "freeform", or "any" to roll among them) and computes
// smart upgrade/tech/swap suggestions via SuggestCardsForDeck.
func RandomizeNewDeck(
	ctx context.Context,
	lookup *search.CardLookup,
	catalog *DeckTypeCatalog,
	banlists *BanlistCatalog,
	pool *ocgcore.WorkerPool,
	cfg RandomizeDeckConfig,
) (RandomizeDeckResult, error) {
	if lookup == nil {
		return RandomizeDeckResult{}, fmt.Errorf("randomize: CardLookup is required")
	}

	bl := resolveBanlist(cfg.Banlist, banlists, cfg.Format)
	targetMain, targetExtra, targetSide := normalizeDeckTargets(bl, cfg.TargetMainSize, cfg.TargetExtraSize, cfg.TargetSideSize)

	seed := cfg.Seed
	if seed == 0 {
		seed = uint64(time.Now().UnixNano())
		if seed == 0 {
			seed = 1
		}
	}
	rng := rand.New(rand.NewSource(int64(seed)))

	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	switch mode {
	case "archetype", "hybrid", "freeform":
	case "", "any":
		modes := []string{"archetype", "hybrid", "freeform"}
		mode = modes[rng.Intn(len(modes))]
	default:
		return RandomizeDeckResult{}, fmt.Errorf("randomize: unsupported mode %q (want any, archetype, hybrid, or freeform)", cfg.Mode)
	}

	// Collect viable format-legal catalog archetypes.
	var viableCatalog []*DeckTypeEntry
	if catalog != nil {
		for i := range catalog.DeckTypes {
			dt := &catalog.DeckTypes[i]
			if isCatalogEntryViable(dt, lookup, bl) {
				viableCatalog = append(viableCatalog, dt)
			}
		}
	}
	var viableSetcodes []setcodeCandidate
	if mode == "archetype" || (mode == "hybrid" && len(viableCatalog) < 2) {
		viableSetcodes = collectViableSetcodes(lookup, bl, cfg.Locale)
	}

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

	var (
		buildRes     AutoBuildResult
		themeSummary string
		modeUsed     = mode
		err          error
	)

	buildAuto := func(deckType string, archetypes []string) (AutoBuildResult, error) {
		return AutoBuildDeck(ctx, lookup, catalog, banlists, pool, AutoBuildConfig{
			DeckType:        deckType,
			Archetypes:      archetypes,
			Format:          cfg.Format,
			Banlist:         bl,
			TargetMainSize:  targetMain,
			TargetExtraSize: targetExtra,
			TargetSideSize:  targetSide,
			Optimize:        cfg.Optimize,
			Generations:     cfg.Generations,
			SimHands:        cfg.SimHands,
			OppHandTrapRate: cfg.OppHandTrapRate,
			Seed:            seed,
		})
	}

	switch mode {
	case "archetype":
		pickedName := ""
		pickedLabel := ""
		// Prefer viable meta catalog archetypes (75% catalog / 25% setcode when both exist).
		useSetcode := len(viableCatalog) == 0 || (len(viableSetcodes) > 0 && rng.Intn(4) == 0)
		if !useSetcode && len(viableCatalog) > 0 {
			dt := viableCatalog[rng.Intn(len(viableCatalog))]
			pickedName = dt.Name
			pickedLabel = fmt.Sprintf("Archetype: %s", dt.Name)
		} else if len(viableSetcodes) > 0 {
			sc := viableSetcodes[rng.Intn(len(viableSetcodes))]
			pickedName = sc.name
			pickedLabel = fmt.Sprintf("Archetype: %s", sc.name)
		}

		if pickedName != "" {
			buildRes, err = buildAuto(pickedName, nil)
			if err != nil {
				return RandomizeDeckResult{}, err
			}
			themeSummary = pickedLabel
		} else {
			// Fallback to freeform if neither catalog nor setcodes have viable entries.
			modeUsed = "freeform"
			roll := rollPlayableFreeformTheme(lookup, bl, rng)
			buildRes, err = BuildFreeformDeck(ctx, lookup, banlists, pool, FreeformDeckConfig{
				Attribute:       roll.attribute,
				Race:            roll.race,
				Mechanic:        roll.mechanic,
				Playstyle:       roll.playstyle,
				Format:          cfg.Format,
				Banlist:         bl,
				TargetMainSize:  targetMain,
				TargetExtraSize: targetExtra,
				TargetSideSize:  targetSide,
				Optimize:        cfg.Optimize,
				Generations:     cfg.Generations,
				SimHands:        cfg.SimHands,
				OppHandTrapRate: cfg.OppHandTrapRate,
				Seed:            seed,
			})
			if err != nil {
				return RandomizeDeckResult{}, err
			}
			themeSummary = fmt.Sprintf("Freeform: %s %s %s (%s)", roll.attribute, roll.race, roll.mechanic, roll.playstyle)
		}

	case "hybrid":
		// Collect viable splash engines for this format.
		var viableSplash []enginePackage
		for _, eng := range PopularSplashEngines() {
			if pkg, ok := isEngineNameViable(eng, catalog, bl, lookup, stapleSet); ok {
				viableSplash = append(viableSplash, pkg)
			}
		}

		// Build candidate primary pool from viable catalog entries (or setcodes if catalog is empty).
		primaryNames := make([]string, 0, len(viableCatalog)+len(viableSetcodes))
		for _, dt := range viableCatalog {
			primaryNames = append(primaryNames, dt.Name)
		}
		if len(primaryNames) < 2 {
			for _, sc := range viableSetcodes {
				primaryNames = append(primaryNames, sc.name)
			}
		}

		var archA, archB string
		if len(primaryNames) >= 1 && (len(viableSplash) >= 1 || len(primaryNames) >= 2) {
			useSplash := len(viableSplash) > 0 && (len(primaryNames) < 2 || rng.Intn(10) < 6)
			bestCompat := -1e9
			trials := 12
			for t := 0; t < trials; t++ {
				nameA := primaryNames[rng.Intn(len(primaryNames))]
				pkgA, okA := isEngineNameViable(nameA, catalog, bl, lookup, stapleSet)
				if !okA {
					continue
				}
				var pkgB enginePackage
				var nameB string
				if useSplash {
					pkgB = viableSplash[rng.Intn(len(viableSplash))]
					nameB = pkgB.name
				} else {
					nameB = primaryNames[rng.Intn(len(primaryNames))]
					var okB bool
					pkgB, okB = isEngineNameViable(nameB, catalog, bl, lookup, stapleSet)
					if !okB {
						continue
					}
				}
				compat := enginePairCompatibility(pkgA, pkgB, lookup) + rng.Float64()*0.8
				if compat > bestCompat {
					bestCompat = compat
					archA = pkgA.name
					archB = nameB
				}
			}
		}

		if archA != "" && archB != "" && !strings.EqualFold(archA, archB) {
			buildRes, err = buildAuto("", []string{archA, archB})
			if err != nil {
				return RandomizeDeckResult{}, err
			}
			themeSummary = fmt.Sprintf("Hybrid: %s + %s", archA, archB)
		} else {
			// Graceful fallback if lookup lacks 2 distinct viable archetypes.
			modeUsed = "freeform"
			roll := rollPlayableFreeformTheme(lookup, bl, rng)
			buildRes, err = BuildFreeformDeck(ctx, lookup, banlists, pool, FreeformDeckConfig{
				Attribute:       roll.attribute,
				Race:            roll.race,
				Mechanic:        roll.mechanic,
				Playstyle:       roll.playstyle,
				Format:          cfg.Format,
				Banlist:         bl,
				TargetMainSize:  targetMain,
				TargetExtraSize: targetExtra,
				TargetSideSize:  targetSide,
				Optimize:        cfg.Optimize,
				Generations:     cfg.Generations,
				SimHands:        cfg.SimHands,
				OppHandTrapRate: cfg.OppHandTrapRate,
				Seed:            seed,
			})
			if err != nil {
				return RandomizeDeckResult{}, err
			}
			themeSummary = fmt.Sprintf("Freeform: %s %s %s (%s)", roll.attribute, roll.race, roll.mechanic, roll.playstyle)
		}

	case "freeform":
		roll := rollPlayableFreeformTheme(lookup, bl, rng)
		buildRes, err = BuildFreeformDeck(ctx, lookup, banlists, pool, FreeformDeckConfig{
			Attribute:       roll.attribute,
			Race:            roll.race,
			Mechanic:        roll.mechanic,
			Playstyle:       roll.playstyle,
			Format:          cfg.Format,
			Banlist:         bl,
			TargetMainSize:  targetMain,
			TargetExtraSize: targetExtra,
			TargetSideSize:  targetSide,
			Optimize:        cfg.Optimize,
			Generations:     cfg.Generations,
			SimHands:        cfg.SimHands,
			OppHandTrapRate: cfg.OppHandTrapRate,
			Seed:            seed,
		})
		if err != nil {
			return RandomizeDeckResult{}, err
		}
		themeSummary = fmt.Sprintf("Freeform: %s %s %s (%s)", roll.attribute, roll.race, roll.mechanic, roll.playstyle)
	}

	// Guarantee 100% banlist legality on the final deck.
	if len(buildRes.ValidationIssues) > 0 && buildRes.Deck != nil {
		repaired, notes := RepairDeckForBanlist(buildRes.Deck, lookup, bl)
		sortDeckSections(repaired, lookup)
		buildRes.Deck = repaired
		buildRes.YDK = FormatYDK(repaired)
		buildRes.Report = AnalyzeDeck(repaired, lookup)
		buildRes.ValidationIssues = ValidateWithBanlist(repaired, lookup, bl)
		buildRes.BanlistAdjustments = append(buildRes.BanlistAdjustments, notes...)
	}

	if err := checkBuildTargets(buildRes.Deck, lookup); err != nil {
		return RandomizeDeckResult{}, err
	}
	suggestions := SuggestCardsForDeck(buildRes.Deck, lookup, bl, cfg.Locale, 12)

	return RandomizeDeckResult{
		Result:       buildRes,
		ModeUsed:     modeUsed,
		ThemeSummary: themeSummary,
		Suggestions:  suggestions,
	}, nil
}

// SplashPreview reports the exact cards, bricks, lock conflicts, Normal Summon delta,
// and consistency impact of injecting a splash engine into a deck without mutating it.
type SplashPreview struct {
	EngineName        string     `json:"engine_name"`
	MainAdded         []CardRef  `json:"main_added"`
	ExtraAdded        []CardRef  `json:"extra_added"`
	MainSlotsNeeded   int        `json:"main_slots_needed"`
	ExtraSlotsNeeded  int        `json:"extra_slots_needed"`
	AddedBricks       []CardRef  `json:"added_bricks,omitempty"`
	LockConflicts     []string   `json:"lock_conflicts,omitempty"`
	NormalSummonDelta int        `json:"normal_summon_delta"`
	BeforeReport      DeckReport `json:"before_report"`
	AfterReport       DeckReport `json:"after_report"`
	StarterDelta      float64    `json:"starter_delta"`
	HandTrapDelta     float64    `json:"handtrap_delta"`
	BrickDelta        float64    `json:"brick_delta"`
	PreviewDeck       *Deck      `json:"-"`
	PreviewYDK        string     `json:"preview_ydk"`
	ValidationIssues  []string   `json:"validation_issues,omitempty"`
}

func isNormalSummonCard(cd *carddb.CardRecord) bool {
	if cd == nil || !isMainDeckMonster(cd) {
		return false
	}
	if (cd.Type & (protocol.TypeRitual | protocol.TypeSpSummon)) != 0 {
		return false
	}
	if (cd.Level&0xff) == 0 || (cd.Level&0xff) > 4 {
		return false
	}
	if cd.RoleMask.Has(carddb.RoleHandTrap) {
		return false
	}
	return cd.RoleMask.Has(carddb.RoleStarter) || strings.Contains(strings.ToLower(cd.Desc), "normal summoned")
}

// PreviewSplashEngine computes a non-destructive preview of splashing engineName into deck,
// reusing PopularSplashEngines() / resolveEnginePackage() and enforcing banlist limits.
func PreviewSplashEngine(
	deck *Deck,
	engineName string,
	lookup *search.CardLookup,
	catalog *DeckTypeCatalog,
	bl *Banlist,
) SplashPreview {
	out := SplashPreview{
		EngineName: strings.TrimSpace(engineName),
		MainAdded:  []CardRef{},
		ExtraAdded: []CardRef{},
	}
	if lookup == nil {
		out.LockConflicts = append(out.LockConflicts, "CardLookup is unavailable.")
		return out
	}
	if bl == nil {
		bl = UnlimitedBanlist()
	}
	if deck == nil {
		deck = &Deck{Name: "deck"}
	}

	out.BeforeReport = AnalyzeDeck(deck, lookup)

	// Clone deck so preview never mutates caller's deck.
	preview := &Deck{
		Name:  deck.Name,
		Main:  append([]uint32(nil), deck.Main...),
		Extra: append([]uint32(nil), deck.Extra...),
		Side:  append([]uint32(nil), deck.Side...),
	}

	if strings.TrimSpace(engineName) == "" {
		out.AfterReport = out.BeforeReport
		out.PreviewDeck = preview
		out.PreviewYDK = FormatYDK(preview)
		return out
	}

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

	pkg := resolveEnginePackage(engineName, catalog, bl, lookup, stapleSet)
	if pkg.name != "" {
		out.EngineName = pkg.name
	}

	// Track existing copy counts across Main/Extra/Side by alias key.
	usedAlias := make(map[uint32]int)
	countSlice := func(xs []uint32) {
		for _, code := range xs {
			if cd := lookup.Get(code); cd != nil {
				usedAlias[cardAliasKey(cd)]++
			}
		}
	}
	countSlice(preview.Main)
	countSlice(preview.Extra)
	countSlice(preview.Side)

	// Select compact Main Deck splash package (target 5..8 copies across top engine cards, capped to Main<=60).
	const (
		maxSplashMainCopies  = 8
		maxSplashMainUnique  = 5
		maxSplashExtraCopies = 4
		maxSplashExtraUnique = 4
	)

	mainRoom := 60 - len(preview.Main)
	if mainRoom < 0 {
		mainRoom = 0
	}
	mainBudget := min(maxSplashMainCopies, mainRoom)

	addedMainMap := make(map[uint32]int)
	for _, cand := range pkg.mainCands {
		if len(out.MainAdded) >= maxSplashMainUnique || out.MainSlotsNeeded >= mainBudget {
			break
		}
		cd := lookup.Get(cand.code)
		if cd == nil || isExtraCard(cd) {
			continue
		}
		lim := bl.MaxCopies(cd)
		if lim == 0 {
			continue
		}
		key := cardAliasKey(cd)
		rem := lim - usedAlias[key]
		if rem <= 0 {
			continue
		}
		want := cand.want
		if want <= 0 {
			want = 1
		}
		if want > rem {
			want = rem
		}
		if left := mainBudget - out.MainSlotsNeeded; want > left {
			want = left
		}
		if want <= 0 {
			continue
		}
		for i := 0; i < want; i++ {
			preview.Main = append(preview.Main, cd.ID)
		}
		usedAlias[key] += want
		addedMainMap[cd.ID] += want
		out.MainSlotsNeeded += want
		out.MainAdded = append(out.MainAdded, CardRef{
			Code:    cd.ID,
			Name:    cd.Name,
			Copies:  want,
			Section: "Main",
			Roles:   cd.RoleMask.Names(),
		})
	}

	// Select Extra Deck splash cards (up to 4 slots).
	var pendingExtra []CardRef
	for _, cand := range pkg.extraCands {
		if len(pendingExtra) >= maxSplashExtraUnique || out.ExtraSlotsNeeded >= maxSplashExtraCopies {
			break
		}
		cd := lookup.Get(cand.code)
		if cd == nil || !isExtraCard(cd) {
			continue
		}
		lim := bl.MaxCopies(cd)
		if lim == 0 {
			continue
		}
		key := cardAliasKey(cd)
		rem := lim - usedAlias[key]
		if rem <= 0 {
			continue
		}
		want := cand.want
		if want <= 0 {
			want = 1
		}
		if want > 2 {
			want = 2
		}
		if want > rem {
			want = rem
		}
		if left := maxSplashExtraCopies - out.ExtraSlotsNeeded; want > left {
			want = left
		}
		if want <= 0 {
			continue
		}
		usedAlias[key] += want
		out.ExtraSlotsNeeded += want
		pendingExtra = append(pendingExtra, CardRef{
			Code:    cd.ID,
			Name:    cd.Name,
			Copies:  want,
			Section: "Extra",
			Roles:   cd.RoleMask.Names(),
		})
	}

	// If Extra Deck would exceed 15, trim lowest-synergy existing Extra Deck cards to fit the splash.
	if len(preview.Extra)+out.ExtraSlotsNeeded > 15 {
		needTrim := len(preview.Extra) + out.ExtraSlotsNeeded - 15
		if needTrim > len(preview.Extra) {
			needTrim = len(preview.Extra)
		}
		if needTrim > 0 {
			// Score existing Extra cards by synergy with existing Main deck so generic flex slots are trimmed first.
			type exSlot struct {
				idx   int
				code  uint32
				score float64
			}
			mainSet := make(map[uint32]bool, len(deck.Main))
			for _, c := range deck.Main {
				mainSet[c] = true
			}
			slots := make([]exSlot, len(preview.Extra))
			for i, c := range preview.Extra {
				sc := 0.0
				for dst, w := range lookup.SynergyAdj[c] {
					if mainSet[dst] {
						sc += w
					}
				}
				if stapleSet[c] {
					sc -= 0.5
				}
				slots[i] = exSlot{idx: i, code: c, score: sc}
			}
			sort.SliceStable(slots, func(i, j int) bool {
				return slots[i].score < slots[j].score
			})
			dropIdx := make(map[int]bool, needTrim)
			for i := 0; i < needTrim; i++ {
				dropIdx[slots[i].idx] = true
			}
			kept := make([]uint32, 0, len(preview.Extra)-needTrim)
			for i, c := range preview.Extra {
				if !dropIdx[i] {
					kept = append(kept, c)
				}
			}
			preview.Extra = kept
			out.LockConflicts = append(out.LockConflicts,
				fmt.Sprintf("Extra Deck had %d/15 cards; preview trims %d flex Extra slot(s) to fit %d splash Extra card(s).",
					len(deck.Extra), needTrim, out.ExtraSlotsNeeded))
		}
	}
	for _, ref := range pendingExtra {
		for i := 0; i < ref.Copies && len(preview.Extra) < 15; i++ {
			preview.Extra = append(preview.Extra, ref.Code)
		}
		out.ExtraAdded = append(out.ExtraAdded, ref)
	}

	// Detect attribute/type/extra-deck lock conflicts against existing deck.
	beforeProf := buildDeckStapleProfile(deck, lookup)
	var (
		splashEffAttrs  uint32
		splashMonAttrs  uint32
		splashMonRaces  uint64
		splashLockCards []string
		deckLockCards   []string
		seenDeckLocks   = make(map[uint32]bool)
	)
	for _, c := range deck.Main {
		if cd := lookup.Get(c); cd != nil && cd.RoleMask.Has(carddb.RoleLocksExtraDeck) && !seenDeckLocks[c] {
			seenDeckLocks[c] = true
			deckLockCards = append(deckLockCards, cd.Name)
		}
	}
	for _, ref := range append(append([]CardRef(nil), out.MainAdded...), out.ExtraAdded...) {
		cd := lookup.Get(ref.Code)
		if cd == nil {
			continue
		}
		if cd.RoleMask.Has(carddb.RoleLocksExtraDeck) {
			splashLockCards = append(splashLockCards, cd.Name)
		}
		if (cd.Type & protocol.TypeMonster) != 0 {
			splashMonAttrs |= cd.Attribute
			splashMonRaces |= cd.Race
			if (cd.Type & protocol.TypeEffect) != 0 {
				splashEffAttrs |= cd.Attribute
			}
		}
	}

	const (
		impulseLocked = protocol.AttributeLight | protocol.AttributeEarth | protocol.AttributeWind
		purgeLocked   = protocol.AttributeDark | protocol.AttributeWater | protocol.AttributeFire
	)
	if beforeProf.seededMain[codeDominusImpulse] && (splashEffAttrs&impulseLocked) != 0 {
		out.LockConflicts = append(out.LockConflicts,
			"Attribute lock conflict: Dominus Impulse in your deck locks LIGHT/EARTH/WIND monster effects used by this splash engine.")
	}
	if beforeProf.seededMain[codeDominusPurge] && (splashEffAttrs&purgeLocked) != 0 {
		out.LockConflicts = append(out.LockConflicts,
			"Attribute lock conflict: Dominus Purge in your deck locks DARK/WATER/FIRE monster effects used by this splash engine.")
	}
	if beforeProf.seededMain[codeGozenMatch] && beforeProf.allMonAttrs != 0 && (splashMonAttrs & ^beforeProf.allMonAttrs) != 0 {
		out.LockConflicts = append(out.LockConflicts,
			"Attribute floodgate conflict: Gozen Match in your deck clashes with new Attribute(s) introduced by this splash.")
	}
	if beforeProf.seededMain[codeRivalryWarlords] && beforeProf.allMonRaces != 0 && (splashMonRaces & ^beforeProf.allMonRaces) != 0 {
		out.LockConflicts = append(out.LockConflicts,
			"Monster Type conflict: Rivalry of Warlords in your deck clashes with new Monster Type(s) introduced by this splash.")
	}
	if len(deckLockCards) > 0 && len(out.ExtraAdded) > 0 {
		sample := deckLockCards
		if len(sample) > 3 {
			sample = sample[:3]
		}
		out.LockConflicts = append(out.LockConflicts,
			fmt.Sprintf("Extra Deck lock conflict: existing deck card(s) (%s) lock Extra Deck summons — sequence splash Extra summons first.", strings.Join(sample, ", ")))
	}
	if len(splashLockCards) > 0 {
		sample := splashLockCards
		if len(sample) > 3 {
			sample = sample[:3]
		}
		out.LockConflicts = append(out.LockConflicts,
			fmt.Sprintf("Splash lock warning: %s applies an Extra Deck/type lock — verify turn sequencing with your main engine.", strings.Join(sample, ", ")))
	}

	sortDeckSections(preview, lookup)
	out.AfterReport = AnalyzeDeck(preview, lookup)
	out.ValidationIssues = ValidateWithBanlist(preview, lookup, bl)

	// Surface newly introduced Extra Deck audit warnings.
	beforeWarn := make(map[string]bool, len(out.BeforeReport.ExtraAudit.Warnings))
	for _, w := range out.BeforeReport.ExtraAudit.Warnings {
		beforeWarn[w] = true
	}
	for _, w := range out.AfterReport.ExtraAudit.Warnings {
		if !beforeWarn[w] {
			out.LockConflicts = append(out.LockConflicts, w)
		}
	}

	// Identify added bricks/garnets among the newly added Main cards.
	beforeGarnets := make(map[uint32]bool, len(out.BeforeReport.Garnets))
	for _, g := range out.BeforeReport.Garnets {
		beforeGarnets[g.Code] = true
	}
	afterGarnets := make(map[uint32]GarnetInfo, len(out.AfterReport.Garnets))
	for _, g := range out.AfterReport.Garnets {
		afterGarnets[g.Code] = g
	}
	for _, ref := range out.MainAdded {
		cd := lookup.Get(ref.Code)
		if cd == nil {
			continue
		}
		if g, isG := afterGarnets[ref.Code]; isG && !beforeGarnets[ref.Code] {
			ref.Reason = "Garnet referenced by engine card(s): " + strings.Join(g.ReferencedBy, ", ")
			out.AddedBricks = append(out.AddedBricks, ref)
			continue
		}
		if (cd.Type & protocol.TypeNormal) != 0 {
			ref.Reason = "Normal Monster soft-brick"
			out.AddedBricks = append(out.AddedBricks, ref)
			continue
		}
		isHighBrick := (cd.Type&protocol.TypeMonster) != 0 &&
			(cd.Type&protocol.TypeRitual) == 0 &&
			(cd.Level&0xff) >= 7 &&
			!cd.RoleMask.Has(carddb.RoleStarter) &&
			!cd.RoleMask.Has(carddb.RoleExtender) &&
			!cd.RoleMask.Has(carddb.RoleHandTrap)
		if isHighBrick {
			ref.Reason = fmt.Sprintf("Level %d high-level soft-brick", cd.Level&0xff)
			out.AddedBricks = append(out.AddedBricks, ref)
		}
	}

	// Normal Summon delta from added Main Deck monsters.
	for _, ref := range out.MainAdded {
		if isNormalSummonCard(lookup.Get(ref.Code)) {
			out.NormalSummonDelta += ref.Copies
		}
	}

	out.StarterDelta = out.AfterReport.GoingFirst5.AtLeast1Starter - out.BeforeReport.GoingFirst5.AtLeast1Starter
	out.HandTrapDelta = out.AfterReport.GoingFirst5.AtLeast1HandTrap - out.BeforeReport.GoingFirst5.AtLeast1HandTrap
	out.BrickDelta = out.AfterReport.GoingFirst5.BrickHand - out.BeforeReport.GoingFirst5.BrickHand
	out.PreviewDeck = preview
	out.PreviewYDK = FormatYDK(preview)
	return out
}

package deckbuilder

import (
	_ "embed"
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"strings"

	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

//go:embed assets/deck_types.json
var embeddedDeckTypesJSON []byte

// CardWeight represents one card's historical play frequency and typical copy count in a DeckType.
type CardWeight struct {
	Code   uint32  `json:"c"`
	Copies int     `json:"n"`
	Rate   float64 `json:"r"` // percentage (0..100)
}

// DeckTypeEntry describes a meta deck archetype from Yu-Gi-Oh Meta (TCG/OCG),
// Master Duel Meta (MD), YGOPRODeck, and Road of the King (OCG CS reports).
type DeckTypeEntry struct {
	ID         string       `json:"id"`
	Name       string       `json:"name"`
	TCGTops    int          `json:"tcg_tops"`
	OCGTops    int          `json:"ocg_tops"`
	ROTKTops   int          `json:"rotk_tops,omitempty"`
	ROTKShare  float64      `json:"rotk_share,omitempty"`
	T3Tops     int          `json:"t3_tops"`
	MDTops     int          `json:"md_tops,omitempty"`
	MDPower    float64      `json:"md_power,omitempty"`
	AvgMainTCG int          `json:"avg_main_tcg,omitempty"`
	AvgMainOCG int          `json:"avg_main_ocg,omitempty"`
	AvgMainMD  int          `json:"avg_main_md,omitempty"`
	TCGCards   []CardWeight `json:"tcg_cards,omitempty"`
	OCGCards   []CardWeight `json:"ocg_cards,omitempty"`
	MDCards    []CardWeight `json:"md_cards,omitempty"`
	TCGSide    []CardWeight `json:"tcg_side,omitempty"`
	OCGSide    []CardWeight `json:"ocg_side,omitempty"`
}

// DeckTypeSummary is the lightweight UI/CLI metadata for a deck type (without full card weight arrays).
type DeckTypeSummary struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	TCGTops    int      `json:"tcg_tops"`
	OCGTops    int      `json:"ocg_tops"`
	ROTKTops   int      `json:"rotk_tops,omitempty"`
	ROTKShare  float64  `json:"rotk_share,omitempty"`
	T3Tops     int      `json:"t3_tops"`
	MDTops     int      `json:"md_tops"`
	MDPower    float64  `json:"md_power"`
	AvgMainTCG int      `json:"avg_main_tcg"`
	AvgMainOCG int      `json:"avg_main_ocg"`
	AvgMainMD  int      `json:"avg_main_md"`
	Formats    []string `json:"formats"`
}

// MetaStaples stores format-wide high-frequency non-engine/tech staples aggregated
// from YGOPRODeck tournament top cuts and MyCard Arena OCG ranked ladder analytics.
type MetaStaples struct {
	TCGMain  []CardWeight `json:"tcg_main,omitempty"`
	TCGSide  []CardWeight `json:"tcg_side,omitempty"`
	OCGMain  []CardWeight `json:"ocg_main,omitempty"`
	OCGExtra []CardWeight `json:"ocg_extra,omitempty"`
	OCGSide  []CardWeight `json:"ocg_side,omitempty"`
}

// MyCardDeckStat records OCG ranked ladder volume and Going-1st / Going-2nd win rates
// from MyCard Arena analytics.
type MyCardDeckStat struct {
	Name     string  `json:"name"`
	Count    int     `json:"count"`
	FirstWR  float64 `json:"first_wr"`
	SecondWR float64 `json:"second_wr"`
}

// ROTKArchetypeStat records one archetype's OCG CS top-cut count and metagame share
// parsed from a Road of the King OCG Metagame Report.
type ROTKArchetypeStat struct {
	Name  string  `json:"name"`
	Slug  string  `json:"slug,omitempty"`
	Tops  int     `json:"tops"`
	Share float64 `json:"share"` // percentage (0..100)
}

// ROTKReportSummary stores metadata and top-cut breakdown from a Road of the King
// OCG Metagame Report (Japan / China Mainland CS tournament aggregation).
type ROTKReportSummary struct {
	Title       string              `json:"title"`
	URL         string              `json:"url,omitempty"`
	Date        string              `json:"date,omitempty"`
	TotalDecks  int                 `json:"total_decks"`
	Tournaments int                 `json:"tournaments,omitempty"`
	Breakdown   []ROTKArchetypeStat `json:"breakdown,omitempty"`
}

// DeckTypeCatalog holds all offline deck-type entries.
type DeckTypeCatalog struct {
	GeneratedAt      string              `json:"generated_at"`
	Source           string              `json:"source"`
	DeckTypes        []DeckTypeEntry     `json:"deck_types"`
	MetaStaples      *MetaStaples        `json:"meta_staples,omitempty"`
	MyCardArchetypes []MyCardDeckStat    `json:"mycard_archetypes,omitempty"`
	ROTKReports      []ROTKReportSummary `json:"rotk_reports,omitempty"`

	byID   map[string]*DeckTypeEntry
	byName map[string]*DeckTypeEntry
}

var catalogSlugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slugifyDeckType(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = catalogSlugRe.ReplaceAllString(s, "-")
	return strings.Trim(s, "-")
}

// LoadDeckTypeCatalog loads the offline deck-type catalog. If path is non-empty and exists on disk,
// it loads from disk; otherwise it uses the embedded offline snapshot.
func LoadDeckTypeCatalog(path string) (*DeckTypeCatalog, error) {
	raw := embeddedDeckTypesJSON
	if path != "" {
		if diskRaw, err := os.ReadFile(path); err == nil && len(diskRaw) > 0 {
			raw = diskRaw
		}
	}
	var cat DeckTypeCatalog
	if err := json.Unmarshal(raw, &cat); err != nil {
		return nil, err
	}
	cat.byID = make(map[string]*DeckTypeEntry, len(cat.DeckTypes))
	cat.byName = make(map[string]*DeckTypeEntry, len(cat.DeckTypes))
	for i := range cat.DeckTypes {
		dt := &cat.DeckTypes[i]
		cat.byID[strings.ToLower(dt.ID)] = dt
		cat.byName[strings.ToLower(dt.Name)] = dt
	}
	return &cat, nil
}

// Find resolves a deck type by exact slug/ID, exact name, or substring match.
func (c *DeckTypeCatalog) Find(query string) *DeckTypeEntry {
	if c == nil || strings.TrimSpace(query) == "" {
		return nil
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if dt, ok := c.byID[q]; ok {
		return dt
	}
	if dt, ok := c.byName[q]; ok {
		return dt
	}
	if dt, ok := c.byID[slugifyDeckType(q)]; ok {
		return dt
	}
	// Prefix match before contains match
	for i := range c.DeckTypes {
		if strings.HasPrefix(strings.ToLower(c.DeckTypes[i].Name), q) {
			return &c.DeckTypes[i]
		}
	}
	for i := range c.DeckTypes {
		if strings.Contains(strings.ToLower(c.DeckTypes[i].Name), q) {
			return &c.DeckTypes[i]
		}
	}
	return nil
}

// Summaries returns deck types sorted by popularity/power in the selected format ("tcg", "ocg", "md", or "all").
func (c *DeckTypeCatalog) Summaries(format string) []DeckTypeSummary {
	if c == nil {
		return nil
	}
	norm := NormalizeFormat(format)
	out := make([]DeckTypeSummary, 0, len(c.DeckTypes))
	for _, dt := range c.DeckTypes {
		var fmts []string
		if len(dt.TCGCards) > 0 || dt.TCGTops > 0 {
			fmts = append(fmts, FormatTCG)
		}
		if len(dt.OCGCards) > 0 || dt.OCGTops > 0 {
			fmts = append(fmts, FormatOCG)
		}
		if len(dt.MDCards) > 0 || dt.MDTops > 0 || dt.MDPower > 0 {
			fmts = append(fmts, FormatMD)
		}
		avgTCG := dt.AvgMainTCG
		if avgTCG < 40 || avgTCG > 60 {
			avgTCG = 40
		}
		avgOCG := dt.AvgMainOCG
		if avgOCG < 40 || avgOCG > 60 {
			avgOCG = 40
		}
		avgMD := dt.AvgMainMD
		if avgMD < 40 || avgMD > 60 {
			avgMD = 40
		}
		out = append(out, DeckTypeSummary{
			ID:         dt.ID,
			Name:       dt.Name,
			TCGTops:    dt.TCGTops,
			OCGTops:    dt.OCGTops,
			ROTKTops:   dt.ROTKTops,
			ROTKShare:  dt.ROTKShare,
			T3Tops:     dt.T3Tops,
			MDTops:     dt.MDTops,
			MDPower:    dt.MDPower,
			AvgMainTCG: avgTCG,
			AvgMainOCG: avgOCG,
			AvgMainMD:  avgMD,
			Formats:    fmts,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		switch norm {
		case FormatTCG:
			if out[i].TCGTops != out[j].TCGTops {
				return out[i].TCGTops > out[j].TCGTops
			}
			if out[i].T3Tops != out[j].T3Tops {
				return out[i].T3Tops > out[j].T3Tops
			}
			return out[i].OCGTops > out[j].OCGTops
		case FormatOCG:
			if out[i].OCGTops != out[j].OCGTops {
				return out[i].OCGTops > out[j].OCGTops
			}
			if out[i].ROTKShare != out[j].ROTKShare {
				return out[i].ROTKShare > out[j].ROTKShare
			}
			if out[i].T3Tops != out[j].T3Tops {
				return out[i].T3Tops > out[j].T3Tops
			}
			return out[i].TCGTops > out[j].TCGTops
		case FormatMD:
			if out[i].MDPower != out[j].MDPower {
				return out[i].MDPower > out[j].MDPower
			}
			if out[i].MDTops != out[j].MDTops {
				return out[i].MDTops > out[j].MDTops
			}
			return (out[i].TCGTops + out[i].OCGTops) > (out[j].TCGTops + out[j].OCGTops)
		default:
			si := out[i].TCGTops + out[i].OCGTops + out[i].MDTops
			sj := out[j].TCGTops + out[j].OCGTops + out[j].MDTops
			if si != sj {
				return si > sj
			}
			return out[i].Name < out[j].Name
		}
	})
	return out
}

// MetaStaplePool returns the format-appropriate Main Deck meta staple weights
// (MyCard Arena OCG ladder or YGOPRODeck TCG tournament staples).
func (c *DeckTypeCatalog) MetaStaplePool(format string) []CardWeight {
	if c == nil || c.MetaStaples == nil {
		return nil
	}
	switch NormalizeFormat(format) {
	case FormatOCG:
		if len(c.MetaStaples.OCGMain) > 0 {
			return c.MetaStaples.OCGMain
		}
		return c.MetaStaples.TCGMain
	default:
		if len(c.MetaStaples.TCGMain) > 0 {
			return c.MetaStaples.TCGMain
		}
		return c.MetaStaples.OCGMain
	}
}

// BuildOppDeckProfiles materializes archetype -> Main Deck card-list profiles from the offline
// catalog for live shadow-state ISMCTS opponent deck inference.
func (c *DeckTypeCatalog) BuildOppDeckProfiles(lookup *search.CardLookup, format string) map[string][]uint32 {
	if c == nil || len(c.DeckTypes) == 0 {
		return nil
	}
	const extraMask = protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink
	fmtNorm := NormalizeFormat(format)
	staples := c.MetaStaplePool(fmtNorm)
	profiles := make(map[string][]uint32, len(c.DeckTypes))
	for i := range c.DeckTypes {
		dt := &c.DeckTypes[i]
		var weights []CardWeight
		switch fmtNorm {
		case FormatOCG:
			weights = dt.OCGCards
		case FormatMD:
			weights = dt.MDCards
		default:
			weights = dt.TCGCards
		}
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
			continue
		}
		cards := make([]uint32, 0, 50)
		seen := make(map[uint32]bool, len(weights))
		mainCount := 0
		for _, cw := range weights {
			if cw.Code == 0 {
				continue
			}
			isExtra := false
			if lookup != nil {
				cd := lookup.Get(cw.Code)
				if cd == nil {
					continue
				}
				isExtra = (cd.Type & extraMask) != 0
			}
			copies := cw.Copies
			if copies <= 0 {
				copies = 1
			}
			if copies > 3 {
				copies = 3
			}
			seen[cw.Code] = true
			for k := 0; k < copies; k++ {
				cards = append(cards, cw.Code)
				if !isExtra {
					mainCount++
				}
			}
		}
		// Backfill sparse tournament profiles with format-wide non-engine staples (hand traps /
		// board breakers from MyCard Arena OCG or YGOPRODeck TCG) so shadow-state sampling
		// reflects realistic competitive disruption density.
		if mainCount < 35 && len(staples) > 0 {
			for _, st := range staples {
				if mainCount >= 40 {
					break
				}
				if st.Code == 0 || seen[st.Code] {
					continue
				}
				if lookup != nil {
					cd := lookup.Get(st.Code)
					if cd == nil || (cd.Type&extraMask) != 0 {
						continue
					}
				}
				copies := st.Copies
				if copies <= 0 {
					copies = 1
				}
				if copies > 3 {
					copies = 3
				}
				seen[st.Code] = true
				for k := 0; k < copies && mainCount < 40; k++ {
					cards = append(cards, st.Code)
					mainCount++
				}
			}
		}
		if len(cards) > 0 {
			profiles[dt.Name] = cards
		}
	}
	return profiles
}

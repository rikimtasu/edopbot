package deckbuilder

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"edopbot/internal/protocol"
)

// ygpDeckRecord mirrors one item returned by ygoprodeck.com/api/decks/getDecks.php.
type ygpDeckRecord struct {
	DeckName            string `json:"deck_name"`
	Format              string `json:"format"`
	MainDeck            string `json:"main_deck"`
	ExtraDeck           string `json:"extra_deck"`
	SideDeck            string `json:"side_deck"`
	TournamentName      string `json:"tournamentName"`
	TournamentPlacement string `json:"tournamentPlacement"`
}

type ygpCardAccum struct {
	weightedDecks  float64
	weightedCopies float64
}

type ygpTournamentAgg struct {
	Slug        string
	Name        string
	DeckCount   int
	WeightSum   float64
	MainSizeSum float64
	MainCards   []CardWeight
	SideCards   []CardWeight
}

// myCardSingleCard mirrors one entry in sapi.moecube.com:444/ygopro/analytics/single/type.
type myCardSingleCard struct {
	ID        uint32          `json:"id"`
	Category  string          `json:"category"`
	Frequency json.RawMessage `json:"frequency"`
	Numbers   json.RawMessage `json:"numbers"`
	PutOne    json.RawMessage `json:"putone"`
	PutTwo    json.RawMessage `json:"puttwo"`
	PutThree  json.RawMessage `json:"putthree"`
}

type myCardSingleResponse struct {
	Monster []myCardSingleCard `json:"monster"`
	Spell   []myCardSingleCard `json:"spell"`
	Trap    []myCardSingleCard `json:"trap"`
	Side    []myCardSingleCard `json:"side"`
	Ex      []myCardSingleCard `json:"ex"`
}

type myCardMatchupSide struct {
	Win  json.RawMessage `json:"win"`
	Draw json.RawMessage `json:"draw"`
	Lose json.RawMessage `json:"lose"`
}

type myCardDeckRecord struct {
	Name    string          `json:"name"`
	Count   json.RawMessage `json:"count"`
	Matchup struct {
		First  myCardMatchupSide `json:"first"`
		Second myCardMatchupSide `json:"second"`
	} `json:"matchup"`
}

type myCardAnalyticsData struct {
	OCGMain    []CardWeight
	OCGExtra   []CardWeight
	OCGSide    []CardWeight
	Archetypes []MyCardDeckStat
	CardCount  int
}

func placementWeight(placement string) float64 {
	p := strings.ToLower(strings.TrimSpace(placement))
	switch {
	case strings.Contains(p, "winner") || strings.Contains(p, "1st"):
		return 1.5
	case strings.Contains(p, "runner") || strings.Contains(p, "2nd"):
		return 1.3
	case strings.Contains(p, "top 4") || strings.Contains(p, "3rd") || strings.Contains(p, "4th"):
		return 1.15
	default:
		return 1.0
	}
}

func parseJSONPasscodeList(raw string, byID map[uint32]string) []uint32 {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" || raw == "[]" {
		return nil
	}
	var strList []string
	if err := json.Unmarshal([]byte(raw), &strList); err == nil {
		out := make([]uint32, 0, len(strList))
		for _, s := range strList {
			v, err := strconv.ParseUint(strings.TrimSpace(s), 10, 32)
			if err != nil || v == 0 {
				continue
			}
			code := uint32(v)
			if len(byID) > 0 {
				if _, ok := byID[code]; !ok {
					continue
				}
			}
			out = append(out, code)
		}
		return out
	}
	var numList []uint32
	if err := json.Unmarshal([]byte(raw), &numList); err == nil {
		out := make([]uint32, 0, len(numList))
		for _, code := range numList {
			if code == 0 {
				continue
			}
			if len(byID) > 0 {
				if _, ok := byID[code]; !ok {
					continue
				}
			}
			out = append(out, code)
		}
		return out
	}
	return nil
}

func parseFlexibleInt(raw json.RawMessage) int {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if s == "" || s == "null" {
		return 0
	}
	if v, err := strconv.Atoi(s); err == nil {
		return v
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return int(math.Round(f))
	}
	return 0
}

func finalizeYGPWeights(acc map[uint32]*ygpCardAccum, totalWeight float64, minRate float64, maxItems int) []CardWeight {
	if totalWeight <= 0 || len(acc) == 0 {
		return nil
	}
	out := make([]CardWeight, 0, len(acc))
	for code, a := range acc {
		if a.weightedDecks <= 0 {
			continue
		}
		rate := (a.weightedDecks / totalWeight) * 100.0
		if rate < minRate {
			continue
		}
		copies := int(math.Round(a.weightedCopies / a.weightedDecks))
		if copies < 1 {
			copies = 1
		}
		if copies > 3 {
			copies = 3
		}
		out = append(out, CardWeight{
			Code:   code,
			Copies: copies,
			Rate:   math.Round(rate*10) / 10,
		})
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
	if maxItems > 0 && len(out) > maxItems {
		out = out[:maxItems]
	}
	return out
}

var (
	ygpBracketMetaRe = regexp.MustCompile(`(?i)\[(?:tcg|ocg|md|master\s*duel|top\s*\d+|1st|2nd|3rd|winner|runner[-\s]?up|post[-\s][^\]]+|\d{4})\]`)
	ygpParenMetaRe   = regexp.MustCompile(`(?i)\((?:tcg|ocg|md|top\s*\d+|\d+(?:st|nd|rd|th)\s*(?:place)?|winner|runner[-\s]?up|ycs[^)]*|wcq[^)]*|regional[^)]*|post[-\s][^)]*|\d{4})\)`)
	ygpLeadNoiseRe   = regexp.MustCompile(`(?i)^\s*(?:(?:\d+(?:st|nd|rd|th)\s+place|top\s+\d+|winner|runner[-\s]?up|tcg|ocg|ycs\s+[a-z0-9]+|wcq\s+[a-z0-9]+|20\d\d)\s*[-–—:|/]*\s*)+`)
	ygpTrailNoiseRe  = regexp.MustCompile(`(?i)\s*[-–—:|/]+\s*(?:(?:\d+(?:st|nd|rd|th)\s+place|top\s+\d+|winner|runner[-\s]?up|tcg|ocg|regional(?:s)?|ycs(?:\s+[a-z0-9]+)?|wcq(?:\s+[a-z0-9]+)?|20\d\d)(?:\s*[-–—:|/]*\s*))+$`)
	ygpMultiSpaceRe  = regexp.MustCompile(`\s+`)
)

// cleanYGOPRODeckName strips common tournament/placement/format noise from YGOPRODeck
// deck titles (e.g. "[TCG] Maliss - 1st Place YCS" -> "Maliss") while preserving the
// original name if stripping would leave an empty string.
func cleanYGOPRODeckName(raw string) string {
	orig := strings.TrimSpace(raw)
	if orig == "" {
		return ""
	}
	s := ygpBracketMetaRe.ReplaceAllString(orig, " ")
	s = ygpParenMetaRe.ReplaceAllString(s, " ")
	s = ygpLeadNoiseRe.ReplaceAllString(s, " ")
	s = ygpTrailNoiseRe.ReplaceAllString(s, " ")
	s = ygpMultiSpaceRe.ReplaceAllString(s, " ")
	s = strings.Trim(s, " -–—:|/")
	if len(s) < 2 {
		return orig
	}
	return s
}

type ygpFetchResult struct {
	Aggs        []ygpTournamentAgg
	StapleMain  []CardWeight
	StapleExtra []CardWeight
	StapleSide  []CardWeight
	TotalDecks  int
}

// fetchYGOPRODeckTournaments fetches recent competitive tournament decklists from
// ygoprodeck.com/api/decks/getDecks.php for a given format ("Tournament Meta Decks"
// or "Tournament Meta Decks OCG"), returning per-archetype aggregations plus format-wide
// top Main, Extra, and Side staple weights.
func fetchYGOPRODeckTournaments(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	format string,
	pages int,
	minRate float64,
	byID map[uint32]string,
) (*ygpFetchResult, error) {
	if pages <= 0 {
		pages = 5
	}
	const pageSize = 20
	base := strings.TrimRight(baseURL, "/")

	type archBucket struct {
		name      string
		decks     int
		weightSum float64
		mainSum   float64
		mainAcc   map[uint32]*ygpCardAccum
		sideAcc   map[uint32]*ygpCardAccum
	}
	buckets := make(map[string]*archBucket)
	globalMain := make(map[uint32]*ygpCardAccum)
	globalExtra := make(map[uint32]*ygpCardAccum)
	globalSide := make(map[uint32]*ygpCardAccum)
	totalDecks := 0
	totalWeight := 0.0

	for p := 0; p < pages; p++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		q := url.Values{}
		q.Set("format", format)
		q.Set("num", strconv.Itoa(pageSize))
		q.Set("offset", strconv.Itoa(p*pageSize))
		u := fmt.Sprintf("%s/api/decks/getDecks.php?%s", base, q.Encode())
		body, err := fetchURL(ctx, client, u)
		if err != nil {
			if totalDecks > 0 {
				break
			}
			return nil, err
		}
		var batch []ygpDeckRecord
		if err := json.Unmarshal(body, &batch); err != nil {
			if totalDecks > 0 {
				break
			}
			return nil, err
		}
		if len(batch) == 0 {
			break
		}

		for _, rec := range batch {
			name := cleanYGOPRODeckName(rec.DeckName)
			slug := slugifyDeckType(name)
			if slug == "" {
				continue
			}
			mainCards := parseJSONPasscodeList(rec.MainDeck, byID)
			extraCards := parseJSONPasscodeList(rec.ExtraDeck, byID)
			sideCards := parseJSONPasscodeList(rec.SideDeck, byID)
			if len(mainCards) < 5 {
				continue
			}

			w := placementWeight(rec.TournamentPlacement)
			totalDecks++
			totalWeight += w

			b := buckets[slug]
			if b == nil {
				b = &archBucket{
					name:    name,
					mainAcc: make(map[uint32]*ygpCardAccum),
					sideAcc: make(map[uint32]*ygpCardAccum),
				}
				buckets[slug] = b
			}
			b.decks++
			b.weightSum += w
			b.mainSum += float64(len(mainCards)) * w

			// Count main+extra per deck for archetype breakdown, main/extra separately for global staples.
			mainCounts := make(map[uint32]int, len(mainCards)+len(extraCards))
			for _, c := range mainCards {
				mainCounts[c]++
			}
			for c, cnt := range mainCounts {
				ga := globalMain[c]
				if ga == nil {
					ga = &ygpCardAccum{}
					globalMain[c] = ga
				}
				ga.weightedDecks += w
				ga.weightedCopies += float64(cnt) * w
			}
			extraCounts := make(map[uint32]int, len(extraCards))
			for _, c := range extraCards {
				extraCounts[c]++
				mainCounts[c]++
			}
			for c, cnt := range extraCounts {
				ge := globalExtra[c]
				if ge == nil {
					ge = &ygpCardAccum{}
					globalExtra[c] = ge
				}
				ge.weightedDecks += w
				ge.weightedCopies += float64(cnt) * w
			}
			for c, cnt := range mainCounts {
				a := b.mainAcc[c]
				if a == nil {
					a = &ygpCardAccum{}
					b.mainAcc[c] = a
				}
				a.weightedDecks += w
				a.weightedCopies += float64(cnt) * w
			}

			sideCounts := make(map[uint32]int, len(sideCards))
			for _, c := range sideCards {
				sideCounts[c]++
			}
			for c, cnt := range sideCounts {
				a := b.sideAcc[c]
				if a == nil {
					a = &ygpCardAccum{}
					b.sideAcc[c] = a
				}
				a.weightedDecks += w
				a.weightedCopies += float64(cnt) * w

				ga := globalSide[c]
				if ga == nil {
					ga = &ygpCardAccum{}
					globalSide[c] = ga
				}
				ga.weightedDecks += w
				ga.weightedCopies += float64(cnt) * w
			}
		}

		if len(batch) < pageSize {
			break
		}
	}

	aggs := make([]ygpTournamentAgg, 0, len(buckets))
	for slug, b := range buckets {
		mc := finalizeYGPWeights(b.mainAcc, b.weightSum, minRate, 65)
		if len(mc) < 5 {
			continue
		}
		sc := finalizeYGPWeights(b.sideAcc, b.weightSum, minRate, 20)
		aggs = append(aggs, ygpTournamentAgg{
			Slug:        slug,
			Name:        b.name,
			DeckCount:   b.decks,
			WeightSum:   b.weightSum,
			MainSizeSum: b.mainSum,
			MainCards:   mc,
			SideCards:   sc,
		})
	}
	sort.SliceStable(aggs, func(i, j int) bool {
		if aggs[i].DeckCount != aggs[j].DeckCount {
			return aggs[i].DeckCount > aggs[j].DeckCount
		}
		return aggs[i].Name < aggs[j].Name
	})

	return &ygpFetchResult{
		Aggs:        aggs,
		StapleMain:  finalizeYGPWeights(globalMain, totalWeight, 12.0, 40),
		StapleExtra: finalizeYGPWeights(globalExtra, totalWeight, 10.0, 30),
		StapleSide:  finalizeYGPWeights(globalSide, totalWeight, 10.0, 30),
		TotalDecks:  totalDecks,
	}, nil
}

func blendCardWeights(existing []CardWeight, existingWeight float64, incoming []CardWeight, incomingWeight float64, minRate float64, maxItems int) []CardWeight {
	if len(existing) == 0 {
		return incoming
	}
	if len(incoming) == 0 {
		return existing
	}
	if existingWeight <= 0 {
		existingWeight = 1
	}
	if incomingWeight <= 0 {
		incomingWeight = 1
	}
	totalW := existingWeight + incomingWeight

	type merged struct {
		rateSum   float64
		copySum   float64
		copyDenom float64
	}
	byCode := make(map[uint32]*merged, len(existing)+len(incoming))
	for _, cw := range existing {
		m := byCode[cw.Code]
		if m == nil {
			m = &merged{}
			byCode[cw.Code] = m
		}
		m.rateSum += cw.Rate * existingWeight
		m.copySum += float64(cw.Copies) * existingWeight
		m.copyDenom += existingWeight
	}
	for _, cw := range incoming {
		m := byCode[cw.Code]
		if m == nil {
			m = &merged{}
			byCode[cw.Code] = m
		}
		m.rateSum += cw.Rate * incomingWeight
		m.copySum += float64(cw.Copies) * incomingWeight
		m.copyDenom += incomingWeight
	}

	out := make([]CardWeight, 0, len(byCode))
	for code, m := range byCode {
		rate := m.rateSum / totalW
		if rate < minRate {
			continue
		}
		copies := int(math.Round(m.copySum / m.copyDenom))
		if copies < 1 {
			copies = 1
		}
		if copies > 3 {
			copies = 3
		}
		out = append(out, CardWeight{
			Code:   code,
			Copies: copies,
			Rate:   math.Round(rate*10) / 10,
		})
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
	if maxItems > 0 && len(out) > maxItems {
		out = out[:maxItems]
	}
	return out
}

func blendAvgMain(oldAvg int, oldW float64, newAvg int, newW float64) int {
	if newAvg < 40 || newAvg > 60 {
		newAvg = 40
	}
	if oldAvg < 40 || oldAvg > 60 || oldW <= 0 {
		return newAvg
	}
	if newW <= 0 {
		return oldAvg
	}
	blended := int(math.Round((float64(oldAvg)*oldW + float64(newAvg)*newW) / (oldW + newW)))
	if blended < 40 {
		blended = 40
	}
	if blended > 60 {
		blended = 60
	}
	return blended
}

func mergeYGOPRODeckIntoCatalog(
	bySlug map[string]*DeckTypeEntry,
	order *[]string,
	aggs []ygpTournamentAgg,
	isOCG bool,
	minRate float64,
) {
	// Cap historical weight when blending card ratios so fresh tournament tech
	// isn't completely drowned out by huge multi-month sample counts.
	const maxHistoricalBlendWeight = 80.0

	for _, agg := range aggs {
		avgMain := 40
		if agg.WeightSum > 0 {
			avgMain = int(math.Round(agg.MainSizeSum / agg.WeightSum))
		}
		if avgMain < 40 || avgMain > 60 {
			avgMain = 40
		}
		targetSlug := resolveCatalogSlug(agg.Name, bySlug)
		if targetSlug == "" {
			targetSlug = agg.Slug
		}
		if existing := bySlug[targetSlug]; existing != nil {
			if isOCG {
				oldW := math.Min(float64(existing.OCGTops), maxHistoricalBlendWeight)
				existing.OCGCards = blendCardWeights(existing.OCGCards, oldW, agg.MainCards, agg.WeightSum, minRate, 65)
				existing.OCGSide = blendCardWeights(existing.OCGSide, oldW, agg.SideCards, agg.WeightSum, minRate, 20)
				existing.AvgMainOCG = blendAvgMain(existing.AvgMainOCG, oldW, avgMain, agg.WeightSum)
				existing.OCGTops += agg.DeckCount
			} else {
				oldW := math.Min(float64(existing.TCGTops), maxHistoricalBlendWeight)
				existing.TCGCards = blendCardWeights(existing.TCGCards, oldW, agg.MainCards, agg.WeightSum, minRate, 65)
				existing.TCGSide = blendCardWeights(existing.TCGSide, oldW, agg.SideCards, agg.WeightSum, minRate, 20)
				existing.AvgMainTCG = blendAvgMain(existing.AvgMainTCG, oldW, avgMain, agg.WeightSum)
				existing.TCGTops += agg.DeckCount
			}
			continue
		}

		entry := &DeckTypeEntry{
			ID:   agg.Slug,
			Name: agg.Name,
		}
		if isOCG {
			entry.OCGTops = agg.DeckCount
			entry.AvgMainOCG = avgMain
			entry.OCGCards = agg.MainCards
			entry.OCGSide = agg.SideCards
		} else {
			entry.TCGTops = agg.DeckCount
			entry.AvgMainTCG = avgMain
			entry.TCGCards = agg.MainCards
			entry.TCGSide = agg.SideCards
		}
		bySlug[agg.Slug] = entry
		*order = append(*order, agg.Slug)
	}
}

func convertMyCardSingleList(cards []myCardSingleCard, byID map[uint32]string, maxItems int) []CardWeight {
	if len(cards) == 0 {
		return nil
	}
	maxNum := 0
	for _, c := range cards {
		if n := parseFlexibleInt(c.Numbers); n > maxNum {
			maxNum = n
		}
	}
	if maxNum <= 0 {
		return nil
	}
	seen := make(map[uint32]bool, len(cards))
	out := make([]CardWeight, 0, len(cards))
	for _, c := range cards {
		if c.ID == 0 || seen[c.ID] {
			continue
		}
		if len(byID) > 0 {
			if _, ok := byID[c.ID]; !ok {
				continue
			}
		}
		nums := parseFlexibleInt(c.Numbers)
		if nums <= 0 {
			continue
		}
		p1 := parseFlexibleInt(c.PutOne)
		p2 := parseFlexibleInt(c.PutTwo)
		p3 := parseFlexibleInt(c.PutThree)
		copies := 1
		bestCnt := p1
		if p2 > bestCnt {
			copies = 2
			bestCnt = p2
		}
		if p3 > bestCnt {
			copies = 3
		}
		if bestCnt == 0 {
			freq := parseFlexibleInt(c.Frequency)
			if freq > 0 {
				copies = int(math.Round(float64(freq) / float64(nums)))
				if copies < 1 {
					copies = 1
				}
				if copies > 3 {
					copies = 3
				}
			}
		}
		rate := math.Round((float64(nums)/float64(maxNum))*1000) / 10
		seen[c.ID] = true
		out = append(out, CardWeight{
			Code:   c.ID,
			Copies: copies,
			Rate:   rate,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Rate != out[j].Rate {
			return out[i].Rate > out[j].Rate
		}
		return out[i].Code < out[j].Code
	})
	if maxItems > 0 && len(out) > maxItems {
		out = out[:maxItems]
	}
	return out
}

// fetchMyCardAnalytics fetches OCG ranked ladder card usage and going-first/second
// deck win-rate stats from MyCard Arena (sapi.moecube.com:444) concurrently.
func fetchMyCardAnalytics(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	byID map[uint32]string,
) (*myCardAnalyticsData, error) {
	base := strings.TrimRight(baseURL, "/")
	res := &myCardAnalyticsData{}

	var wg sync.WaitGroup
	wg.Add(2)

	// 1. Card usage stats (monster, spell, trap, side, ex)
	go func() {
		defer wg.Done()
		singleURL := base + "/ygopro/analytics/single/type?type=month&source=mycard-athletic"
		if body, err := fetchURL(ctx, client, singleURL); err == nil {
			var sr myCardSingleResponse
			if json.Unmarshal(body, &sr) == nil {
				mainRaw := make([]myCardSingleCard, 0, len(sr.Monster)+len(sr.Spell)+len(sr.Trap))
				mainRaw = append(mainRaw, sr.Monster...)
				mainRaw = append(mainRaw, sr.Spell...)
				mainRaw = append(mainRaw, sr.Trap...)
				res.OCGMain = convertMyCardSingleList(mainRaw, byID, 50)
				res.OCGExtra = convertMyCardSingleList(sr.Ex, byID, 30)
				res.OCGSide = convertMyCardSingleList(sr.Side, byID, 30)
				res.CardCount = len(res.OCGMain) + len(res.OCGExtra) + len(res.OCGSide)
			}
		}
	}()

	// 2. Archetype popularity + going-1st/going-2nd win-rate stats
	go func() {
		defer wg.Done()
		deckURL := base + "/ygopro/analytics/deck/type?type=month&source=mycard-athletic"
		if body, err := fetchURL(ctx, client, deckURL); err == nil {
			var decks []myCardDeckRecord
			if json.Unmarshal(body, &decks) == nil {
				for _, d := range decks {
					name := strings.TrimSpace(d.Name)
					cnt := parseFlexibleInt(d.Count)
					if name == "" || cnt <= 0 {
						continue
					}
					fWin := parseFlexibleInt(d.Matchup.First.Win)
					fLose := parseFlexibleInt(d.Matchup.First.Lose)
					sWin := parseFlexibleInt(d.Matchup.Second.Win)
					sLose := parseFlexibleInt(d.Matchup.Second.Lose)
					var fWR, sWR float64
					if fWin+fLose > 0 {
						fWR = math.Round((float64(fWin)/float64(fWin+fLose))*1000) / 10
					}
					if sWin+sLose > 0 {
						sWR = math.Round((float64(sWin)/float64(sWin+sLose))*1000) / 10
					}
					res.Archetypes = append(res.Archetypes, MyCardDeckStat{
						Name:     name,
						Count:    cnt,
						FirstWR:  fWR,
						SecondWR: sWR,
					})
				}
				sort.SliceStable(res.Archetypes, func(i, j int) bool {
					if res.Archetypes[i].Count != res.Archetypes[j].Count {
						return res.Archetypes[i].Count > res.Archetypes[j].Count
					}
					return res.Archetypes[i].Name < res.Archetypes[j].Name
				})
				if len(res.Archetypes) > 60 {
					res.Archetypes = res.Archetypes[:60]
				}
			}
		}
	}()

	wg.Wait()

	if res.CardCount == 0 && len(res.Archetypes) == 0 {
		return nil, fmt.Errorf("mycard analytics returned no usable data")
	}
	return res, nil
}

// mergeMyCardIntoCatalog enriches matching DeckTypeEntry records with MyCard OCG
// ranked ladder volume and Going-1st / Going-2nd win rates.
func mergeMyCardIntoCatalog(bySlug map[string]*DeckTypeEntry, archs []MyCardDeckStat) int {
	matched := 0
	for _, mc := range archs {
		target := resolveCatalogSlug(mc.Name, bySlug)
		if target == "" {
			continue
		}
		existing := bySlug[target]
		if existing == nil {
			continue
		}
		if mc.Count > existing.MyCardCount {
			existing.MyCardCount = mc.Count
			existing.MyCardFirstWR = mc.FirstWR
			existing.MyCardSecondWR = mc.SecondWR
			matched++
		}
	}
	return matched
}

// aggregateMDMetaStaples derives format-wide Master Duel Main and Extra Deck staple pools
// from the active Master Duel Meta deck-type breakdowns, weighted by tournament power and sample size.
func aggregateMDMetaStaples(
	activeMD []updMDDeckType,
	mdResolved map[string]uint32,
	byType map[uint32]uint32,
) (mdMain []CardWeight, mdExtra []CardWeight) {
	if len(activeMD) == 0 {
		return nil, nil
	}
	const extraMask = protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink
	mainAcc := make(map[uint32]*ygpCardAccum, 256)
	extraAcc := make(map[uint32]*ygpCardAccum, 128)
	totalW := 0.0

	for _, dt := range activeMD {
		if len(dt.DeckBreakdown.Cards) == 0 {
			continue
		}
		w := float64(dt.DeckBreakdown.Total)
		if w < 1 {
			w = 1
		}
		if dt.TournamentPower > 0 {
			w *= 1.0 + dt.TournamentPower/10.0
		}
		totalW += w

		seenDeck := make(map[uint32]bool, len(dt.DeckBreakdown.Cards))
		for _, e := range dt.DeckBreakdown.Cards {
			if e.TotalPer <= 0 {
				continue
			}
			code, ok := mdResolved[e.Card]
			if !ok || code == 0 || seenDeck[code] {
				continue
			}
			seenDeck[code] = true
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
			deckFrac := math.Min(e.TotalPer/100.0, 1.0)
			contrib := w * deckFrac

			target := mainAcc
			if (byType[code] & extraMask) != 0 {
				target = extraAcc
			}
			a := target[code]
			if a == nil {
				a = &ygpCardAccum{}
				target[code] = a
			}
			a.weightedDecks += contrib
			a.weightedCopies += contrib * float64(copies)
		}
	}

	mdMain = finalizeYGPWeights(mainAcc, totalW, 12.0, 45)
	mdExtra = finalizeYGPWeights(extraAcc, totalW, 10.0, 30)
	return mdMain, mdExtra
}

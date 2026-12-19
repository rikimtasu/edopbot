package deckbuilder

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const rotkWeeklyTagSlug = "ocg-metagame-weekly"

type wpTagRecord struct {
	ID   int    `json:"id"`
	Slug string `json:"slug"`
}

type wpPostRendered struct {
	Rendered string `json:"rendered"`
}

type wpPostRecord struct {
	Date    string         `json:"date"`
	Link    string         `json:"link"`
	Slug    string         `json:"slug"`
	Title   wpPostRendered `json:"title"`
	Content wpPostRendered `json:"content"`
}

type rssFeed struct {
	Channel struct {
		Items []rssItem `xml:"item"`
	} `xml:"channel"`
}

type rssItem struct {
	Title          string `xml:"title"`
	Link           string `xml:"link"`
	PubDate        string `xml:"pubDate"`
	Description    string `xml:"description"`
	ContentEncoded string `xml:"http://purl.org/rss/1.0/modules/content/ encoded"`
}

var (
	rotkTabulatesRe    = regexp.MustCompile(`(?i)tabulates\s+(\d+)\s+(?:top[-\s]*)?performing\s+decks?(?:\s+from\s+(\d+)\s+tournaments?)?`)
	rotkTitleTagRe     = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	rotkH1TagRe        = regexp.MustCompile(`(?is)<h1[^>]*>(.*?)</h1>`)
	rotkStripScriptRe  = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	rotkBreakSectionRe = regexp.MustCompile(`(?is)(?:metagame\s+breakdown|deck\s+breakdown)`)
	rotkSectionStopRe  = regexp.MustCompile(`(?is)<h[1-4][^>]*>[^<]*(?:references|conclusion|deck\s+analysis|featured|summary|comments)`)
	rotkListItemRe     = regexp.MustCompile(`(?is)<li[^>]*>(.*?)</li>`)
	rotkTableRowRe     = regexp.MustCompile(`(?is)<tr[^>]*>(.*?)</tr>`)
	rotkTableCellRe    = regexp.MustCompile(`(?is)<t[dh][^>]*>(.*?)</t[dh]>`)
	rotkTagRe          = regexp.MustCompile(`(?is)<[^>]+>`)
	rotkSpaceRe        = regexp.MustCompile(`\s+`)

	// Extract post links from a WordPress tag archive page (/tag/ocg-metagame-weekly/).
	rotkEntryLinkRe    = regexp.MustCompile(`(?is)<h[1-3][^>]*class="[^"]*entry-title[^"]*"[^>]*>\s*<a[^>]*href="([^"]+)"`)
	rotkArticleRe      = regexp.MustCompile(`(?is)<article[^>]*>.*?<a[^>]*href="(https?://[^"]+)"`)
	rotkMetagameHrefRe = regexp.MustCompile(`(?is)href="(https?://[^"]*(?:ocg-[^"]*metagame-report[^"]*|metagame-report[^"]*))"`)

	// Leading count patterns:
	//   "32 Harpie/Amazoness (24.4%)"
	//   "28 - Elfnote (21.4%)"
	//   "12 Power Patron (4 Power Patron Ars Magna, ...)"
	rotkLeadingCountRe = regexp.MustCompile(`^\s*(\d{1,3})\s*(?:[-–—:\.]\s*)?([A-Za-z0-9][A-Za-z0-9\s/'&+\-:.!?]{1,64}?)(?:\s*\(([^)]*)\))?\s*$`)

	// Trailing count patterns:
	//   "Harpie/Amazoness - 32 (24.4%)"
	//   "Elfnote: 28 (21.4%)"
	//   "Magistus (5)"
	rotkTrailingDashRe  = regexp.MustCompile(`^\s*([A-Za-z0-9][A-Za-z0-9\s/'&+\-:.!?]{1,64}?)\s*(?:[-–—:]\s*)(\d{1,3})(?:\s*(?:decks?|tops?))?(?:\s*\(([^)]*)\))?\s*$`)
	rotkTrailingParenRe = regexp.MustCompile(`^\s*([A-Za-z0-9][A-Za-z0-9\s/'&+\-:.!?]{1,64}?)\s*\(\s*(\d{1,3})\s*(?:,\s*([0-9.]+)\s*%)?\s*\)\s*$`)
	rotkPercentRe       = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*%`)
)

func cleanHTMLText(s string) string {
	s = rotkStripScriptRe.ReplaceAllString(s, " ")
	s = rotkTagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\u00a0", " ")
	s = rotkSpaceRe.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func isROTKNoiseName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" || len(low) < 2 {
		return true
	}
	switch low {
	case "other", "others", "total", "rogue", "miscellaneous", "misc", "unknown", "deck", "decks", "archetype", "archetypes", "count", "share", "percentage", "representation":
		return true
	}
	if strings.HasPrefix(low, "other ") || strings.HasPrefix(low, "others ") || strings.HasPrefix(low, "total ") {
		return true
	}
	if len(strings.Fields(low)) > 6 {
		return true
	}
	return false
}

func parseROTKLine(raw string) (ROTKArchetypeStat, bool) {
	line := strings.TrimSpace(raw)
	if line == "" {
		return ROTKArchetypeStat{}, false
	}
	line = strings.TrimLeft(line, "•*-–— \t")
	line = strings.TrimSpace(line)
	if line == "" {
		return ROTKArchetypeStat{}, false
	}

	var (
		name  string
		tops  int
		share float64
	)

	if m := rotkLeadingCountRe.FindStringSubmatch(line); len(m) >= 3 {
		tops, _ = strconv.Atoi(m[1])
		name = strings.TrimSpace(m[2])
		if len(m) >= 4 && m[3] != "" {
			if pm := rotkPercentRe.FindStringSubmatch(m[3]); len(pm) == 2 {
				share, _ = strconv.ParseFloat(pm[1], 64)
			}
		}
	} else if m := rotkTrailingDashRe.FindStringSubmatch(line); len(m) >= 3 {
		name = strings.TrimSpace(m[1])
		tops, _ = strconv.Atoi(m[2])
		if len(m) >= 4 && m[3] != "" {
			if pm := rotkPercentRe.FindStringSubmatch(m[3]); len(pm) == 2 {
				share, _ = strconv.ParseFloat(pm[1], 64)
			}
		}
	} else if m := rotkTrailingParenRe.FindStringSubmatch(line); len(m) >= 3 {
		name = strings.TrimSpace(m[1])
		tops, _ = strconv.Atoi(m[2])
		if len(m) >= 4 && m[3] != "" {
			if pm := rotkPercentRe.FindStringSubmatch(m[3]); len(pm) == 2 {
				share, _ = strconv.ParseFloat(pm[1], 64)
			}
		}
	} else {
		return ROTKArchetypeStat{}, false
	}

	name = strings.Trim(name, " -–—:,.;")
	if tops <= 0 || tops > 500 || isROTKNoiseName(name) {
		return ROTKArchetypeStat{}, false
	}
	if share < 0 || share > 100 {
		share = 0
	}
	return ROTKArchetypeStat{
		Name:  name,
		Slug:  slugifyDeckType(name),
		Tops:  tops,
		Share: math.Round(share*10) / 10,
	}, true
}

// extractROTKLatestPostLinks returns ordered unique post URLs from a Road of the King
// tag archive HTML page (e.g. /tag/ocg-metagame-weekly/).
func extractROTKLatestPostLinks(tagHTML string, limit int) []string {
	if limit <= 0 {
		limit = 1
	}
	seen := make(map[string]bool)
	var links []string
	add := func(u string) {
		u = strings.TrimSpace(html.UnescapeString(u))
		if u == "" || seen[u] || strings.Contains(strings.ToLower(u), "/tag/") || strings.Contains(strings.ToLower(u), "/category/") {
			return
		}
		seen[u] = true
		links = append(links, u)
	}

	for _, m := range rotkEntryLinkRe.FindAllStringSubmatch(tagHTML, -1) {
		add(m[1])
		if len(links) >= limit {
			return links
		}
	}
	for _, m := range rotkArticleRe.FindAllStringSubmatch(tagHTML, -1) {
		add(m[1])
		if len(links) >= limit {
			return links
		}
	}
	for _, m := range rotkMetagameHrefRe.FindAllStringSubmatch(tagHTML, -1) {
		add(m[1])
		if len(links) >= limit {
			return links
		}
	}
	return links
}

// parseROTKReportHTML extracts OCG CS tournament counts and archetype breakdown
// from a Road of the King Metagame Report HTML body (or saved webpage HTML).
func parseROTKReportHTML(title, reportURL, date, rawHTML string) ROTKReportSummary {
	rep := ROTKReportSummary{
		Title: strings.TrimSpace(cleanHTMLText(title)),
		URL:   strings.TrimSpace(reportURL),
		Date:  strings.TrimSpace(date),
	}
	if rep.Title == "" {
		if m := rotkH1TagRe.FindStringSubmatch(rawHTML); len(m) == 2 {
			rep.Title = cleanHTMLText(m[1])
		} else if m := rotkTitleTagRe.FindStringSubmatch(rawHTML); len(m) == 2 {
			rep.Title = cleanHTMLText(m[1])
		}
	}

	plainAll := cleanHTMLText(rawHTML)
	if m := rotkTabulatesRe.FindStringSubmatch(plainAll); len(m) >= 2 {
		rep.TotalDecks, _ = strconv.Atoi(m[1])
		if len(m) >= 3 && m[2] != "" {
			rep.Tournaments, _ = strconv.Atoi(m[2])
		}
	}

	section := rawHTML
	if loc := rotkBreakSectionRe.FindStringIndex(rawHTML); loc != nil {
		sub := rawHTML[loc[0]:]
		if stop := rotkSectionStopRe.FindStringIndex(sub); stop != nil && stop[0] > 0 {
			sub = sub[:stop[0]]
		}
		section = sub
	}

	seen := make(map[string]ROTKArchetypeStat)
	record := func(st ROTKArchetypeStat) {
		if st.Slug == "" || st.Tops <= 0 {
			return
		}
		if prev, ok := seen[st.Slug]; !ok || st.Tops > prev.Tops {
			seen[st.Slug] = st
		}
	}

	// 1. Parse HTML tables (e.g. | Deck | Count | Share |).
	for _, rowM := range rotkTableRowRe.FindAllStringSubmatch(section, -1) {
		cellsM := rotkTableCellRe.FindAllStringSubmatch(rowM[1], -1)
		if len(cellsM) < 2 {
			continue
		}
		cells := make([]string, 0, len(cellsM))
		for _, cm := range cellsM {
			cells = append(cells, cleanHTMLText(cm[1]))
		}
		name := cells[0]
		if isROTKNoiseName(name) {
			continue
		}
		tops := 0
		share := 0.0
		for _, c := range cells[1:] {
			if pm := rotkPercentRe.FindStringSubmatch(c); len(pm) == 2 {
				share, _ = strconv.ParseFloat(pm[1], 64)
				continue
			}
			if v, err := strconv.Atoi(strings.TrimSpace(c)); err == nil && v > 0 && tops == 0 {
				tops = v
			}
		}
		if tops > 0 && tops <= 500 {
			record(ROTKArchetypeStat{
				Name:  name,
				Slug:  slugifyDeckType(name),
				Tops:  tops,
				Share: math.Round(share*10) / 10,
			})
		}
	}

	// 2. Parse HTML list items (Road of the King's primary breakdown format).
	for _, liM := range rotkListItemRe.FindAllStringSubmatch(section, -1) {
		inner := liM[1]
		if idx := strings.Index(strings.ToLower(inner), "<ul"); idx >= 0 {
			inner = inner[:idx]
		}
		if st, ok := parseROTKLine(cleanHTMLText(inner)); ok {
			record(st)
		}
	}

	// 3. Fallback: line-by-line plain text.
	if len(seen) == 0 {
		withBreaks := strings.NewReplacer("</p>", "\n", "<br>", "\n", "<br/>", "\n", "<br />", "\n", "</div>", "\n").Replace(section)
		withBreaks = rotkStripScriptRe.ReplaceAllString(withBreaks, "\n")
		withBreaks = rotkTagRe.ReplaceAllString(withBreaks, " ")
		withBreaks = html.UnescapeString(withBreaks)
		for _, line := range strings.Split(withBreaks, "\n") {
			if st, ok := parseROTKLine(line); ok {
				record(st)
			}
		}
	}

	breakdown := make([]ROTKArchetypeStat, 0, len(seen))
	sumTops := 0
	for _, st := range seen {
		breakdown = append(breakdown, st)
		sumTops += st.Tops
	}
	if rep.TotalDecks <= 0 {
		rep.TotalDecks = sumTops
	}
	for i := range breakdown {
		if breakdown[i].Share <= 0 && rep.TotalDecks > 0 {
			breakdown[i].Share = math.Round((float64(breakdown[i].Tops)/float64(rep.TotalDecks))*1000) / 10
		}
	}
	sort.SliceStable(breakdown, func(i, j int) bool {
		if breakdown[i].Tops != breakdown[j].Tops {
			return breakdown[i].Tops > breakdown[j].Tops
		}
		return breakdown[i].Name < breakdown[j].Name
	})
	rep.Breakdown = breakdown
	return rep
}

// fetchROTKReports fetches the latest OCG Metagame Weekly report from Road of the King's
// /tag/ocg-metagame-weekly/ tag (defaulting to maxReports = 1, i.e., only the latest post),
// or parses explicit report URLs / local saved HTML files.
func fetchROTKReports(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	explicitURLs []string,
	maxReports int,
) ([]ROTKReportSummary, error) {
	if maxReports <= 0 {
		maxReports = 1
	}

	// 1. Explicit URLs (including tag archive URLs) or local saved HTML files.
	if len(explicitURLs) > 0 {
		var reports []ROTKReportSummary
		for _, src := range explicitURLs {
			src = strings.TrimSpace(src)
			if src == "" {
				continue
			}
			isHTTP := strings.HasPrefix(strings.ToLower(src), "http://") || strings.HasPrefix(strings.ToLower(src), "https://")
			var raw []byte
			var err error
			if isHTTP {
				raw, err = fetchURL(ctx, client, src)
			} else {
				raw, err = os.ReadFile(src)
			}
			if err != nil {
				continue
			}
			// If the user explicitly passed a tag archive URL (e.g. /tag/ocg-metagame-weekly/),
			// follow the latest post link(s) from that tag page.
			if isHTTP && strings.Contains(strings.ToLower(src), "/tag/") {
				for _, postURL := range extractROTKLatestPostLinks(string(raw), maxReports) {
					if postRaw, perr := fetchURL(ctx, client, postURL); perr == nil {
						rep := parseROTKReportHTML("", postURL, "", string(postRaw))
						if len(rep.Breakdown) > 0 {
							reports = append(reports, rep)
							if len(reports) >= maxReports {
								break
							}
						}
					}
				}
				continue
			}
			rep := parseROTKReportHTML("", src, "", string(raw))
			if len(rep.Breakdown) > 0 {
				reports = append(reports, rep)
				if len(reports) >= maxReports {
					break
				}
			}
		}
		if len(reports) == 0 {
			return nil, fmt.Errorf("rotk: no breakdown data found in explicit report sources")
		}
		return reports, nil
	}

	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return nil, fmt.Errorf("rotk: empty base URL")
	}
	tagBase := base + "/tag/" + rotkWeeklyTagSlug

	// 2. Primary discovery: WordPress tag RSS feed (/tag/ocg-metagame-weekly/feed/).
	// The first item is always the latest OCG Metagame Weekly post.
	if body, err := fetchURL(ctx, client, tagBase+"/feed/"); err == nil {
		var feed rssFeed
		if xml.Unmarshal(body, &feed) == nil {
			var reports []ROTKReportSummary
			for _, it := range feed.Channel.Items {
				content := it.ContentEncoded
				if strings.TrimSpace(content) == "" {
					content = it.Description
				}
				rep := parseROTKReportHTML(it.Title, it.Link, it.PubDate, content)
				if len(rep.Breakdown) == 0 && strings.HasPrefix(strings.ToLower(strings.TrimSpace(it.Link)), "http") {
					if pageRaw, ferr := fetchURL(ctx, client, it.Link); ferr == nil {
						rep = parseROTKReportHTML(it.Title, it.Link, it.PubDate, string(pageRaw))
					}
				}
				if len(rep.Breakdown) > 0 {
					reports = append(reports, rep)
					if len(reports) >= maxReports {
						return reports, nil
					}
				}
			}
		}
	}

	// 3. Fallback discovery: Tag archive HTML page (/tag/ocg-metagame-weekly/) -> latest post link.
	if tagRaw, err := fetchURL(ctx, client, tagBase+"/"); err == nil {
		var reports []ROTKReportSummary
		for _, postURL := range extractROTKLatestPostLinks(string(tagRaw), maxReports) {
			if postRaw, perr := fetchURL(ctx, client, postURL); perr == nil {
				rep := parseROTKReportHTML("", postURL, "", string(postRaw))
				if len(rep.Breakdown) > 0 {
					reports = append(reports, rep)
					if len(reports) >= maxReports {
						return reports, nil
					}
				}
			}
		}
	}

	// 4. Fallback discovery: WordPress REST API filtered by tag slug "ocg-metagame-weekly".
	tagAPI := fmt.Sprintf("%s/wp-json/wp/v2/tags?slug=%s", base, url.QueryEscape(rotkWeeklyTagSlug))
	if tagBody, err := fetchURL(ctx, client, tagAPI); err == nil {
		var tags []wpTagRecord
		if json.Unmarshal(tagBody, &tags) == nil && len(tags) > 0 && tags[0].ID > 0 {
			q := url.Values{}
			q.Set("tags", strconv.Itoa(tags[0].ID))
			q.Set("per_page", strconv.Itoa(maxReports))
			q.Set("_fields", "date,link,slug,title,content")
			postAPI := fmt.Sprintf("%s/wp-json/wp/v2/posts?%s", base, q.Encode())
			if body, perr := fetchURL(ctx, client, postAPI); perr == nil {
				var posts []wpPostRecord
				if json.Unmarshal(body, &posts) == nil {
					var reports []ROTKReportSummary
					for _, p := range posts {
						dateStr := p.Date
						if len(dateStr) >= 10 {
							dateStr = dateStr[:10]
						}
						rep := parseROTKReportHTML(p.Title.Rendered, p.Link, dateStr, p.Content.Rendered)
						if len(rep.Breakdown) > 0 {
							reports = append(reports, rep)
							if len(reports) >= maxReports {
								return reports, nil
							}
						}
					}
				}
			}
		}
	}

	return nil, fmt.Errorf("rotk: no OCG Metagame Weekly report parsed from %s", tagBase+"/")
}

// rotkArchetypeAliases maps common Road of the King OCG report archetype names
// to candidate catalog slugs used by YugiohMeta / YGOPRODeck.
var rotkArchetypeAliases = map[string][]string{
	"amazoness-harpie":       {"harpie-amazoness", "amazoness", "harpie"},
	"harpie-amazoness":       {"harpie-amazoness", "amazoness", "harpie"},
	"elfnote-ars-magna":      {"elfnote"},
	"power-patron-ars-magna": {"power-patron"},
	"sacred-beasts":          {"sacred-beast"},
	"spellcaster":            {"magistus-fairy-tail", "magistus", "witchcrafter"},
	"magistus":               {"magistus-fairy-tail", "magistus"},
	"rolad":                  {"dark-magician-chaos-ritual", "mitsurugi-chaos-ritual", "rolad"},
	"light-and-darkness":     {"dark-magician-chaos-ritual", "mitsurugi-chaos-ritual"},
	"mitsu-rolad":            {"mitsurugi-chaos-ritual", "mitsurugi"},
	"fallen-rolad":           {"branded", "fallen-of-albaz"},
	"killer-tune":            {"kewl-tune", "killer-tune"},
}

func resolveROTKSlug(name string, bySlug map[string]*DeckTypeEntry) string {
	slug := slugifyDeckType(name)
	if slug == "" {
		return ""
	}
	if bySlug[slug] != nil {
		return slug
	}
	if alts, ok := rotkArchetypeAliases[slug]; ok {
		for _, cand := range alts {
			if bySlug[cand] != nil {
				return cand
			}
		}
	}
	rotkTokens := strings.Split(slug, "-")
	rotkSet := make(map[string]bool, len(rotkTokens))
	for _, tok := range rotkTokens {
		if len(tok) >= 3 {
			rotkSet[tok] = true
		}
	}
	bestSlug := ""
	bestScore := 0
	for k := range bySlug {
		ktoks := strings.Split(k, "-")
		if len(ktoks) == 0 {
			continue
		}
		matched := 0
		for _, tok := range ktoks {
			if len(tok) >= 3 && rotkSet[tok] {
				matched++
			}
		}
		if matched > 0 && matched == len(ktoks) && matched > bestScore {
			bestScore = matched
			bestSlug = k
		}
	}
	return bestSlug
}

// mergeROTKIntoCatalog blends Road of the King OCG CS tournament top-cut counts
// and latest metagame share into the unified DeckTypeEntry map.
func mergeROTKIntoCatalog(
	bySlug map[string]*DeckTypeEntry,
	order *[]string,
	reports []ROTKReportSummary,
) (matched int, totalDecks int) {
	if len(reports) == 0 {
		return 0, 0
	}

	type agg struct {
		name        string
		tops        int
		latestShare float64
	}
	byResolved := make(map[string]*agg)

	for rIdx, rep := range reports {
		totalDecks += rep.TotalDecks
		for _, st := range rep.Breakdown {
			target := resolveROTKSlug(st.Name, bySlug)
			if target == "" {
				if st.Tops < 3 {
					continue
				}
				target = st.Slug
			}
			a := byResolved[target]
			if a == nil {
				a = &agg{name: st.Name}
				byResolved[target] = a
			}
			a.tops += st.Tops
			if rIdx == 0 && st.Share > a.latestShare {
				a.latestShare = st.Share
			}
		}
	}

	for slug, a := range byResolved {
		if existing := bySlug[slug]; existing != nil {
			existing.ROTKTops += a.tops
			if a.latestShare > 0 {
				existing.ROTKShare = math.Round(a.latestShare*10) / 10
			}
			existing.OCGTops += a.tops
			matched++
			continue
		}
		entry := &DeckTypeEntry{
			ID:         slug,
			Name:       a.name,
			OCGTops:    a.tops,
			ROTKTops:   a.tops,
			ROTKShare:  math.Round(a.latestShare*10) / 10,
			AvgMainOCG: 40,
		}
		bySlug[slug] = entry
		*order = append(*order, slug)
		matched++
	}
	return matched, totalDecks
}

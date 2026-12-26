package deckbuilder

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/search"
)

func TestParseROTKReportHTMLFormats(t *testing.T) {
	listHTML := `
	<html><head><title>OCG 2026.10 Metagame Report #9, #10 - Road of the King</title></head>
	<body>
		<h1>OCG 2026.10 Metagame Report #9, #10</h1>
		<p>Welcome to Week #9, #10 of the OCG 2026.10 format. This report tabulates 131 performing decks from 21 tournaments that were held in Japan and China Mainland.</p>
		<h2>Metagame Breakdown</h2>
		<ul>
			<li>30 Harpie/Amazoness (22.9%)</li>
			<li>26 Elfnote (19.8%)</li>
			<li>10 Raise Moon</li>
			<li>5 Magistus (3.8%)</li>
			<li>4 Power Patron (3 Power Patron Ars Magna, 1 Power Patron Elfnote Ars Magna)</li>
			<li>2 Marincess</li>
			<li>18 Others</li>
		</ul>
		<h2>References</h2>
		<ul><li>100 Random Tournament Link</li></ul>
	</body></html>`

	rep := parseROTKReportHTML("", "https://roadoftheking.com/ocg-2026-10-metagame-report-9-10/", "2026-12-11", listHTML)
	if rep.TotalDecks != 131 || rep.Tournaments != 21 {
		t.Fatalf("unexpected header counts: total=%d tournaments=%d", rep.TotalDecks, rep.Tournaments)
	}
	if len(rep.Breakdown) != 6 {
		t.Fatalf("expected 6 archetypes (Others and References excluded), got %d: %+v", len(rep.Breakdown), rep.Breakdown)
	}
	if rep.Breakdown[0].Name != "Harpie/Amazoness" || rep.Breakdown[0].Tops != 30 || rep.Breakdown[0].Share != 22.9 {
		t.Fatalf("unexpected #1 entry: %+v", rep.Breakdown[0])
	}
	if rep.Breakdown[2].Name != "Raise Moon" || rep.Breakdown[2].Tops != 10 || rep.Breakdown[2].Share != 7.6 {
		t.Fatalf("unexpected computed share for Raise Moon: %+v", rep.Breakdown[2])
	}

	tableHTML := `
	<h2>Metagame Breakdown</h2>
	<table>
		<tr><th>Deck</th><th>Count</th><th>Share</th></tr>
		<tr><td>Elfnote Ars Magna</td><td>18</td><td>25.0%</td></tr>
		<tr><td>Sacred Beasts</td><td>12</td><td>16.7%</td></tr>
		<tr><td>Others</td><td>10</td><td>13.9%</td></tr>
	</table>`
	tabRep := parseROTKReportHTML("OCG Table Report", "", "2026-12-11", tableHTML)
	if len(tabRep.Breakdown) != 2 || tabRep.Breakdown[0].Name != "Elfnote Ars Magna" || tabRep.Breakdown[0].Tops != 18 {
		t.Fatalf("unexpected table parse result: %+v", tabRep)
	}

	metaHTML := `<html><head><meta property="article:published_time" content="2026-12-18T09:00:00+00:00"></head>
	<body><h1>OCG 2026.10 Metagame Report #11</h1>
	<p>This report tabulated 80 top performing decks across 12 tournaments.</p>
	<h2>Metagame Breakdown</h2><ul><li>5 @Ignister (6.3%)</li></ul></body></html>`
	metaRep := parseROTKReportHTML("", "", "", metaHTML)
	if metaRep.Date != "2026-12-18" || metaRep.TotalDecks != 80 || metaRep.Tournaments != 12 {
		t.Fatalf("unexpected HTML date/header parse: %+v", metaRep)
	}
	if len(metaRep.Breakdown) != 1 || metaRep.Breakdown[0].Name != "@Ignister" || metaRep.Breakdown[0].Tops != 5 {
		t.Fatalf("expected @Ignister parsed from ROTK HTML, got %+v", metaRep.Breakdown)
	}
}

func TestUpdateMetaDataWithROTKWeeklyTagLatestOnly(t *testing.T) {
	lookup := &search.CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			14558127: {ID: 14558127, OT: 3, Name: "Ash Blossom & Joyous Spring"},
			23434538: {ID: 23434538, OT: 3, Name: `Maxx "C"`},
			24224830: {ID: 24224830, OT: 3, Name: "Called by the Grave"},
			10045474: {ID: 10045474, OT: 3, Name: "Infinite Impermanence"},
			84815190: {ID: 84815190, OT: 3, Name: "Baronne de Fleur"},
		},
	}

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/0TCG.lflist.conf":
			_, _ = w.Write([]byte("#[2026.10 TCG]\n!2026.10 TCG\n"))
		case r.URL.Path == "/OCG.lflist.conf":
			_, _ = w.Write([]byte("#[2026.10 OCG]\n!2026.10 OCG\n"))
		case r.URL.Path == "/md/api/v1/cards":
			if r.URL.Query().Get("page") == "1" {
				_, _ = w.Write([]byte(`[
					{"_id":"c1","konamiID":"14558127","name":"Ash Blossom & Joyous Spring","release":"2022-01-19T06:00:00.000Z"},
					{"_id":"c2","konamiID":"23434538","name":"Maxx \"C\"","release":"2022-01-19T06:00:00.000Z"},
					{"_id":"c3","konamiID":"24224830","name":"Called by the Grave","release":"2022-01-19T06:00:00.000Z"},
					{"_id":"c4","konamiID":"10045474","name":"Infinite Impermanence","release":"2022-01-19T06:00:00.000Z"},
					{"_id":"c5","konamiID":"84815190","name":"Baronne de Fleur","release":"2022-01-19T06:00:00.000Z"}
				]`))
			} else {
				_, _ = w.Write([]byte(`[]`))
			}
		case r.URL.Path == "/ym/api/v1/deck-types":
			if r.URL.Query().Get("page") == "1" {
				_, _ = w.Write([]byte(`[
					{
						"name":"Elfnote",
						"deckBreakdownOCG":{"total":20,"avgMainSize":40,"cards":[
							{"card":"c1","at":3,"totalPer":100},{"card":"c2","at":2,"totalPer":90},
							{"card":"c3","at":1,"totalPer":80},{"card":"c4","at":3,"totalPer":70},{"card":"c5","at":1,"totalPer":60}
						]}
					},
					{
						"name":"Harpie/Amazoness",
						"deckBreakdownOCG":{"total":15,"avgMainSize":40,"cards":[
							{"card":"c1","at":3,"totalPer":100},{"card":"c2","at":2,"totalPer":90},
							{"card":"c3","at":1,"totalPer":80},{"card":"c4","at":3,"totalPer":70},{"card":"c5","at":1,"totalPer":60}
						]}
					}
				]`))
			} else {
				_, _ = w.Write([]byte(`[]`))
			}
		case r.URL.Path == "/md/api/v1/deck-types":
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/rotk/tag/ocg-metagame-weekly/feed/":
			// Two items in tag RSS feed: updater must ingest ONLY the latest (#9, #10), ignoring older (#7, #8).
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:content="http://purl.org/rss/1.0/modules/content/">
  <channel>
    <title>OCG Metagame Weekly - Road of the King</title>
    <item>
      <title>OCG 2026.10 Metagame Report #9, #10</title>
      <link>` + srvURL + `/rotk/ocg-2026-10-metagame-report-9-10/</link>
      <pubDate>Fri, 11 Dec 2026 10:00:00 +0000</pubDate>
      <content:encoded><![CDATA[<p>This report tabulates 131 performing decks from 21 tournaments.</p><h2>Metagame Breakdown</h2><ul><li>30 Amazoness Harpie (22.9%)</li><li>20 Elfnote Ars Magna (15.3%)</li><li>8 Raise Moon (6.1%)</li></ul>]]></content:encoded>
    </item>
    <item>
      <title>OCG 2026.10 Metagame Report #7, #8</title>
      <link>` + srvURL + `/rotk/ocg-2026-10-metagame-report-7-8/</link>
      <pubDate>Fri, 27 Nov 2026 10:00:00 +0000</pubDate>
      <content:encoded><![CDATA[<p>This report tabulates 150 performing decks from 25 tournaments.</p><h2>Metagame Breakdown</h2><ul><li>50 Elfnote Ars Magna (33.3%)</li></ul>]]></content:encoded>
    </item>
  </channel>
</rss>`))
		case r.URL.Path == "/rotk-html/tag/ocg-metagame-weekly/":
			_, _ = w.Write([]byte(`<html><body>
				<article><h2 class="entry-title"><a href="` + srvURL + `/rotk-html/ocg-2026-10-metagame-report-9-10/">OCG 2026.10 Metagame Report #9, #10</a></h2></article>
				<article><h2 class="entry-title"><a href="` + srvURL + `/rotk-html/ocg-2026-10-metagame-report-7-8/">OCG 2026.10 Metagame Report #7, #8</a></h2></article>
			</body></html>`))
		case r.URL.Path == "/rotk-html/ocg-2026-10-metagame-report-9-10/":
			_, _ = w.Write([]byte(`<html><body><h1>OCG 2026.10 Metagame Report #9, #10</h1><p>This report tabulates 131 performing decks from 21 tournaments.</p><h2>Metagame Breakdown</h2><ul><li>30 Harpie/Amazoness (22.9%)</li></ul></body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	tmp := t.TempDir()
	dtPath := filepath.Join(tmp, "deck_types.json")
	res, err := UpdateMetaData(context.Background(), UpdateMetaConfig{
		Lookup:         lookup,
		LFListsDir:     filepath.Join(tmp, "lflists"),
		DeckTypesPath:  dtPath,
		MDReleasedPath: filepath.Join(tmp, "md_released.json"),
		HTTPClient:     srv.Client(),
		TCGListURL:     srv.URL + "/0TCG.lflist.conf",
		OCGListURL:     srv.URL + "/OCG.lflist.conf",
		YugiohMetaBase: srv.URL + "/ym",
		MasterDuelBase: srv.URL + "/md",
		ROTKBase:       srv.URL + "/rotk",
	})
	if err != nil {
		t.Fatalf("UpdateMetaData: %v", err)
	}
	if res.ROTKReports != 1 || res.ROTKDecks != 131 || res.ROTKMatched != 3 {
		t.Fatalf("expected only latest 1 report (131 decks, 3 matched), got: %+v", res)
	}

	cat, err := LoadDeckTypeCatalog(dtPath)
	if err != nil {
		t.Fatalf("LoadDeckTypeCatalog: %v", err)
	}
	if !strings.Contains(cat.Source, "roadoftheking.com") {
		t.Fatalf("expected source to include roadoftheking.com, got %q", cat.Source)
	}
	if len(cat.ROTKReports) != 1 || cat.ROTKReports[0].Title != "OCG 2026.10 Metagame Report #9, #10" {
		t.Fatalf("unexpected persisted ROTKReports: %+v", cat.ROTKReports)
	}
	// Harpie/Amazoness started with 15 + 30 = 45, overtaking Elfnote (20 + 20 = 40; older #7/#8 50 must NOT be added).
	sums := cat.Summaries(FormatOCG)
	if len(sums) < 3 || sums[0].ID != "harpie-amazoness" || sums[0].OCGTops != 45 || sums[0].ROTKTops != 30 || sums[0].ROTKShare != 22.9 {
		t.Fatalf("expected Harpie/Amazoness #1 in OCG after latest-only ROTK merge, got %+v", sums)
	}
	if sums[1].ID != "elfnote" || sums[1].ROTKTops != 20 {
		t.Fatalf("expected Elfnote ROTKTops=20 (ignoring older report), got %+v", sums[1])
	}

	// Verify HTML tag archive fallback (/tag/ocg-metagame-weekly/ when /feed/ is 404).
	htmlReps, err := fetchROTKReports(context.Background(), srv.Client(), srv.URL+"/rotk-html", nil, 0)
	if err != nil || len(htmlReps) != 1 || htmlReps[0].TotalDecks != 131 || htmlReps[0].Breakdown[0].Name != "Harpie/Amazoness" {
		t.Fatalf("tag HTML fallback failed: reps=%+v err=%v", htmlReps, err)
	}

	// Verify local saved HTML file ingestion via ROTKReportURLs.
	localHTML := filepath.Join(tmp, "rotk_saved.html")
	if err := os.WriteFile(localHTML, []byte(`<h1>OCG 2026.10 Metagame Report #9, #10</h1><p>This report tabulates 131 performing decks from 21 tournaments.</p><h2>Metagame Breakdown</h2><ul><li>12 Sacred Beasts (9.2%)</li></ul>`), 0o644); err != nil {
		t.Fatalf("write local html: %v", err)
	}
	reps, err := fetchROTKReports(context.Background(), srv.Client(), "", []string{localHTML}, 1)
	if err != nil || len(reps) != 1 || reps[0].Breakdown[0].Name != "Sacred Beasts" {
		t.Fatalf("local HTML ROTK parse failed: reps=%+v err=%v", reps, err)
	}
}

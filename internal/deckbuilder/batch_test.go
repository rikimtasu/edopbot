package deckbuilder

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

func TestBatchBuildDecksParallelAndSkipExisting(t *testing.T) {
	// Build a minimal synthetic lookup + catalog with 2 distinct archetypes (40+ legal cards).
	cards := make(map[uint32]*carddb.CardRecord)
	var wA, wB []CardWeight
	for i := 0; i < 16; i++ {
		codeA := uint32(100001 + i)
		cards[codeA] = &carddb.CardRecord{
			ID:       codeA,
			OT:       3,
			Type:     protocol.TypeMonster | protocol.TypeEffect,
			Name:     "Alpha Card",
			RoleMask: carddb.RoleStarter,
		}
		cards[codeA].Scores[carddb.IdxStarter] = 0.8
		wA = append(wA, CardWeight{Code: codeA, Copies: 3, Rate: 95.0 - float64(i)})

		codeB := uint32(200001 + i)
		cards[codeB] = &carddb.CardRecord{
			ID:       codeB,
			OT:       3,
			Type:     protocol.TypeMonster | protocol.TypeEffect,
			Name:     "Beta Card",
			RoleMask: carddb.RoleStarter,
		}
		cards[codeB].Scores[carddb.IdxStarter] = 0.7
		wB = append(wB, CardWeight{Code: codeB, Copies: 3, Rate: 95.0 - float64(i)})
	}

	lookup := &search.CardLookup{Cards: cards}
	catalog := &DeckTypeCatalog{
		DeckTypes: []DeckTypeEntry{
			{ID: "alpha-deck", Name: "Alpha Deck", TCGTops: 20, AvgMainTCG: 40, TCGCards: wA},
			{ID: "beta-deck", Name: "Beta Deck", TCGTops: 10, AvgMainTCG: 40, TCGCards: wB},
		},
	}
	catalog.byID = map[string]*DeckTypeEntry{
		"alpha-deck": &catalog.DeckTypes[0],
		"beta-deck":  &catalog.DeckTypes[1],
	}
	catalog.byName = map[string]*DeckTypeEntry{
		"alpha deck": &catalog.DeckTypes[0],
		"beta deck":  &catalog.DeckTypes[1],
	}

	outDir := t.TempDir()
	res, err := BatchBuildDecks(context.Background(), lookup, catalog, nil, nil, BatchBuildConfig{
		TopMeta:        2,
		Format:         FormatTCG,
		OutDir:         outDir,
		TargetMainSize: 40,
		TargetSideSize: 0,
		Optimize:       false,
		SimHands:       0,
		Concurrency:    2,
		Seed:           42,
	})
	if err != nil {
		t.Fatalf("BatchBuildDecks: %v", err)
	}
	if res.Total != 2 || res.Succeeded != 2 || res.Failed != 0 {
		t.Fatalf("unexpected BatchBuildResult: %+v", res)
	}

	// Verify both .ydk files exist and reload cleanly via LoadYDK.
	for _, it := range res.Items {
		if it.Error != "" {
			t.Fatalf("item %s failed: %s", it.Query, it.Error)
		}
		d, lerr := LoadYDK(it.OutPath)
		if lerr != nil {
			t.Fatalf("LoadYDK(%s): %v", it.OutPath, lerr)
		}
		if len(d.Main) != 40 {
			t.Fatalf("expected 40 main cards in %s, got %d", it.OutPath, len(d.Main))
		}
	}

	// Verify batch_manifest.json was written cleanly.
	raw, err := os.ReadFile(filepath.Join(outDir, "batch_manifest.json"))
	if err != nil {
		t.Fatalf("ReadFile batch_manifest.json: %v", err)
	}
	var manifest BatchBuildResult
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("Unmarshal batch_manifest.json: %v", err)
	}
	if manifest.Succeeded != 2 {
		t.Fatalf("expected manifest.Succeeded=2, got %d", manifest.Succeeded)
	}

	// Verify SkipExisting skips already-built decks.
	res2, err := BatchBuildDecks(context.Background(), lookup, catalog, nil, nil, BatchBuildConfig{
		TopMeta:      2,
		Format:       FormatTCG,
		OutDir:       outDir,
		SkipExisting: true,
		Concurrency:  2,
	})
	if err != nil {
		t.Fatalf("BatchBuildDecks(SkipExisting): %v", err)
	}
	if res2.Skipped != 2 || res2.Succeeded != 0 {
		t.Fatalf("expected 2 skipped on second run, got %+v", res2)
	}
}

func TestEvaluateDeckFitnessRatioTuning(t *testing.T) {
	base := DeckReport{
		MainSize:          40,
		NormalSummonCount: 8,
		SynergyDensity:    0.75,
		GoingFirst5: HandOdds{
			AtLeast1Starter:   0.85,
			StarterAndExtend:  0.55,
			StarterAndHT:      0.60,
			AtLeast1HandTrap:  0.75,
			AtLeast2HandTraps: 0.25,
			BrickHand:         0.05,
			DuplicateHOPTRate: 0.10,
		},
		GoingSecond6: HandOdds{
			AtLeast1Starter: 0.90,
			AtLeast1Breaker: 0.50,
		},
	}

	modernHT := base
	modernHT.GoingFirst5.AtLeast2HandTraps = 0.50
	if got, want := EvaluateDeckFitness(modernHT), EvaluateDeckFitness(base); got != want {
		t.Fatalf("modern 12-15 HT build (P2+HT=0.50) should not be penalized: got %.3f want %.3f", got, want)
	}

	floodedHT := base
	floodedHT.GoingFirst5.AtLeast2HandTraps = 0.75
	if EvaluateDeckFitness(floodedHT) >= EvaluateDeckFitness(base) {
		t.Fatalf("over-flooded HT build (P2+HT=0.75) should score lower than base")
	}

	nsClog := base
	nsClog.NormalSummonCount = 15
	if EvaluateDeckFitness(nsClog) >= EvaluateDeckFitness(base) {
		t.Fatalf("Normal Summon clog (15 NS) should score lower than 8 NS")
	}

	badExtra := base
	badExtra.ExtraAudit = ExtraDeckAudit{
		Entries: []ExtraDeckAuditEntry{
			{Code: 900001, Name: "Unsummonable Boss", Summonable: false},
			{Code: 900002, Name: "Summonable Boss", Summonable: true},
		},
	}
	if EvaluateDeckFitness(badExtra) >= EvaluateDeckFitness(base) {
		t.Fatalf("unsummonable Extra Deck card should lower fitness")
	}
}

func TestCatalogMainStaplesPrependsMeta(t *testing.T) {
	cat := &DeckTypeCatalog{
		MetaStaples: &MetaStaples{
			TCGMain: []CardWeight{
				{Code: 99988877, Copies: 3, Rate: 80},
				{Code: 14558127, Copies: 3, Rate: 75}, // Ash Blossom (also in static fallback)
			},
		},
	}
	bl := &Banlist{Format: FormatTCG}
	got := catalogMainStaples(cat, bl)
	if len(got) == 0 || got[0] != 99988877 {
		t.Fatalf("expected live MetaStaples code 99988877 first, got %v", got[:min(3, len(got))])
	}
	seen := make(map[uint32]bool, len(got))
	for _, code := range got {
		if seen[code] {
			t.Fatalf("duplicate staple code %d in catalogMainStaples", code)
		}
		seen[code] = true
	}
}

func TestCatalogExtraStaplesAndCopyTargets(t *testing.T) {
	cat := &DeckTypeCatalog{
		MetaStaples: &MetaStaples{
			TCGMain:  []CardWeight{{Code: 24224830, Copies: 1, Rate: 70}},
			TCGExtra: []CardWeight{{Code: 88877766, Copies: 2, Rate: 65}, {Code: 29301450, Copies: 1, Rate: 60}},
			MDExtra:  []CardWeight{{Code: 77766655, Copies: 1, Rate: 80}},
		},
	}

	tcgBL := &Banlist{Format: FormatTCG}
	gotExtra := catalogExtraStaples(cat, tcgBL)
	if len(gotExtra) == 0 || gotExtra[0] != 88877766 {
		t.Fatalf("expected live TCGExtra 88877766 first, got %v", gotExtra[:min(3, len(gotExtra))])
	}
	seen := make(map[uint32]bool, len(gotExtra))
	for _, code := range gotExtra {
		if seen[code] {
			t.Fatalf("duplicate extra staple code %d in catalogExtraStaples", code)
		}
		seen[code] = true
	}

	mdBL := &Banlist{Format: FormatMD}
	gotMDExtra := catalogExtraStaples(cat, mdBL)
	if len(gotMDExtra) == 0 || gotMDExtra[0] != 77766655 {
		t.Fatalf("expected live MDExtra 77766655 first, got %v", gotMDExtra[:min(3, len(gotMDExtra))])
	}

	mainCopies := catalogStapleCopies(cat, tcgBL, "main")
	if stapleWantCopies(mainCopies, 24224830, 3) != 1 || stapleWantCopies(mainCopies, 14558127, 3) != 3 {
		t.Fatalf("unexpected main staple copy targets: %+v", mainCopies)
	}
	extraCopies := catalogStapleCopies(cat, tcgBL, "extra")
	if stapleWantCopies(extraCopies, 88877766, 1) != 2 || stapleWantCopies(extraCopies, 29301450, 1) != 1 {
		t.Fatalf("unexpected extra staple copy targets: %+v", extraCopies)
	}
}

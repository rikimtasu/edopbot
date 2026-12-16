package deckbuilder

import (
	"context"
	"strings"
	"testing"
	"time"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

func loadTestRandomizerDeps(t *testing.T) (*search.CardLookup, *DeckTypeCatalog, *BanlistCatalog, *OfflineLocaleData) {
	t.Helper()
	lookup, err := search.LoadCardLookup("../../data/card_index.db")
	if err != nil {
		t.Fatalf("LoadCardLookup: %v", err)
	}
	banlists, err := LoadBanlistCatalog("../../data/lflists")
	if err != nil {
		t.Fatalf("LoadBanlistCatalog: %v", err)
	}
	catalog, err := LoadDeckTypeCatalog("../../data/deck_types.json")
	if err != nil {
		t.Fatalf("LoadDeckTypeCatalog: %v", err)
	}
	locale := LoadOfflineLocaleData("", "", "")
	return lookup, catalog, banlists, locale
}

func TestRandomizeNewDeckModesAndDistinctness(t *testing.T) {
	lookup, catalog, banlists, locale := loadTestRandomizerDeps(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	modes := []string{"archetype", "hybrid", "freeform"}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			seenYDKs := make(map[string]bool)
			seenThemes := make(map[string]bool)
			seeds := []uint64{101, 202, 303, 404}
			for _, seed := range seeds {
				res, err := RandomizeNewDeck(ctx, lookup, catalog, banlists, nil, RandomizeDeckConfig{
					Mode:           mode,
					Format:         FormatTCG,
					Locale:         locale,
					TargetMainSize: 40,
					TargetSideSize: 15,
					Optimize:       false,
					Seed:           seed,
				})
				if err != nil {
					t.Fatalf("RandomizeNewDeck(mode=%s, seed=%d): %v", mode, seed, err)
				}
				if res.ModeUsed != mode {
					t.Errorf("mode=%s seed=%d: ModeUsed=%q, want %q", mode, seed, res.ModeUsed, mode)
				}
				if strings.TrimSpace(res.ThemeSummary) == "" {
					t.Errorf("mode=%s seed=%d: expected non-empty ThemeSummary", mode, seed)
				}
				if res.Result.Deck == nil || len(res.Result.Deck.Main) < 40 || len(res.Result.Deck.Main) > 60 {
					t.Fatalf("mode=%s seed=%d: invalid Main size %d", mode, seed, len(res.Result.Deck.Main))
				}
				if len(res.Result.Deck.Extra) > 15 {
					t.Errorf("mode=%s seed=%d: Extra size %d > 15", mode, seed, len(res.Result.Deck.Extra))
				}
				if len(res.Result.Deck.Side) > 15 {
					t.Errorf("mode=%s seed=%d: Side size %d > 15", mode, seed, len(res.Result.Deck.Side))
				}
				if len(res.Result.ValidationIssues) != 0 {
					t.Errorf("mode=%s seed=%d (%s): banlist validation issues: %v", mode, seed, res.ThemeSummary, res.Result.ValidationIssues)
				}
				if len(res.Suggestions.Additions) == 0 {
					t.Errorf("mode=%s seed=%d (%s): expected non-empty Suggestions.Additions", mode, seed, res.ThemeSummary)
				}
				if strings.TrimSpace(res.Suggestions.Summary) == "" {
					t.Errorf("mode=%s seed=%d: expected non-empty Suggestions.Summary", mode, seed)
				}

				// Verify every suggested addition is banlist-legal in TCG and not already maxed out.
				tcgBL := banlists.Get(FormatTCG)
				for _, sug := range res.Suggestions.Additions {
					cd := lookup.Get(sug.Code)
					if cd == nil {
						t.Errorf("suggested unknown card code %d", sug.Code)
						continue
					}
					maxLim := tcgBL.MaxCopies(cd)
					if maxLim == 0 {
						t.Errorf("suggested forbidden/illegal TCG card %s (%d)", sug.Name, sug.Code)
					}
					if sug.CurrentCount >= maxLim {
						t.Errorf("suggested already-maxed card %s (%d/%d)", sug.Name, sug.CurrentCount, maxLim)
					}
				}

				seenYDKs[res.Result.YDK] = true
				seenThemes[res.ThemeSummary] = true
				t.Logf("[%s seed=%d] %s | Main=%d Extra=%d Side=%d | Sugs=%d Swaps=%d",
					mode, seed, res.ThemeSummary, len(res.Result.Deck.Main), len(res.Result.Deck.Extra),
					len(res.Result.Deck.Side), len(res.Suggestions.Additions), len(res.Suggestions.Swaps))
			}

			if len(seenYDKs) < 2 {
				t.Errorf("mode=%s: expected distinct decks across seeds, got only %d unique YDK(s) (themes=%v)",
					mode, len(seenYDKs), seenThemes)
			}
		})
	}
}

func TestRandomizeNewDeckAnyModeAndFormats(t *testing.T) {
	lookup, catalog, banlists, locale := loadTestRandomizerDeps(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for _, format := range []string{FormatTCG, FormatOCG, FormatMD} {
		res, err := RandomizeNewDeck(ctx, lookup, catalog, banlists, nil, RandomizeDeckConfig{
			Mode:           "any",
			Format:         format,
			Locale:         locale,
			TargetMainSize: 40,
			TargetSideSize: 15,
			Seed:           999,
		})
		if err != nil {
			t.Fatalf("RandomizeNewDeck(any, %s): %v", format, err)
		}
		if res.ModeUsed != "archetype" && res.ModeUsed != "hybrid" && res.ModeUsed != "freeform" {
			t.Errorf("format=%s: unexpected ModeUsed=%q", format, res.ModeUsed)
		}
		if len(res.Result.ValidationIssues) != 0 {
			t.Errorf("format=%s (%s): validation issues: %v", format, res.ThemeSummary, res.Result.ValidationIssues)
		}
		if format == FormatMD && len(res.Result.Deck.Side) != 0 {
			t.Errorf("Master Duel deck must have 0 Side cards, got %d", len(res.Result.Deck.Side))
		}
		if len(res.Suggestions.Additions) == 0 {
			t.Errorf("format=%s: expected non-empty suggestions", format)
		}
	}
}

func TestBuildFreeformDeckMechanics(t *testing.T) {
	lookup, _, banlists, _ := loadTestRandomizerDeps(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	cases := []FreeformDeckConfig{
		{Attribute: "DARK", Race: "Dragon", Mechanic: "Synchro", Playstyle: "Combo", Format: FormatTCG, Seed: 11},
		{Attribute: "LIGHT", Race: "Spellcaster", Mechanic: "Fusion", Playstyle: "Midrange", Format: FormatOCG, Seed: 22},
		{Attribute: "WATER", Race: "Machine", Mechanic: "Xyz", Playstyle: "Control", Format: FormatTCG, Seed: 33},
		{Attribute: "FIRE", Race: "Cyberse", Mechanic: "Link", Playstyle: "Going Second", Format: FormatTCG, Seed: 44},
		{Attribute: "LIGHT", Race: "Fairy", Mechanic: "Ritual", Playstyle: "Midrange", Format: FormatTCG, Seed: 55},
	}

	for _, tc := range cases {
		res, err := BuildFreeformDeck(ctx, lookup, banlists, nil, tc)
		if err != nil {
			t.Fatalf("BuildFreeformDeck(%+v): %v", tc, err)
		}
		if len(res.ResultDeckMain()) < 40 {
			t.Errorf("%s: Main size %d < 40", res.DeckTypeName, len(res.Deck.Main))
		}
		if len(res.ValidationIssues) != 0 {
			t.Errorf("%s: banlist issues: %v", res.DeckTypeName, res.ValidationIssues)
		}
		if res.SourceMode != "freeform_theme" {
			t.Errorf("%s: SourceMode=%q, want freeform_theme", res.DeckTypeName, res.SourceMode)
		}
	}
}

func (r AutoBuildResult) ResultDeckMain() []uint32 {
	if r.Deck == nil {
		return nil
	}
	return r.Deck.Main
}

func TestIsCatalogEntryViableFiltersDeadArchetype(t *testing.T) {
	lookup := &search.CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			1001: {ID: 1001, Name: "Banned Starter A", Type: protocol.TypeMonster | protocol.TypeEffect, OT: 3, RoleMask: carddb.RoleStarter},
			1002: {ID: 1002, Name: "Banned Starter B", Type: protocol.TypeMonster | protocol.TypeEffect, OT: 3, RoleMask: carddb.RoleStarter},
			1003: {ID: 1003, Name: "Legal Extender C", Type: protocol.TypeMonster | protocol.TypeEffect, OT: 3, RoleMask: carddb.RoleExtender},
			2001: {ID: 2001, Name: "Live Starter 1", Type: protocol.TypeMonster | protocol.TypeEffect, OT: 3, RoleMask: carddb.RoleStarter},
			2002: {ID: 2002, Name: "Live Extender 2", Type: protocol.TypeMonster | protocol.TypeEffect, OT: 3, RoleMask: carddb.RoleExtender},
			2003: {ID: 2003, Name: "Live Card 3", Type: protocol.TypeSpell, OT: 3, RoleMask: carddb.RoleStarter},
			2004: {ID: 2004, Name: "Live Card 4", Type: protocol.TypeMonster | protocol.TypeEffect, OT: 3, RoleMask: carddb.RoleExtender},
			2005: {ID: 2005, Name: "Live Card 5", Type: protocol.TypeTrap, OT: 3, RoleMask: carddb.RoleQuickDisruption},
			2006: {ID: 2006, Name: "Live Boss 6", Type: protocol.TypeMonster | protocol.TypeLink, OT: 3, RoleMask: carddb.RoleBossPayoff},
		},
	}
	bl := &Banlist{
		Name:   "Test TCG",
		Format: FormatTCG,
		Limits: map[uint32]int{
			1001: 0, // Forbidden
			1002: 0, // Forbidden
		},
	}

	deadDT := &DeckTypeEntry{
		ID:   "dead-arch",
		Name: "Dead Archetype",
		TCGCards: []CardWeight{
			{Code: 1001, Copies: 3, Rate: 100},
			{Code: 1002, Copies: 3, Rate: 95},
			{Code: 1003, Copies: 3, Rate: 80},
		},
	}
	liveDT := &DeckTypeEntry{
		ID:   "live-arch",
		Name: "Live Archetype",
		TCGCards: []CardWeight{
			{Code: 2001, Copies: 3, Rate: 100},
			{Code: 2002, Copies: 3, Rate: 95},
			{Code: 2003, Copies: 3, Rate: 90},
			{Code: 2004, Copies: 3, Rate: 85},
			{Code: 2005, Copies: 2, Rate: 70},
			{Code: 2006, Copies: 2, Rate: 80},
		},
	}

	if isCatalogEntryViable(deadDT, lookup, bl) {
		t.Fatalf("expected deadDT with Forbidden starters to be filtered out as non-viable")
	}
	if !isCatalogEntryViable(liveDT, lookup, bl) {
		t.Fatalf("expected liveDT with 6 legal core cards to be viable")
	}
}

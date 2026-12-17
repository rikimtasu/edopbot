//go:build ignore

// update_meta_data.go refreshes the local offline TCG/OCG/Master Duel banlists,
// Master Duel released card pool, and TCG/OCG/MD meta deck-type breakdowns.
//
// Usage: go run ./scripts/update_meta_data.go
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"time"

	"edopbot/internal/deckbuilder"
)

func main() {
	cdbPath := flag.String("cdb", "./data/cards.cdb", "Path to cards.cdb")
	lflistsDir := flag.String("lflists", "./data/lflists", "Output directory for .lflist.conf files")
	deckTypesPath := flag.String("deck-types", "./data/deck_types.json", "Output path for deck_types.json")
	syncAssets := flag.Bool("sync-assets", true, "Also mirror updated files into internal/deckbuilder/assets")
	maxYMDecks := flag.Int("max-ym-decks", 160, "Maximum active TCG/OCG deck types to snapshot")
	maxMDDecks := flag.Int("max-md-decks", 120, "Maximum active Master Duel deck types to snapshot")
	minRate := flag.Float64("min-rate", 15.0, "Minimum play rate % to retain in deck breakdown")
	flag.Parse()

	extraRoot := ""
	if *syncAssets {
		extraRoot = "./internal/deckbuilder/assets"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	res, err := deckbuilder.UpdateMetaData(ctx, deckbuilder.UpdateMetaConfig{
		CDBPath:        *cdbPath,
		LFListsDir:     *lflistsDir,
		DeckTypesPath:  *deckTypesPath,
		ExtraAssetRoot: extraRoot,
		MaxYMDecks:     *maxYMDecks,
		MaxMDDecks:     *maxMDDecks,
		MinPlayRate:    *minRate,
	})
	if err != nil {
		log.Fatalf("UpdateMetaData: %v", err)
	}
	fmt.Printf("Updated offline data (%s) in %s:\n", res.UpdatedAt, res.Elapsed)
	fmt.Printf("  TCG Banlist : %s\n", res.TCGBanlist)
	fmt.Printf("  OCG Banlist : %s\n", res.OCGBanlist)
	fmt.Printf("  MD Banlist  : %s (%dF / %dL / %dS, %d released cards)\n",
		res.MDBanlist, res.MDForbidden, res.MDLimited, res.MDSemiLimited, res.MDReleased)
	fmt.Printf("  Deck-Types  : %d unified TCG/OCG/MD archetypes\n", res.DeckTypesCount)
	if res.YGOPRODeckTCGDecks > 0 || res.YGOPRODeckOCGDecks > 0 {
		fmt.Printf("  YGOPRODeck  : %d TCG + %d OCG tournament decks merged\n", res.YGOPRODeckTCGDecks, res.YGOPRODeckOCGDecks)
	}
	if res.MyCardCards > 0 || res.MyCardArchetypes > 0 {
		fmt.Printf("  MyCard OCG  : %d ranked card stats, %d archetypes\n", res.MyCardCards, res.MyCardArchetypes)
	}
}

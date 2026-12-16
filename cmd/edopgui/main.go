package main

import (
	"flag"
	"log"
	"os"
	"path/filepath"

	"edopbot/internal/deckbuilder"
	"edopbot/internal/deckoptui"
	"edopbot/internal/ocgcore"
	"edopbot/internal/search"
)

// resolvePath checks path as-is first, then relative to the executable's directory and parent directory
// so double-clicking bin/edopgui.exe from Windows Explorer finds ./data and ./third_party automatically.
func resolvePath(p string) string {
	if _, err := os.Stat(p); err == nil {
		return p
	}
	exe, err := os.Executable()
	if err != nil {
		return p
	}
	exeDir := filepath.Dir(exe)
	for _, base := range []string{exeDir, filepath.Dir(exeDir)} {
		cand := filepath.Join(base, p)
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return p
}

func main() {
	deckPath := flag.String("deck", "./decks/starter_warrior.ydk", "Path to initial .ydk deck")
	indexPath := flag.String("index", "./data/card_index.db", "Path to offline card_index.db")
	cdbPath := flag.String("cdb", "./data/cards.cdb", "Path to offline English cards.cdb")
	jaCDBPath := flag.String("cdb-ja", "./data/cards_ja.cdb", "Path to offline Japanese cards_ja.cdb")
	picsDir := flag.String("pics", "./pics", "Optional local EDOPro pics/ directory for offline artwork")
	scriptsDir := flag.String("scripts", "./third_party/scripts", "Path to CardScripts directory")
	lflistsDir := flag.String("lflists", "./data/lflists", "Directory of EDOPro .lflist.conf banlists")
	deckTypesPath := flag.String("deck-types", "./data/deck_types.json", "Path to offline deck_types.json")
	format := flag.String("format", "tcg", "Initial banlist format: tcg, ocg, md, or none")
	flag.Parse()

	resolvedIndex := resolvePath(*indexPath)
	resolvedCDB := resolvePath(*cdbPath)
	resolvedJACDB := resolvePath(*jaCDBPath)
	resolvedScripts := resolvePath(*scriptsDir)
	resolvedLFLists := resolvePath(*lflistsDir)
	resolvedDeckTypes := resolvePath(*deckTypesPath)
	resolvedDeck := resolvePath(*deckPath)
	resolvedPics := resolvePath(*picsDir)
	dataDir := filepath.Dir(resolvedDeckTypes)

	banlists, err := deckbuilder.LoadBanlistCatalog(resolvedLFLists)
	if err != nil {
		log.Fatalf("LoadBanlistCatalog(%s): %v", resolvedLFLists, err)
	}
	catalog, err := deckbuilder.LoadDeckTypeCatalog(resolvedDeckTypes)
	if err != nil {
		log.Fatalf("LoadDeckTypeCatalog(%s): %v", resolvedDeckTypes, err)
	}
	lookup, err := search.LoadCardLookup(resolvedIndex)
	if err != nil {
		log.Fatalf("LoadCardLookup(%s): %v", resolvedIndex, err)
	}
	locale := deckbuilder.LoadOfflineLocaleData(
		resolvedJACDB,
		filepath.Join(dataDir, "strings_en.conf"),
		filepath.Join(dataDir, "strings_ja.conf"),
	)

	var pool *ocgcore.WorkerPool
	env, err := ocgcore.NewEnv(resolvedCDB, resolvedScripts)
	if err != nil {
		log.Printf("Warning: ocgcore unavailable (%v); Turn-1 simulation disabled", err)
	} else {
		defer env.Close()
		if p, perr := ocgcore.NewWorkerPool(env, 0); perr == nil {
			pool = p
			defer pool.Close()
		}
	}

	log.Printf("Starting EDOPBot Desktop GUI (MyGo) | %d cards | %d offline JP cards | %d archetypes",
		len(lookup.Cards), locale.JACount(), len(locale.AllArchetypes()))

	err = deckoptui.RunDesktopApp(deckoptui.Config{
		DefaultDeckPath: resolvedDeck,
		DefaultFormat:   *format,
		CDBPath:         resolvedCDB,
		JACDBPath:       resolvedJACDB,
		StringsENPath:   filepath.Join(dataDir, "strings_en.conf"),
		StringsJAPath:   filepath.Join(dataDir, "strings_ja.conf"),
		PicsDir:         resolvedPics,
		LFListsDir:      resolvedLFLists,
		DeckTypesPath:   resolvedDeckTypes,
		Lookup:          lookup,
		Catalog:         catalog,
		Banlists:        banlists,
		Locale:          locale,
		Pool:            pool,
	})
	if err != nil {
		log.Fatalf("EDOPBot Desktop GUI error: %v", err)
	}
}

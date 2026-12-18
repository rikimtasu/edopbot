package main

import (
	"flag"
	"log"
	"os"
	"path/filepath"

	"edopbot/internal/botrunner"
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

func resolveDataTargetPath(flagVal, defaultVal, dataDir string) string {
	if flagVal == defaultVal {
		if _, err := os.Stat(flagVal); err == nil {
			return flagVal
		}
		cand := filepath.Join(dataDir, filepath.Base(defaultVal))
		return cand
	}
	return resolvePath(flagVal)
}

func resolveOptionalOverride(flagVal, fallbackDiskPath string) string {
	if flagVal != "" {
		return resolvePath(flagVal)
	}
	if fallbackDiskPath != "" {
		if _, err := os.Stat(fallbackDiskPath); err == nil {
			return fallbackDiskPath
		}
	}
	return ""
}

func main() {
	deckPath := flag.String("deck", "./decks/starter_warrior.ydk", "Path to initial .ydk deck")
	indexPath := flag.String("index", "./data/card_index.db", "Path to offline card_index.db")
	cdbPath := flag.String("cdb", "./data/cards.cdb", "Path to offline English cards.cdb")
	jaCDBPath := flag.String("cdb-ja", "./data/cards_ja.cdb", "Path to offline Japanese cards_ja.cdb")
	stringsENPath := flag.String("strings-en", "", "Optional override path to English strings.conf (defaults to embedded setcodes)")
	stringsJAPath := flag.String("strings-ja", "", "Optional override path to Japanese strings.conf (defaults to embedded setcodes)")
	picsDir := flag.String("pics", "./pics", "Optional local EDOPro pics/ directory for offline artwork")
	artDBPath := flag.String("art-db", "./data/card_art.db", "Path to local SQLite offline card artwork database")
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
	resolvedArtDB := resolveDataTargetPath(*artDBPath, "./data/card_art.db", dataDir)
	resolvedStringsEN := resolveOptionalOverride(*stringsENPath, filepath.Join(dataDir, "strings_en.conf"))
	resolvedStringsJA := resolveOptionalOverride(*stringsJAPath, filepath.Join(dataDir, "strings_ja.conf"))

	banlists, err := deckbuilder.LoadBanlistCatalog(resolvedLFLists)
	if err != nil {
		fatalError("LoadBanlistCatalog(%s): %v", resolvedLFLists, err)
	}
	catalog, err := deckbuilder.LoadDeckTypeCatalog(resolvedDeckTypes)
	if err != nil {
		fatalError("LoadDeckTypeCatalog(%s): %v", resolvedDeckTypes, err)
	}
	lookup, err := search.LoadCardLookup(resolvedIndex)
	if err != nil {
		fatalError("LoadCardLookup(%s): %v", resolvedIndex, err)
	}
	locale := deckbuilder.LoadOfflineLocaleData(
		resolvedJACDB,
		resolvedStringsEN,
		resolvedStringsJA,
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

	picsDirs := deckoptui.DefaultLocalPicsDirs(resolvedPics, resolvedCDB)
	artStore, err := deckoptui.NewOfflineArtStore(resolvedArtDB, picsDirs...)
	if err != nil {
		log.Printf("Warning: offline art DB unavailable (%v); using indexed pics/ only", err)
		artStore, _ = deckoptui.NewOfflineArtStore("", picsDirs...)
	}
	if artStore != nil {
		defer artStore.Close()
	}

	log.Printf("Starting EDOPBot Desktop GUI (MyGo) | %d cards | %d offline JP cards | %d archetypes",
		len(lookup.Cards), locale.JACount(), len(locale.AllArchetypes()))

	botRunner := botrunner.NewRunner()
	defer botRunner.Stop()

	err = deckoptui.RunDesktopApp(deckoptui.Config{
		DefaultDeckPath: resolvedDeck,
		DefaultFormat:   *format,
		CDBPath:         resolvedCDB,
		JACDBPath:       resolvedJACDB,
		StringsENPath:   resolvedStringsEN,
		StringsJAPath:   resolvedStringsJA,
		PicsDir:         resolvedPics,
		ArtDBPath:       resolvedArtDB,
		LFListsDir:      resolvedLFLists,
		DeckTypesPath:   resolvedDeckTypes,
		Lookup:          lookup,
		Catalog:         catalog,
		Banlists:        banlists,
		Locale:          locale,
		Pool:            pool,
		ArtStore:        artStore,
		BotRunner:       botRunner,
	})
	if err != nil {
		fatalError("EDOPBot Desktop GUI error: %v", err)
	}
}

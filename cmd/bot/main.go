package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"edopbot/internal/botrunner"
	"edopbot/internal/deckbuilder"
	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

func main() {
	host := flag.String("host", "127.0.0.1", "EDOPro server or LAN host IP")
	port := flag.Int("port", 7911, "EDOPro server or LAN host port (default 7911)")
	name := flag.String("name", "EDOPBot", "Bot display name in EDOPro")
	pass := flag.String("pass", "", "Room password (empty for open LAN room)")
	protocolName := flag.String("protocol", "edopro", "TCP protocol dialect: edopro or ygopro")
	proVerText := flag.String("pro-ver", "", "Classic YGOPro PRO_VERSION override (decimal or hex, e.g. 0x1360)")
	roomName := flag.String("room", "EDOPBot Room", "Room name when -mode=create")
	mode := flag.String("mode", "join", "Connection mode: 'join' (EDOPro LAN Host) or 'create'")
	deckPath := flag.String("deck", "./decks/starter_warrior.ydk", "Path to .ydk deck file")
	opponentPrior := flag.String("opponent-prior", "", "Optional open opponent .ydk list for hand-trap priors (Main Deck only)")
	autoBuild := flag.String("autobuild", "", "Auto-build a banlist-legal deck for the given deck-type instead of loading -deck (e.g. 'Elfnote', 'Sky Striker')")
	format := flag.String("format", "", "Enforce latest banlist format before joining: tcg, ocg, md (Master Duel), or none")
	lflistsDir := flag.String("lflists", "./data/lflists", "Optional directory of EDOPro .lflist.conf banlists")
	deckTypesPath := flag.String("deck-types", "./data/deck_types.json", "Optional offline deck_types.json catalog override")
	indexPath := flag.String("index", "./data/card_index.db", "Path to card_index.db")
	cdbPath := flag.String("cdb", "./data/cards.cdb", "Path to cards.cdb (for local ocgcore pool)")
	scriptsDir := flag.String("scripts", "./third_party/scripts", "Path to CardScripts directory")
	coreName := flag.String("core", "auto", "Local simulation core: auto, edopro, or ygopro (Fluorohydride DLL)")
	coreDLL := flag.String("core-dll", "", "Optional path to Fluorohydride ygopro-core DLL (used with -core ygopro or -core auto + -protocol ygopro)")
	think := flag.Duration("think", 400*time.Millisecond, "Search budget per decision (0 = tactical scoring without simulations)")
	handChoice := flag.Int("hand", 2, "RPS choice: 1=Scissors, 2=Rock, 3=Paper")
	goFirst := flag.Bool("go-first", true, "Choose to go first when winning RPS")
	rematch := flag.Bool("rematch", true, "Automatically accept rematches")
	matchMode := flag.Bool("match", false, "When -mode=create, host a Best-of-3 Match room instead of Single")
	enableChat := flag.Bool("chat", false, "Send polite [AI] lobby greeting and GG chat messages (recommended for online testing)")
	greeting := flag.String("greeting", "", "Custom lobby greeting when -chat is enabled")
	lobbyTimeout := flag.Duration("lobby-timeout", 0, "Max idle wait in lobby before rehosting in -loop mode (e.g. 10m)")
	replayDir := flag.String("replay-dir", "", "Optional directory to save live duels as EDOPro-playable .yrpX replays")
	traceDir := flag.String("trace-dir", "", "Optional directory to save per-decision JSONL traces for inspection")
	comboBookPath := flag.String("combo-book", "", "Optional path to a compiled combo_book.json opening book override")
	chokePointsPath := flag.String("chokepoints", "", "Optional path to a chokepoints.json hand-trap table override")
	deckDir := flag.String("deck-dir", "", "Optional directory of .ydk decks to rotate through on each -loop session")
	waitForHost := flag.Bool("wait", true, "Keep retrying until EDOPro host is listening")
	loop := flag.Bool("loop", false, "After a duel finishes, wait and join the next room")
	verbose := flag.Bool("verbose", false, "Log every prompt decision")
	flag.Parse()
	if *think < 0 {
		log.Fatal("-think cannot be negative")
	}

	// Also support srvpro/WindBot Key=Value positional args.
	ver := protocol.DefaultClientVersion()
	dialect, proVer, ver, err := resolveProtocolArgs(flag.Args(), host, port, pass, name, deckPath, handChoice, protocolName, *proVerText, ver)
	if err != nil {
		log.Fatalf("%v", err)
	}
	if _, statErr := os.Stat(*deckPath); statErr != nil && !strings.HasSuffix(strings.ToLower(*deckPath), ".ydk") {
		candidate := filepath.Join("decks", *deckPath+".ydk")
		if _, cErr := os.Stat(candidate); cErr == nil {
			*deckPath = candidate
		}
	}

	log.SetFlags(log.Ltime)

	var prior []uint32
	if path := strings.TrimSpace(*opponentPrior); path != "" {
		d, err := deckbuilder.LoadYDK(path)
		if err != nil {
			log.Fatalf("Failed to load opponent prior %q: %v", path, err)
		}
		if len(d.Main) == 0 {
			log.Fatalf("Opponent prior %q has an empty Main Deck", path)
		}
		prior = d.Main
	}

	lookup, err := search.LoadCardLookupWithCDB(*indexPath, *cdbPath)
	if err != nil {
		log.Fatalf("Failed to load card index %q (run cmd/indexer first): %v", *indexPath, err)
	}
	if strings.TrimSpace(*comboBookPath) != "" {
		cb, cbErr := search.LoadComboBook(*comboBookPath)
		if cbErr != nil {
			log.Fatalf("Failed to load combo book %q: %v", *comboBookPath, cbErr)
		}
		lookup.ComboBook = cb
		log.Printf("Loaded combo book %q (%d lines)", *comboBookPath, len(cb.Lines))
	}
	if strings.TrimSpace(*chokePointsPath) != "" {
		cp, cpErr := search.LoadChokePoints(*chokePointsPath)
		if cpErr != nil {
			log.Fatalf("Failed to load choke points %q: %v", *chokePointsPath, cpErr)
		}
		lookup.ChokePoints = cp
		log.Printf("Loaded choke points %q (%d rules)", *chokePointsPath, len(cp.Cards))
	}

	resolvedDeckTypes := *deckTypesPath
	if fi, stErr := os.Stat(resolvedDeckTypes); stErr != nil || fi.IsDir() || fi.Size() == 0 {
		resolvedDeckTypes = search.ResolveDataAssetPath(filepath.Dir(*indexPath), "deck_types.json")
	}
	catalog, cerr := deckbuilder.LoadDeckTypeCatalog(resolvedDeckTypes)
	if cerr != nil {
		log.Printf("Note: deck-type catalog unavailable (%v); opponent archetype inference disabled", cerr)
	}

	var deckPool []*deckbuilder.Deck
	if strings.TrimSpace(*deckDir) != "" {
		entries, derr := os.ReadDir(*deckDir)
		if derr != nil {
			log.Fatalf("Failed to read -deck-dir %q: %v", *deckDir, derr)
		}
		var banlists *deckbuilder.BanlistCatalog
		if strings.TrimSpace(*format) != "" {
			banlists, _ = deckbuilder.LoadBanlistCatalog(*lflistsDir)
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".ydk") {
				continue
			}
			d, lerr := deckbuilder.LoadYDK(filepath.Join(*deckDir, e.Name()))
			if lerr != nil {
				continue
			}
			if banlists != nil {
				bl := banlists.Get(*format)
				if issues := deckbuilder.ValidateWithBanlist(d, lookup, bl); len(issues) > 0 {
					d, _ = deckbuilder.RepairDeckForBanlist(d, lookup, bl)
				}
			}
			deckPool = append(deckPool, d)
		}
		if len(deckPool) > 0 {
			log.Printf("Loaded %d decks from %s for session rotation", len(deckPool), *deckDir)
		}
	}

	var deck *deckbuilder.Deck
	if strings.TrimSpace(*autoBuild) != "" {
		banlists, berr := deckbuilder.LoadBanlistCatalog(*lflistsDir)
		if berr != nil {
			log.Fatalf("Failed to load banlists: %v", berr)
		}
		if catalog == nil {
			log.Fatalf("Failed to load deck-type catalog %q: %v", *deckTypesPath, cerr)
		}
		fmtChoice := *format
		if fmtChoice == "" {
			fmtChoice = deckbuilder.FormatTCG
		}
		res, aerr := deckbuilder.AutoBuildDeck(context.Background(), lookup, catalog, banlists, nil, deckbuilder.AutoBuildConfig{
			DeckType:       *autoBuild,
			Format:         fmtChoice,
			TargetMainSize: 40,
			TargetSideSize: 15,
			Optimize:       true,
			Generations:    25,
			Seed:           42,
		})
		if aerr != nil {
			log.Fatalf("AutoBuildDeck(%q, %s): %v", *autoBuild, fmtChoice, aerr)
		}
		deck = res.Deck
		log.Printf("Auto-built %s deck (%s | mode=%s)", res.DeckTypeName, res.Banlist.Name, res.SourceMode)
	} else if len(deckPool) > 0 {
		deck = deckPool[0]
	} else {
		deck, err = deckbuilder.LoadYDK(*deckPath)
		if err != nil {
			log.Fatalf("Failed to load deck %q: %v", *deckPath, err)
		}
		if strings.TrimSpace(*format) != "" {
			banlists, berr := deckbuilder.LoadBanlistCatalog(*lflistsDir)
			if berr != nil {
				log.Fatalf("Failed to load banlists: %v", berr)
			}
			bl := banlists.Get(*format)
			if issues := deckbuilder.ValidateWithBanlist(deck, lookup, bl); len(issues) > 0 {
				repaired, notes := deckbuilder.RepairDeckForBanlist(deck, lookup, bl)
				deck = repaired
				log.Printf("Auto-repaired deck %s to match %s (%d adjustments):", *deckPath, bl.Name, len(notes))
				for _, n := range notes {
					log.Printf("  * %s", n)
				}
			}
		}
	}

	if issues := deckbuilder.Validate(deck, lookup); len(issues) > 0 {
		log.Printf("Deck validation warnings for %s:", deck.Name)
		for _, iss := range issues {
			log.Printf("  - %s", iss)
		}
	}
	rep := deckbuilder.AnalyzeDeck(deck, lookup)
	log.Printf("Loaded deck %q: %d Main / %d Extra / %d Side | P(>=1 Starter)=%.1f%% P(>=1 HandTrap)=%.1f%%",
		deck.Name, rep.MainSize, rep.ExtraSize, rep.SideSize,
		rep.GoingFirst5.AtLeast1Starter*100, rep.GoingFirst5.AtLeast1HandTrap*100)

	coreOpts, coreErr := resolveCoreOptions(*coreName, *coreDLL, dialect)
	if coreErr != nil {
		log.Fatalf("%v", coreErr)
	}

	// Initialize optional local ocgcore pool (kept ready for local lookahead / diagnostics).
	var pool *ocgcore.WorkerPool
	if *think == 0 {
		log.Print("Tactical mode: simulations disabled")
	} else if env, err := ocgcore.NewEnvWithOptions(*cdbPath, *scriptsDir, coreOpts); err == nil {
		defer env.Close()
		log.Printf("Local ocgcore initialized: core=%s cards=%d", env.CoreKind(), env.CardCount())
		if p, perr := ocgcore.NewWorkerPool(env, 0); perr == nil {
			pool = p
			defer pool.Close()
			pool.WarmupCards(context.Background(), deck.Main, deck.Extra)
		}
	} else {
		log.Printf("Note: local ocgcore env unavailable (core=%s: %v); running pure heuristic/index mode", coreOpts.Core, err)
	}

	engine := search.NewEngine(pool, lookup, search.Config{
		ThinkBudget: *think,
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	chatGreet := ""
	chatEnd := ""
	if *enableChat {
		chatGreet = strings.TrimSpace(*greeting)
		if chatGreet == "" {
			chatGreet = "[AI] EDOPBot (offline Go AI) — casual testing, GLHF!"
		}
		chatEnd = "GG!"
	}

	runner := botrunner.NewRunner()
	sessionIdx := 0
	backoff := 2 * time.Second
	const maxBackoff = 30 * time.Second
	for {
		curDeck := deck
		if len(deckPool) > 0 {
			curDeck = deckPool[sessionIdx%len(deckPool)]
			log.Printf("Session #%d deck: %s (%d Main / %d Extra / %d Side)",
				sessionIdx+1, curDeck.Name, len(curDeck.Main), len(curDeck.Extra), len(curDeck.Side))
		}
		sessionIdx++
		err := runner.RunSession(ctx, botrunner.RunConfig{
			Client: protocol.ClientConfig{
				Protocol:     dialect,
				ProVersion:   uint16(proVer),
				Verbose:      *verbose,
				Host:         *host,
				Port:         *port,
				Name:         *name,
				Pass:         *pass,
				RoomName:     *roomName,
				Mode:         *mode,
				MainDeck:     curDeck.Main,
				ExtraDeck:    curDeck.Extra,
				SideDeck:     curDeck.Side,
				HandChoice:   uint8(*handChoice),
				PreferFirst:  *goFirst,
				AutoRematch:  *rematch,
				Match:        *matchMode,
				ChatGreeting: chatGreet,
				ChatDuelEnd:  chatEnd,
				LobbyTimeout: *lobbyTimeout,
				WaitForHost:  *waitForHost,
				Version:      ver,
			},
			Engine:        engine,
			OpponentPrior: prior,
			Pool:          pool,
			Lookup:        lookup,
			Catalog:       catalog,
			Format:        *format,
			ReplayDir:     *replayDir,
			TraceDir:      *traceDir,
			ThinkBudget:   *think,
			Verbose:       *verbose,
			OnLog: func(line string) {
				log.Print(line)
			},
		})
		if err != nil {
			if ctx.Err() != nil {
				log.Printf("Shutting down.")
				return
			}
			log.Printf("Session ended with error: %v", err)
			if !*loop {
				os.Exit(1)
			}
		} else {
			backoff = 2 * time.Second
		}
		if !*loop || ctx.Err() != nil {
			return
		}
		wait := backoff
		if err != nil {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
		log.Printf("Waiting %s before reconnecting for next duel...", wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func newIdleCycleDetector() *botrunner.IdleCycleDetector {
	return botrunner.NewIdleCycleDetector()
}

func runSession(ctx context.Context, cfg protocol.ClientConfig, engine *search.Engine, liveCtx *search.LiveContext, verbose bool) error {
	_ = liveCtx
	runner := botrunner.NewRunner()
	return runner.RunSession(ctx, botrunner.RunConfig{
		Client:  cfg,
		Engine:  engine,
		Verbose: verbose,
		OnLog: func(line string) {
			log.Print(line)
		},
	})
}

func resolveProtocolArgs(
	posArgs []string,
	host *string,
	port *int,
	pass *string,
	name *string,
	deckPath *string,
	handChoice *int,
	protocolName *string,
	proVerText string,
	ver protocol.ClientVersion,
) (protocol.ProtocolDialect, uint16, protocol.ClientVersion, error) {
	var windVersion uint64
	for _, arg := range posArgs {
		eq := strings.IndexByte(arg, '=')
		if eq <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(arg[:eq]))
		v := strings.Trim(arg[eq+1:], `"`)
		switch k {
		case "host":
			if v != "" {
				*host = v
			}
		case "port":
			if p, err := strconv.Atoi(v); err == nil && p > 0 {
				*port = p
			}
		case "hostinfo", "pass":
			*pass = v
		case "name":
			if v != "" {
				*name = v
			}
		case "deck", "deckfile":
			if v != "" {
				*deckPath = v
			}
		case "hand":
			if h, err := strconv.Atoi(v); err == nil && h >= 1 && h <= 3 {
				*handChoice = h
			}
		case "version":
			if u, err := strconv.ParseUint(v, 0, 32); err == nil {
				windVersion = u
			}
		case "protocol":
			if v != "" {
				*protocolName = v
			}
		}
	}
	dialect := protocol.NormalizeProtocolDialect(protocol.ProtocolDialect(strings.ToLower(strings.TrimSpace(*protocolName))))
	var proVer uint64
	if strings.TrimSpace(proVerText) != "" {
		parsed, perr := strconv.ParseUint(strings.TrimSpace(proVerText), 0, 16)
		if perr != nil || parsed == 0 {
			return "", 0, ver, fmt.Errorf("invalid -pro-ver %q: expected a non-zero 16-bit decimal or hex value", proVerText)
		}
		proVer = parsed
	}
	if dialect == protocol.DialectYGOPro {
		if proVer == 0 && windVersion > 0 && windVersion <= 0xffff {
			proVer = windVersion
		}
	} else if windVersion > 0 {
		ver = protocol.ClientVersion{
			ClientMajor: uint8(windVersion & 0xff),
			ClientMinor: uint8((windVersion >> 8) & 0xff),
			CoreMajor:   uint8((windVersion >> 16) & 0xff),
			CoreMinor:   uint8((windVersion >> 24) & 0xff),
		}
	}
	return dialect, uint16(proVer), ver, nil
}

func resolveCoreOptions(coreFlag, coreDLLFlag string, dialect protocol.ProtocolDialect) (ocgcore.EnvOptions, error) {
	dll := strings.TrimSpace(coreDLLFlag)
	raw := strings.ToLower(strings.TrimSpace(coreFlag))
	if raw == "" || raw == "auto" {
		if dll != "" {
			return ocgcore.EnvOptions{Core: ocgcore.CoreYGOPro, CoreDLLPath: dll}, nil
		}
		if dialect == protocol.DialectYGOPro {
			if found := ocgcore.FindYGOProCoreDLL(""); found != "" {
				return ocgcore.EnvOptions{Core: ocgcore.CoreYGOPro, CoreDLLPath: found}, nil
			}
		}
		return ocgcore.EnvOptions{Core: ocgcore.CoreEDOPro}, nil
	}
	kind, err := ocgcore.ParseCoreKind(raw)
	if err != nil {
		return ocgcore.EnvOptions{}, err
	}
	return ocgcore.EnvOptions{Core: kind, CoreDLLPath: dll}, nil
}

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"edopbot/internal/deckbuilder"
	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
	"edopbot/internal/state"
)

func main() {
	host := flag.String("host", "127.0.0.1", "EDOPro server or LAN host IP")
	port := flag.Int("port", 7911, "EDOPro server or LAN host port (default 7911)")
	name := flag.String("name", "EDOPBot", "Bot display name in EDOPro")
	pass := flag.String("pass", "", "Room password (empty for open LAN room)")
	roomName := flag.String("room", "EDOPBot Room", "Room name when -mode=create")
	mode := flag.String("mode", "join", "Connection mode: 'join' (EDOPro LAN Host) or 'create'")
	deckPath := flag.String("deck", "./decks/starter_warrior.ydk", "Path to .ydk deck file")
	autoBuild := flag.String("autobuild", "", "Auto-build a banlist-legal deck for the given deck-type instead of loading -deck (e.g. 'Elfnote', 'Sky Striker')")
	format := flag.String("format", "", "Enforce latest banlist format before joining: tcg, ocg, md (Master Duel), or none")
	lflistsDir := flag.String("lflists", "./data/lflists", "Optional directory of EDOPro .lflist.conf banlists")
	deckTypesPath := flag.String("deck-types", "./data/deck_types.json", "Optional offline deck_types.json catalog override")
	indexPath := flag.String("index", "./data/card_index.db", "Path to card_index.db")
	cdbPath := flag.String("cdb", "./data/cards.cdb", "Path to cards.cdb (for local ocgcore pool)")
	scriptsDir := flag.String("scripts", "./third_party/scripts", "Path to CardScripts directory")
	think := flag.Duration("think", 400*time.Millisecond, "Max search think budget per decision")
	handChoice := flag.Int("hand", 2, "RPS choice: 1=Scissors, 2=Rock, 3=Paper")
	goFirst := flag.Bool("go-first", true, "Choose to go first when winning RPS")
	rematch := flag.Bool("rematch", true, "Automatically accept rematches")
	waitForHost := flag.Bool("wait", true, "Keep retrying until EDOPro host is listening")
	loop := flag.Bool("loop", false, "After a duel finishes, wait and join the next room")
	verbose := flag.Bool("verbose", false, "Log every prompt decision")
	flag.Parse()

	// Also support EDOPro WindBot-style Key=Value positional args (HostInfo= Port= Version= Name= DeckFile= Hand= Host=).
	ver := protocol.DefaultClientVersion()
	for _, arg := range flag.Args() {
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
		case "deckfile":
			if v != "" {
				*deckPath = v
			}
		case "hand":
			if h, err := strconv.Atoi(v); err == nil && h >= 1 && h <= 3 {
				*handChoice = h
			}
		case "version":
			if u, err := strconv.ParseUint(v, 0, 32); err == nil && u > 0 {
				ver = protocol.ClientVersion{
					ClientMajor: uint8(u & 0xff),
					ClientMinor: uint8((u >> 8) & 0xff),
					CoreMajor:   uint8((u >> 16) & 0xff),
					CoreMinor:   uint8((u >> 24) & 0xff),
				}
			}
		}
	}

	log.SetFlags(log.Ltime)

	lookup, err := search.LoadCardLookup(*indexPath)
	if err != nil {
		log.Fatalf("Failed to load card index %q (run cmd/indexer first): %v", *indexPath, err)
	}

	var deck *deckbuilder.Deck
	if strings.TrimSpace(*autoBuild) != "" {
		banlists, berr := deckbuilder.LoadBanlistCatalog(*lflistsDir)
		if berr != nil {
			log.Fatalf("Failed to load banlists: %v", berr)
		}
		catalog, cerr := deckbuilder.LoadDeckTypeCatalog(*deckTypesPath)
		if cerr != nil {
			log.Fatalf("Failed to load deck-type catalog: %v", cerr)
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

	// Initialize optional local ocgcore pool (kept ready for local lookahead / diagnostics).
	var pool *ocgcore.WorkerPool
	if env, err := ocgcore.NewEnv(*cdbPath, *scriptsDir); err == nil {
		defer env.Close()
		if p, perr := ocgcore.NewWorkerPool(env, 0); perr == nil {
			pool = p
			defer pool.Close()
		}
	} else {
		log.Printf("Note: local ocgcore env unavailable (%v); running pure heuristic/index mode", err)
	}

	engine := search.NewEngine(pool, lookup, search.Config{
		ThinkBudget: *think,
	})

	liveCtx := &search.LiveContext{
		SelfMainDeck:  deck.Main,
		SelfExtraDeck: deck.Extra,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	for {
		if err := runSession(ctx, protocol.ClientConfig{
			Host:        *host,
			Port:        *port,
			Name:        *name,
			Pass:        *pass,
			RoomName:    *roomName,
			Mode:        *mode,
			MainDeck:    deck.Main,
			ExtraDeck:   deck.Extra,
			SideDeck:    deck.Side,
			HandChoice:  uint8(*handChoice),
			PreferFirst: *goFirst,
			AutoRematch: *rematch,
			WaitForHost: *waitForHost,
			Version:     ver,
		}, engine, liveCtx, *verbose); err != nil {
			if ctx.Err() != nil {
				log.Printf("Shutting down.")
				return
			}
			log.Printf("Session ended with error: %v", err)
			if !*loop {
				os.Exit(1)
			}
		}
		if !*loop || ctx.Err() != nil {
			return
		}
		log.Printf("Waiting 2s before reconnecting for next duel...")
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

type idleCycleDetector struct {
	lastTurn       int
	seenIdleStates map[uint64]int
}

func newIdleCycleDetector() *idleCycleDetector {
	return &idleCycleDetector{
		lastTurn:       -1,
		seenIdleStates: make(map[uint64]int),
	}
}

func (d *idleCycleDetector) Reset() {
	d.lastTurn = -1
	clear(d.seenIdleStates)
}

func idleStateActionHash(stateHash uint64, actionKey string) uint64 {
	const fnvPrime64 uint64 = 1099511628211
	h := stateHash ^ 0x9e3779b97f4a7c15
	h *= fnvPrime64
	for i := 0; i < len(actionKey); i++ {
		h ^= uint64(actionKey[i])
		h *= fnvPrime64
	}
	return h
}

// Check records (board.StateHash(), canonicalIdleKey) for the current turn.
// When the exact same (stateHash, action) pair repeats >= 3 times in the same turn,
// it forces Battle Phase (if CanBP) or End Phase (if CanEP) to break true non-HOPT loops
// without cutting off long distinct combo lines.
func (d *idleCycleDetector) Check(board *state.BoardState, idle *protocol.SelectIdleCmdPrompt, resp []byte) ([]byte, bool) {
	if board.Turn != d.lastTurn {
		d.lastTurn = board.Turn
		clear(d.seenIdleStates)
	}
	actionKey := search.CanonicalActionKey(idle, resp)
	if actionKey == "idle:6" || actionKey == "idle:7" {
		return resp, false
	}
	key := idleStateActionHash(board.StateHash(), actionKey)
	d.seenIdleStates[key]++
	if d.seenIdleStates[key] >= 3 {
		if idle.CanBP {
			return protocol.EncodeCmdResponse(6, 0), true
		}
		if idle.CanEP {
			return protocol.EncodeCmdResponse(7, 0), true
		}
	}
	return resp, false
}

func runSession(ctx context.Context, cfg protocol.ClientConfig, engine *search.Engine, liveCtx *search.LiveContext, verbose bool) error {
	board := state.NewBoardState()
	cycleGuard := newIdleCycleDetector()

	cli := protocol.NewClient(cfg, protocol.ClientHandlers{
		OnLog: func(format string, args ...any) {
			log.Printf("[edopro] "+format, args...)
		},
		OnDuelStart: func() {
			board.Reset()
			cycleGuard.Reset()
		},
		OnGameMsg: func(msg protocol.RawMsg) {
			board.ApplyMsg(msg)
			if msg.Type == protocol.MsgWin {
				log.Printf("[duel] MSG_WIN: winner=%d reason=%d (Turn %d, LP %d vs %d)",
					board.Winner, board.WinReason, board.Turn, board.Players[0].LP, board.Players[1].LP)
			}
		},
		OnPrompt: func(pCtx context.Context, prompt protocol.Prompt) ([]byte, error) {
			res, err := engine.ChooseAction(pCtx, board, prompt, nil, board.ActionLog, liveCtx)
			if err != nil {
				return nil, fmt.Errorf("engine.ChooseAction: %w", err)
			}
			resp := res.Response
			// Guard against infinite non-HOPT idle loops on arbitrary user decks.
			if idle, ok := prompt.(*protocol.SelectIdleCmdPrompt); ok {
				if override, broke := cycleGuard.Check(board, idle, resp); broke {
					resp = override
				}
			}
			board.RecordAction(resp)
			if verbose {
				log.Printf("[bot] turn=%d phase=%#x prompt=%d -> resp=%x sims=%d (%s)",
					board.Turn, board.Phase, prompt.MsgType(), resp, res.Simulations, res.String())
			}
			return resp, nil
		},
	})
	return cli.Run(ctx)
}

# EDOPBot

100% offline, non-LLM, deck-agnostic standalone EDOPro bot, auto-deck builder, and GA ratio optimizer in Go.

## Quick Start: Duel the Bot in EDOPro Client

1. **Host a LAN room in EDOPro Client**:
   - Launch **EDOPro** -> click **LAN** -> click **Host** (default port `7911`, empty password or choose a password).
2. **Launch EDOPBot**:
   - Double-click `play_edopro.bat` or run from terminal with any `.ydk` deck:
     ```powershell
     .\bin\edopbot.exe -host 127.0.0.1 -port 7911 -deck .\decks\starter_warrior.ydk
     ```
   - With a room password, custom deck, or automatic TCG/OCG/Master Duel banlist check:
     ```powershell
     .\bin\edopbot.exe -host 127.0.0.1 -port 7911 -pass "1234" -deck .\decks\MyDeck.ydk -format tcg -name "EDOPBot"
     ```
   - Or auto-build a banlist-legal meta deck on the fly and join immediately:
     ```powershell
     .\bin\edopbot.exe -autobuild "Elfnote" -format tcg -host 127.0.0.1 -port 7911
     ```
   - EDOPBot automatically waits for the host (`-wait`), negotiates `ClientVersion` (`VERERROR2` auto-reconnect), repairs banlist violations if needed, uploads the `.ydk` deck, marks **Ready**, plays RPS, selects turn order (`-go-first`), confirms turn timers, handles rematches, and duels using the offline card index + search engine.

### Create-Room Mode (for Remote/Local EDOPro Servers)
```powershell
.\bin\edopbot.exe -mode create -host 127.0.0.1 -port 7911 -room "EDOPBot" -pass "" -deck .\decks\starter_warrior.ydk
```

## Offline Auto-Deck Builder, Banlists & Ratio Optimizer

Supports **TCG**, **OCG**, **Master Duel** (including Master Duel's banlist, released card pool, and top-tier archetypes), and **Unlimited** formats — 100% offline at runtime.

- **Local Web UI** (`http://127.0.0.1:8080`, zero external CDNs):
  Double-click `run_deckopt.bat` or run:
  ```powershell
  .\bin\deckopt.exe -serve 127.0.0.1:8080 -deck .\decks\starter_warrior.ydk
  ```
- **CLI Auto-Build & Deck-Type Listing**:
  ```powershell
  # List top meta deck-types for TCG, OCG, or Master Duel (md)
  .\bin\deckopt.exe -list-deck-types -format tcg
  .\bin\deckopt.exe -list-deck-types -format ocg
  .\bin\deckopt.exe -list-deck-types -format md

  # Auto-build + banlist-aware GA optimize + Turn-1 OCGCore simulation
  .\bin\deckopt.exe -autobuild "Elfnote" -format tcg -optimize -sim-hands 64 -out .\decks\elfnote_tcg.ydk
  .\bin\deckopt.exe -autobuild "Sacred Beast" -format md -optimize -sim-hands 64 -out .\decks\sacred_beast_md.ydk
  ```
- **CLI Ratio Optimization on an Existing `.ydk`**:
  ```powershell
  .\bin\deckopt.exe -deck .\decks\starter_warrior.ydk -format tcg -optimize -sim-hands 64 -out .\decks\optimized.ydk
  ```
- **On-Demand Banlist & Meta Sync (Optional)**:
  Stays 100% offline unless explicitly requested via `update_meta.bat`, `.\bin\deckopt.exe -update-meta`, or the **Update Latest Banlists & Meta Decklists** button inside the Web UI's **Advanced Settings** drawer.

## Rebuilding from Source

```powershell
# 1. Build static libocgcore.a (C++17 + C++-compiled Lua 5.4)
go run ./scripts/build_ocgcore.go

# 2. Build offline card index (data/card_index.db)
go run ./cmd/indexer -cdb ./data/cards.cdb -scripts ./third_party/scripts -out ./data/card_index.db

# 3. Build standalone executables (stripped, no embedded local paths)
go build -trimpath -ldflags="-s -w" -o ./bin/indexer.exe ./cmd/indexer
go build -trimpath -ldflags="-s -w" -o ./bin/edopbot.exe ./cmd/bot
go build -trimpath -ldflags="-s -w" -o ./bin/deckopt.exe ./cmd/deckopt

# 4. Run full test suite
go test -count=1 ./...
```

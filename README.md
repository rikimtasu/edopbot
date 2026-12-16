# EDOPBot

100% offline, non-LLM, deck-agnostic standalone EDOPro bot and deck-building optimizer in Go.

## Quick Start: Duel the Bot in EDOPro Client

1. **Host a LAN room in EDOPro Client**:
   - Launch **EDOPro** -> click **LAN** -> click **Host** (keep the default port `7911`, empty password or choose a password).
2. **Launch EDOPBot**:
   - Double-click `play_edopro.bat` (or run from terminal with any `.ydk` deck, including decks straight from EDOPro's `deck/` folder):
     ```powershell
     .\bin\edopbot.exe -host 127.0.0.1 -port 7911 -deck .\decks\starter_warrior.ydk
     ```
   - With a room password or custom EDOPro deck:
     ```powershell
     .\bin\edopbot.exe -host 127.0.0.1 -port 7911 -pass "1234" -deck "C:\ProjectIgnis\deck\MyDeck.ydk" -name "EDOPBot"
     ```
   - EDOPBot automatically waits for the host (`-wait`), auto-negotiates `ClientVersion` if your EDOPro Client version differs (`VERERROR2` auto-reconnect), uploads the `.ydk` deck, marks **Ready**, plays RPS, selects turn order (`-go-first`), confirms turn timers (`CTOS_TIME_CONFIRM`), handles siding/rematches, and duels using the offline card index + search engine.

### Create-Room Mode (for Remote/Local EDOPro Servers)
```powershell
.\bin\edopbot.exe -mode create -host 127.0.0.1 -port 7911 -room "EDOPBot" -pass "" -deck .\decks\starter_warrior.ydk
```

## Offline Deck Analyzer & Ratio Optimizer

- **Local Web UI** (`http://127.0.0.1:8080`, 100% offline, zero external CDNs):
  Double-click `run_deckopt.bat` or run:
  ```powershell
  .\bin\deckopt.exe -serve 127.0.0.1:8080 -deck .\decks\starter_warrior.ydk
  ```
- **CLI Analysis & GA Ratio Optimization**:
  ```powershell
  .\bin\deckopt.exe -deck .\decks\starter_warrior.ydk -optimize -sim-hands 64 -out .\decks\optimized.ydk
  ```

## Rebuilding from Source

```powershell
# 1. Build static libocgcore.a (C++17 + C++-compiled Lua 5.4)
go run ./scripts/build_ocgcore.go

# 2. Build offline card index (data/card_index.db)
go run ./cmd/indexer -cdb ./data/cards.cdb -scripts ./third_party/scripts -out ./data/card_index.db

# 3. Build standalone executables
go build -o ./bin/indexer.exe ./cmd/indexer
go build -o ./bin/edopbot.exe ./cmd/bot
go build -o ./bin/deckopt.exe ./cmd/deckopt

# 4. Run full test suite
go test -count=1 ./...
```

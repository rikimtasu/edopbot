# EDOPBot

100% offline, non-LLM, deck-agnostic standalone EDOPro bot, native desktop GUI deck builder, and GA ratio optimizer in Go.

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
   - EDOPBot automatically waits for the host (`-wait`), negotiates `ClientVersion` (`VERERROR2` auto-reconnect), repairs banlist violations if needed, uploads the `.ydk` deck, marks **Ready**, plays RPS, selects turn order (`-go-first`), confirms turn timers, handles rematches, and duels using the offline card index + live shadow-state multi-level ISMCTS engine.

### Create-Room Mode (for Remote/Local EDOPro Servers)
```powershell
.\bin\edopbot.exe -mode create -host 127.0.0.1 -port 7911 -room "EDOPBot" -pass "" -deck .\decks\starter_warrior.ydk
```

## Offline Desktop GUI & Auto-Deck Builder

Supports **TCG**, **OCG**, **Master Duel** (banlist, released card pool, and top-tier archetypes), and **Unlimited** formats — **100% offline at runtime** with English & Japanese card search (`data/cards_ja.cdb` + `data/strings_*.conf`).

- **Native Desktop GUI** (powered by [MyGo](https://github.com/egoist/mygo) — in-process custom protocol, native OS Open/Save `.ydk` dialogs, zero open TCP ports):
  Double-click `.\bin\edopgui.exe` or run:
  ```powershell
  .\bin\edopgui.exe
  # or launch from deckopt CLI:
  .\bin\deckopt.exe -gui
  ```
- **Local Browser Mode** (`http://127.0.0.1:8080`, zero external CDNs):
  ```powershell
  .\bin\deckopt.exe -serve 127.0.0.1:8080 -deck .\decks\starter_warrior.ydk
  ```
- **Deck Builder Features (100% Offline)**:
  - **English & Japanese Search + Card Text Search**: Search by English name, Japanese name (Kanji / Hiragana / Katakana), official EN/JP archetype setnames, English & Japanese effect text, or passcode.
  - **Full Yu-Gi-Oh Card Filters**: Filter by Card Kind (Monster, Main Monster, Extra Deck, Spell, Trap), Card Types (Normal, Effect, Fusion, Synchro, Xyz, Link, Ritual, Pendulum, Tuner, Flip, Spirit, Union, Gemini, Toon, Quick-Play, Field, Equip, Continuous, Counter), Monster Type/Race (all 26 races), Attribute, Level/Rank/Link range, Pendulum Scale range, ATK/DEF ranges, and interactive 3×3 Link Arrows.
  - **Manual Deckbuilding & Seed-Based Auto-Build**: Add/remove individual cards directly into Main/Extra/Side, or click **Auto-Build from Added Cards** (`-autobuild-from-deck`) to build a complete legal deck around your manually added cards.
  - **Multi-Archetype & Engine Combination Auto-Builder**: Combine 2+ archetypes/engines (e.g., `Blue-Eyes + Primite`, `Sky Striker + Fiendsmith`, `Branded + Bystial`) using the scrollable Archetype & Engine picker or CLI `-autobuild "Blue-Eyes + Primite"`.
  - **Two-Stage GA + Turn-1 Simulation**: Analytical hypergeometric consistency, dead-card telemetry, Extra Deck summonability & lock auditing, Garnet detection, HOPT duplicate math, hand-trap resilience testing, and Bo3 Side-Deck plans.
- **CLI Auto-Build & Deck-Type Listing**:
  ```powershell
  # List top meta deck-types for TCG, OCG, or Master Duel (md)
  .\bin\deckopt.exe -list-deck-types -format tcg
  .\bin\deckopt.exe -list-deck-types -format ocg
  .\bin\deckopt.exe -list-deck-types -format md

  # Auto-build single archetype or multi-engine combo + GA optimize + Turn-1 sim
  .\bin\deckopt.exe -autobuild "Elfnote" -format tcg -optimize -sim-hands 64 -out .\decks\elfnote_tcg.ydk
  .\bin\deckopt.exe -autobuild "Blue-Eyes + Primite" -format tcg -optimize -sim-hands 64 -out .\decks\be_primite.ydk
  .\bin\deckopt.exe -autobuild-from-deck -deck .\decks\my_seed.ydk -format tcg -optimize -out .\decks\built.ydk
  ```
- **On-Demand Offline Data Sync (Optional)**:
  Stays 100% offline unless explicitly triggered via `.\bin\deckopt.exe -update-meta` or the **Update Offline Banlists, Meta & JP Card DB** button inside **Advanced Settings**.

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
go build -trimpath -ldflags="-s -w -H=windowsgui" -o ./bin/edopgui.exe ./cmd/edopgui

# 4. Run full test suite
go test -count=1 ./...
```

## Credits & Acknowledgments

EDOPBot is built on top of and inspired by the work of the open-source Yu-Gi-Oh and Go communities:

- **[MyGo](https://github.com/egoist/mygo)** by [@egoist](https://github.com/egoist) — Pure-Go cross-platform native desktop GUI framework powering `edopgui.exe` and `deckopt -gui` (native WebView2/WKWebView/WebKitGTK windows, custom in-process protocol, OS file dialogs, and application menus).
- **[ProjectIgnis / EDOPro](https://github.com/ProjectIgnis)** (`ygopro-core`, `CardScripts`, `LFLists`, `BabelCDB`) — Core Yu-Gi-Oh! duel simulation engine, Lua card scripts, English card database, and official TCG/OCG banlist files.
- **[MyCard / ygopro-database](https://github.com/mycard/ygopro-database)** — Offline localized Japanese card database (`locales/ja-JP/cards.cdb`) and official English/Japanese archetype setcode strings (`strings.conf`).
- **[Yu-Gi-Oh! Meta](https://www.yugiohmeta.com)** & **[Master Duel Meta](https://www.masterduelmeta.com)** — Optional on-demand tournament meta deck-type breakdowns and Master Duel banlist / released card pool data.
- **[modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite)** — Pure-Go SQLite driver used to read `cards.cdb`, `cards_ja.cdb`, and `card_index.db` offline.
- **[nordic.nvim](https://github.com/AlexvZyl/nordic.nvim)** by AlexvZyl — MyGo's Nordic palette. **[Google Fonts](https://fonts.google.com/)** — bundled Plus Jakarta Sans, Inter, and JetBrains Mono files served locally.

*Yu-Gi-Oh! and all card names, images, and related properties are trademarks of Studio Dice / SHUEISHA, TV TOKYO, and KONAMI. This project is an unofficial fan-made tool for educational and offline playtesting purposes.*

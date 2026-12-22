# EDOPBot

100% offline, non-LLM, non-neural-net, deck-agnostic standalone EDOPro bot, native desktop GUI deck builder, off-meta brewer, headless self-play arena, and GA ratio optimizer in Go.

## Highlights (v1.9.0)

- **Deck-Agnostic Search Engine**: Shadow-state MO-ISMCTS (Smooth-UCT, LGRF, GRAVE, RHEA, belief tracking), tapered board evaluation (`data/eval_weights.json`), mined `.yrpX` replay priors (`data/replay_priors.json`), optional card-specific tactical overrides (`data/card_overrides.json`), Bo3 carryover, and live posture adaptation.
- **Broad Card-Effect Coverage & Chain Context**: 28-flag PSCT & Lua effect classification across Monsters, Spells, Traps, and specialty mechanics, value-ranked multi-card subset selection for large `SelectCard`/`SelectTribute` pools, live resolving/negated chain-link tracking (`MsgChainSolving`/`MsgChainNegated`), and material/tribute cancel-loop protection.
- **Online Playtesting & Arena Analytics**: Bo3 match rooms (`-match`), lobby timeouts, optional chat greetings, live `.yrpX` recording, per-duel JSONL decision traces (`-trace-dir`), head-to-head matchup counter matrices (`-matrix-out`), and league snapshot gauntlets (`-gauntlet-dir`).
- **100% Offline Deck Builder**: Native desktop GUI (`edopgui.exe`), TCG/OCG/Master Duel banlists, EN/JP search, off-meta synergy brewer, and GA ratio optimizer.

## Quick Start: Duel the Bot in EDOPro Client

> Prebuilt Windows binaries (`bin/*.exe`) and offline card databases are distributed in GitHub Releases. If you cloned this repository from source, follow **Rebuilding from Source** below first.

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
   - EDOPBot automatically waits for the host (`-wait`), negotiates `ClientVersion` (`VERERROR2` auto-reconnect), repairs banlist violations if needed, uploads the `.ydk` deck, marks **Ready**, plays RPS, selects turn order (`-go-first`), confirms turn timers, handles rematches, and duels using the offline card index, mined replay priors (`data/replay_priors.json`), and live shadow-state multi-level ISMCTS engine.

### Create-Room & Online Playtesting Mode (for Remote/Local EDOPro Servers)
```powershell
# Create a Bo3 room with chat greeting, live .yrpX recording, and JSONL decision traces
.\bin\edopbot.exe -mode create -host 127.0.0.1 -port 7911 -room "EDOPBot" -match -chat -greeting "GLHF!" -lobby-timeout 10m -deck .\decks\starter_warrior.ydk -replay-dir .\replay\live -trace-dir .\replay\traces
```

## Offline Desktop GUI, Batch Builder & Off-Meta Brewer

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
  - **Multi-Archetype & Batch Deck Builder**: Combine 2+ archetypes/engines (`Blue-Eyes + Primite`, `Sky Striker + Fiendsmith`), or batch-build Top-N meta / custom lists into `.ydk` files + `batch_manifest.json` directly from the **Batch Deck Builder** panel in `edopgui` or CLI `-batch` / `-batch-top`.
  - **Off-Meta & Seed-Card Brewer (Card Interaction Graph)**: Automatically extracts reusable `EnginePackage` modules across all legal setcodes in `cards.cdb`, builds a directed synergy graph (stat tutors, discard/banish/destroy/GY trigger-to-cost edges, Extra Deck bridges), discovers lock-compatible off-meta hybrids or builds 2-hop reverse shells around any single card, and runs `ocgcore` Turn-1 dead-card surgery + GA polish. Available in `edopgui` and CLI `-brew` / `-brew-seed-card`.
  - **Two-Stage GA + Turn-1 Simulation**: Tuned analytical hypergeometric consistency (modern 12–15 hand-trap friendly, Normal Summon clog and unsummonable Extra Deck penalties), live YGOPRODeck/MyCard meta staple backfilling, dead-card telemetry, Garnet detection, HOPT duplicate math, hand-trap resilience testing, and Bo3 Side-Deck plans.
- **CLI Auto-Build, Batch Build & Off-Meta Brewing**:
  ```powershell
  # List top meta deck-types for TCG, OCG, or Master Duel (md)
  .\bin\deckopt.exe -list-deck-types -format tcg
  .\bin\deckopt.exe -list-deck-types -format ocg
  .\bin\deckopt.exe -list-deck-types -format md

  # Auto-build single archetype or multi-engine combo + GA optimize + Turn-1 sim
  .\bin\deckopt.exe -autobuild "Elfnote" -format tcg -optimize -sim-hands 64 -out .\decks\elfnote_tcg.ydk
  .\bin\deckopt.exe -autobuild "Blue-Eyes + Primite" -format tcg -optimize -sim-hands 64 -out .\decks\be_primite.ydk
  .\bin\deckopt.exe -autobuild-from-deck -deck .\decks\my_seed.ydk -format tcg -optimize -out .\decks\built.ydk

  # Parallel batch-build Top-8 TCG meta decks into ./decks/meta_tcg
  .\bin\deckopt.exe -batch-top 8 -format tcg -batch-out .\decks\meta_tcg -optimize

  # Discover 5 off-meta hybrids with real ocgcore Turn-1 dead-card surgery + GA polish
  .\bin\deckopt.exe -brew -brew-count 5 -format tcg -sim-hands 24 -optimize -brew-out .\decks\brewed

  # Build around any specific card in cards.cdb (2-hop reverse enabler walk)
  .\bin\deckopt.exe -brew-seed-card "King of the Feral Imps" -brew-count 3 -format tcg -sim-hands 24 -optimize -brew-out .\decks\brewed_seed
  ```
- **On-Demand Offline Data Sync (Optional)**:
  Stays 100% offline unless explicitly triggered via `.\bin\deckopt.exe -update-meta` or the **Update Offline Banlists, Meta & JP Card DB** button inside **Advanced Settings**. Syncs ProjectIgnis banlists, Yu-Gi-Oh! Meta, Master Duel Meta, YGOPRODeck TCG/OCG tournament decks, MyCard Arena OCG ranked analytics, and the offline Japanese card DB.

## WindBot CPU benchmark

EDOPBot won from **both starting positions against all 80 playable IceYGO WindBot decks** in a 2,560-game run. One fixed [Morganite Control deck](decks/morganite_control_ocg.ydk) scored 1,802 wins, 743 losses and 15 incomplete games. See the [per-opponent results](docs/benchmarks/windbot.csv) and [reproduction and replay checks](docs/windbot.md).

Join a local EDOPro room with the tested tactical settings. In the desktop GUI, load the same deck and set **Think** to **0**. The default 400 ms setting keeps simulation search enabled.

```powershell
.\bin\edopbot.exe -deck .\decks\morganite_control_ocg.ydk -format ocg -think 0 -host 127.0.0.1 -port 7911
```

## Headless Self-Play Arena & EDOPro Replay Miner

Test decks offline at full `ocgcore` speed, export EDOPro-playable `.yrpX` replays, and mine choke points & winning openers into `./data/replay_priors.json` (automatically loaded by ISMCTS in future duels). Note: mining LZMA-compressed `.yrpX` files requires `xz` or `python3`/`python` on `PATH`.

```powershell
# 1v1 headless bot-vs-bot match with .yrpX export + auto replay mining
.\bin\arena.exe -autobuild-a "Sky Striker" -autobuild-b "Blue-Eyes" -games 6 -replay-dir .\replay\arena -mine-out .\data\replay_priors.json

# Paired Top-10 OCG/TCG meta round-robin with .yrpX export + replay prior mining
.\bin\arena.exe -top-meta 10 -format ocg -games 4 -paired -replay-dir .\replay\ocg_rr -mine-out .\data\replay_priors.json

# Parallel round-robin tournament across a folder of .ydk decks (or comma-separated archetypes/paths)
.\bin\arena.exe -roster .\decks\meta_tcg -games 2 -parallel 4 -think 60ms -game-timeout 20s -replay-dir .\replay\meta_tcg -mine-out .\data\replay_priors.json

# Round-robin with head-to-head counter matrix export (.csv or .json) + JSONL decision traces
.\bin\arena.exe -roster .\decks\meta_tcg -games 4 -parallel 4 -matrix-out .\replay\matrix.csv -trace-dir .\replay\traces

# League snapshot gauntlet (pit current bot against a folder of saved search_config / eval_weights snapshots)
.\bin\arena.exe -deck-a .\decks\labrynth_ocg_opt.ydk -deck-b .\decks\traptrix_ocg_opt.ydk -games 6 -gauntlet-dir .\data\snapshots

# Standalone offline .yrpX replay miner (also works on your own EDOPro replay folder)
.\bin\replayminer.exe -dir .\replay\meta_tcg -out .\data\replay_priors.json
```

## Rebuilding from Source

### Prerequisites
- **Go** (see `go.mod`) and a **C++17 toolchain** (`g++` + `ar`, plus `sqlite3` dev headers/library; e.g., MSYS2 MinGW-w64 on Windows).
- **ProjectIgnis assets** (excluded from git via `.gitignore`):
  - Clone `ProjectIgnis/ygopro-core` (including its `lua/` directory) into `./third_party/ygopro-core`.
  - Clone `ProjectIgnis/CardScripts` into `./third_party/scripts`.
  - Place an EDOPro English card database (`cards.cdb`, e.g., from `ProjectIgnis/BabelCDB` or your local EDOPro install) at `./data/cards.cdb`.

```powershell
# 1. Build static libocgcore.a (C++17 + C++-compiled Lua 5.4)
go run ./scripts/build_ocgcore.go

# 2. Build offline card index (data/card_index.db)
go run ./cmd/indexer -cdb ./data/cards.cdb -scripts ./third_party/scripts -out ./data/card_index.db

# 3. Build standalone executables (stripped, no embedded local paths)
go build -trimpath -ldflags="-s -w" -o ./bin/indexer.exe ./cmd/indexer
go build -trimpath -ldflags="-s -w" -o ./bin/edopbot.exe ./cmd/bot
go build -trimpath -ldflags="-s -w" -o ./bin/deckopt.exe ./cmd/deckopt
go build -trimpath -ldflags="-s -w" -o ./bin/arena.exe ./cmd/arena
go build -trimpath -ldflags="-s -w" -o ./bin/windbotbench.exe ./cmd/windbotbench
go build -trimpath -ldflags="-s -w" -o ./bin/replayminer.exe ./cmd/replayminer
go build -trimpath -ldflags="-s -w -H=windowsgui" -o ./bin/edopgui.exe ./cmd/edopgui

# 4. Run full test suite (or package a full Windows release zip + SHA256 checksum)
go test -count=1 ./...
.\scripts\package_release.ps1 -Version v1.9.0
```

## Credits & Acknowledgments

EDOPBot is built on top of and inspired by the work of the open-source Yu-Gi-Oh and Go communities:

- **[MyGo](https://github.com/egoist/mygo)** by [@egoist](https://github.com/egoist) — Pure-Go cross-platform native desktop GUI framework powering `edopgui.exe` and `deckopt -gui` (native WebView2/WKWebView/WebKitGTK windows, custom in-process protocol, OS file dialogs, and application menus).
- **[ProjectIgnis / EDOPro](https://github.com/ProjectIgnis)** (`ygopro-core`, `CardScripts`, `LFLists`, `BabelCDB`) — Core Yu-Gi-Oh! duel simulation engine, Lua card scripts, English card database, `.yrpX` replay format, and official TCG/OCG banlist files.
- **[WindBot (`IceYGO/windbot`)](https://github.com/IceYGO/windbot)** & **[ProjectIgnis / WindBot-Ignite](https://github.com/ProjectIgnis/WindBot-Ignite)** — Inspiration for per-card tactical overrides (`data/card_overrides.json`), lobby chat etiquette, and online real-player testing workflows.
- **[Galatea-Core](https://github.com/Noctfom/Galatea-Core)** by [@Noctfom](https://github.com/Noctfom) — Inspiration for per-duel JSONL decision traces (`-trace-dir`), value-ranked multi-card selection, resolving chain-link context, head-to-head matchup counter matrices, league snapshot gauntlets, and SHA256 release packaging.
- **[YGOCardCompiler](https://github.com/jjangsangy/YGOCardCompiler)** by [@jjangsangy](https://github.com/jjangsangy) — Inspiration for the offline Series-10 vector SVG card frame aesthetics, quote- and parenthesis-aware PSCT clause breakdown, official conjunction ruling tags (`same · A→B`, `seq · A→B`, `same · indep`, `seq · indep`), interactive quoted card/archetype chips, dossier restriction/timing badges, pre-PSCT warnings, and banlist pill styling in `edopgui`.
- **[MyCard / ygopro-database](https://github.com/mycard/ygopro-database)** & **MyCard Arena** — Offline localized Japanese card database (`locales/ja-JP/cards.cdb`), official English/Japanese archetype setcode strings (`strings.conf`), and optional OCG ranked analytics.
- **[YGOPRODeck](https://ygoprodeck.com)**, **[Yu-Gi-Oh! Meta](https://www.yugiohmeta.com)** & **[Master Duel Meta](https://www.masterduelmeta.com)** — Optional on-demand tournament meta deck-type breakdowns, staple pools, and Master Duel banlist / released card pool data.
- **[modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite)** — Pure-Go SQLite driver used to read `cards.cdb`, `cards_ja.cdb`, and `card_index.db` offline.
- **[nordic.nvim](https://github.com/AlexvZyl/nordic.nvim)** by AlexvZyl — MyGo's Nordic palette. **[Google Fonts](https://fonts.google.com/)** & **Katagami** — bundled Katagami Sans/Mono, Plus Jakarta Sans, Inter, and JetBrains Mono font files served locally under SIL OFL.

*Yu-Gi-Oh! and all card names, images, and related properties are trademarks of Studio Dice / SHUEISHA, TV TOKYO, and KONAMI. This project is an unofficial fan-made tool for educational and offline playtesting purposes.*

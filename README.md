# EDOPBot

100% offline, non-LLM, non-neural-net, deck-agnostic standalone EDOPro bot, native desktop GUI deck builder, off-meta brewer, headless self-play arena, and GA ratio optimizer in Go.

## Highlights (v1.22.0)

[Download the full Windows x64 portable package](https://github.com/rikimtasu/edopbot/releases/download/v1.22.0/edopbot-v1.22.0-portable-win64.zip) with the card index, scripts, GUI and command-line tools.

- **Cyberse, Maliss and Ryzeal:** Use Sigma before filling the Extra Monster Zone, preserve useful Link Monsters and choose Maliss banishes that enable a return. Ice Ryzeal can bring out Sword and set up Detonator with material.
- **Responses and targets:** Compare legal choices on the same sampled position and follow publicly announced targets through the chain. [Read how the search works](docs/decision-search.md).
- **YGOPro:** Continue through reveal notifications that pause the engine without asking for player input.

- **Link Summons and battle decisions:** EDOPBot accounts for the attackers it would spend as Link Materials, checks whether an incoming attack could end the duel, and considers follow-up plays with Maliss White Binder and Hearts Crypter.
- **Deck building:** The builder checks for missing targets of mandatory effects and can replace unsupported cards in freeform builds. See the [Maliss tuning notes](docs/maliss-tuning-2027-01.md) for the experimental settings and results.

- **Opening bait:** On turn one, EDOPBot gives Upstart Goblin and designated bait effects a higher score when it can also play a key card vulnerable to Ash Blossom, such as Branded Fusion. The preference is stronger after a public reveal and ends once Ash has been used. The final play still depends on the search.

- **Anticipating the opponent’s next play:** EDOPBot checks the selected Lua effect for where a Special Summon will come from. It prefers Purulia for the hand, Fuwalos for the Deck or Extra Deck, and Meowls for the Graveyard or banishment. If a revealed Spell can search or draw again, the bot can use Droll & Lock Bird or save Ash Blossom by using a field negate first. These decisions use revealed cards and the current chain. Ambiguous effects keep the usual timing rules.

- **Dual OCGCore Support (Project Ignis & Fluorohydride)**: Supports both the static Project Ignis `ygopro-core` build and dynamic Fluorohydride (`ygopro-core`) DLL loading with dual-core CLI selection (`-core`).
- **Deck-Agnostic Search Engine & Tactical AI**: Shadow-state MO-ISMCTS (Smooth-UCT, LGRF, GRAVE, RHEA, belief tracking), shadow turn-state locks, Turn-End calibration, battle reflection & DEF-position attacker handling, card string decoding, tapered board evaluation (`data/eval_weights.json`), mined `.yrpX` replay priors (`data/replay_priors.json`), optional card-specific tactical overrides (`data/card_overrides.json`), Bo3 carryover, and live posture adaptation.
- **Broad Card-Effect Coverage & Chain Context**: 28-flag PSCT & Lua effect classification across Monsters, Spells, Traps, and specialty mechanics, value-ranked multi-card subset selection for large `SelectCard`/`SelectTribute` pools, live resolving/negated chain-link tracking (`MsgChainSolving`/`MsgChainNegated`), and material/tribute cancel-loop protection.
- **Online Playtesting, Hardening & Arena Analytics**: Bo3 match rooms (`-match`), server presets & TCP probe, reconnect backoff, remote join & enforced lobby timeouts, deck size & tribute fallbacks, symlink confinement, optional chat greetings, live `.yrpX` recording, per-duel JSONL decision traces (`-trace-dir`), head-to-head matchup counter matrices (`-matrix-out`), and league snapshot gauntlets (`-gauntlet-dir`).
- **100% Offline Desktop GUI (`edopgui.exe`)**: Native desktop GUI with Series-10 vector SVG card frames, quote- and parenthesis-aware PSCT clause breakdown, official conjunction ruling tags, interactive quoted card/archetype chips, online testing settings with GUI persistence, TCG/OCG/Master Duel banlists, EN/JP search, off-meta synergy brewer, and GA ratio optimizer.

## Quick Start: Duel the Bot in EDOPro Client

> Prebuilt Windows binaries (`bin/*.exe`) and offline card databases are distributed in GitHub Releases. If you cloned this repository from source, follow **Rebuilding from Source** below first.

1. **Host a LAN room in EDOPro Client**:
   - Launch **EDOPro** (or **EDOProMod**) -> click **LAN** -> click **Host** (default port `7911`, empty password or choose a password).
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
   - EDOPBot automatically waits for the host (`-wait`), negotiates `ClientVersion` (`VERERROR2` auto-reconnect with backoff), repairs banlist violations if needed, uploads the `.ydk` deck, marks **Ready**, plays RPS, selects turn order (`-go-first`), confirms turn timers, handles rematches, and duels using the offline card index, mined replay priors (`data/replay_priors.json`), and live shadow-state multi-level ISMCTS engine.

### Create-Room & Online Playtesting Mode (for Remote/Local EDOPro Servers)
```powershell
# Create a Bo3 room with chat greeting, live .yrpX recording, and JSONL decision traces
.\bin\edopbot.exe -mode create -host 127.0.0.1 -port 7911 -room "EDOPBot" -match -chat -greeting "GLHF!" -lobby-timeout 10m -deck .\decks\starter_warrior.ydk -replay-dir .\replay\live -trace-dir .\replay\traces
```

## Card effects and opponent estimates

The Go indexer reads both `s.initial_effect` and classic `c12345.initial_effect` Lua scripts. It saves each effect's costs, triggers, operations, target restrictions and summon limits in `card_index.db`. The bot matches prompts by card string and activation location so a banished monster's revival cost stays separate from its on-summon search. Older indexes still load. Rebuild with the indexer in [Rebuilding from Source](#rebuilding-from-source) to include details from Lua callbacks. Dynamic script behavior can escape static analysis, so the bot also uses card text and role scores.

When EDOProMod supplies `repositories/delta-bagooska/script`, both the indexer and duel simulator use the updated scripts there first and look up missing cards in the full `script` folder. The classic YGOPro profile uses its own scripts.

During play the bot tracks public reveals, draws and unanswered actions. It estimates seven hand-trap groups: Ash Blossom, Maxx “C”/Mulcharmy, Impermanence/Veiler, Nibiru, Ghost Ogre, Ghost Belle and Droll. For example, it can prioritize a monster negate on the fifth summon when Nibiru is likely. Players can intentionally pass, so each estimate retains some uncertainty.

- `edopbot -opponent-prior path/to/open-list.ydk` optionally uses a published Main Deck list to set the initial probabilities. Without it the bot starts from generic estimates. Arena seats never receive each other's private deck lists for this calculation.
- `-trace-dir` adds a `belief` object to each JSONL decision. It includes revealed copy counts, unknown hand size, face-down count, remaining deck size, the seven estimates and six overlapping indicators for damage reflection, one-turn kills, burn, traps, combos and hand traps.

## Offline Desktop GUI, Batch Builder & Off-Meta Brewer

Supports **TCG**, **OCG**, **Master Duel** (banlist, released card pool, and top-tier archetypes), and **Unlimited** formats — **100% offline at runtime** with English & Japanese card search (`data/cards_ja.cdb` + `data/strings_*.conf`).

- **Native Desktop GUI** (powered by [MyGo](https://github.com/egoist/mygo) — in-process custom protocol, native OS Open/Save `.ydk` dialogs, persistent GUI settings, zero open TCP ports):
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
- **Deck Builder & Card Inspector Features (100% Offline)**:
  - **Series-10 Vector Card Display & PSCT Breakdown**: Renders Series-10 SVG card frames, structured PSCT clauses (`condition : cost ; effect`), official conjunction ruling tags, interactive quoted card/archetype chips, restriction/timing badges, and pre-PSCT warnings.
  - **English & Japanese Search + Card Text Search**: Search by English name, Japanese name (Kanji / Hiragana / Katakana), official EN/JP archetype setnames, English & Japanese effect text, or passcode.
  - **Full Yu-Gi-Oh Card Filters**: Filter by Card Kind, Card Types, Monster Type/Race (all 26 races), Attribute, Level/Rank/Link range, Pendulum Scale range, ATK/DEF ranges, and interactive 3×3 Link Arrows.
  - **Manual Deckbuilding & Seed-Based Auto-Build**: Add/remove individual cards directly into Main/Extra/Side, or click **Auto-Build from Added Cards** (`-autobuild-from-deck`) to build a complete legal deck around your manually added cards.
  - **Multi-Archetype & Batch Deck Builder**: Combine 2+ archetypes/engines (`Blue-Eyes + Primite`, `Sky Striker + Fiendsmith`), or batch-build Top-N meta / custom lists into `.ydk` files + `batch_manifest.json` directly from `edopgui` or CLI `-batch` / `-batch-top`.
  - **Off-Meta & Seed-Card Brewer (Card Interaction Graph)**: Extracts reusable `EnginePackage` modules across all legal setcodes in `cards.cdb`, builds a directed synergy graph, discovers lock-compatible off-meta hybrids or 2-hop reverse shells around any single card, and runs `ocgcore` Turn-1 dead-card surgery + GA polish (`-brew` / `-brew-seed-card`).
  - **Two-Stage GA + Turn-1 Simulation**: Tuned analytical hypergeometric consistency, meta staple backfilling, dead-card telemetry, Garnet detection, HOPT duplicate math, hand-trap resilience testing, and Bo3 Side-Deck plans.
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
  Stays 100% offline unless explicitly triggered via `.\bin\deckopt.exe -update-meta` or the **Update Offline Banlists, Meta & JP Card DB** button inside **Advanced Settings**.

## WindBot CPU Benchmark

EDOPBot won from **both starting positions against all 80 playable IceYGO WindBot decks** in a 2,560-game run. One fixed [Morganite Control deck](decks/morganite_control_ocg.ydk) scored 1,802 wins, 743 losses, and 15 incomplete games. See the [per-opponent results](docs/benchmarks/windbot.csv) and [reproduction and replay checks](docs/windbot.md).

Join a local EDOPro room with the tested tactical settings (in the desktop GUI, load the same deck and set **Think** to **0**; the default 400 ms setting keeps simulation search enabled):

```powershell
.\bin\edopbot.exe -deck .\decks\morganite_control_ocg.ydk -format ocg -think 0 -host 127.0.0.1 -port 7911
```

## Headless Self-Play Arena & EDOPro Replay Miner

Test decks offline at full `ocgcore` speed (with Project Ignis or Fluorohydride core selection), export EDOPro-playable `.yrpX` replays, and mine choke points & winning openers into `./data/replay_priors.json` (automatically loaded by ISMCTS in future duels). Note: mining LZMA-compressed `.yrpX` files requires `xz` or `python3`/`python` on `PATH`.

```powershell
# 1v1 headless bot-vs-bot match with .yrpX export + auto replay mining
.\bin\arena.exe -autobuild-a "Sky Striker" -autobuild-b "Blue-Eyes" -games 6 -replay-dir .\replay\arena -mine-out .\data\replay_priors.json

# Paired Top-10 OCG/TCG meta round-robin with .yrpX export + replay prior mining
.\bin\arena.exe -top-meta 10 -format ocg -games 4 -paired -replay-dir .\replay\ocg_rr -mine-out .\data\replay_priors.json

# Parallel round-robin tournament across a folder of .ydk decks
.\bin\arena.exe -roster .\decks\meta_tcg -games 2 -parallel 4 -think 60ms -game-timeout 20s -replay-dir .\replay\meta_tcg -mine-out .\data\replay_priors.json

# Round-robin with head-to-head counter matrix export (.csv or .json) + JSONL decision traces
.\bin\arena.exe -roster .\decks\meta_tcg -games 4 -parallel 4 -matrix-out .\replay\matrix.csv -trace-dir .\replay\traces

# League snapshot gauntlet (pit current bot against saved search_config / eval_weights snapshots)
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
.\scripts\package_release.ps1 -Version v1.22.0
```

## Credits & Acknowledgments

EDOPBot is built on top of and inspired by the work of the open-source Yu-Gi-Oh and Go communities:

- **[YZJEDG/ygo-duel-ai](https://github.com/YZJEDG/ygo-duel-ai)** and **[EDOProMod](https://github.com/rikimtasu/edopromod)** — Card-IR and Belief-Engine concepts, implemented here with EDOPBot's Lua indexer, public game messages and search engine.
- **[MyGo](https://github.com/egoist/mygo)** by [@egoist](https://github.com/egoist) — Pure-Go cross-platform native desktop GUI framework powering `edopgui.exe` and `deckopt -gui`.
- **[ProjectIgnis / EDOPro](https://github.com/ProjectIgnis)** (`ygopro-core`, `CardScripts`, `LFLists`, `BabelCDB`) & **[Fluorohydride (`ygopro-core`)](https://github.com/Fluorohydride/ygopro-core)** — Core Yu-Gi-Oh! duel simulation engines, Lua card scripts, English card database, `.yrpX` replay format, and official TCG/OCG banlist files.
- **[WindBot (`IceYGO/windbot`)](https://github.com/IceYGO/windbot)** & **[ProjectIgnis / WindBot-Ignite](https://github.com/ProjectIgnis/WindBot-Ignite)** — Inspiration for per-card tactical overrides (`data/card_overrides.json`), lobby chat etiquette, and online real-player testing workflows.
- **[Galatea-Core](https://github.com/Noctfom/Galatea-Core)** by [@Noctfom](https://github.com/Noctfom) — Inspiration for per-duel JSONL decision traces (`-trace-dir`), value-ranked multi-card selection, resolving chain-link context, head-to-head matchup counter matrices, league snapshot gauntlets, and SHA256 release packaging.
- **[YGOCardCompiler](https://github.com/jjangsangy/YGOCardCompiler)** by [@jjangsangy](https://github.com/jjangsangy) — Inspiration for the offline Series-10 vector SVG card frame aesthetics, quote- and parenthesis-aware PSCT clause breakdown, official conjunction ruling tags, interactive quoted card/archetype chips, dossier restriction/timing badges, pre-PSCT warnings, and banlist pill styling in `edopgui`.
- **[MyCard / ygopro-database](https://github.com/mycard/ygopro-database)** & **MyCard Arena** — Offline localized Japanese card database (`locales/ja-JP/cards.cdb`), official English/Japanese archetype setcode strings (`strings.conf`), and optional OCG ranked analytics.
- **[YGOPRODeck](https://ygoprodeck.com)**, **[Yu-Gi-Oh! Meta](https://www.yugiohmeta.com)** & **[Master Duel Meta](https://www.masterduelmeta.com)** — Optional on-demand tournament meta deck-type breakdowns, staple pools, and Master Duel banlist / released card pool data.
- **[modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite)** — Pure-Go SQLite driver used to read `cards.cdb`, `cards_ja.cdb`, and `card_index.db` offline.
- **[nordic.nvim](https://github.com/AlexvZyl/nordic.nvim)** by AlexvZyl — MyGo's Nordic palette. **[Google Fonts](https://fonts.google.com/)** & **Katagami** — bundled Katagami Sans/Mono, Plus Jakarta Sans, Inter, and JetBrains Mono font files served locally under SIL OFL.

*Yu-Gi-Oh! and all card names, images, and related properties are trademarks of Studio Dice / SHUEISHA, TV TOKYO, and KONAMI. This project is an unofficial fan-made tool for educational and offline playtesting purposes.*

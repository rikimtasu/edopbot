# EDOPBot against IceYGO WindBot

The improved CPU beat each of the **80 playable WindBot opponents** at least once going first and once going second. It did this in two separate runs with one [Morganite Control list](../decks/morganite_control_ocg.ydk), 40 main cards, 15 extra cards and no side deck. The list passed the project's October 2026 OCG banlist check. WindBot used its own published decks unchanged, including lists from other formats.

## Results

| CPU and per-opponent report | Seed | Games per deck | Wins | Losses | Draws | Incomplete | Win rate | Opponents beaten from both seats | Opponents with more wins than losses for EDOPBot |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [v1.8.0](benchmarks/windbot-v180.csv) | 1286771 | 32 | 1,375 | 1,173 | 0 | 12 | 54.0% | 79 | 40 |
| [Improved](benchmarks/windbot.csv) | 1286771 | 32 | 1,802 | 743 | 0 | 15 | 70.8% | 80 | 66 |
| [Fresh seed](benchmarks/windbot-confirm.csv) | 8257493 | 40 | 2,236 | 944 | 1 | 19 | 70.3% | 80 | 68 |

Every row includes wins over all 80 opponents. On the matched schedule, EDOPBot improved by **427 wins** and **16.8 percentage points**. Both versions used the same deck, shuffled opening hands, assigned seats, benchmark adapter and tactical mode. The baseline used the search, state and runner logic from [EDOPBot v1.8.0](../README.md) at `51f03cfd9408c12a55c282aee53ab07fafaaa601`, with the live runner's existing action tracking exposed to the adapter. WindBot may make different choices when a run is repeated.

Win rate is wins divided by finished games, including draws. The fresh run had 1,140 wins going first and 1,096 going second. There were 2,225 LP wins and 11 deck-out wins. ChainBurn (9–31), Apophis (10–30) and ChaosRitual (12–28) still won their series. These results measure a fixed EDOPBot deck against the roster. They do not establish a winning record with every mirror deck or a win in every duel.

All incomplete games were against Archfiend. Its executor repeatedly chose to Special Summon Regenesis Archfiend (95718355) and cancelled the reveal selection. Each reached the 1,000-decision limit without a core winner. The harness recorded an error and never substituted a play or awarded a win. In the fresh run, the other 21 Archfiend games ended 14–7 for EDOPBot.

## Play with the tested settings

From the project root with an EDOPro host listening on loopback, run

```powershell
.\bin\edopbot.exe -deck .\decks\morganite_control_ocg.ydk -format ocg -think 0 -host 127.0.0.1 -port 7911
```

The desktop equivalent is to load the same YDK, choose OCG and set **Think** to **0**. Zero uses the CPU's tactical scoring and battle solver without simulations. The normal live default is 400 ms. For the exact benchmark card index, add `-index .\bin\wb-data\card_index.db` after the preparation step below.

The CPU now considers when to remove a board, when to leave the field empty for Evenly Matched, how to sequence draws and summons, which monster should receive an equip, and when to negate a summon or an opposing effect. The battle solver and target picker use the same equipped combat stats. The decision logic receives the player's own deck and visible duel information. It never receives the WindBot executor name.

## Reproduce the runs

Start with the [source build prerequisites](../README.md#rebuilding-from-source). The tested platform was Windows amd64 with Go 1.27.3 and ProjectIgnis/ygopro-core at `e7f3e9b461c09c1aca63a291883bb33ac21d6f58`. Build the core before the Go commands. The steps below use Python 3 and 7-Zip. Skip clones or preparation steps already completed with the same revisions.

```powershell
git clone https://github.com/IceYGO/windbot.git third_party/ice-windbot
git -C third_party/ice-windbot checkout 8c432e437f75056f543b9b447ece0e04d740279b
git clone https://github.com/ProjectIgnis/BabelCDB.git third_party/wb-cdb
git -C third_party/wb-cdb checkout b8268f3d719c358f7151892afddce82fb24a86a7
git clone https://github.com/ProjectIgnis/CardScripts.git third_party/wb-scripts
git -C third_party/wb-scripts checkout 21e3d3c74af73edbf8d82269588b0805df4bb89f
```

Download the [WindBot release](https://github.com/IceYGO/windbot/releases/download/latest/WindBot.7z) into `third_party/WindBot.7z`. The release tag moves. The archive used here had SHA-256 `211b230e3ac2931fc000fe594f23a4a6c0fa19e7973f1c271bcfca26c8c776bf`. If it changes, use a saved copy or build the pinned source with its [upstream workflow](https://github.com/IceYGO/windbot/blob/8c432e437f75056f543b9b447ece0e04d740279b/.github/workflows/test-build.yml).

```powershell
7z x third_party/WindBot.7z -othird_party/windbot-release
python scripts/prepare_windbot.py
go run ./cmd/indexer -cdb bin/wb-data/cards.cdb -scripts bin/wb-data/scripts -out bin/wb-data/card_index.db
go build -o bin/windbotbench.exe ./cmd/windbotbench
go test ./cmd/windbotbench -run TestMorganiteControlOCG
```

[Preparation](../scripts/prepare_windbot.py) writes a new directory under `bin` and leaves the normal card database intact. The staged database has 14,890 entries. The base data was missing 21 IDs used by WindBot. The staging step adds the BETB release and maps six IMPH preview IDs to their printed passcodes for Ashtra, including the corresponding Lua filenames. Both sides use the staged data.

Run the 40-game schedule from the project root. The adapter launches the released WindBot executable on loopback. Reduce `-parallel` if necessary. Give each run a separate CSV and replay directory.

```powershell
.\bin\windbotbench.exe -windbot-exe third_party/windbot-release/WindBot/WindBot.exe -decks all -edop-deck decks/morganite_control_ocg.ydk -cdb bin/wb-data/cards.cdb -index bin/wb-data/card_index.db -scripts bin/wb-data/scripts -games 40 -paired -seed 8257493 -think 0 -parallel 14 -game-timeout 100s -max-steps 1000 -csv bin/confirm.csv -replay-dir replay/confirm -verbose
```

The 32-game comparison used `-games 32 -seed 1286771`. Add `-trace-dir replay/decisions` to save EDOPBot's ranked decisions. Omitting `-edop-deck` selects mirror play, a different experiment.

## Audit the evidence

```powershell
.\bin\windbotbench.exe -windbot-exe third_party/windbot-release/WindBot/WindBot.exe -windbot-source third_party/ice-windbot -edop-deck decks/morganite_control_ocg.ydk -games 40 -seed 8257493 -csv bin/confirm.csv -replay-dir replay/confirm -audit bin/confirm-summary.csv
```

The [verifier](../cmd/windbotbench/audit.go) compares the release lists to the case-sensitive [source registrations](https://github.com/IceYGO/windbot/tree/8c432e437f75056f543b9b447ece0e04d740279b/Game/AI/Decks). There are 74 Normal and 6 Easy opponents. The two Test registrations, Test and Lucky, point to an absent `AI_Test.ydk`. During play, the server checks the complete main-plus-extra card multiset uploaded by WindBot. Both clients receive filtered messages, including hidden draws, sets and selections. Each pair reuses the seed with seats exchanged. Each seat gets its own shuffle stream.

The audit requires exactly one row per scheduled game, checks seat names, seed, deck sizes and both opening hands, then reconstructs the turn count, LP, winner and win reason from the recorded core packets. Incomplete replays have no win message. A repeated identical win packet counts only once. This checks the recorded outcomes independently of the live score counters. It does not re-simulate hidden decisions from the packet stream.

In a saved evidence archive, the three folders `v180`, `improved` and `confirm` each contain `games.csv`, `summary.csv` and a `replays` directory. To verify an extracted folder, point `-csv` and `-replay-dir` at those paths and use the matching seed and game count. The file `wins.csv` indexes one winning replay per opponent and starting position for each improved run.

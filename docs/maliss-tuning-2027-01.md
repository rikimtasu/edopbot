# Maliss OCG search tuning, January 2027 list

Run date: 2026-12-26

## Deck and list

The 40-card Main Deck, 15-card Extra Deck, and 15-card Side Deck are in [`decks/maliss_ocg_2027-01.ydk`](../decks/maliss_ocg_2027-01.ydk). It was generated from the project's offline Maliss OCG meta catalog with the January 2027 list snapshot in [`data/lflists/2027.01-OCG.lflist.conf`](../data/lflists/2027.01-OCG.lflist.conf). The deck builder reported it legal under that snapshot and removed Droll & Lock Bird, which becomes Forbidden on January 1, 2027. Its 64-hand turn-one simulation reported 98.4% playable hands. The Extra Deck audit produced nine off-archetype/lock warnings, so treat the result as a starting list, not a tournament-verified list.

The list snapshot keeps the October 2026 OCG file intact and applies the January changes listed in the official announcement: Cross-Sheep, Protectcode Talker, Droll, and Elfnote Tinia Forbidden; Elfnote Power Patron, Ars Magna the Finite and the Infinite, Ragged Records of Rites, and Heat Wave Limited; Chaos Ruler, Dandylion, Cyber-Stein, Fishborg Blaster, and Level Eater Limited; Phantom of Yubel, Premature Burial, and One for One Semi-Limited; and Snake-Eyes Poplar, Superheavy Samurai Soulpiercer, Primeval Planet Perlereino, and Pot of Extravagance Unlimited.

Sources: [official January 2027 OCG announcement, via YGOrganization](https://ygorganization.com/drollnomore), [January 2027 OCG list reference](https://yugipedia.com/wiki/January_2027_Lists_(OCG)). The project card catalog is generated from several sources and dated 2026-12-19; validate card-pool coverage and the Extra Deck lines before treating this generated list as final.

## Search tuning

Both tuning passes used the existing `cmd/arena` optimizers with the same Maliss list for both bots, paired seats, and 400 ms per decision. They tuned search settings only, leaving `data/eval_weights.json` unchanged.

| Candidate | Training | Held-out mirror result vs `data/search_config.json` | Readout |
| --- | ---: | ---: | --- |
| SPSA [`data/search_config_maliss_2027-01.json`](../data/search_config_maliss_2027-01.json) | 8 iterations, 2 games per evaluation; optimizer reported 100% best score | 19–29 over two independent 24-game paired runs (39.6% total) | Rejected; training score did not generalize |
| NTBEA [`data/search_config_maliss_ntbea_2027-01.json`](../data/search_config_maliss_ntbea_2027-01.json) | 20 evaluations, 2 games per evaluation; optimizer reported 100% best score | 12–12 over one 24-game paired run (50%, reported 95% interval ±20 percentage points) | No demonstrated gain |

The existing baseline remains the recommended configuration. Its settings are `exploration_c=1.614`, `pw_constant=2.82`, `pw_exponent=0.548`, and `smooth_uct_gamma=0.182`. Neither candidate should replace it on this evidence. The very small tuning evaluations produce noisy scores, and the self-play optimizer's 100% training scores were misleading. The SPSA candidate lost both larger validations. NTBEA tied on its first held-out seed and needs more evaluation before adoption.

The SPSA candidate also recorded 3–5 against each of Labrynth Control, Cyberse Combo, and Traptrix Control in eight paired games apiece at 400 ms. Those are matchup stress checks only; they compare different decks and do not isolate the effect of the search settings.

## Follow-up: common-seed tuning

The initial tuner changed the duel seed on every candidate (`base seed + evaluation number * 7919`). That made SPSA/NTBEA compare different opening hands and shuffle outcomes along with the search settings. Candidate A and baseline B also shared a mutable `CardLookup`, so optional evaluation-weight tuning could leak candidate weights into the baseline during a match. Both issues are fixed in `cmd/arena`: candidate evaluations reuse the same paired seed schedule, and each bot gets its own lookup copy. Snapshot configs and weights are now honored by the tuning path.

Using that evaluator, SPSA and NTBEA still failed held-out validation on paired Maliss mirrors at 400 ms:

| Candidate | Training budget | Held-out results vs baseline |
| --- | ---: | ---: |
| [`search_config_maliss_common-seed_2027-01.json`](../data/search_config_maliss_common-seed_2027-01.json) | SPSA, 4 iterations × 4 games/evaluation; 100% reported best score | 19–29 across two independent 24-game runs |
| [`search_config_maliss_common-ntbea_2027-01.json`](../data/search_config_maliss_common-ntbea_2027-01.json) | NTBEA, 12 evaluations × 4 games/evaluation; 75% reported best score | 20–28 across two independent 24-game runs |

The original baseline remains the only supported recommendation. Common seeds improve candidate comparability, but small self-play schedules still overfit to Maliss mirror lines. This evaluation result does not imply that the finite-inventory hidden-hand sampler itself reduces strength; the benchmark compares search configs with the same code and sampler.

The same 30-generation GA deck ratio optimizer was tried on the Maliss list with 128 opening hands. Its proxy fitness rose from 119.91 to 170.53 and simulated playability went from 99.2% to 100%, while average simulated board score rose from 15.81 to 17.07. However, the optimizer moved the list away from core cards and added several off-engine @Ignister/Cyberdark cards. In 48 paired same-list matches, that optimized deck lost 15–33 to the original list. The proxy improved while actual duels worsened, so the generated [`maliss_ocg_2027-01-optimized.ydk`](../decks/maliss_ocg_2027-01-optimized.ydk) is retained as a rejected experiment, not a recommended deck.

Two quick current-code checks also compared the finite-inventory hidden-hand change against the pre-change v1.13.0 executable on the same paired WindBot schedule. With the Maliss list the score was 3–29 current versus 4–28 old. With the Morganite benchmark list it was 22–10 current versus 23–9 old. These 32-game checks show no measurable strength lift and are too small to establish a regression. The paired simulation runs use a different core build and data path from those WindBot checks, so they should not be combined into one estimate.

## Reproduction

Build the arena from the EDOPBot repository root:

```powershell
go build -o .\bin\arena.exe .\cmd\arena
```

Example small SPSA run:

```powershell
.\bin\arena.exe -deck-a .\decks\maliss_ocg_2027-01.ydk -deck-b .\decks\maliss_ocg_2027-01.ydk -format ocg -paired -games 2 -think 400ms -seed 20270103 -game-timeout 60s -max-steps 600 -replay-dir "" -tune-spsa -tune-iters 8 -tune-config-out .\data\search_config_maliss_2027-01.json
```

Held-out comparison of a candidate in A against the baseline in B:

```powershell
.\bin\arena.exe -deck-a .\decks\maliss_ocg_2027-01.ydk -deck-b .\decks\maliss_ocg_2027-01.ydk -format ocg -paired -games 24 -think 400ms -seed 20270210 -game-timeout 60s -max-steps 600 -replay-dir "" -config-a .\data\search_config_maliss_2027-01.json -config-b .\data\search_config.json
```

## `hint_timing` hidden-information report

The bundled YGOPro core writes both `core.hint_timing[playerid]` and `core.hint_timing[1-playerid]` into `MSG_SELECT_CHAIN` in [`third_party/ygopro-core/playerop.cpp`](../third_party/ygopro-core/playerop.cpp#L477). The protocol parser stores those values as `SelectChainPrompt.HintSelf` and `HintOppo` in [`internal/protocol/messages.go`](../internal/protocol/messages.go#L275) and [`internal/protocol/messages.go`](../internal/protocol/messages.go#L756). A repository-wide reference search found no reads of either field outside parsing and WindBot packet serialization. The search action key for chain choices uses the visible chain item's code, location, and description in [`internal/search/ismcts.go`](../internal/search/ismcts.go#L2577); it does not incorporate timing hints. Based on the checked Go code, the reported hidden-information value is transmitted and parsed but does not currently enter EDOPBot's search, action signature, score, or trace key.

This is a source-level check of this repository revision. It does not establish that every external engine build or client adapter handles the fields identically.

## Hidden-hand and strategy scenario follow-up

The shadow-state builder now samples each hidden opponent hand from a finite remaining-card inventory. It removes known pinned cards and, when using the generic fallback pool, publicly visible cards; each draw removes one copy before the next draw. When an inferred archetype pool is available, current-game face-up/revealed copies have already been removed by `InferOpponentArchetype`, so the sampler avoids subtracting them twice. Pass-window, match-history, and replay priors adjust draw odds without adding a card outside the remaining inventory. State-delta pass evidence now includes a single unknown hand card. Once live protocol messages are observed, coarse state-delta inference is disabled so unrelated actions cannot create phantom pass windows.

Focused tests cover deck copy conservation, no reuse of a publicly seen copy, pass evidence with one unknown card, and action-conditioned sampling. Video-derived tactical scenarios are recorded beside the test cases in [`internal/search/chokepoints_test.go`](../internal/search/chokepoints_test.go): hold Ash on Pot of Desires/Aluber, use it on Branded Fusion, and let a visible lethal board change the hold decision. The linked videos are strategy sources for hypotheses; tests assert EDOPBot's scorer on these explicit state fixtures.

Validation run: `go test ./internal/search -count=1` passed after the hidden-hand and strategy-case changes.

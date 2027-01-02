# Live decision search

EDOPBot v1.22.0 extends the v1.21.0 search engine. The normal `cmd/bot` and `cmd/windbotbench` entry points both use it. The tactical settings, sidecar wire protocol and card database format are unchanged.

## Combo sequencing

For Cyberse and Maliss lists, the bot checks the acting player's own deck and the legal commands for the current prompt. It can bring back Mathmech Sigma before using an Extra Monster Zone, keep a revived Transcode Talker pair, and choose Maliss banishes with a useful return. It defers to the battle policy when an attack can win the duel. For Ryzeal, it can Normal Summon Ice to bring out Sword and make Detonator with material. See [Cyberse decisions](../internal/search/cyberse.go) and [target preferences](../internal/search/payoff.go).

## Decisions between Main Phase commands

After a Normal Summon, Special Summon or activation, the engine keeps a copy of the last visible position and a short sequence of the acting player's decisions. It discards that sequence on an opposing activation, negation, phase change or turn change. It also skips positions whose equip relationships the simulation cannot reconstruct.

At a target, material, effect or option prompt, an existing continuation from the deeper search takes priority if the prompt and action still match. Otherwise, the bot can compare up to three distinct legal responses, including optional own triggers. All branches use the same sampled world. The solver tries to reach the next open position with each choice, using the existing tactical policy for intervening decisions. If any branch fails, times out or cannot reproduce the selected action, it falls back to the ordinary decision policy. The time limit is one third of the configured think time, capped at 65 ms. This extra search needs a worker pool and at least 80 ms of configured think time.

If a challenger wins a three-way comparison, the bot checks that choice and the original favorite in a second sampled position within the same deadline. A missing or late result preserves the tactical choice.

End Phase stays legal throughout the search. If the selected live action would end the turn with an unused defensive trap or Quick-Play Spell, the bot can switch to a Set action it already explored. This check preserves a free zone and skips duplicate sets, an empty-field Evenly Matched line and traps that can already activate from hand.

## Following a response through the chain

The bot tracks the response it picked until the core announces that activation. A target or declaration prompt may arrive after that announcement. In this case the bot looks one link below its own effect to identify the opposing action. For example, Effect Veiler prefers the monster that activated its effect over a larger unrelated monster. A declaration for Crossout Designator must satisfy the core's opcode filter. Copies already in the player's hand or visible zones do not count as remaining in the Main Deck.

The host can blank every opposing card code in a selection packet. Before scoring and deduplication, the bot maps public field, graveyard and face-up banished slots back to the visible board. Opposing hands, decks, Extra Decks and face-down cards stay masked. The original packet stays intact. A graveyard target announced by `MSG_BECOME_TARGET` is associated with its chain link in both protocol dialects. Called by the Grave checks for the activating monster in the graveyard or a matching declared revival target. A slot that now contains a different card no longer qualifies.

## Verification

From the EDOPBot repository, with the native core and indexed card data available:

```powershell
go test ./... -count=1
go vet ./...
go test ./internal/search -run 'Test(LiveSearchResolves|MaterialKeysAnd|ResolutionDoesNotReuse|ShadowUsesActing|EngineDefers|ResponseFollows|ExosisterProtects|CrossoutRequires|TraceOnlyCollapses|CalledBy|PublicSelection|PreserveBattleAndEndPhase)' -count=1 -v
```

The live search test uses the native core to resolve Reinforcement of the Army for each seat. Check that it runs on your platform; it skips if the core is unavailable. The response returned to a live duel always comes from the actual prompt. Simulated action indices are local to their branches.

Report fixed-deck and same-list results separately. A control deck can do well across the opponent roster even when the general bot still struggles to pilot some of the opponents' own decks. Compare identical seeds and seats and retain incomplete games in the report.

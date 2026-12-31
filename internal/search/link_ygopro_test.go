package search

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// Exercise the actual material, placement, trigger, banish and revival
// prompts. Both Links are available, with different follow-up resources.
func TestMalissYGOProLinkLines(t *testing.T) {
	root := os.Getenv("EDOPBOT_TEST_YGOPRO_PROFILE")
	if root == "" {
		t.Skip("set EDOPBOT_TEST_YGOPRO_PROFILE to a YGOPro profile directory")
	}
	env, err := ocgcore.NewEnvWithOptions(filepath.Join(root, "cards.cdb"), filepath.Join(root, "script"), ocgcore.EnvOptions{Core: ocgcore.CoreYGOPro, CoreDLLPath: filepath.Join(root, "ocgcore_ygopro64.dll")})
	if err != nil {
		t.Fatal(err)
	}
	defer env.Close()
	lookup := loadTestLookup(t)
	for _, want := range []uint32{whiteBinder, heartsCrypter} {
		t.Run(lookup.Get(want).Name, func(t *testing.T) {
			cfg := ocgcore.StateConfig{Seed: [4]uint64{1, 2, 3, 4}, Flags: protocol.DuelModeMR5, LP: [2]uint32{8000, 8000}, Cards: []ocgcore.PlacedCard{
				{Code: fixMalissWhiteRabbit, Loc: protocol.LocationMZone, Seq: 0, Pos: protocol.PosFaceUpAttack},
				{Code: fixMalissMarchHare, Loc: protocol.LocationMZone, Seq: 1, Pos: protocol.PosFaceUpAttack},
				{Code: fixAshBlossom, Loc: protocol.LocationMZone, Seq: 2, Pos: protocol.PosFaceUpAttack},
				{Code: whiteBinder, Loc: protocol.LocationExtra, Pos: protocol.PosFaceDownDefense},
				{Code: heartsCrypter, Loc: protocol.LocationExtra, Pos: protocol.PosFaceDownDefense},
				{Code: 20726052, Loc: protocol.LocationDeck, Pos: protocol.PosFaceDownDefense},
				{Code: fixAshBlossom, Loc: protocol.LocationDeck, Pos: protocol.PosFaceDownDefense},
				{Code: fixAshBlossom, Owner: 1, Con: 1, Loc: protocol.LocationDeck, Pos: protocol.PosFaceDownDefense},
			}}
			if want == heartsCrypter {
				cfg.Cards = append(cfg.Cards, ocgcore.PlacedCard{Code: 20726052, Loc: protocol.LocationRemoved, Pos: protocol.PosFaceUpAttack})
				cfg.Cards = append(cfg.Cards, ocgcore.PlacedCard{Code: 89631139, Owner: 1, Con: 1, Loc: protocol.LocationMZone, Pos: protocol.PosFaceUpAttack})
			}
			duel, err := env.NewDuelFromState(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer duel.Close()
			st := state.NewBoardState()
			engine := NewEngine(nil, lookup, Config{Seed: 1})
			revived := false
			for i := 0; i < maxComboPrompts; i++ {
				res, err := duel.Step()
				if err != nil || res.Status != ocgcore.StatusAwaiting {
					t.Fatalf("step %d: %v status %v", i, err, res.Status)
				}
				if err = st.ApplyBatchWithDialect(res.Messages, duel.ProtocolDialect()); err != nil {
					t.Fatal(err)
				}
				if err = st.SyncFromDuel(duel); err != nil {
					t.Fatal(err)
				}
				pr, ok := extractLastPromptWithDialect(res.Messages, duel.ProtocolDialect())
				if !ok {
					t.Fatalf("step %d: missing prompt", i)
				}
				for _, m := range st.Players[0].MZone {
					if m != nil && m.Code == fixMalissWhiteRabbit && st.Players[0].LP == 7700 {
						revived = true
					}
				}
				if _, idle := pr.(*protocol.SelectIdleCmdPrompt); idle && i > 0 {
					summoned := false
					for _, m := range st.Players[0].MZone {
						if m != nil {
							summoned = summoned || m.Code == want
						}
					}
					if !summoned || want == whiteBinder && !revived {
						t.Fatalf("summoned=%v revived=%v LP=%d", summoned, revived, st.Players[0].LP)
					}
					return
				}
				a, err := engine.ChooseAction(context.Background(), st, pr, nil, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("%d %s", i, CanonicalActionKey(pr, a.Response))
				st.RecordPromptAction(pr, a.Response)
				if err = duel.Respond(a.Response); err != nil {
					t.Fatal(err)
				}
			}
			t.Fatal("did not complete line")
		})
	}
}

package search

import (
	"context"
	"encoding/binary"
	"path/filepath"
	"testing"
	"time"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func loadTestLookup(t *testing.T) *CardLookup {
	t.Helper()
	idxPath := filepath.Join("..", "..", "data", "card_index.db")
	l, err := LoadCardLookup(idxPath)
	if err != nil {
		t.Fatalf("LoadCardLookup(%s): %v", idxPath, err)
	}
	return l
}

func TestBoardScorerAndTacticalPriors(t *testing.T) {
	lookup := loadTestLookup(t)

	// 1. Board scorer favors Baronne de Fleur + higher LP over empty board
	st := state.NewBoardState()
	st.Players[0].MZone[0] = &state.CardInstance{Code: 84815190, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
	s0 := ScoreBoard(st, 0, lookup)
	s1 := ScoreBoard(st, 1, lookup)
	if s0 <= 5.0 || s1 != -s0 {
		t.Fatalf("unexpected board score symmetry: s0=%.2f s1=%.2f", s0, s1)
	}

	// 2. Ash Blossom chains to opponent's ROTA, but NOT to our own ROTA!
	chainPrompt := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Forced:   false,
		Chains: []protocol.ChainItem{
			{Code: 14558127, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand)}},
		},
	}
	// Case A: Opponent activated ROTA
	st.CurrentChain = []state.ChainLink{{Code: 32807846, Controller: 1}}
	useAsh := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(0), st, lookup)
	passAsh := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(-1), st, lookup)
	if useAsh <= passAsh {
		t.Fatalf("expected Ash Blossom to chain to opponent ROTA (use=%.2f <= pass=%.2f)", useAsh, passAsh)
	}
	// Case B: Self activated ROTA -> must NOT Ash our own ROTA!
	st.CurrentChain = []state.ChainLink{{Code: 32807846, Controller: 0}}
	useSelfAsh := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(0), st, lookup)
	passSelfAsh := ScorePromptAction(chainPrompt, protocol.EncodeI32Response(-1), st, lookup)
	if useSelfAsh >= passSelfAsh {
		t.Fatalf("Ash Blossom must NOT negate own chain (use=%.2f >= pass=%.2f)", useSelfAsh, passSelfAsh)
	}
}

func TestParallelISMCTSOnRealDuel(t *testing.T) {
	lookup := loadTestLookup(t)
	cdb := filepath.Join("..", "..", "data", "cards.cdb")
	scripts := filepath.Join("..", "..", "third_party", "scripts")

	env, err := ocgcore.NewEnv(cdb, scripts)
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	defer env.Close()

	pool, err := ocgcore.NewWorkerPool(env, 4)
	if err != nil {
		t.Fatalf("NewWorkerPool: %v", err)
	}
	defer pool.Close()

	// Construct opening hand with ROTA + 2000 ATK Photon Crusher + Pot of Greed + Gearfried + Skill Drain
	deck := make([]uint32, 40)
	deck[0] = 55144522 // Pot of Greed
	deck[1] = 32807846 // ROTA
	deck[2] = 1362589  // Photon Crusher (2000 ATK Warrior)
	deck[3] = 423705   // Gearfried the Iron Knight (1800 ATK Warrior)
	deck[4] = 82732705 // Skill Drain
	for i := 5; i < 40; i++ {
		deck[i] = 1362589
	}

	cfg := ocgcore.DuelConfig{
		Seed:      [4]uint64{10, 20, 30, 40},
		Flags:     protocol.DuelModeMR5,
		LP:        [2]uint32{8000, 8000},
		StartHand: [2]uint32{5, 5},
		DrawCount: [2]uint32{1, 1},
		MainDeck:  [2][]uint32{deck, deck},
	}

	var firstPrompt protocol.Prompt
	bs := state.NewBoardState()
	err = pool.Submit(context.Background(), func(ctx context.Context, e *ocgcore.Env) error {
		d, err := e.NewDuel(cfg)
		if err != nil {
			return err
		}
		defer d.Close()
		sr, err := d.Step()
		if err != nil {
			return err
		}
		_ = bs.ApplyBatch(sr.Messages)
		_ = bs.SyncFromDuel(d)
		frames, err := protocol.SplitCoreBatch(sr.Messages)
		if err != nil {
			return err
		}
		for i := len(frames) - 1; i >= 0; i-- {
			if protocol.IsPromptMsgType(frames[i].Type) {
				firstPrompt, err = protocol.ParsePrompt(frames[i])
				return err
			}
		}
		return nil
	})
	if err != nil || firstPrompt == nil {
		t.Fatalf("setup initial prompt failed: %v", err)
	}

	eng := NewEngine(pool, lookup, Config{
		ThinkBudget:     120 * time.Millisecond,
		MaxRolloutDepth: 10,
	})
	res, err := eng.ChooseAction(context.Background(), bs, firstPrompt, &cfg, nil)
	if err != nil {
		t.Fatalf("ChooseAction: %v", err)
	}
	if res.Simulations == 0 {
		t.Fatalf("expected >0 ISMCTS simulations within 120ms budget, got 0")
	}
	// Verify ISMCTS does NOT pass immediately to End Phase (cmdType == 7) when holding Pot of Greed + ROTA + Summons
	cmdType := binary.LittleEndian.Uint32(res.Response[:4]) & 0xffff
	if cmdType == 7 {
		t.Fatalf("ISMCTS chose End Phase on a loaded opening hand (res=%s)", res.String())
	}
	t.Logf("ISMCTS Turn-1 choice: cmdType=%d (%s)", cmdType, res.String())
}

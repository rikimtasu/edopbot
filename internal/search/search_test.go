package search

import (
	"context"
	"encoding/binary"
	"math"
	"math/rand"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"edopbot/internal/carddb"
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
	res, err := eng.ChooseAction(context.Background(), bs, firstPrompt, &cfg, nil, nil)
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

func makeSyntheticLookup() *CardLookup {
	cards := map[uint32]*carddb.CardRecord{
		// Vanilla brick (Normal Monster, 1000 ATK, no roles)
		1001: {
			ID:   1001,
			Name: "Vanilla Brick",
			Type: protocol.TypeMonster | protocol.TypeNormal,
			ATK:  1000,
			DEF:  1000,
		},
		// GY Floater (triggers in GY, low ATK)
		1002: {
			ID:       1002,
			Name:     "GY Floater",
			Type:     protocol.TypeMonster | protocol.TypeEffect,
			ATK:      800,
			DEF:      800,
			RoleMask: carddb.RoleGYResource,
			Scores:   [carddb.NumRoles]float64{carddb.IdxGYResource: 0.90},
		},
		// Token (expendable)
		1003: {
			ID:   1003,
			Name: "Sheep Token",
			Type: protocol.TypeMonster | protocol.TypeNormal | protocol.TypeToken,
			ATK:  0,
			DEF:  0,
		},
		// Low-ATK extender
		1004: {
			ID:       1004,
			Name:     "Small Extender",
			Type:     protocol.TypeMonster | protocol.TypeEffect,
			ATK:      1000,
			DEF:      500,
			RoleMask: carddb.RoleExtender,
			Scores:   [carddb.NumRoles]float64{carddb.IdxExtender: 0.70},
		},
		// Starter
		2001: {
			ID:       2001,
			Name:     "Combo Starter",
			Type:     protocol.TypeSpell,
			RoleMask: carddb.RoleStarter,
			Scores:   [carddb.NumRoles]float64{carddb.IdxStarter: 0.90},
		},
		// Board Breaker
		2002: {
			ID:       2002,
			Name:     "Board Wipe",
			Type:     protocol.TypeSpell,
			RoleMask: carddb.RoleBoardBreaker,
			Scores:   [carddb.NumRoles]float64{carddb.IdxBoardBreaker: 0.95},
		},
		// Low-value bait spell
		2003: {
			ID:   2003,
			Name: "Sparks Bait",
			Type: protocol.TypeSpell,
		},
		// HandTrap (Ash-like)
		3001: {
			ID:       3001,
			Name:     "Hand Trap Negate",
			Type:     protocol.TypeMonster | protocol.TypeEffect | protocol.TypeTuner,
			ATK:      0,
			DEF:      1800,
			RoleMask: carddb.RoleHandTrap | carddb.RoleNegate | carddb.RoleQuickDisruption,
			Scores: [carddb.NumRoles]float64{
				carddb.IdxHandTrap:        0.90,
				carddb.IdxNegate:          0.85,
				carddb.IdxQuickDisruption: 0.80,
			},
		},
		// OmniNegate Boss (Baronne-like)
		4001: {
			ID:       4001,
			Name:     "Omni Boss",
			Type:     protocol.TypeMonster | protocol.TypeEffect | protocol.TypeSynchro,
			ATK:      3000,
			DEF:      2400,
			RoleMask: carddb.RoleOmniNegate | carddb.RoleNegate | carddb.RoleQuickDisruption | carddb.RoleBossPayoff,
			Scores: [carddb.NumRoles]float64{
				carddb.IdxOmniNegate:      0.95,
				carddb.IdxNegate:          0.90,
				carddb.IdxQuickDisruption: 0.85,
				carddb.IdxBossPayoff:      0.90,
			},
		},
		// Pure Floodgate (Skill Drain-like)
		4002: {
			ID:       4002,
			Name:     "Continuous Floodgate",
			Type:     protocol.TypeTrap | protocol.TypeContinuous,
			RoleMask: carddb.RoleFloodgate,
			Scores:   [carddb.NumRoles]float64{carddb.IdxFloodgate: 0.95},
		},
		// Pure BossPayoff (3000 ATK)
		4003: {
			ID:       4003,
			Name:     "Beatstick Boss",
			Type:     protocol.TypeMonster | protocol.TypeEffect | protocol.TypeFusion,
			ATK:      3000,
			DEF:      2500,
			RoleMask: carddb.RoleBossPayoff,
			Scores:   [carddb.NumRoles]float64{carddb.IdxBossPayoff: 0.90},
		},
		// High-ATK vanilla (3000 ATK)
		4004: {
			ID:   4004,
			Name: "Blue-Eyes Vanilla",
			Type: protocol.TypeMonster | protocol.TypeNormal,
			ATK:  3000,
			DEF:  2500,
		},
	}
	return &CardLookup{Cards: cards}
}

func TestSelectCardCostVsBenefitInversion(t *testing.T) {
	syn := makeSyntheticLookup()
	realLookup := loadTestLookup(t)

	// 1. HINTMSG_DISCARD from own hand: prefer vanilla brick > GY floater > Starter > Ash > Boss
	st := state.NewBoardState()
	st.LastSelectHint[0] = protocol.HintMsgDiscard
	discardPrompt := &protocol.SelectCardPrompt{
		PlayerID: 0,
		Min:      1,
		Max:      1,
		Cards: []protocol.SelectCardItem{
			{Code: 4001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}}, // Omni Boss
			{Code: 3001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 1}}, // HandTrap
			{Code: 2001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 2}}, // Starter
			{Code: 1001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 3}}, // Vanilla brick
			{Code: 1002, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 4}}, // GY Floater
		},
	}
	sBoss := ScorePromptAction(discardPrompt, protocol.EncodeCardListResponse([]uint32{0}), st, syn)
	sAsh := ScorePromptAction(discardPrompt, protocol.EncodeCardListResponse([]uint32{1}), st, syn)
	sStarter := ScorePromptAction(discardPrompt, protocol.EncodeCardListResponse([]uint32{2}), st, syn)
	sVanilla := ScorePromptAction(discardPrompt, protocol.EncodeCardListResponse([]uint32{3}), st, syn)
	sFloater := ScorePromptAction(discardPrompt, protocol.EncodeCardListResponse([]uint32{4}), st, syn)
	if !(sVanilla > sFloater && sFloater > sStarter && sStarter > sAsh && sAsh > sBoss) {
		t.Fatalf("HINTMSG_DISCARD order wrong: floater=%.2f vanilla=%.2f starter=%.2f ash=%.2f boss=%.2f",
			sFloater, sVanilla, sStarter, sAsh, sBoss)
	}

	// Verify with real card_index.db cards too: vanilla Normal Monster (Celtic Guardian 91152256) vs Ash Blossom (14558127) vs ROTA (32807846) vs Baronne (84815190)
	realDiscard := &protocol.SelectCardPrompt{
		PlayerID: 0,
		Min:      1,
		Max:      1,
		Cards: []protocol.SelectCardItem{
			{Code: 14558127, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand)}}, // Ash Blossom
			{Code: 32807846, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand)}}, // ROTA
			{Code: 84815190, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand)}}, // Baronne
			{Code: 91152256, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand)}}, // Celtic Guardian (vanilla)
		},
	}
	if realLookup.Get(91152256) == nil {
		t.Fatalf("expected Celtic Guardian (91152256) in card_index.db")
	}
	rAsh := ScorePromptAction(realDiscard, protocol.EncodeCardListResponse([]uint32{0}), st, realLookup)
	rROTA := ScorePromptAction(realDiscard, protocol.EncodeCardListResponse([]uint32{1}), st, realLookup)
	rBaronne := ScorePromptAction(realDiscard, protocol.EncodeCardListResponse([]uint32{2}), st, realLookup)
	rVanilla := ScorePromptAction(realDiscard, protocol.EncodeCardListResponse([]uint32{3}), st, realLookup)
	if !(rVanilla > rROTA && rVanilla > rAsh && rVanilla > rBaronne) {
		t.Fatalf("real card HINTMSG_DISCARD should prefer vanilla over ROTA/Ash/Baronne: vanilla=%.2f rota=%.2f ash=%.2f baronne=%.2f",
			rVanilla, rROTA, rAsh, rBaronne)
	}

	// 2. Fallback when LastSelectHint == 0 from own Hand defaults to cost minimization
	st.LastSelectHint[0] = 0
	sVanillaNoHint := ScorePromptAction(discardPrompt, protocol.EncodeCardListResponse([]uint32{3}), st, syn)
	sBossNoHint := ScorePromptAction(discardPrompt, protocol.EncodeCardListResponse([]uint32{0}), st, syn)
	if sVanillaNoHint <= sBossNoHint {
		t.Fatalf("hand selection with hint=0 should prefer minimizing cost: vanilla=%.2f <= boss=%.2f", sVanillaNoHint, sBossNoHint)
	}

	// 3. HINTMSG_ATOHAND from own Deck: prefer Starter over vanilla brick
	st.LastSelectHint[0] = protocol.HintMsgAToHand
	searchPrompt := &protocol.SelectCardPrompt{
		PlayerID: 0,
		Min:      1,
		Max:      1,
		Cards: []protocol.SelectCardItem{
			{Code: 1001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationDeck), Sequence: 0}}, // Vanilla brick
			{Code: 2001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationDeck), Sequence: 1}}, // Starter
		},
	}
	sBrickSearch := ScorePromptAction(searchPrompt, protocol.EncodeCardListResponse([]uint32{0}), st, syn)
	sStarterSearch := ScorePromptAction(searchPrompt, protocol.EncodeCardListResponse([]uint32{1}), st, syn)
	if sStarterSearch <= sBrickSearch {
		t.Fatalf("HINTMSG_ATOHAND from Deck should prefer Starter over brick: starter=%.2f <= brick=%.2f", sStarterSearch, sBrickSearch)
	}

	// 4. Opponent removal (HINTMSG_DESTROY): OmniNegate > Floodgate > BossPayoff > highest ATK > own card
	st.LastSelectHint[0] = protocol.HintMsgDestroy
	destroyPrompt := &protocol.SelectCardPrompt{
		PlayerID: 0,
		Min:      1,
		Max:      1,
		Cards: []protocol.SelectCardItem{
			{Code: 4001, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 0}}, // Opp OmniNegate
			{Code: 4002, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationSZone), Sequence: 0}}, // Opp Floodgate
			{Code: 4003, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 1}}, // Opp BossPayoff
			{Code: 4004, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 2}}, // Opp 3000 ATK vanilla
			{Code: 1001, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 3}}, // Opp 1000 ATK vanilla
			{Code: 1002, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}}, // Own GY Floater
		},
	}
	dOmni := ScorePromptAction(destroyPrompt, protocol.EncodeCardListResponse([]uint32{0}), st, syn)
	dFlood := ScorePromptAction(destroyPrompt, protocol.EncodeCardListResponse([]uint32{1}), st, syn)
	dBoss := ScorePromptAction(destroyPrompt, protocol.EncodeCardListResponse([]uint32{2}), st, syn)
	dHighATK := ScorePromptAction(destroyPrompt, protocol.EncodeCardListResponse([]uint32{3}), st, syn)
	dLowATK := ScorePromptAction(destroyPrompt, protocol.EncodeCardListResponse([]uint32{4}), st, syn)
	dOwn := ScorePromptAction(destroyPrompt, protocol.EncodeCardListResponse([]uint32{5}), st, syn)
	if !(dOmni > dFlood && dFlood > dBoss && dBoss > dHighATK && dHighATK > dLowATK && dLowATK > dOwn) {
		t.Fatalf("HINTMSG_DESTROY threat ordering wrong: omni=%.2f flood=%.2f boss=%.2f hiATK=%.2f loATK=%.2f own=%.2f",
			dOmni, dFlood, dBoss, dHighATK, dLowATK, dOwn)
	}
}

func TestThreatWeightedChainNegation(t *testing.T) {
	syn := makeSyntheticLookup()
	realLookup := loadTestLookup(t)

	// Test both HandTrap (Ash-like) and OmniNegate (Baronne-like)
	for _, tc := range []struct {
		name    string
		negCode uint32
		lookup  *CardLookup
		starter uint32
		breaker uint32
		bait    uint32
	}{
		{name: "synthetic-handtrap", negCode: 3001, lookup: syn, starter: 2001, breaker: 2002, bait: 2003},
		{name: "synthetic-omninegate", negCode: 4001, lookup: syn, starter: 2001, breaker: 2002, bait: 2003},
		{name: "real-ash", negCode: 14558127, lookup: realLookup, starter: 32807846, breaker: 12580477, bait: 76103675},     // Sparks (76103675)
		{name: "real-baronne", negCode: 84815190, lookup: realLookup, starter: 32807846, breaker: 12580477, bait: 76103675}, // Sparks (76103675)
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompt := &protocol.SelectChainPrompt{
				PlayerID: 0,
				Chains: []protocol.ChainItem{
					{Code: tc.negCode, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand)}},
				},
			}
			st := state.NewBoardState()
			passOpp := ScorePromptAction(prompt, protocol.EncodeI32Response(-1), st, tc.lookup)

			// Opponent activates Starter
			st.CurrentChain = []state.ChainLink{{Code: tc.starter, Controller: 1}}
			scStarter := ScorePromptAction(prompt, protocol.EncodeI32Response(0), st, tc.lookup)

			// Opponent activates BoardBreaker
			st.CurrentChain = []state.ChainLink{{Code: tc.breaker, Controller: 1}}
			scBreaker := ScorePromptAction(prompt, protocol.EncodeI32Response(0), st, tc.lookup)

			// Opponent activates low-impact bait
			st.CurrentChain = []state.ChainLink{{Code: tc.bait, Controller: 1}}
			scBait := ScorePromptAction(prompt, protocol.EncodeI32Response(0), st, tc.lookup)

			if scStarter <= passOpp || scBreaker <= passOpp {
				t.Fatalf("expected negate > pass(%.2f) on high threats: starter=%.2f breaker=%.2f", passOpp, scStarter, scBreaker)
			}
			if scStarter <= scBait || scBreaker <= scBait {
				t.Fatalf("expected starter(%.2f)/breaker(%.2f) > bait(%.2f)", scStarter, scBreaker, scBait)
			}
			if scBait >= passOpp {
				t.Fatalf("expected limited negate on bait (%.2f) < pass (%.2f)", scBait, passOpp)
			}

			// Own chain link -> must NEVER negate own effect
			st.CurrentChain = []state.ChainLink{{Code: tc.starter, Controller: 0}}
			scSelf := ScorePromptAction(prompt, protocol.EncodeI32Response(0), st, tc.lookup)
			passSelf := ScorePromptAction(prompt, protocol.EncodeI32Response(-1), st, tc.lookup)
			if scSelf >= passSelf || scSelf >= 0 {
				t.Fatalf("must never negate own chain link: self=%.2f pass=%.2f", scSelf, passSelf)
			}
		})
	}
}

func TestSelectTributeSumAndUnselectCardScoring(t *testing.T) {
	syn := makeSyntheticLookup()
	st := state.NewBoardState()

	// 1. SelectTributePrompt: opponent monster > own vanilla > own GY floater > own Boss/OmniNegate
	tribPrompt := &protocol.SelectTributePrompt{
		PlayerID: 0,
		Min:      1,
		Max:      1,
		Cards: []protocol.TributeCardItem{
			{Code: 4001, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0, ReleaseParam: 1}, // Own Omni Boss
			{Code: 1001, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1, ReleaseParam: 1}, // Own Vanilla
			{Code: 1002, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 2, ReleaseParam: 1}, // Own GY Floater
			{Code: 1001, Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 0, ReleaseParam: 1}, // Opp Vanilla
			{Code: 4001, Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 1, ReleaseParam: 1}, // Opp Omni Boss
		},
	}
	tOwnBoss := ScorePromptAction(tribPrompt, protocol.EncodeCardListResponse([]uint32{0}), st, syn)
	tOwnVanilla := ScorePromptAction(tribPrompt, protocol.EncodeCardListResponse([]uint32{1}), st, syn)
	tOwnFloater := ScorePromptAction(tribPrompt, protocol.EncodeCardListResponse([]uint32{2}), st, syn)
	tOppVanilla := ScorePromptAction(tribPrompt, protocol.EncodeCardListResponse([]uint32{3}), st, syn)
	tOppBoss := ScorePromptAction(tribPrompt, protocol.EncodeCardListResponse([]uint32{4}), st, syn)
	if !(tOppBoss > tOppVanilla && tOppVanilla > tOwnVanilla && tOwnVanilla > tOwnFloater && tOwnFloater > tOwnBoss) {
		t.Fatalf("SelectTribute order wrong: oppBoss=%.2f oppVan=%.2f ownFloat=%.2f ownVan=%.2f ownBoss=%.2f",
			tOppBoss, tOppVanilla, tOwnFloater, tOwnVanilla, tOwnBoss)
	}

	// 2. SelectSumPrompt: preserve Boss/OmniNegate, prefer Tokens/GY-resource, avoid overpaying extra cards
	sumPrompt := &protocol.SelectSumPrompt{
		PlayerID:   0,
		SelectMode: 0,
		TargetSum:  8,
		Min:        1,
		Max:        2,
		SelectCards: []protocol.SumCardItem{
			{Code: 4001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}, SumParam: 8}, // Own Omni Boss (Lv 8)
			{Code: 1002, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1}, SumParam: 8}, // Own GY Floater (Lv 8)
			{Code: 1003, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 2}, SumParam: 4}, // Own Token (Lv 4)
			{Code: 1004, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 3}, SumParam: 4}, // Own Extender (Lv 4)
		},
	}
	sumBoss := ScorePromptAction(sumPrompt, protocol.EncodeCardListResponse([]uint32{0}), st, syn)
	sumFloater1 := ScorePromptAction(sumPrompt, protocol.EncodeCardListResponse([]uint32{1}), st, syn)
	sumTwoLow := ScorePromptAction(sumPrompt, protocol.EncodeCardListResponse([]uint32{2, 3}), st, syn)
	if !(sumFloater1 > sumTwoLow && sumTwoLow > sumBoss) {
		t.Fatalf("SelectSum order wrong: singleFloater=%.2f twoLow=%.2f singleBoss=%.2f", sumFloater1, sumTwoLow, sumBoss)
	}

	// 3. SelectUnselectCardPrompt:
	// Case A: Cost/material hint with Finishable=false -> prefer GY floater/Token over Boss/OmniNegate
	st.LastSelectHint[0] = protocol.HintMsgLMaterial
	unselectCost := &protocol.SelectUnselectCardPrompt{
		PlayerID:   0,
		Finishable: false,
		Cancelable: true,
		Min:        1,
		Max:        2,
		SelectCards: []protocol.SelectCardItem{
			{Code: 4001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}}, // Own Omni Boss
			{Code: 1002, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1}}, // Own GY Floater
			{Code: 1003, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 2}}, // Own Token
		},
	}
	uBoss := ScorePromptAction(unselectCost, protocol.EncodeUnselectCardResponse(0), st, syn)
	uFloater := ScorePromptAction(unselectCost, protocol.EncodeUnselectCardResponse(1), st, syn)
	uToken := ScorePromptAction(unselectCost, protocol.EncodeUnselectCardResponse(2), st, syn)
	if !(uFloater > uBoss && uToken > uBoss) {
		t.Fatalf("SelectUnselectCard material preference wrong: floater=%.2f token=%.2f boss=%.2f", uFloater, uToken, uBoss)
	}

	// Case B: Once Finishable=true on a cost/own-removal hint, prefer finishing (-1) over paying more cards or unselecting
	unselectFinish := &protocol.SelectUnselectCardPrompt{
		PlayerID:   0,
		Finishable: true,
		Cancelable: false,
		Min:        1,
		Max:        2,
		SelectCards: []protocol.SelectCardItem{
			{Code: 1001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}},
		},
		UnselectCards: []protocol.SelectCardItem{
			{Code: 1002, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1}},
		},
	}
	uFinish := ScorePromptAction(unselectFinish, protocol.EncodeI32Response(-1), st, syn)
	uSelectMore := ScorePromptAction(unselectFinish, protocol.EncodeUnselectCardResponse(0), st, syn)
	uUnselect := ScorePromptAction(unselectFinish, protocol.EncodeUnselectCardResponse(1), st, syn)
	if !(uFinish > uSelectMore && uFinish > uUnselect) {
		t.Fatalf("SelectUnselectCard should finish when Finishable=true on cost hint: finish=%.2f more=%.2f unselect=%.2f",
			uFinish, uSelectMore, uUnselect)
	}

	// Case C: Finishable=true on beneficial HINTMSG_ATOHAND -> prefer selecting Starter over finishing (-1)
	st.LastSelectHint[0] = protocol.HintMsgAToHand
	unselectBenefit := &protocol.SelectUnselectCardPrompt{
		PlayerID:   0,
		Finishable: true,
		Min:        1,
		Max:        2,
		SelectCards: []protocol.SelectCardItem{
			{Code: 2001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationDeck), Sequence: 0}},
		},
	}
	uBenFinish := ScorePromptAction(unselectBenefit, protocol.EncodeI32Response(-1), st, syn)
	uBenStarter := ScorePromptAction(unselectBenefit, protocol.EncodeUnselectCardResponse(0), st, syn)
	if uBenStarter <= uBenFinish {
		t.Fatalf("SelectUnselectCard beneficial search should pick Starter over finish: starter=%.2f <= finish=%.2f",
			uBenStarter, uBenFinish)
	}
}

func TestMatchShadowIdleResponse(t *testing.T) {
	// Live prompt for TurnPlayer=1 (swap=1), with actions in a different order than shadowPrompt (where TurnPlayer=0).
	livePrompt := &protocol.SelectIdleCmdPrompt{
		PlayerID: 1,
		Summonable: []protocol.IdleCard{
			{Code: 1362589, Controller: 1, Location: uint8(protocol.LocationHand), Sequence: 2},
		},
		Activatables: []protocol.ActivatableCard{
			{Code: 32807846, Controller: 1, Location: uint8(protocol.LocationHand), Sequence: 0, Desc: 0},
			{Code: 55144522, Controller: 1, Location: uint8(protocol.LocationHand), Sequence: 1, Desc: 0},
			{Code: 99999999, Controller: 1, Location: uint8(protocol.LocationGrave), Sequence: 0, Desc: 123}, // Unmatchable
		},
		CanBP: true,
		CanEP: true,
	}
	shadowPrompt := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		Summonable: []protocol.IdleCard{
			{Code: 423705, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0},
			{Code: 1362589, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 2},
		},
		Activatables: []protocol.ActivatableCard{
			{Code: 55144522, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 1, Desc: 0},
			{Code: 32807846, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0, Desc: 0},
		},
		CanBP: true,
		CanEP: true,
	}

	// Summon index 0 in live -> index 1 in shadow
	got, ok := matchShadowIdleResponse(livePrompt, protocol.EncodeCmdResponse(0, 0), shadowPrompt, 1)
	if !ok || binary.LittleEndian.Uint32(got) != binary.LittleEndian.Uint32(protocol.EncodeCmdResponse(0, 1)) {
		t.Fatalf("expected summon remapped to idx 1, got ok=%v resp=%x", ok, got)
	}
	// Activate index 0 (ROTA) in live -> index 1 in shadow
	got, ok = matchShadowIdleResponse(livePrompt, protocol.EncodeCmdResponse(5, 0), shadowPrompt, 1)
	if !ok || binary.LittleEndian.Uint32(got) != binary.LittleEndian.Uint32(protocol.EncodeCmdResponse(5, 1)) {
		t.Fatalf("expected activate ROTA remapped to idx 1, got ok=%v resp=%x", ok, got)
	}
	// Unmatchable action returns false cleanly
	if _, ok := matchShadowIdleResponse(livePrompt, protocol.EncodeCmdResponse(5, 2), shadowPrompt, 1); ok {
		t.Fatalf("expected unmatchable action to return ok=false")
	}
	// Battle Phase and End Phase map cleanly
	if got, ok := matchShadowIdleResponse(livePrompt, protocol.EncodeCmdResponse(6, 0), shadowPrompt, 1); !ok || binary.LittleEndian.Uint32(got)&0xffff != 6 {
		t.Fatalf("expected CanBP match, got ok=%v resp=%x", ok, got)
	}
	if got, ok := matchShadowIdleResponse(livePrompt, protocol.EncodeCmdResponse(7, 0), shadowPrompt, 1); !ok || binary.LittleEndian.Uint32(got)&0xffff != 7 {
		t.Fatalf("expected CanEP match, got ok=%v resp=%x", ok, got)
	}
}

func TestLiveShadowStateISMCTS(t *testing.T) {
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

	deck := make([]uint32, 40)
	deck[0] = 55144522 // Pot of Greed
	deck[1] = 32807846 // ROTA
	deck[2] = 83764718 // Monster Reborn
	for i := 3; i < 22; i++ {
		deck[i] = 1362589 // Photon Crusher (2000 ATK Warrior)
	}
	for i := 22; i < 40; i++ {
		deck[i] = 423705 // Gearfried (1800 ATK Warrior)
	}
	liveCtx := &LiveContext{
		SelfMainDeck:  deck,
		SelfExtraDeck: []uint32{84013237}, // Number 39: Utopia
	}

	eng := NewEngine(pool, lookup, Config{
		ThinkBudget:     400 * time.Millisecond,
		MaxRolloutDepth: 8,
	})

	// Test both TurnPlayer=0 and TurnPlayer=1 (verifies 0<->1 perspective swap in shadow duel).
	for _, turnPlayer := range []uint8{0, 1} {
		opp := 1 - turnPlayer
		bs := state.NewBoardState()
		bs.SelfPlayer = turnPlayer
		bs.Turn = 3
		bs.TurnPlayer = turnPlayer
		bs.Phase = protocol.PhaseMain1
		bs.Players[turnPlayer].LP = 5000
		bs.Players[opp].LP = 4000
		bs.Players[turnPlayer].DeckCount = 25
		bs.Players[opp].DeckCount = 28
		bs.Players[turnPlayer].MZone[0] = &state.CardInstance{Code: 1362589, Attack: 2000, Position: protocol.PosFaceUpAttack, Public: true}
		bs.Players[opp].MZone[0] = &state.CardInstance{Code: 423705, Attack: 1800, Position: protocol.PosFaceUpAttack, Public: true}
		bs.Players[turnPlayer].Hand = []state.CardInstance{
			{Code: 55144522, Position: protocol.PosFaceDown, Public: true},
			{Code: 32807846, Position: protocol.PosFaceDown, Public: true},
			{Code: 1362589, Position: protocol.PosFaceDown, Public: true},
		}
		// Unseen opponent hand cards (Code == 0) must be determinized cleanly without choking ocgcore.
		bs.Players[opp].Hand = []state.CardInstance{{Code: 0}, {Code: 0}}
		bs.Players[turnPlayer].Grave = []state.CardInstance{{Code: 423705, Position: protocol.PosFaceUp, Public: true}}

		// Intentionally reverse Activatables order vs hand order to verify matchShadowIdleResponse remapping.
		livePrompt := &protocol.SelectIdleCmdPrompt{
			PlayerID: turnPlayer,
			Summonable: []protocol.IdleCard{
				{Code: 1362589, Controller: turnPlayer, Location: uint8(protocol.LocationHand), Sequence: 2},
			},
			Activatables: []protocol.ActivatableCard{
				{Code: 32807846, Controller: turnPlayer, Location: uint8(protocol.LocationHand), Sequence: 1},
				{Code: 55144522, Controller: turnPlayer, Location: uint8(protocol.LocationHand), Sequence: 0},
			},
			CanBP: true,
			CanEP: true,
		}

		res, err := eng.ChooseAction(context.Background(), bs, livePrompt, nil, nil, liveCtx)
		if err != nil {
			t.Fatalf("TurnPlayer=%d ChooseAction shadow ISMCTS error: %v", turnPlayer, err)
		}
		if res.Simulations == 0 {
			t.Fatalf("TurnPlayer=%d expected >0 shadow ISMCTS simulations with replayCfg==nil & liveCtx!=nil, got 0", turnPlayer)
		}
		cmdType := binary.LittleEndian.Uint32(res.Response[:4]) & 0xffff
		if cmdType == 7 {
			t.Fatalf("TurnPlayer=%d shadow ISMCTS unexpectedly passed to End Phase (%s)", turnPlayer, res.String())
		}
		t.Logf("Shadow ISMCTS (TurnPlayer=%d): cmdType=%d (%s)", turnPlayer, cmdType, res.String())
	}

	// Mid-chain SelectChainPrompt must cleanly fall back to heuristic priors (Simulations == 0).
	chainState := state.NewBoardState()
	chainState.CurrentChain = []state.ChainLink{{Code: 32807846, Controller: 1}}
	chainPrompt := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains: []protocol.ChainItem{
			{Code: 14558127, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand)}},
		},
	}
	chainRes, err := eng.ChooseAction(context.Background(), chainState, chainPrompt, nil, nil, liveCtx)
	if err != nil {
		t.Fatalf("SelectChainPrompt fallback error: %v", err)
	}
	if chainRes.Simulations != 0 {
		t.Fatalf("expected 0 shadow simulations on mid-chain SelectChainPrompt, got %d", chainRes.Simulations)
	}
}

func TestShadowStateMP2NoPhantomBattlePhase(t *testing.T) {
	syn := makeSyntheticLookup()
	eng := NewEngine(nil, syn, Config{})
	st := state.NewBoardState()
	st.Turn = 3
	st.TurnPlayer = 0
	st.Phase = protocol.PhaseMain2
	liveCtx := &LiveContext{
		SelfMainDeck: []uint32{1362589, 423705},
	}

	// Main Phase 2 (canBP == false) on Turn 3 must NOT set DuelAttackFirstTurn.
	rng := rand.New(rand.NewSource(42))
	mp2Cfg := eng.buildShadowStateConfig(st, 0, 0, false, liveCtx, eng.oppFallbackPool, rng)
	if (mp2Cfg.Flags & protocol.DuelAttackFirstTurn) != 0 {
		t.Fatalf("Main Phase 2 shadow config must NOT set DuelAttackFirstTurn (flags=%#x)", mp2Cfg.Flags)
	}

	// Main Phase 1 (canBP == true) on Turn 3 MUST set DuelAttackFirstTurn.
	st.Phase = protocol.PhaseMain1
	mp1Cfg := eng.buildShadowStateConfig(st, 0, 0, true, liveCtx, eng.oppFallbackPool, rng)
	if (mp1Cfg.Flags & protocol.DuelAttackFirstTurn) == 0 {
		t.Fatalf("Main Phase 1 (canBP=true) shadow config must set DuelAttackFirstTurn (flags=%#x)", mp1Cfg.Flags)
	}
}

func TestClearBoardLethalDetectionAndBattleOrdering(t *testing.T) {
	syn := makeSyntheticLookup()

	// Case A: Guaranteed lethal: 2000 + 2500 ATK vs 1800 ATK blocker and 2500 LP ((2000-1800) + 2500 = 2700 >= 2500)
	st := state.NewBoardState()
	st.Turn = 2
	st.Phase = protocol.PhaseMain1
	st.Players[0].LP = 8000
	st.Players[1].LP = 2500
	st.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Attack: 2000, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].MZone[1] = &state.CardInstance{Code: 1004, Attack: 2500, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[1].MZone[0] = &state.CardInstance{Code: 1001, Attack: 1800, Position: protocol.PosFaceUpAttack, Public: true}

	if !hasClearBoardLethal(st, 0, syn) {
		t.Fatalf("expected hasClearBoardLethal=true for 2000+2500 ATK vs 1800 ATK and 2500 LP")
	}

	idlePrompt := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		Summonable: []protocol.IdleCard{
			{Code: 2001, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0},
		},
		Activatables: []protocol.ActivatableCard{
			{Code: 2001, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 1},
		},
		CanBP: true,
		CanEP: true,
	}
	scBP := ScorePromptAction(idlePrompt, protocol.EncodeCmdResponse(6, 0), st, syn)
	scNS := ScorePromptAction(idlePrompt, protocol.EncodeCmdResponse(0, 0), st, syn)
	scAct := ScorePromptAction(idlePrompt, protocol.EncodeCmdResponse(5, 0), st, syn)
	if !(scBP == 18.0 && scBP > scNS && scBP > scAct) {
		t.Fatalf("expected lethal BP (%.2f) to be 18.0 and outscore NS (%.2f) & Activate (%.2f)", scBP, scNS, scAct)
	}

	// Case B: Opponent has a face-down monster -> conservatively NOT guaranteed lethal
	stFaceDown := state.NewBoardState()
	*stFaceDown = *st
	stFaceDown.Players[1].MZone[1] = &state.CardInstance{Code: 0, Position: protocol.PosFaceDownDefense, Public: false}
	if hasClearBoardLethal(stFaceDown, 0, syn) {
		t.Fatalf("expected hasClearBoardLethal=false when opponent controls a face-down monster")
	}
	scBPFaceDown := ScorePromptAction(idlePrompt, protocol.EncodeCmdResponse(6, 0), stFaceDown, syn)
	if scBPFaceDown >= scAct {
		t.Fatalf("expected Activate (%.2f) to outscore BP (%.2f) when opponent has face-down monster", scAct, scBPFaceDown)
	}

	// Case C: Opponent has a higher-ATK blocker (3000 ATK) -> NOT lethal
	stBigBlocker := state.NewBoardState()
	*stBigBlocker = *st
	stBigBlocker.Players[1].MZone[0] = &state.CardInstance{Code: 4004, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
	if hasClearBoardLethal(stBigBlocker, 0, syn) {
		t.Fatalf("expected hasClearBoardLethal=false when opponent has 3000 ATK blocker against 2000/2500 ATK")
	}

	// Case D: SelectBattleCmdPrompt on open board prefers lowest-ATK direct attacker first
	stOpen := state.NewBoardState()
	stOpen.Players[1].LP = 4000
	stOpen.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Attack: 1500, Position: protocol.PosFaceUpAttack, Public: true}
	stOpen.Players[0].MZone[1] = &state.CardInstance{Code: 4004, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
	battlePrompt := &protocol.SelectBattleCmdPrompt{
		PlayerID: 0,
		Attackables: []protocol.AttackableCard{
			{Code: 1001, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0, DirectAttackable: true},
			{Code: 4004, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1, DirectAttackable: true},
		},
		CanM2: true,
		CanEP: true,
	}
	scLowDirect := ScorePromptAction(battlePrompt, protocol.EncodeCmdResponse(1, 0), stOpen, syn)
	scHighDirect := ScorePromptAction(battlePrompt, protocol.EncodeCmdResponse(1, 1), stOpen, syn)
	scM2 := ScorePromptAction(battlePrompt, protocol.EncodeCmdResponse(2, 0), stOpen, syn)
	if !(scLowDirect > scHighDirect && scHighDirect > scM2) {
		t.Fatalf("expected low-ATK direct (%.2f) > high-ATK direct (%.2f) > MP2 (%.2f)", scLowDirect, scHighDirect, scM2)
	}
}

func TestBattleSolverLethalAndCrashAvoidance(t *testing.T) {
	lookup := makeSyntheticLookup()
	st := state.NewBoardState()
	st.Players[1].LP = 2500
	st.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Attack: 2000, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].MZone[1] = &state.CardInstance{Code: 4004, Attack: 2500, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[1].MZone[0] = &state.CardInstance{Code: 1001, Attack: 1800, Position: protocol.PosFaceUpAttack, Public: true}
	prompt := &protocol.SelectBattleCmdPrompt{PlayerID: 0, Attackables: []protocol.AttackableCard{
		{Code: 1001, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0},
		{Code: 4004, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1},
	}}
	plan := SolveBattlePhase(st, 0, prompt, lookup)
	if !plan.Lethal || plan.Damage < 2500 || len(plan.Attacks) != 2 {
		t.Fatalf("expected a two-attack lethal line, got %+v", plan)
	}
	if plan.Attacks[0].Direct || !plan.Attacks[1].Direct || plan.Attacks[1].AttackerSeq != 0 {
		t.Fatalf("expected to clear the blocker before the lowest-ATK direct attacker: %+v", plan.Attacks)
	}

	// A normal monster should not crash into a larger attacker when skipping is better.
	suicide := state.NewBoardState()
	suicide.Players[1].LP = 8000
	suicide.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Attack: 1000, Position: protocol.PosFaceUpAttack, Public: true}
	suicide.Players[1].MZone[0] = &state.CardInstance{Code: 4004, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
	crashPrompt := &protocol.SelectBattleCmdPrompt{PlayerID: 0, Attackables: []protocol.AttackableCard{
		{Code: 1001, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0},
	}}
	crashPlan := SolveBattlePhase(suicide, 0, crashPrompt, lookup)
	if len(crashPlan.Attacks) != 0 || crashPlan.Score != 0 {
		t.Fatalf("solver chose a harmful crash instead of skipping: %+v", crashPlan)
	}
	tie := state.NewBoardState()
	tie.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Attack: 1000, Position: protocol.PosFaceUpAttack, Public: true}
	tie.Players[1].MZone[0] = &state.CardInstance{Code: 1001, Attack: 1000, Position: protocol.PosFaceUpAttack, Public: true}
	tiePlan := SolveBattlePhase(tie, 0, crashPrompt, lookup)
	if len(tiePlan.Attacks) != 0 {
		t.Fatalf("solver should avoid a noncritical tie crash: %+v", tiePlan)
	}

	// A tie that removes a critical negate is a useful trade.
	trade := state.NewBoardState()
	trade.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
	trade.Players[1].MZone[0] = &state.CardInstance{Code: 4001, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
	tradePrompt := &protocol.SelectBattleCmdPrompt{PlayerID: 0, Attackables: []protocol.AttackableCard{
		{Code: 1001, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0},
	}}
	tradePlan := SolveBattlePhase(trade, 0, tradePrompt, lookup)
	if len(tradePlan.Attacks) != 1 || !tradePlan.Attacks[0].DestroyedAttacker || !tradePlan.Attacks[0].DestroyedDefender {
		t.Fatalf("expected a trade into a critical negate, got %+v", tradePlan)
	}

	lookup.Protections = map[uint32]ProtectionMask{4004: ProtBattleIndestructible}
	protected := state.NewBoardState()
	protected.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Attack: 1000, Position: protocol.PosFaceUpAttack, Public: true}
	protected.Players[1].MZone[0] = &state.CardInstance{Code: 4004, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
	protectedPlan := SolveBattlePhase(protected, 0, crashPrompt, lookup)
	if len(protectedPlan.Attacks) != 0 {
		t.Fatalf("solver should not crash into a battle-indestructible attacker: %+v", protectedPlan)
	}
}

func BenchmarkSolveBattlePhase(b *testing.B) {
	lookup := makeSyntheticLookup()
	st := state.NewBoardState()
	st.Players[1].LP = 30000
	attackables := make([]protocol.AttackableCard, 6)
	for i := 0; i < 6; i++ {
		st.Players[0].MZone[i] = &state.CardInstance{Code: 4004, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
		st.Players[1].MZone[i] = &state.CardInstance{Code: 4004, Attack: 2500, Position: protocol.PosFaceUpAttack, Public: true}
		attackables[i] = protocol.AttackableCard{Code: 4004, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: uint8(i)}
	}
	prompt := &protocol.SelectBattleCmdPrompt{PlayerID: 0, Attackables: attackables}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		SolveBattlePhase(st, 0, prompt, lookup)
	}
}

func TestProtectionAndFloodgateTargetScoring(t *testing.T) {
	lookup := makeSyntheticLookup()
	lookup.Cards[5001] = &carddb.CardRecord{
		ID: 5001, Name: "Effect Indestructible", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 2800,
		Desc: "This card cannot be destroyed by card effects.",
	}
	lookup.Cards[5002] = &carddb.CardRecord{
		ID: 5002, Name: "Untargetable", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 1800,
		Desc: "Neither player can target this card with card effects.",
	}
	lookup.Cards[5003] = &carddb.CardRecord{
		ID: 5003, Name: "GY Floater", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 1800,
		Desc: "If this card is destroyed, you can add a card from your GY to your hand.",
	}
	lookup.Protections = map[uint32]ProtectionMask{
		5001: CardProtections(lookup.Cards[5001]),
		5002: CardProtections(lookup.Cards[5002]),
		5003: CardProtections(lookup.Cards[5003]),
	}
	allProtection := CardProtections(&carddb.CardRecord{Desc: "Neither player can target this card. It is unaffected by card effects, cannot be destroyed by card effects or by battle, and if sent to the GY it floats."})
	if !allProtection.Has(ProtUntargetable | ProtEffectIndestructible | ProtBattleIndestructible | ProtUnaffected | ProtGYFloater) {
		t.Fatalf("protection text parser missed a common clause: %#x", allProtection)
	}

	st := state.NewBoardState()
	st.Players[1].MZone[0] = &state.CardInstance{Code: 5001, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[1].MZone[1] = &state.CardInstance{Code: 5002, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[1].MZone[2] = &state.CardInstance{Code: 5003, Position: protocol.PosFaceUpAttack, Public: true}
	destroy := &protocol.SelectCardPrompt{PlayerID: 0, Cards: []protocol.SelectCardItem{
		{Code: 5001, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 0}},
		{Code: 1001, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 1}},
	}}
	st.LastSelectHint[0] = protocol.HintMsgDestroy
	protectedDestroy := ScorePromptAction(destroy, protocol.EncodeCardListResponse([]uint32{0}), st, lookup)
	plainDestroy := ScorePromptAction(destroy, protocol.EncodeCardListResponse([]uint32{1}), st, lookup)
	if protectedDestroy >= plainDestroy {
		t.Fatalf("destruction protection did not lower target value: protected=%.2f plain=%.2f", protectedDestroy, plainDestroy)
	}

	target := &protocol.SelectCardPrompt{PlayerID: 0, Cards: []protocol.SelectCardItem{
		{Code: 5002, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 1}},
		{Code: 1001, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 3}},
	}}
	st.LastSelectHint[0] = protocol.HintMsgTarget
	protectedTarget := ScorePromptAction(target, protocol.EncodeCardListResponse([]uint32{0}), st, lookup)
	plainTarget := ScorePromptAction(target, protocol.EncodeCardListResponse([]uint32{1}), st, lookup)
	if protectedTarget >= plainTarget {
		t.Fatalf("untargetable protection did not lower target value: protected=%.2f plain=%.2f", protectedTarget, plainTarget)
	}

	floater := &protocol.SelectCardPrompt{PlayerID: 0, Cards: []protocol.SelectCardItem{
		{Code: 5003, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 2}},
	}}
	st.LastSelectHint[0] = protocol.HintMsgDestroy
	floaterDestroy := ScorePromptAction(floater, protocol.EncodeCardListResponse([]uint32{0}), st, lookup)
	st.LastSelectHint[0] = protocol.HintMsgRemove
	floaterBanish := ScorePromptAction(floater, protocol.EncodeCardListResponse([]uint32{0}), st, lookup)
	if floaterBanish <= floaterDestroy {
		t.Fatalf("banishing a GY floater should score above destroying it: destroy=%.2f banish=%.2f", floaterDestroy, floaterBanish)
	}

	st.Players[1].SZone[0] = &state.CardInstance{Code: 82732705, Position: protocol.PosFaceUp, Public: true}
	floodgateVsBeatstick := &protocol.SelectCardPrompt{PlayerID: 0, Cards: []protocol.SelectCardItem{
		{Code: 82732705, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationSZone), Sequence: 0}},
		{Code: 4004, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 4}},
	}}
	st.LastSelectHint[0] = protocol.HintMsgDestroy
	floodgateScore := ScorePromptAction(floodgateVsBeatstick, protocol.EncodeCardListResponse([]uint32{0}), st, lookup)
	beatstickScore := ScorePromptAction(floodgateVsBeatstick, protocol.EncodeCardListResponse([]uint32{1}), st, lookup)
	if floodgateScore <= beatstickScore {
		t.Fatalf("face-up floodgate should outrank a beatstick: floodgate=%.2f beatstick=%.2f", floodgateScore, beatstickScore)
	}
}

func TestScoreBoardXyzMaterialsAndInterruptionDiversity(t *testing.T) {
	lookup := makeSyntheticLookup()
	xyz := *lookup.Get(4001)
	xyz.ID = 5101
	xyz.Name = "Xyz Negate"
	xyz.Type = protocol.TypeMonster | protocol.TypeEffect | protocol.TypeXyz
	lookup.Cards[5101] = &xyz
	noMaterial := state.NewBoardState()
	noMaterial.Players[0].MZone[0] = &state.CardInstance{Code: 5101, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
	scoreSpent := ScoreBoard(noMaterial, 0, lookup)
	noMaterial.Players[0].MZone[0].OverlayCount = 1
	scoreLive := ScoreBoard(noMaterial, 0, lookup)
	if scoreLive <= scoreSpent {
		t.Fatalf("Xyz negate should score higher with material: live=%.2f spent=%.2f", scoreLive, scoreSpent)
	}

	lookup.Cards[5201] = &carddb.CardRecord{ID: 5201, Name: "Omni", Type: protocol.TypeMonster | protocol.TypeEffect, Scores: [carddb.NumRoles]float64{carddb.IdxOmniNegate: 0.5}}
	lookup.Cards[5202] = &carddb.CardRecord{ID: 5202, Name: "Monster Negate", Type: protocol.TypeMonster | protocol.TypeEffect, Scores: [carddb.NumRoles]float64{carddb.IdxNegate: 0.5}}
	lookup.Cards[5203] = &carddb.CardRecord{ID: 5203, Name: "Quick Disruption", Type: protocol.TypeMonster | protocol.TypeEffect, Scores: [carddb.NumRoles]float64{carddb.IdxQuickDisruption: 0.5}}
	duplicate := state.NewBoardState()
	diverse := state.NewBoardState()
	for i := 0; i < 3; i++ {
		duplicate.Players[0].MZone[i] = &state.CardInstance{Code: 5201, Attack: 1800, Position: protocol.PosFaceUpAttack, Public: true}
	}
	for i, code := range []uint32{5201, 5202, 5203} {
		diverse.Players[0].MZone[i] = &state.CardInstance{Code: code, Attack: 1800, Position: protocol.PosFaceUpAttack, Public: true}
	}
	if got, want := countDisruptionBuckets(&diverse.Players[0], lookup), 3; got != want {
		t.Fatalf("expected three distinct disruption buckets, got %d", got)
	}
	if diverseScore, duplicateScore := ScoreBoard(diverse, 0, lookup), ScoreBoard(duplicate, 0, lookup); diverseScore <= duplicateScore {
		t.Fatalf("diverse interruptions should outscore redundant copies: diverse=%.2f duplicate=%.2f", diverseScore, duplicateScore)
	}

	faceUp := state.NewBoardState()
	faceDown := state.NewBoardState()
	faceUp.Players[0].MZone[0] = &state.CardInstance{Code: 4001, Position: protocol.PosFaceUpAttack, Public: true}
	faceDown.Players[0].MZone[0] = &state.CardInstance{Code: 4001, Position: protocol.PosFaceDownDefense, Public: true}
	if ScoreBoard(faceDown, 0, lookup) >= ScoreBoard(faceUp, 0, lookup) {
		t.Fatalf("face-down monster should not receive active negate/floodgate value")
	}

	// Two live backrow interruptions with no monster negate trigger caution at summon five.
	nibiruGuard := state.NewBoardState()
	nibiruGuard.Turn = 1
	nibiruGuard.TurnPlayer = 0
	nibiruGuard.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Position: protocol.PosFaceUpAttack, Public: true}
	nibiruGuard.Players[0].SZone[0] = &state.CardInstance{Code: 4002, Position: protocol.PosFaceUp, Public: true}
	nibiruGuard.Players[0].SZone[1] = &state.CardInstance{Code: 4002, Position: protocol.PosFaceUp, Public: true}
	scoreBeforeFifth := ScoreBoard(nibiruGuard, 0, lookup)
	nibiruGuard.SelfSummonsThisTurn = 4
	scoreAtFifth := ScoreBoard(nibiruGuard, 0, lookup)
	if math.Abs((scoreBeforeFifth-scoreAtFifth)-1.5) > 0.001 {
		t.Fatalf("expected a 1.5 caution penalty at the fifth summon: before=%.2f after=%.2f", scoreBeforeFifth, scoreAtFifth)
	}

	// Reserve a starter plus a graveyard resource on turn three when an active board remains.
	followUp := state.NewBoardState()
	followUp.Turn = 3
	followUp.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Position: protocol.PosFaceUpAttack, Public: true}
	followUp.Players[0].Hand = []state.CardInstance{{Code: 2001}}
	followUp.Players[0].Grave = []state.CardInstance{{Code: 1002}}
	beforeFollowUpTurn := *followUp
	beforeFollowUpTurn.Turn = 2
	noReserve := ScoreBoard(&beforeFollowUpTurn, 0, lookup)
	withReserve := ScoreBoard(followUp, 0, lookup)
	if math.Abs((withReserve-noReserve)-2.0) > 0.001 {
		t.Fatalf("expected +2.0 for starter and GY follow-up reserve: without=%.2f with=%.2f", noReserve, withReserve)
	}
}

func TestSEGOCOrderingAndPlaceScoring(t *testing.T) {
	lookup := makeSyntheticLookup()
	lookup.Cards[6001] = &carddb.CardRecord{
		ID: 6001, Name: "Deck Starter", Type: protocol.TypeMonster | protocol.TypeEffect,
		Desc:     "If this card is summoned: add 1 card from your Deck to your hand.",
		RoleMask: carddb.RoleStarter, Scores: [carddb.NumRoles]float64{carddb.IdxStarter: 0.9},
	}
	lookup.Cards[6002] = &carddb.CardRecord{ID: 6002, Name: "Secondary Trigger", Type: protocol.TypeMonster | protocol.TypeEffect, Scores: [carddb.NumRoles]float64{carddb.IdxExtender: 0.6}}
	lookup.Cards[6003] = &carddb.CardRecord{ID: 6003, Name: "Settable Trap", Type: protocol.TypeTrap}
	lookup.Cards[6010] = &carddb.CardRecord{ID: 6010, Name: "Main Zone Monster", Type: protocol.TypeMonster | protocol.TypeEffect}
	lookup.Cards[6011] = &carddb.CardRecord{ID: 6011, Name: "Link Arrow", Type: protocol.TypeMonster | protocol.TypeLink}
	lookup.Cards[6011].LinkMarker = linkMarkerBottomLeft | linkMarkerBottom

	chain := &protocol.SelectChainPrompt{PlayerID: 0, Chains: []protocol.ChainItem{
		{Code: 6002, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone)}},
		{Code: 6001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone)}},
	}}
	st := state.NewBoardState()
	cl1Starter := ScorePromptAction(chain, protocol.EncodeI32Response(1), st, lookup)
	cl1Secondary := ScorePromptAction(chain, protocol.EncodeI32Response(0), st, lookup)
	if cl1Starter <= cl1Secondary {
		t.Fatalf("Ash-able search trigger should be preferred as Chain Link 1: starter=%.2f secondary=%.2f", cl1Starter, cl1Secondary)
	}
	st.CurrentChain = []state.ChainLink{{Code: 6001, Controller: 0}}
	chain.Chains = []protocol.ChainItem{{Code: 6002, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone)}}}
	chainBlock := ScorePromptAction(chain, protocol.EncodeI32Response(0), st, lookup)
	pass := ScorePromptAction(chain, protocol.EncodeI32Response(-1), st, lookup)
	if chainBlock <= pass {
		t.Fatalf("secondary own trigger should be preferred as a Chain Link 2 shield: trigger=%.2f pass=%.2f", chainBlock, pass)
	}

	// Set Spell/Trap placement avoids a facedown card in the mirrored column.
	place := &protocol.SelectPlacePrompt{Type: protocol.MsgSelectPlace, PlayerID: 0, Count: 1}
	st = state.NewBoardState()
	st.LastHintType = protocol.HintSelectMsg
	st.LastHintCardCode = 6003
	st.Players[1].SZone[4] = &state.CardInstance{Code: 82732705, Position: protocol.PosFaceDown}
	blockedMirror := ScorePromptAction(place, protocol.EncodePlaceResponse([]protocol.ZoneSelection{{Player: 0, Location: uint8(protocol.LocationSZone), Sequence: 0}}), st, lookup)
	cleanColumn := ScorePromptAction(place, protocol.EncodePlaceResponse([]protocol.ZoneSelection{{Player: 0, Location: uint8(protocol.LocationSZone), Sequence: 1}}), st, lookup)
	if blockedMirror >= cleanColumn {
		t.Fatalf("backrow placement should avoid a facedown mirrored column: blocked=%.2f clean=%.2f", blockedMirror, cleanColumn)
	}

	// Link placement values open own arrows and penalizes arrows into opponent zones.
	lookup.Cards[6011].LinkMarker |= linkMarkerTopLeft | linkMarkerTop | linkMarkerTopRight
	st = state.NewBoardState()
	st.LastHintType = protocol.HintSelectMsg
	st.LastHintCardCode = 6011
	st.Players[0].MZone[2] = &state.CardInstance{Code: 6010, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].MZone[3] = &state.CardInstance{Code: 6010, Position: protocol.PosFaceUpAttack, Public: true}
	linkLeft := ScorePromptAction(place, protocol.EncodePlaceResponse([]protocol.ZoneSelection{{Player: 0, Location: uint8(protocol.LocationMZone), Sequence: 5}}), st, lookup)
	linkRight := ScorePromptAction(place, protocol.EncodePlaceResponse([]protocol.ZoneSelection{{Player: 0, Location: uint8(protocol.LocationMZone), Sequence: 6}}), st, lookup)
	if linkLeft <= linkRight {
		t.Fatalf("Link should prefer EMZ arrows to the most open own zones: left=%.2f right=%.2f", linkLeft, linkRight)
	}

	// Normal summons prefer a Link-pointed zone unless that would consume the last open arrow zone.
	st.Players[0].MZone[2] = nil
	st.Players[0].MZone[3] = nil
	st.Players[0].MZone[5] = &state.CardInstance{Code: 6011, Position: protocol.PosFaceUpAttack, Public: true}
	st.LastHintCardCode = 6010
	pointed := ScorePromptAction(place, protocol.EncodePlaceResponse([]protocol.ZoneSelection{{Player: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}}), st, lookup)
	unpointed := ScorePromptAction(place, protocol.EncodePlaceResponse([]protocol.ZoneSelection{{Player: 0, Location: uint8(protocol.LocationMZone), Sequence: 3}}), st, lookup)
	if pointed <= unpointed {
		t.Fatalf("non-Link should prefer an open Link-pointed zone when multiple arrows remain: pointed=%.2f other=%.2f", pointed, unpointed)
	}
	st.Players[0].MZone[1] = &state.CardInstance{Code: 6010, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].MZone[2] = &state.CardInstance{Code: 6010, Position: protocol.PosFaceUpAttack, Public: true}
	lastArrow := ScorePromptAction(place, protocol.EncodePlaceResponse([]protocol.ZoneSelection{{Player: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}}), st, lookup)
	otherOpen := ScorePromptAction(place, protocol.EncodePlaceResponse([]protocol.ZoneSelection{{Player: 0, Location: uint8(protocol.LocationMZone), Sequence: 4}}), st, lookup)
	if lastArrow >= otherOpen {
		t.Fatalf("non-Link placement should preserve the last open Link arrow when alternatives exist: arrow=%.2f other=%.2f", lastArrow, otherOpen)
	}
}

func TestMultiLevelISMCTSTreeDepthAndVirtualLossCleanup(t *testing.T) {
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

	deck := make([]uint32, 40)
	deck[0] = 55144522 // Pot of Greed
	deck[1] = 32807846 // ROTA
	deck[2] = 1362589  // Photon Crusher
	deck[3] = 423705   // Gearfried
	deck[4] = 82732705 // Skill Drain
	for i := 5; i < 40; i++ {
		deck[i] = 1362589
	}

	eng := NewEngine(pool, lookup, Config{
		ThinkBudget:     200 * time.Millisecond,
		MaxRolloutDepth: 10,
		MaxTreeDepth:    5,
		MaxBranching:    8,
		MaxCandidates:   6,
		RetainLastTree:  true,
	})

	// 1. Replay mode multi-level tree check
	replayCfg := ocgcore.DuelConfig{
		Seed:      [4]uint64{10, 20, 30, 40},
		Flags:     protocol.DuelModeMR5,
		LP:        [2]uint32{8000, 8000},
		StartHand: [2]uint32{5, 5},
		DrawCount: [2]uint32{1, 1},
		MainDeck:  [2][]uint32{deck, deck},
	}
	var firstPrompt protocol.Prompt
	bsReplay := state.NewBoardState()
	err = pool.Submit(context.Background(), func(ctx context.Context, e *ocgcore.Env) error {
		d, err := e.NewDuel(replayCfg)
		if err != nil {
			return err
		}
		defer d.Close()
		sr, err := d.Step()
		if err != nil {
			return err
		}
		_ = bsReplay.ApplyBatch(sr.Messages)
		_ = bsReplay.SyncFromDuel(d)
		pr, ok := extractLastPrompt(sr.Messages)
		if !ok {
			t.Fatalf("failed to extract initial prompt")
		}
		firstPrompt = pr
		return nil
	})
	if err != nil {
		t.Fatalf("replay setup: %v", err)
	}

	resReplay, err := eng.ChooseAction(context.Background(), bsReplay, firstPrompt, &replayCfg, nil, nil)
	if err != nil {
		t.Fatalf("replay ChooseAction: %v", err)
	}
	eng.lastTreeMu.Lock()
	replayRoot := eng.lastRoot
	eng.lastTreeMu.Unlock()
	rMaxDepth, rNodes, rInFlight := treeStats(replayRoot)
	if resReplay.Simulations == 0 || rMaxDepth < 2 || rInFlight != 0 {
		t.Fatalf("replay multi-level tree check failed: sims=%d maxDepth=%d nodes=%d nonZeroInFlight=%d",
			resReplay.Simulations, rMaxDepth, rNodes, rInFlight)
	}
	t.Logf("Replay multi-level ISMCTS: %s (nodes=%d inFlight=%d)", resReplay.String(), rNodes, rInFlight)

	// 2. Shadow-state live mode multi-level tree check
	bsLive := state.NewBoardState()
	bsLive.SelfPlayer = 0
	bsLive.Turn = 3
	bsLive.TurnPlayer = 0
	bsLive.Phase = protocol.PhaseMain1
	bsLive.Players[0].LP = 5000
	bsLive.Players[1].LP = 4000
	bsLive.Players[0].DeckCount = 25
	bsLive.Players[1].DeckCount = 25
	bsLive.Players[0].MZone[0] = &state.CardInstance{Code: 1362589, Attack: 2000, Position: protocol.PosFaceUpAttack, Public: true}
	bsLive.Players[1].MZone[0] = &state.CardInstance{Code: 423705, Attack: 1800, Position: protocol.PosFaceUpAttack, Public: true}
	bsLive.Players[0].Hand = []state.CardInstance{
		{Code: 55144522, Position: protocol.PosFaceDown, Public: true},
		{Code: 32807846, Position: protocol.PosFaceDown, Public: true},
		{Code: 1362589, Position: protocol.PosFaceDown, Public: true},
	}
	bsLive.Players[1].Hand = []state.CardInstance{{Code: 0}, {Code: 0}}

	livePrompt := &protocol.SelectIdleCmdPrompt{
		PlayerID: 0,
		Summonable: []protocol.IdleCard{
			{Code: 1362589, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 2},
		},
		Activatables: []protocol.ActivatableCard{
			{Code: 32807846, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 1},
			{Code: 55144522, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0},
		},
		CanBP: true,
		CanEP: true,
	}
	liveCtx := &LiveContext{
		SelfMainDeck:  deck,
		SelfExtraDeck: []uint32{84013237},
	}

	resShadow, err := eng.ChooseAction(context.Background(), bsLive, livePrompt, nil, nil, liveCtx)
	if err != nil {
		t.Fatalf("shadow ChooseAction: %v", err)
	}
	eng.lastTreeMu.Lock()
	shadowRoot := eng.lastRoot
	eng.lastTreeMu.Unlock()
	sMaxDepth, sNodes, sInFlight := treeStats(shadowRoot)
	if resShadow.Simulations == 0 || sMaxDepth < 2 || sInFlight != 0 {
		t.Fatalf("shadow multi-level tree check failed: sims=%d maxDepth=%d nodes=%d nonZeroInFlight=%d",
			resShadow.Simulations, sMaxDepth, sNodes, sInFlight)
	}
	t.Logf("Shadow multi-level ISMCTS: %s (nodes=%d inFlight=%d)", resShadow.String(), sNodes, sInFlight)

	// 3. Default Config (RetainLastTree=false) must NOT pin lastRoot after ChooseAction.
	engNoRetain := NewEngine(pool, lookup, Config{
		ThinkBudget:     60 * time.Millisecond,
		MaxRolloutDepth: 6,
		MaxTreeDepth:    4,
	})
	if _, err := engNoRetain.ChooseAction(context.Background(), bsLive, livePrompt, nil, nil, liveCtx); err != nil {
		t.Fatalf("engNoRetain ChooseAction: %v", err)
	}
	engNoRetain.lastTreeMu.Lock()
	retained := engNoRetain.lastRoot
	engNoRetain.lastTreeMu.Unlock()
	if retained != nil {
		t.Fatalf("expected eng.lastRoot == nil when RetainLastTree is false, got non-nil tree")
	}
}

func TestCancelledRolloutDiscardsWithoutFailureOrPollution(t *testing.T) {
	syn := makeSyntheticLookup()
	eng := NewEngine(nil, syn, Config{
		ThinkBudget:     200 * time.Millisecond,
		MaxRolloutDepth: 8,
		MaxTreeDepth:    4,
	})

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	rng := rand.New(rand.NewSource(7))
	bs := state.NewBoardState()
	bs.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Attack: 2000, Position: protocol.PosFaceUpAttack, Public: true}

	// (a) Cancelled ctx mid-rollout returns ok = false and does not score the incomplete board.
	if val, ok := eng.finishRolloutWithDepth(cancelledCtx, nil, bs, ocgcore.StepResult{Status: ocgcore.StatusAwaiting}, 0, 6, rng); ok || val != 0 {
		t.Fatalf("expected cancelled finishRolloutWithDepth to return (0, false), got (%.2f, %v)", val, ok)
	}

	// (b) Completed rollout depth while a chain is still active returns ok = false.
	bsChain := state.NewBoardState()
	bsChain.CurrentChain = []state.ChainLink{{Code: 2001, Controller: 0}}
	if val, ok := eng.finishRolloutWithDepth(context.Background(), nil, bsChain, ocgcore.StepResult{Status: ocgcore.StatusAwaiting}, 0, 0, rng); ok || val != 0 {
		t.Fatalf("expected mid-chain finishRolloutWithDepth to return (0, false), got (%.2f, %v)", val, ok)
	}

	// (c) Terminal duel StatusEnd is still scored even if ctx just expired.
	if val, ok := eng.finishRolloutWithDepth(cancelledCtx, nil, bs, ocgcore.StepResult{Status: ocgcore.StatusEnd, Winner: 0}, 0, 6, rng); !ok || val <= 0 {
		t.Fatalf("expected StatusEnd finishRolloutWithDepth to return (>0, true), got (%.2f, %v)", val, ok)
	}

	// (d) End-to-end runTreeEpisode cancellation (both during rollout after expansion and mid-tree
	// on a second pass) must release inFlight without incrementing failures or polluting sumVal.
	lookup := loadTestLookup(t)
	cdb := filepath.Join("..", "..", "data", "cards.cdb")
	scripts := filepath.Join("..", "..", "third_party", "scripts")
	env, err := ocgcore.NewEnv(cdb, scripts)
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	defer env.Close()
	pool, err := ocgcore.NewWorkerPool(env, 1)
	if err != nil {
		t.Fatalf("NewWorkerPool: %v", err)
	}
	defer pool.Close()

	deck := make([]uint32, 40)
	deck[0] = 55144522
	deck[1] = 32807846
	for i := 2; i < 40; i++ {
		deck[i] = 1362589
	}
	replayCfg := ocgcore.DuelConfig{
		Seed:      [4]uint64{11, 22, 33, 44},
		Flags:     protocol.DuelModeMR5,
		LP:        [2]uint32{8000, 8000},
		StartHand: [2]uint32{5, 5},
		DrawCount: [2]uint32{1, 1},
		MainDeck:  [2][]uint32{deck, deck},
	}

	liveEng := NewEngine(pool, lookup, Config{
		ThinkBudget:     200 * time.Millisecond,
		MaxRolloutDepth: 10,
		MaxTreeDepth:    4,
		MaxBranching:    6,
		MaxCandidates:   4,
	})

	err = pool.Submit(context.Background(), func(_ context.Context, e *ocgcore.Env) error {
		d, err := e.NewDuel(replayCfg)
		if err != nil {
			return err
		}
		sr, err := d.Step()
		if err != nil {
			d.Close()
			return err
		}
		st := state.NewBoardState()
		_ = st.ApplyBatch(sr.Messages)
		_ = st.SyncFromDuel(d)
		pr, ok := extractLastPrompt(sr.Messages)
		d.Close()
		if !ok {
			t.Fatalf("failed to extract initial prompt")
		}
		resps, err := protocol.LegalResponses(pr, lookup.Declarable)
		if err != nil || len(resps) == 0 {
			t.Fatalf("LegalResponses: %v", err)
		}
		rootEdges := liveEng.buildPromptEdgesFromResps(pr, resps, st, 1)
		rootEdges[0].rootResp = rootEdges[0].execResp

		var treeMu sync.Mutex
		totalSim := 0
		root := &mctsNode{
			key:      "root",
			children: make(map[string]*mctsNode),
			player:   0,
		}

		// Pass 1: expands depth-0 child, then hits cancelled ctx in finishRolloutWithDepth.
		didSetup := liveEng.runTreeEpisode(
			cancelledCtx, e, &treeMu, root, &totalSim, rootEdges, 0,
			true, &replayCfg, nil, st, nil, nil, 0, nil, nil, lookup.Declarable, rand.New(rand.NewSource(1)),
		)
		if !didSetup {
			t.Fatalf("expected pass 1 setup to succeed")
		}

		// Pass 2: traverses already-expanded depth-0 child, then hits cancelled ctx mid-tree at depth 1.
		didSetup = liveEng.runTreeEpisode(
			cancelledCtx, e, &treeMu, root, &totalSim, rootEdges, 0,
			true, &replayCfg, nil, st, nil, nil, 0, nil, nil, lookup.Declarable, rand.New(rand.NewSource(2)),
		)
		if !didSetup {
			t.Fatalf("expected pass 2 setup to succeed")
		}

		if totalSim != 0 || root.visits != 0 || root.sumVal != 0 {
			t.Fatalf("cancelled episodes polluted root: totalSim=%d visits=%d sumVal=%.2f", totalSim, root.visits, root.sumVal)
		}
		ch := root.children[rootEdges[0].key]
		if ch == nil {
			t.Fatalf("expected depth-0 child node to be created")
		}
		if ch.visits != 0 || ch.sumVal != 0 || ch.inFlight != 0 || ch.failures != 0 {
			t.Fatalf("cancelled episodes corrupted child node: visits=%d sumVal=%.2f inFlight=%d failures=%d",
				ch.visits, ch.sumVal, ch.inFlight, ch.failures)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("pool.Submit: %v", err)
	}
}

func TestMatchShadowBattleResponseShiftedZones(t *testing.T) {
	livePrompt := &protocol.SelectBattleCmdPrompt{
		PlayerID: 1,
		Activatables: []protocol.ActivatableCard{
			{Code: 10045474, Controller: 1, Location: uint8(protocol.LocationSZone), Sequence: 2, Desc: 100},
			{Code: 10045474, Controller: 1, Location: uint8(protocol.LocationSZone), Sequence: 2, Desc: 200},
		},
		Attackables: []protocol.AttackableCard{
			{Code: 1362589, Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 3, DirectAttackable: true},
			{Code: 423705, Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 1, DirectAttackable: false},
			{Code: 1362589, Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 0, DirectAttackable: true},
		},
		CanM2: true,
		CanEP: true,
	}

	// Shadow prompt has swap=1 (live controller 1 -> shadow controller 0), reordered lists, and shifted sequences.
	shadowPrompt := &protocol.SelectBattleCmdPrompt{
		PlayerID: 0,
		Activatables: []protocol.ActivatableCard{
			{Code: 8267140, Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0, Desc: 0},
			{Code: 10045474, Controller: 0, Location: uint8(protocol.LocationSZone), Sequence: 4, Desc: 200}, // shifted seq 2->4, desc 200
			{Code: 10045474, Controller: 0, Location: uint8(protocol.LocationSZone), Sequence: 4, Desc: 100}, // shifted seq 2->4, desc 100
		},
		Attackables: []protocol.AttackableCard{
			{Code: 423705, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 4},  // shifted seq 1->4, idx 1->0
			{Code: 1362589, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}, // exact seq 0, idx 2->1
			{Code: 1362589, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 3}, // exact seq 3, idx 0->2
		},
		CanM2: true,
		CanEP: false,
	}

	// 1. Battle effect with shifted zone sequence and Desc disambiguation (live idx 1, Desc=200 -> shadow idx 1)
	got, ok := matchShadowBattleResponse(livePrompt, protocol.EncodeCmdResponse(0, 1), shadowPrompt, 1)
	if !ok || binary.LittleEndian.Uint32(got) != binary.LittleEndian.Uint32(protocol.EncodeCmdResponse(0, 1)) {
		t.Fatalf("expected battle effect Desc=200 to map to (0, 1), got ok=%v resp=%x", ok, got)
	}
	// Live idx 0, Desc=100 -> shadow idx 2
	got, ok = matchShadowBattleResponse(livePrompt, protocol.EncodeCmdResponse(0, 0), shadowPrompt, 1)
	if !ok || binary.LittleEndian.Uint32(got) != binary.LittleEndian.Uint32(protocol.EncodeCmdResponse(0, 2)) {
		t.Fatalf("expected battle effect Desc=100 to map to (0, 2), got ok=%v resp=%x", ok, got)
	}

	// 2. Attacker with shifted zone sequence (423705 live seq 1 idx 1 -> shadow seq 4 idx 0)
	got, ok = matchShadowBattleResponse(livePrompt, protocol.EncodeCmdResponse(1, 1), shadowPrompt, 1)
	if !ok || binary.LittleEndian.Uint32(got) != binary.LittleEndian.Uint32(protocol.EncodeCmdResponse(1, 0)) {
		t.Fatalf("expected shifted attacker 423705 to map to (1, 0), got ok=%v resp=%x", ok, got)
	}

	// 3. Duplicate attacker codes prefer exact sequence match (1362589 live seq 3 idx 0 -> shadow seq 3 idx 2)
	got, ok = matchShadowBattleResponse(livePrompt, protocol.EncodeCmdResponse(1, 0), shadowPrompt, 1)
	if !ok || binary.LittleEndian.Uint32(got) != binary.LittleEndian.Uint32(protocol.EncodeCmdResponse(1, 2)) {
		t.Fatalf("expected exact-seq attacker 1362589@3 to map to (1, 2), got ok=%v resp=%x", ok, got)
	}

	// 4. CanM2 allowed, CanEP disallowed on shadowPrompt
	got, ok = matchShadowBattleResponse(livePrompt, protocol.EncodeCmdResponse(2, 0), shadowPrompt, 1)
	if !ok || binary.LittleEndian.Uint32(got) != binary.LittleEndian.Uint32(protocol.EncodeCmdResponse(2, 0)) {
		t.Fatalf("expected CanM2 to map to (2, 0), got ok=%v resp=%x", ok, got)
	}
	if _, ok := matchShadowBattleResponse(livePrompt, protocol.EncodeCmdResponse(3, 0), shadowPrompt, 1); ok {
		t.Fatalf("expected CanEP to fail when shadowPrompt.CanEP == false")
	}
}

func TestShadowStateBattleCmdISMCTS(t *testing.T) {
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

	deck := make([]uint32, 40)
	for i := 0; i < 20; i++ {
		deck[i] = 1362589 // Photon Crusher (2000 ATK)
	}
	for i := 20; i < 40; i++ {
		deck[i] = 423705 // Gearfried (1800 ATK)
	}
	liveCtx := &LiveContext{SelfMainDeck: deck}

	eng := NewEngine(pool, lookup, Config{
		ThinkBudget:     120 * time.Millisecond,
		MaxRolloutDepth: 8,
	})

	for _, turnPlayer := range []uint8{0, 1} {
		opp := 1 - turnPlayer
		bs := state.NewBoardState()
		bs.SelfPlayer = turnPlayer
		bs.Turn = 2
		bs.TurnPlayer = turnPlayer
		bs.Phase = protocol.PhaseBattle
		bs.Players[turnPlayer].LP = 8000
		bs.Players[opp].LP = 3500
		bs.Players[turnPlayer].DeckCount = 25
		bs.Players[opp].DeckCount = 25
		bs.Players[turnPlayer].MZone[0] = &state.CardInstance{Code: 1362589, Attack: 2000, Position: protocol.PosFaceUpAttack, Public: true}
		bs.Players[turnPlayer].MZone[1] = &state.CardInstance{Code: 423705, Attack: 1800, Position: protocol.PosFaceUpAttack, Public: true}
		bs.Players[opp].Hand = []state.CardInstance{{Code: 0}, {Code: 0}}

		battlePrompt := &protocol.SelectBattleCmdPrompt{
			PlayerID: turnPlayer,
			Attackables: []protocol.AttackableCard{
				{Code: 423705, Controller: turnPlayer, Location: uint8(protocol.LocationMZone), Sequence: 1, DirectAttackable: true},
				{Code: 1362589, Controller: turnPlayer, Location: uint8(protocol.LocationMZone), Sequence: 0, DirectAttackable: true},
			},
			CanM2: true,
			CanEP: true,
		}

		res, err := eng.ChooseAction(context.Background(), bs, battlePrompt, nil, nil, liveCtx)
		if err != nil {
			t.Fatalf("TurnPlayer=%d battle shadow ISMCTS error: %v", turnPlayer, err)
		}
		if res.Simulations == 0 {
			t.Fatalf("TurnPlayer=%d expected >0 shadow ISMCTS simulations on SelectBattleCmdPrompt, got 0", turnPlayer)
		}
		cmdType := binary.LittleEndian.Uint32(res.Response[:4]) & 0xffff
		if cmdType != 1 {
			t.Fatalf("TurnPlayer=%d expected battle ISMCTS to declare an attack (cmdType=1), got cmdType=%d (%s)", turnPlayer, cmdType, res.String())
		}
		t.Logf("Battle Shadow ISMCTS (TurnPlayer=%d): cmdType=%d (%s)", turnPlayer, cmdType, res.String())
	}
}

func TestChooseWorkerCountScaling(t *testing.T) {
	ncpu := runtime.NumCPU()
	wantNormal := ncpu
	if wantNormal < 2 {
		wantNormal = 2
	}
	if got := chooseWorkerCount(0, 200*time.Millisecond); got != wantNormal {
		t.Fatalf("chooseWorkerCount(0, 200ms) = %d, want %d", got, wantNormal)
	}
	if got := chooseWorkerCount(3, 200*time.Millisecond); got != min(wantNormal, 3) {
		t.Fatalf("chooseWorkerCount(3, 200ms) = %d, want %d", got, min(wantNormal, 3))
	}
	if got := chooseWorkerCount(1, 200*time.Millisecond); got != 1 {
		t.Fatalf("chooseWorkerCount(1, 200ms) = %d, want 1", got)
	}
	if got := chooseWorkerCount(32, 10*time.Millisecond); got > 4 {
		t.Fatalf("chooseWorkerCount(32, 10ms) = %d, expected <= 4 for tiny budget", got)
	}
}

func TestOpponentArchetypeInferenceAndShadowSampling(t *testing.T) {
	syn := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			// Generic staple
			14558127: {ID: 14558127, Name: "Ash Blossom & Joyous Spring", Type: protocol.TypeMonster | protocol.TypeEffect},
			// Blue-Eyes archetype
			89631139: {ID: 89631139, Name: "Blue-Eyes White Dragon", Type: protocol.TypeMonster | protocol.TypeNormal, Setcodes: [4]uint16{0x00dd}},
			8240199:  {ID: 8240199, Name: "Sage with Eyes of Blue", Type: protocol.TypeMonster | protocol.TypeEffect, Setcodes: [4]uint16{0x00dd}},
			38517737: {ID: 38517737, Name: "Blue-Eyes Alternative White Dragon", Type: protocol.TypeMonster | protocol.TypeEffect, Setcodes: [4]uint16{0x00dd}},
			// Sky Striker archetype
			26077387: {ID: 26077387, Name: "Sky Striker Ace - Raye", Type: protocol.TypeMonster | protocol.TypeEffect, Setcodes: [4]uint16{0x1115}},
			63166095: {ID: 63166095, Name: "Sky Striker Mobilize - Engage!", Type: protocol.TypeSpell, Setcodes: [4]uint16{0x0115}},
			98338152: {ID: 98338152, Name: "Sky Striker Mecha - Widow Anchor", Type: protocol.TypeSpell | protocol.TypeQuickPlay, Setcodes: [4]uint16{0x0115}},
		},
	}

	liveCtx := &LiveContext{
		OppDeckProfiles: map[string][]uint32{
			"Blue-Eyes":   {89631139, 89631139, 89631139, 8240199, 8240199, 8240199, 38517737, 38517737, 14558127},
			"Sky Striker": {26077387, 26077387, 26077387, 63166095, 63166095, 98338152, 98338152, 14558127},
		},
	}

	// 1. Generic staple alone (Ash Blossom in opponent GY) must NOT trigger a false archetype match.
	stStaple := state.NewBoardState()
	stStaple.Players[1].Grave = []state.CardInstance{{Code: 14558127}}
	if arch, _ := InferOpponentArchetype(stStaple, 1, liveCtx, syn); arch != "" {
		t.Fatalf("expected no archetype inference from generic Ash Blossom alone, got %q", arch)
	}

	// 2. Revealed Sky Striker cards (Raye on field + Engage in GY) infer "Sky Striker" and subtract revealed copies.
	stSS := state.NewBoardState()
	stSS.Turn = 2
	stSS.TurnPlayer = 0
	stSS.Players[1].MZone[0] = &state.CardInstance{Code: 26077387, Position: protocol.PosFaceUpAttack, Public: true}
	stSS.Players[1].Grave = []state.CardInstance{{Code: 63166095, Public: true}, {Code: 63166095, Public: true}}
	stSS.Players[1].Hand = []state.CardInstance{{Code: 0}, {Code: 0}}
	stSS.Players[1].DeckCount = 5
	stSS.OppKnownHand[1] = []uint32{26077387}

	arch, rem := InferOpponentArchetype(stSS, 1, liveCtx, syn)
	if arch != "Sky Striker" {
		t.Fatalf("expected inferred opponent archetype 'Sky Striker', got %q", arch)
	}
	// Both copies of Engage (63166095) were already revealed in GY -> 0 copies should remain in inferred pool.
	rayeCount := 0
	for _, c := range rem {
		if c == 63166095 {
			t.Fatalf("expected already-revealed Engage (63166095) subtracted from inferred pool, got %v", rem)
		}
		if c == 26077387 {
			rayeCount++
		}
	}
	if rayeCount != 2 {
		t.Fatalf("expected 2 remaining copies of Raye (3 - 1 revealed), got %d in %v", rayeCount, rem)
	}

	// 3. buildShadowStateConfig samples hidden opponent hand cards from the inferred profile.
	eng := NewEngine(nil, syn, Config{})
	sCfg := eng.buildShadowStateConfig(stSS, 0, 0, true, liveCtx, eng.oppFallbackPool, rand.New(rand.NewSource(9)))
	ssSet := map[uint32]bool{26077387: true, 98338152: true, 14558127: true}
	oppHandSampled := 0
	knownPinned := 0
	rayeTotal := 0
	for _, pc := range sCfg.Cards {
		if pc.Owner == 1 && pc.Loc == protocol.LocationHand {
			oppHandSampled++
			if pc.Code == 26077387 {
				knownPinned++
			}
			if !ssSet[pc.Code] {
				t.Fatalf("expected hidden opponent hand card sampled from inferred Sky Striker profile, got %d", pc.Code)
			}
		}
		if pc.Owner == 1 && (pc.Loc == protocol.LocationHand || pc.Loc == protocol.LocationDeck) && pc.Code == 26077387 {
			rayeTotal++
		}
	}
	if oppHandSampled != 2 {
		t.Fatalf("expected 2 hidden opponent hand cards sampled, got %d", oppHandSampled)
	}
	if knownPinned != 1 {
		t.Fatalf("expected the revealed Raye to be pinned in hand exactly once, got %d copies in %v", knownPinned, sCfg.Cards)
	}
	if rayeTotal != 2 {
		t.Fatalf("expected pinned Raye to be deducted from the unseen deck pool (one field + one remaining copy), found %d hand/deck copies", rayeTotal)
	}
}

func TestFilterBlockedBattleResponses(t *testing.T) {
	st := state.NewBoardState()
	st.Turn = 1
	st.Players[0].MZone[0] = &state.CardInstance{Code: 1362589, Position: protocol.PosFaceUpAttack}
	st.Players[0].MZone[1] = &state.CardInstance{Code: 423705, Position: protocol.PosFaceUpAttack}
	st.AttackedThisTurn[(uint32(0)<<8)|0] = true // seq 0 already attacked

	liveBattle := &protocol.SelectBattleCmdPrompt{
		PlayerID: 0,
		Attackables: []protocol.AttackableCard{
			{Code: 423705, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1},
		},
		CanM2: true,
	}
	blocked := buildBlockedBattleAttackers(st, liveBattle)
	if !blocked[blockedAttackKey{code: 1362589, seq: 0}] {
		t.Fatalf("expected already-attacked monster (1362589@0) to be blocked")
	}
	if blocked[blockedAttackKey{code: 423705, seq: 1}] {
		t.Fatalf("expected fresh attacker (423705@1) NOT to be blocked")
	}

	shadowBattle := &protocol.SelectBattleCmdPrompt{
		PlayerID: 0,
		Attackables: []protocol.AttackableCard{
			{Code: 1362589, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0},
			{Code: 423705, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1},
		},
		CanM2: true,
	}
	resps, _ := protocol.LegalResponses(shadowBattle, nil)
	filtered := filterBlockedBattleResponses(shadowBattle, resps, st, blocked)
	if len(filtered) != 2 { // seq 1 attack + CanM2
		t.Fatalf("expected 2 legal battle responses after filtering already-attacked seq 0, got %d", len(filtered))
	}
	for _, r := range filtered {
		if binary.LittleEndian.Uint32(r) == binary.LittleEndian.Uint32(protocol.EncodeCmdResponse(1, 0)) {
			t.Fatalf("blocked attacker (1362589@0) should have been filtered out")
		}
	}
}

func TestEffectiveThinkBudgetScaling(t *testing.T) {
	base := 400 * time.Millisecond
	stateNow := state.NewBoardState()
	stateNow.Turn = 4
	stateNow.TurnPlayer = 0
	prompt := &protocol.SelectIdleCmdPrompt{PlayerID: 0}

	if got := effectiveThinkBudget(base, stateNow, prompt, []legalEdge{{rawPrior: 1}}); got != 0 {
		t.Fatalf("one legal edge budget = %s, want instant", got)
	}

	stateNow.Turn = 1
	stateNow.Phase = protocol.PhaseMain1
	stateNow.SelfActionsThisTurn = 0
	edges := []legalEdge{{rawPrior: 4}, {rawPrior: 3}, {rawPrior: 2}, {rawPrior: 1}}
	if got, want := effectiveThinkBudget(base, stateNow, prompt, edges), base*5/2; got != want {
		t.Fatalf("opening budget = %s, want 2.5x base (%s)", got, want)
	}
	stateNow.Turn = 2
	stateNow.TurnPlayer = 1
	promptTurn2 := &protocol.SelectIdleCmdPrompt{PlayerID: 1}
	if got, want := effectiveThinkBudget(base, stateNow, promptTurn2, edges), base*5/2; got != want {
		t.Fatalf("Turn 2 opening budget = %s, want 2.5x base (%s)", got, want)
	}

	stateNow.Turn = 4
	fiveEdges := append(append([]legalEdge(nil), edges...), legalEdge{rawPrior: 0})
	if got := effectiveThinkBudget(base, stateNow, prompt, fiveEdges); got != base {
		t.Fatalf("five-branch late-turn budget = %s, want normal budget %s", got, base)
	}
	if got, want := effectiveThinkBudget(base, stateNow, prompt, edges[:3]), base*35/100; got != want {
		t.Fatalf("low-branching budget = %s, want 0.35x base (%s)", got, want)
	}
	if got, want := effectiveThinkBudget(100*time.Millisecond, stateNow, prompt, edges[:3]), 40*time.Millisecond; got != want {
		t.Fatalf("fast budget floor = %s, want %s", got, want)
	}
}

func TestProgressiveHistoryWarmStartAndPlanInvalidation(t *testing.T) {
	engine := NewEngine(nil, nil, Config{})
	engine.ensureTurnMemory(1)
	engine.recordProgressiveHistoryForTurn(1, []string{"a", "a"}, 30)
	engine.recordProgressiveHistoryForTurn(1, []string{"b"}, -30)
	if engine.histStats["a"].visits != 2 || engine.histStats["b"].visits != 1 || engine.historyMean("a") <= engine.historyMean("b") {
		t.Fatalf("unexpected progressive history: %+v", engine.histStats)
	}

	root := &mctsNode{
		player: 0,
		children: map[string]*mctsNode{
			"a": {key: "a", player: 0, visits: 10, availVisits: 10},
			"b": {key: "b", player: 0, visits: 10, availVisits: 10},
		},
	}
	treeMu := &sync.Mutex{}
	edges := []legalEdge{{key: "a", prob: 0.5}, {key: "b", prob: 0.5}}
	_, chosen, _, ok := selectOrExpandChild(treeMu, root, 0, edges, 0, 0,
		childSelectionContext{promptType: protocol.MsgSelectIdleCmd, stateHash: 1, historyMean: engine.historyMean})
	if !ok || chosen.key != "a" {
		t.Fatalf("progressive history did not favor action a: chosen=%q ok=%v", chosen.key, ok)
	}

	deep := &mctsNode{key: "next", player: 0, visits: 50, availVisits: 40, sumVal: 100,
		children: map[string]*mctsNode{"deep": {key: "deep", player: 0, visits: 8, availVisits: 8}}}
	chosenNode := &mctsNode{key: "first", visits: 30, children: map[string]*mctsNode{"next": deep}}
	previousRoot := &mctsNode{children: map[string]*mctsNode{"first": chosenNode}}
	engine.rememberChosen(previousRoot, "first", 1)
	warmRoot := &mctsNode{children: make(map[string]*mctsNode)}
	engine.warmStartRoot(warmRoot, []legalEdge{{key: "next", rootResp: []byte{1}}}, engine.previousContinuation(1))
	if warm := warmRoot.children["next"]; warm == nil || warm.visits != 20 || warm.parent != warmRoot || warm.children["deep"].visits != 4 {
		t.Fatalf("subtree was not warm-started with capped decay: %+v", warm)
	}

	stateNow := state.NewBoardState()
	stateNow.Turn = 1
	prompt := &protocol.SelectIdleCmdPrompt{PlayerID: 0, Activatables: []protocol.ActivatableCard{{Code: 2001}}}
	response := protocol.EncodeCmdResponse(5, 0)
	key := canonicalActionKey(prompt, response)
	stepNode := &mctsNode{key: key, parent: root}
	planned := pvStep{actionKey: key, expectedStateHash: stateNow.StateHash(), node: stepNode}
	engine.setActivePlan([]pvStep{planned}, 1, stateNow.OpponentInterruptionCount)
	if edge, _, valid := engine.plannedAction(stateNow, prompt, []legalEdge{{key: key, rootResp: response, rawPrior: 1}}); !valid || string(edge.rootResp) != string(response) {
		t.Fatalf("expected legal plan step to execute, got valid=%v edge=%+v", valid, edge)
	}

	engine.setActivePlan([]pvStep{planned}, 1, stateNow.OpponentInterruptionCount)
	stateNow.OpponentInterruptionCount++
	if _, _, valid := engine.plannedAction(stateNow, prompt, []legalEdge{{key: key, rootResp: response, rawPrior: 1}}); valid || len(engine.activePlan) != 0 {
		t.Fatalf("opponent interruption should invalidate plan immediately")
	}

	engine.setActivePlan([]pvStep{planned}, 1, stateNow.OpponentInterruptionCount)
	engine.ensureTurnMemory(2)
	if len(engine.activePlan) != 0 || engine.prevRoot != nil || len(engine.histStats) != 0 {
		t.Fatalf("turn change should clear plan, subtree, and history")
	}
	engine.setActivePlan([]pvStep{planned}, 2, 0)
	engine.rememberChosen(previousRoot, "first", 2)
	engine.ResetSearchMemory()
	if len(engine.activePlan) != 0 || engine.prevRoot != nil || len(engine.histStats) != 0 || engine.histTurn != -1 {
		t.Fatalf("ResetSearchMemory did not clear turn memory")
	}

	pvRoot := &mctsNode{player: 0, visits: 8, children: map[string]*mctsNode{}}
	pvSecond := &mctsNode{key: "idle:next", player: 0, visits: 5, promptType: protocol.MsgSelectIdleCmd, expectedStateHash: 22, children: map[string]*mctsNode{}}
	pvFirst := &mctsNode{key: "idle:first", player: 0, visits: 8, promptType: protocol.MsgSelectIdleCmd, expectedStateHash: 11, children: map[string]*mctsNode{"idle:next": pvSecond}}
	pvRoot.children["idle:first"] = pvFirst
	pv := extractPrincipalVariation(pvRoot, 0, 6)
	if len(pv) != 2 || pv[0].actionKey != "idle:first" || pv[0].expectedStateHash != 11 || pv[1].actionKey != "idle:next" {
		t.Fatalf("unexpected principal variation: %+v", pv)
	}
}

func TestRolloutPolicyExcludesCatastrophicActions(t *testing.T) {
	lookup := makeSyntheticLookup()
	prompt := &protocol.SelectIdleCmdPrompt{
		PlayerID:     0,
		Activatables: []protocol.ActivatableCard{{Code: 2001}},
		CanShuffle:   true,
	}
	responses := [][]byte{
		protocol.EncodeCmdResponse(8, 0),
		protocol.EncodeCmdResponse(5, 0),
	}
	for seed := int64(0); seed < 100; seed++ {
		got := sampleTopKRolloutResponse(prompt, responses, state.NewBoardState(), lookup, rand.New(rand.NewSource(seed)))
		if binary.LittleEndian.Uint32(got)&0xffff != 5 {
			t.Fatalf("rollout selected catastrophic shuffle action for seed %d: %x", seed, got)
		}
	}
}

func TestSacrificeScoringProtectsBoardAndSoleStarter(t *testing.T) {
	lookup := makeSyntheticLookup()
	st := state.NewBoardState()
	st.LastSelectHint[0] = protocol.HintMsgDiscard
	st.Players[0].Hand = []state.CardInstance{{Code: 1002}, {Code: 2001}, {Code: 1004}}
	st.Players[0].MZone[0] = &state.CardInstance{Code: 4001, Position: protocol.PosFaceUpAttack}
	st.Players[0].MZone[1] = &state.CardInstance{Code: 1003, Type: protocol.TypeMonster | protocol.TypeToken, Position: protocol.PosFaceUpAttack}
	st.Players[0].MZone[2] = &state.CardInstance{Code: 1002, Position: protocol.PosFaceUpAttack}
	st.ActivatedThisTurn[1004] = 1
	pr := &protocol.SelectCardPrompt{
		PlayerID: 0,
		Min:      1,
		Max:      1,
		Cards: []protocol.SelectCardItem{
			{Code: 1003, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1}},
			{Code: 1002, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 0}},
			{Code: 2001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 1}},
			{Code: 4001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}},
			{Code: 1004, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationHand), Sequence: 2}},
		},
	}
	token := ScorePromptAction(pr, protocol.EncodeCardListResponse([]uint32{0}), st, lookup)
	floater := ScorePromptAction(pr, protocol.EncodeCardListResponse([]uint32{1}), st, lookup)
	starter := ScorePromptAction(pr, protocol.EncodeCardListResponse([]uint32{2}), st, lookup)
	activeBoss := ScorePromptAction(pr, protocol.EncodeCardListResponse([]uint32{3}), st, lookup)
	duplicateHOPT := ScorePromptAction(pr, protocol.EncodeCardListResponse([]uint32{4}), st, lookup)
	if !(token > floater && floater > duplicateHOPT && duplicateHOPT > starter && token > activeBoss && floater > activeBoss) {
		t.Fatalf("sacrifice order should protect active boss and sole starter: token=%.2f floater=%.2f duplicate=%.2f starter=%.2f boss=%.2f", token, floater, duplicateHOPT, starter, activeBoss)
	}

	tribute := &protocol.SelectTributePrompt{PlayerID: 0, Min: 1, Max: 1, Cards: []protocol.TributeCardItem{
		{Code: 4001, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0},
		{Code: 1003, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1},
		{Code: 1002, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 2},
	}}
	tributeBoss := ScorePromptAction(tribute, protocol.EncodeCardListResponse([]uint32{0}), st, lookup)
	tributeToken := ScorePromptAction(tribute, protocol.EncodeCardListResponse([]uint32{1}), st, lookup)
	tributeFloater := ScorePromptAction(tribute, protocol.EncodeCardListResponse([]uint32{2}), st, lookup)
	if !(tributeToken > tributeFloater && tributeFloater > tributeBoss) {
		t.Fatalf("tribute scoring should prefer Token, then floater, over active boss: token=%.2f floater=%.2f boss=%.2f", tributeToken, tributeFloater, tributeBoss)
	}

	st.LastSelectHint[0] = protocol.HintMsgLMaterial
	unselect := &protocol.SelectUnselectCardPrompt{PlayerID: 0, Min: 1, Max: 1, SelectCards: []protocol.SelectCardItem{
		{Code: 4001, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0}},
		{Code: 1003, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1}},
		{Code: 1002, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 2}},
	}}
	unselectBoss := ScorePromptAction(unselect, protocol.EncodeUnselectCardResponse(0), st, lookup)
	unselectToken := ScorePromptAction(unselect, protocol.EncodeUnselectCardResponse(1), st, lookup)
	unselectFloater := ScorePromptAction(unselect, protocol.EncodeUnselectCardResponse(2), st, lookup)
	if !(unselectToken > unselectFloater && unselectFloater > unselectBoss) {
		t.Fatalf("material scoring should prefer Token, then floater, over active boss: token=%.2f floater=%.2f boss=%.2f", unselectToken, unselectFloater, unselectBoss)
	}
}

func TestGoingSecondTimingChokePointsAndSelfHarmGuards(t *testing.T) {
	lookup := makeSyntheticLookup()
	lookup.Cards[5001] = &carddb.CardRecord{ID: 5001, Name: "Draw One", Type: protocol.TypeSpell, Scores: [carddb.NumRoles]float64{carddb.IdxDrawPower: 0.9}}
	lookup.Cards[5002] = &carddb.CardRecord{ID: 5002, Name: "Deck Searcher", Type: protocol.TypeMonster | protocol.TypeEffect,
		RoleMask: carddb.RoleStarter, Scores: [carddb.NumRoles]float64{carddb.IdxStarter: 0.9}}
	lookup.Cards[6001] = &carddb.CardRecord{ID: 6001, Name: "Monster Wipe", Desc: "Destroy all monsters", Type: protocol.TypeSpell,
		RoleMask: carddb.RoleBoardBreaker, Scores: [carddb.NumRoles]float64{carddb.IdxBoardBreaker: 0.95}}

	st := state.NewBoardState()
	st.Players[1].MZone[0] = &state.CardInstance{Code: 4001, Position: protocol.PosFaceUpAttack}
	idle := &protocol.SelectIdleCmdPrompt{
		PlayerID:   0,
		Summonable: []protocol.IdleCard{{Code: 2001}},
		Activatables: []protocol.ActivatableCard{
			{Code: 2002},
			{Code: 1004},
			{Code: 2001},
		},
	}
	scBreaker := ScorePromptAction(idle, protocol.EncodeCmdResponse(5, 0), st, lookup)
	scExtender := ScorePromptAction(idle, protocol.EncodeCmdResponse(5, 1), st, lookup)
	scStarter := ScorePromptAction(idle, protocol.EncodeCmdResponse(5, 2), st, lookup)
	scNormal := ScorePromptAction(idle, protocol.EncodeCmdResponse(0, 0), st, lookup)
	if !(scBreaker > scExtender && scExtender > scStarter && scExtender > scNormal) {
		t.Fatalf("going-second ordering should lead with breaker and bait with extender: breaker=%.2f extender=%.2f starter=%.2f normal=%.2f", scBreaker, scExtender, scStarter, scNormal)
	}

	chain := &protocol.SelectChainPrompt{PlayerID: 0, Chains: []protocol.ChainItem{{Code: 3001}}}
	pass := ScorePromptAction(chain, protocol.EncodeI32Response(-1), st, lookup)
	st.CurrentChain = []state.ChainLink{{Code: 5001, Controller: 1}}
	lowImpact := ScorePromptAction(chain, protocol.EncodeI32Response(0), st, lookup)
	if lowImpact >= pass {
		t.Fatalf("hand trap should be held against draw-one bait: fire=%.2f pass=%.2f", lowImpact, pass)
	}
	st.CurrentChain = []state.ChainLink{{Code: 5002, Controller: 1}}
	holdBeforeNormal := ScorePromptAction(chain, protocol.EncodeI32Response(0), st, lookup)
	st.OppNormalSummoned = true
	chokePoint := ScorePromptAction(chain, protocol.EncodeI32Response(0), st, lookup)
	if chokePoint <= holdBeforeNormal || chokePoint <= pass {
		t.Fatalf("hand trap should favor a post-Normal-Summon search choke point: before=%.2f fire=%.2f pass=%.2f", holdBeforeNormal, chokePoint, pass)
	}
	st.CurrentChain = []state.ChainLink{{Code: 5002, Controller: 0}}
	ownChainNegate := ScorePromptAction(chain, protocol.EncodeI32Response(0), st, lookup)
	ownChainPass := ScorePromptAction(chain, protocol.EncodeI32Response(-1), st, lookup)
	if ownChainNegate >= ownChainPass {
		t.Fatalf("must never negate our own chain link: negate=%.2f pass=%.2f", ownChainNegate, ownChainPass)
	}

	st.CurrentChain = nil
	st.Players[0].MZone[0] = &state.CardInstance{Code: 4001, Position: protocol.PosFaceUpAttack}
	st.Players[1].MZone = [7]*state.CardInstance{}
	wipePrompt := &protocol.SelectIdleCmdPrompt{PlayerID: 0, Activatables: []protocol.ActivatableCard{{Code: 6001}}, CanEP: true}
	wipe := ScorePromptAction(wipePrompt, protocol.EncodeCmdResponse(5, 0), st, lookup)
	endPhase := ScorePromptAction(wipePrompt, protocol.EncodeCmdResponse(7, 0), st, lookup)
	if wipe >= endPhase {
		t.Fatalf("must guard destructive activation with no opponent targets while ahead: wipe=%.2f end=%.2f", wipe, endPhase)
	}
}

func TestBattleSolverFaceUpZeroDefAndDirectUpperBound(t *testing.T) {
	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{
		7001: {ID: 7001, Name: "Small Attacker", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 1000, DEF: 1000},
		7002: {ID: 7002, Name: "Direct Finisher", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 2500, DEF: 2000},
		7003: {ID: 7003, Name: "Zero Def Token", Type: protocol.TypeMonster | protocol.TypeNormal, ATK: 0, DEF: 0},
		7004: {ID: 7004, Name: "Mid Attacker", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 2000, DEF: 1500},
	}}

	// (a) Clearing a face-up 0 DEF monster with a 1000 ATK attacker enables a 2500 direct lethal.
	st := state.NewBoardState()
	st.Players[1].LP = 2500
	st.Players[0].MZone[0] = &state.CardInstance{Code: 7001, Position: protocol.PosFaceUpAttack, Attack: 1000, Public: true}
	st.Players[0].MZone[1] = &state.CardInstance{Code: 7002, Position: protocol.PosFaceUpAttack, Attack: 2500, Public: true}
	st.Players[1].MZone[0] = &state.CardInstance{Code: 7003, Position: protocol.PosFaceUpDefense, Attack: 0, Defense: 0, Public: true}
	bp := &protocol.SelectBattleCmdPrompt{
		PlayerID: 0,
		Attackables: []protocol.AttackableCard{
			{Code: 7001, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0},
			{Code: 7002, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1},
		},
	}
	plan := SolveBattlePhase(st, 0, bp, lookup)
	if !plan.Lethal || plan.Damage < 2500 || len(plan.Attacks) != 2 {
		t.Fatalf("expected lethal by clearing face-up 0 DEF monster with 1000 ATK attacker, got %+v", plan)
	}
	if plan.Attacks[0].AttackerSeq != 0 || plan.Attacks[0].TargetSeq != 0 || !plan.Attacks[0].DestroyedDefender {
		t.Fatalf("expected 1000 ATK attacker to destroy 0 DEF blocker first, got %+v", plan.Attacks[0])
	}
	if plan.Attacks[1].AttackerSeq != 1 || !plan.Attacks[1].Direct {
		t.Fatalf("expected 2500 ATK finisher to attack directly second, got %+v", plan.Attacks[1])
	}

	// (b) Multi-attacker direct lethal when blockers == 0 and DirectAttackable is false on AttackableCard.
	stOpen := state.NewBoardState()
	stOpen.Players[1].LP = 4500
	stOpen.Players[0].MZone[0] = &state.CardInstance{Code: 7004, Position: protocol.PosFaceUpAttack, Attack: 2000, Public: true}
	stOpen.Players[0].MZone[1] = &state.CardInstance{Code: 7002, Position: protocol.PosFaceUpAttack, Attack: 2500, Public: true}
	bpOpen := &protocol.SelectBattleCmdPrompt{
		PlayerID: 0,
		Attackables: []protocol.AttackableCard{
			{Code: 7004, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0, DirectAttackable: false},
			{Code: 7002, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1, DirectAttackable: false},
		},
	}
	planOpen := SolveBattlePhase(stOpen, 0, bpOpen, lookup)
	if !planOpen.Lethal || planOpen.Damage != 4500 || len(planOpen.Attacks) != 2 {
		t.Fatalf("expected multi-attacker direct lethal on open board, got %+v", planOpen)
	}
	// Also verify battleRemainingUpperBound credits direct damage when blockers==0 and not when unmodeledDefenders==true.
	attackers := []battleAttacker{
		{seq: 0, code: 7004, atk: 2000, direct: false},
		{seq: 1, code: 7002, atk: 2500, direct: false},
	}
	emptyOutcomes := [][]battleOutcome{{}, {}}
	if dmg, _ := battleRemainingUpperBound(0, 0, false, attackers, emptyOutcomes); dmg != 4500 {
		t.Fatalf("upper bound on open board = %d, want 4500", dmg)
	}
	if dmg, _ := battleRemainingUpperBound(0, 0, true, attackers, emptyOutcomes); dmg != 0 {
		t.Fatalf("upper bound with unmodeled defenders and no direct attackers = %d, want 0", dmg)
	}
}

func TestLinkEMZPlacementAfterHintSelectMsg(t *testing.T) {
	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{
		7101: {
			ID:         7101,
			Name:       "Arrow Link",
			Type:       protocol.TypeMonster | protocol.TypeLink,
			LinkMarker: linkMarkerBottomLeft | linkMarkerBottom | linkMarkerBottomRight,
		},
		7102: {ID: 7102, Name: "Body", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 1500},
	}}
	st := state.NewBoardState()
	// Record Link card via HintCard, then send HintSelectMsg(500) just before MSG_SELECT_PLACE.
	hintCard := make([]byte, 10)
	hintCard[0] = protocol.HintCard
	hintCard[1] = 0
	binary.LittleEndian.PutUint64(hintCard[2:10], 7101)
	st.ApplyMsg(protocol.RawMsg{Type: protocol.MsgHint, Body: hintCard})

	hintSel := make([]byte, 10)
	hintSel[0] = protocol.HintSelectMsg
	hintSel[1] = 0
	binary.LittleEndian.PutUint64(hintSel[2:10], 500)
	st.ApplyMsg(protocol.RawMsg{Type: protocol.MsgHint, Body: hintSel})

	// Occupy MZone 2 and 3 so left EMZ (seq 5 -> zones 0,1,2) has 2 open arrows while right EMZ (seq 6 -> zones 2,3,4) has only 1.
	st.Players[0].MZone[2] = &state.CardInstance{Code: 7102, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].MZone[3] = &state.CardInstance{Code: 7102, Position: protocol.PosFaceUpAttack, Public: true}

	place := &protocol.SelectPlacePrompt{Type: protocol.MsgSelectPlace, PlayerID: 0, Count: 1}
	leftEMZ := ScorePromptAction(place, protocol.EncodePlaceResponse([]protocol.ZoneSelection{{Player: 0, Location: uint8(protocol.LocationMZone), Sequence: 5}}), st, lookup)
	rightEMZ := ScorePromptAction(place, protocol.EncodePlaceResponse([]protocol.ZoneSelection{{Player: 0, Location: uint8(protocol.LocationMZone), Sequence: 6}}), st, lookup)
	if leftEMZ <= rightEMZ {
		t.Fatalf("Link EMZ scoring should survive HintSelectMsg(500) and prefer more open own arrows: left=%.2f right=%.2f", leftEMZ, rightEMZ)
	}
}

func TestScoreBattleTargetUsesActiveAttackerSeq(t *testing.T) {
	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{
		7201: {ID: 7201, Name: "Small Attacker", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 1200, DEF: 1000},
		7202: {ID: 7202, Name: "Boss Monster", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 3000, DEF: 2500},
		7203: {ID: 7203, Name: "Weak Defender", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 1000, DEF: 1000},
		7204: {ID: 7204, Name: "Strong Defender", Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 2500, DEF: 2000},
	}}
	st := state.NewBoardState()
	st.SelfPlayer = 0
	st.Players[0].MZone[0] = &state.CardInstance{Code: 7201, Position: protocol.PosFaceUpAttack, Attack: 1200, Public: true}
	st.Players[0].MZone[1] = &state.CardInstance{Code: 7202, Position: protocol.PosFaceUpAttack, Attack: 3000, Public: true}
	st.Players[1].MZone[0] = &state.CardInstance{Code: 7203, Position: protocol.PosFaceUpAttack, Attack: 1000, Public: true}
	st.Players[1].MZone[1] = &state.CardInstance{Code: 7204, Position: protocol.PosFaceUpAttack, Attack: 2500, Public: true}

	// Declare attack with the 1200 ATK monster (seq 0) while the 3000 ATK boss (seq 1) is also on board.
	bp := &protocol.SelectBattleCmdPrompt{
		PlayerID: 0,
		Attackables: []protocol.AttackableCard{
			{Code: 7201, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 0},
			{Code: 7202, Controller: 0, Location: uint8(protocol.LocationMZone), Sequence: 1},
		},
	}
	st.RecordPromptAction(bp, protocol.EncodeCmdResponse(1, 0))
	st.LastSelectHint[0] = protocol.HintMsgAttackTarget

	targetPrompt := &protocol.SelectCardPrompt{
		PlayerID: 0,
		Min:      1,
		Max:      1,
		Cards: []protocol.SelectCardItem{
			{Code: 7203, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 0, Position: protocol.PosFaceUpAttack}},
			{Code: 7204, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationMZone), Sequence: 1, Position: protocol.PosFaceUpAttack}},
		},
	}
	scWeak := ScorePromptAction(targetPrompt, protocol.EncodeCardListResponse([]uint32{0}), st, lookup)
	scStrong := ScorePromptAction(targetPrompt, protocol.EncodeCardListResponse([]uint32{1}), st, lookup)
	if scWeak <= scStrong {
		t.Fatalf("with 1200 ATK active attacker, expected 1000 ATK target > 2500 ATK target: weak=%.2f strong=%.2f", scWeak, scStrong)
	}
}

package search

import (
	"path/filepath"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func makeChokeChainPrompt(code uint32, loc uint8) *protocol.SelectChainPrompt {
	return &protocol.SelectChainPrompt{
		PlayerID: 0,
		Forced:   false,
		Chains: []protocol.ChainItem{
			{
				Code: code,
				Loc:  protocol.LocInfo{Controller: 0, Location: loc, Sequence: 0},
			},
		},
	}
}

func TestLoadBundledChokePointsJSON(t *testing.T) {
	path := filepath.Join("..", "..", "data", "chokepoints.json")
	cp, err := LoadChokePoints(path)
	if err != nil {
		t.Fatalf("LoadChokePoints(%q) failed: %v", path, err)
	}
	if len(cp.Cards) < 40 {
		t.Fatalf("expected >= 40 curated choke points, got %d", len(cp.Cards))
	}
	if cp.Nibiru == nil || cp.Nibiru.Code != codeNibiru {
		t.Fatalf("expected Nibiru timing rule for %d, got %+v", codeNibiru, cp.Nibiru)
	}
	bf := cp.Get(44362883, nil)
	if bf == nil || !bf.MustInterrupt {
		t.Fatalf("expected Branded Fusion (44362883) marked must_interrupt, got %+v", bf)
	}
	desires := cp.Get(35261759, nil)
	if desires == nil || !desires.HoldBait {
		t.Fatalf("expected Pot of Desires (35261759) marked hold_bait, got %+v", desires)
	}
}

func TestChokePointsHoldBaitAndFireOnMustInterrupt(t *testing.T) {
	// Strategy scenarios derived from creator guidance:
	// - Dkayed, “Optimal Salamangreat Combo Guide!” (2022-10-26): preserve resources through bait.
	//   https://www.youtube.com/watch?v=aV2-W6i9pRQ
	// - Kugane Gaming, “Mastering Handtraps” (2023-04-23): save Ash for Branded Fusion when Aluber is bait.
	//   https://www.youtube.com/watch?v=ry9tV8wRJKo
	// These are tactical hypotheses; the test checks EDOPBot's current scorer on explicit chains.
	cp, err := LoadChokePoints(filepath.Join("..", "..", "data", "chokepoints.json"))
	if err != nil {
		t.Fatalf("LoadChokePoints: %v", err)
	}

	const (
		ashCanon  uint32 = 14558127
		ashAltArt uint32 = 14558128
		imperm    uint32 = 10045474
		desires   uint32 = 35261759
		aluber    uint32 = 62962630
		brandedF  uint32 = 44362883
	)

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			ashCanon: {
				ID: ashCanon, Name: "Ash Blossom & Joyous Spring",
				Type:     protocol.TypeMonster | protocol.TypeEffect,
				RoleMask: carddb.RoleHandTrap | carddb.RoleNegate,
				Scores:   [carddb.NumRoles]float64{carddb.IdxHandTrap: 1.0, carddb.IdxNegate: 0.9},
			},
			ashAltArt: {
				ID: ashAltArt, Alias: ashCanon, Name: "Ash Blossom & Joyous Spring",
				Type:     protocol.TypeMonster | protocol.TypeEffect,
				RoleMask: carddb.RoleHandTrap | carddb.RoleNegate,
				Scores:   [carddb.NumRoles]float64{carddb.IdxHandTrap: 1.0, carddb.IdxNegate: 0.9},
			},
			imperm: {
				ID: imperm, Name: "Infinite Impermanence",
				Type:     protocol.TypeTrap,
				RoleMask: carddb.RoleHandTrap | carddb.RoleNegate,
				Scores:   [carddb.NumRoles]float64{carddb.IdxHandTrap: 1.0, carddb.IdxNegate: 0.9},
			},
			desires: {
				ID: desires, Name: "Pot of Desires",
				Type:     protocol.TypeSpell,
				RoleMask: carddb.RoleDrawPower,
				Scores:   [carddb.NumRoles]float64{carddb.IdxDrawPower: 0.9},
			},
			aluber: {
				ID: aluber, Name: "Aluber the Jester of Despia",
				Type:     protocol.TypeMonster | protocol.TypeEffect,
				RoleMask: carddb.RoleStarter,
				Scores:   [carddb.NumRoles]float64{carddb.IdxStarter: 0.9},
			},
			brandedF: {
				ID: brandedF, Name: "Branded Fusion",
				Type:     protocol.TypeSpell,
				RoleMask: carddb.RoleStarter | carddb.RoleBossPayoff,
				Scores:   [carddb.NumRoles]float64{carddb.IdxStarter: 0.95, carddb.IdxBossPayoff: 0.8},
			},
		},
		ChokePoints: cp,
	}

	chainResp := protocol.EncodeI32Response(0)
	passResp := protocol.EncodeI32Response(-1)
	passScore := ScorePromptAction(makeChokeChainPrompt(ashAltArt, uint8(protocol.LocationHand)), passResp, state.NewBoardState(), lookup)

	// 1. Alt-art Ash Blossom should HOLD on Pot of Desires (bait) — score below Pass.
	stBait := state.NewBoardState()
	stBait.Turn = 1
	stBait.TurnPlayer = 1
	stBait.SelfPlayer = 0
	stBait.Phase = protocol.PhaseMain1
	stBait.CurrentChain = []state.ChainLink{{Code: desires, Controller: 1, Location: uint8(protocol.LocationSZone)}}
	ashOnDesires := ScorePromptAction(makeChokeChainPrompt(ashAltArt, uint8(protocol.LocationHand)), chainResp, stBait, lookup)
	if ashOnDesires >= passScore {
		t.Fatalf("expected alt-art Ash Blossom to HOLD on Pot of Desires (score %.2f >= pass %.2f)", ashOnDesires, passScore)
	}

	// 2. Ash Blossom should HOLD on Aluber (avoid_hand_traps), while Imperm should FIRE on Aluber (best_hand_traps).
	stAluber := state.NewBoardState()
	stAluber.Turn = 1
	stAluber.TurnPlayer = 1
	stAluber.SelfPlayer = 0
	stAluber.Phase = protocol.PhaseMain1
	stAluber.CurrentChain = []state.ChainLink{{Code: aluber, Controller: 1, Location: uint8(protocol.LocationMZone)}}
	ashOnAluber := ScorePromptAction(makeChokeChainPrompt(ashAltArt, uint8(protocol.LocationHand)), chainResp, stAluber, lookup)
	impermOnAluber := ScorePromptAction(makeChokeChainPrompt(imperm, uint8(protocol.LocationHand)), chainResp, stAluber, lookup)
	if ashOnAluber >= passScore {
		t.Fatalf("expected Ash Blossom to HOLD on Aluber for Branded Fusion (score %.2f >= pass %.2f)", ashOnAluber, passScore)
	}
	if impermOnAluber <= passScore {
		t.Fatalf("expected Impermanence to FIRE on Aluber (score %.2f <= pass %.2f)", impermOnAluber, passScore)
	}

	// 3. Alt-art Ash Blossom should strongly FIRE on Branded Fusion (must_interrupt + best_hand_traps).
	stBF := state.NewBoardState()
	stBF.Turn = 1
	stBF.TurnPlayer = 1
	stBF.SelfPlayer = 0
	stBF.Phase = protocol.PhaseMain1
	stBF.CurrentChain = []state.ChainLink{{Code: brandedF, Controller: 1, Location: uint8(protocol.LocationSZone)}}
	ashOnBF := ScorePromptAction(makeChokeChainPrompt(ashAltArt, uint8(protocol.LocationHand)), chainResp, stBF, lookup)
	if ashOnBF <= passScore+8.0 {
		t.Fatalf("expected Ash Blossom to strongly FIRE on Branded Fusion (score %.2f, pass %.2f)", ashOnBF, passScore)
	}
}

func TestVideoStrategyCase_VisibleLethalChangesHandTrapTiming(t *testing.T) {
	// Hex Lex's July 2026 guide emphasizes timing an interruption from the visible board and
	// available responses: https://www.youtube.com/watch?v=YZSlche-xl0
	// Aluber is normally a hold target for Ash when Branded Fusion remains available. If the
	// visible board already presents lethal damage, the same chain becomes urgent.
	const (
		ash      uint32 = 14558127
		aluber   uint32 = 62962630
		attacker uint32 = 990001
	)
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			ash: {
				ID: ash, Name: "Ash Blossom & Joyous Spring",
				Type:     protocol.TypeMonster | protocol.TypeEffect,
				RoleMask: carddb.RoleHandTrap | carddb.RoleNegate,
				Scores:   [carddb.NumRoles]float64{carddb.IdxHandTrap: 1, carddb.IdxNegate: 0.9},
			},
			aluber: {
				ID: aluber, Name: "Aluber the Jester of Despia",
				Type:     protocol.TypeMonster | protocol.TypeEffect,
				RoleMask: carddb.RoleStarter,
				Scores:   [carddb.NumRoles]float64{carddb.IdxStarter: 0.9},
			},
		},
		ChokePoints: &ChokePointTable{Cards: map[uint32]*ChokePointRule{
			aluber: {AvoidHandTraps: []uint32{ash}},
		}},
	}
	st := state.NewBoardState()
	st.SelfPlayer = 0
	st.Turn = 1
	st.TurnPlayer = 1
	st.Phase = protocol.PhaseMain1
	st.Players[0].LP = 2000
	st.Players[1].MZone[0] = &state.CardInstance{
		Code: attacker, Attack: 2500, Position: protocol.PosFaceUpAttack,
	}
	st.CurrentChain = []state.ChainLink{{Code: aluber, Controller: 1, Location: uint8(protocol.LocationMZone)}}

	prompt := makeChokeChainPrompt(ash, uint8(protocol.LocationHand))
	score := func(choice int32) float64 {
		return ScorePromptAction(prompt, protocol.EncodeI32Response(choice), st, lookup)
	}
	if fire, hold := score(0), score(-1); fire >= hold {
		t.Fatalf("no Battle Phase on turn one: expected to hold Ash on Aluber: fire %.2f, hold %.2f", fire, hold)
	}
	st.Turn = 2
	fire, hold := score(0), score(-1)
	if fire <= hold {
		t.Fatalf("visible lethal board should make Ash activation outrank holding on Aluber: fire %.2f, hold %.2f", fire, hold)
	}
}

func TestNibiruTimingDiscipline(t *testing.T) {
	cp, err := LoadChokePoints(filepath.Join("..", "..", "data", "chokepoints.json"))
	if err != nil {
		t.Fatalf("LoadChokePoints: %v", err)
	}

	const (
		nibiruAlt uint32 = 27204313
		weakMon   uint32 = 1001
		bossMon   uint32 = 1002
	)
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			codeNibiru: {
				ID: codeNibiru, Name: "Nibiru, the Primal Being",
				Type:     protocol.TypeMonster | protocol.TypeEffect,
				RoleMask: carddb.RoleHandTrap | carddb.RoleQuickDisruption,
				Scores:   [carddb.NumRoles]float64{carddb.IdxHandTrap: 1.0, carddb.IdxQuickDisruption: 0.9},
			},
			nibiruAlt: {
				ID: nibiruAlt, Alias: codeNibiru, Name: "Nibiru, the Primal Being",
				Type:     protocol.TypeMonster | protocol.TypeEffect,
				RoleMask: carddb.RoleHandTrap | carddb.RoleQuickDisruption,
				Scores:   [carddb.NumRoles]float64{carddb.IdxHandTrap: 1.0, carddb.IdxQuickDisruption: 0.9},
			},
			weakMon: {ID: weakMon, Name: "Weak Link-1", Type: protocol.TypeMonster | protocol.TypeLink, ATK: 1200},
			bossMon: {ID: bossMon, Name: "Own Boss", Type: protocol.TypeMonster | protocol.TypeSynchro, ATK: 3000},
		},
		ChokePoints: cp,
	}

	prompt := makeChokeChainPrompt(nibiruAlt, uint8(protocol.LocationHand))
	chainResp := protocol.EncodeI32Response(0)
	passResp := protocol.EncodeI32Response(-1)
	passScore := ScorePromptAction(prompt, passResp, state.NewBoardState(), lookup)

	// 1. Hold Nibiru in MP1 when opponent only has 1 weak monster.
	stSmall := state.NewBoardState()
	stSmall.Turn = 1
	stSmall.TurnPlayer = 1
	stSmall.SelfPlayer = 0
	stSmall.Phase = protocol.PhaseMain1
	stSmall.Players[1].MZone[0] = &state.CardInstance{Code: weakMon, Attack: 1200, Position: protocol.PosFaceUpAttack}
	if sc := ScorePromptAction(prompt, chainResp, stSmall, lookup); sc >= passScore {
		t.Fatalf("expected Nibiru to HOLD on 1 weak monster in MP1 (score %.2f >= pass %.2f)", sc, passScore)
	}

	// 2. Fire Nibiru when opponent has 3 monsters committed in MP1.
	stBig := stSmall.Clone()
	stBig.Players[1].MZone[1] = &state.CardInstance{Code: weakMon, Attack: 1800, Position: protocol.PosFaceUpAttack}
	stBig.Players[1].MZone[2] = &state.CardInstance{Code: weakMon, Attack: 1600, Position: protocol.PosFaceUpAttack}
	if sc := ScorePromptAction(prompt, chainResp, stBig, lookup); sc <= passScore+5.0 {
		t.Fatalf("expected Nibiru to FIRE on 3 opponent monsters (score %.2f, pass %.2f)", sc, passScore)
	}

	// 3. Hold Nibiru when our own board is significantly stronger and opponent has no boss/lethal.
	stOwnStronger := state.NewBoardState()
	stOwnStronger.Turn = 3
	stOwnStronger.TurnPlayer = 1
	stOwnStronger.SelfPlayer = 0
	stOwnStronger.Phase = protocol.PhaseMain1
	stOwnStronger.Players[0].MZone[0] = &state.CardInstance{Code: bossMon, Attack: 3000, Position: protocol.PosFaceUpAttack}
	stOwnStronger.Players[0].MZone[1] = &state.CardInstance{Code: bossMon, Attack: 3000, Position: protocol.PosFaceUpAttack}
	stOwnStronger.Players[1].MZone[0] = &state.CardInstance{Code: weakMon, Attack: 1200, Position: protocol.PosFaceUpAttack}
	stOwnStronger.Players[1].MZone[1] = &state.CardInstance{Code: weakMon, Attack: 1200, Position: protocol.PosFaceUpAttack}
	if sc := ScorePromptAction(prompt, chainResp, stOwnStronger, lookup); sc >= passScore {
		t.Fatalf("expected Nibiru to HOLD when own board is much stronger (score %.2f >= pass %.2f)", sc, passScore)
	}
}

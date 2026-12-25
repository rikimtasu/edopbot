package search

import (
	"encoding/binary"
	"math"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func encodeInt32Resp(v int32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, uint32(v))
	return b
}

func TestScoreSelectYesNo(t *testing.T) {
	const (
		codeBaronne  = 84815190
		codeDrawCard = 99000101
		codePopCard  = 99000102
		codePayCard  = 99000103
		codeFullSS   = 99000104
		codeOwnBoss  = 99000105
	)

	baronne := &carddb.CardRecord{
		ID:       codeBaronne,
		Name:     "Baronne de Fleur",
		Type:     protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
		ATK:      3000,
		DEF:      2400,
		RoleMask: carddb.RoleOmniNegate | carddb.RoleBossPayoff,
		Desc:     "Once per turn: You can target 1 card on the field; destroy it. Once per turn, during the Standby Phase: You can target 1 Level 9 or lower monster in your GY; return this card to the Extra Deck, and if you do, Special Summon that monster.",
	}
	baronne.Scores[carddb.IdxOmniNegate] = 0.95
	baronne.Strings[1] = "Return this card to the Extra Deck"

	drawCard := &carddb.CardRecord{
		ID:   codeDrawCard,
		Name: "Optional Drawer",
		Type: protocol.TypeSpell,
		Desc: "You can draw 1 card.",
	}
	drawCard.Strings[0] = "Draw 1 card?"

	popCard := &carddb.CardRecord{
		ID:   codePopCard,
		Name: "Optional Popper",
		Type: protocol.TypeMonster | protocol.TypeEffect,
		ATK:  2000,
		Desc: "Once per turn: You can target 1 card on the field; destroy it.",
	}
	popCard.Strings[0] = "Destroy 1 card on the field?"

	payCard := &carddb.CardRecord{
		ID:   codePayCard,
		Name: "Optional Payer",
		Type: protocol.TypeTrap,
		Desc: "You can pay 1500 LP to keep this card.",
	}
	payCard.Strings[0] = "Pay 1500 LP?"

	fullSS := &carddb.CardRecord{
		ID:   codeFullSS,
		Name: "Optional Summoner",
		Type: protocol.TypeSpell,
		Desc: "You can Special Summon 1 monster.",
	}
	fullSS.Strings[0] = "Special Summon 1 monster?"

	ownBoss := &carddb.CardRecord{
		ID:   codeOwnBoss,
		Name: "Friendly Boss",
		Type: protocol.TypeMonster | protocol.TypeEffect,
		ATK:  3000,
	}

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			codeBaronne:  baronne,
			codeDrawCard: drawCard,
			codePopCard:  popCard,
			codePayCard:  payCard,
			codeFullSS:   fullSS,
			codeOwnBoss:  ownBoss,
		},
	}

	yesResp := encodeInt32Resp(1)
	noResp := encodeInt32Resp(0)

	// 1. Empty opponent board optional field destroy -> decline (No > Yes).
	stEmptyOpp := state.NewBoardState()
	stEmptyOpp.Turn = 2
	stEmptyOpp.TurnPlayer = 0
	stEmptyOpp.Players[0].LP = 8000
	stEmptyOpp.Players[1].LP = 8000
	stEmptyOpp.Players[0].MZone[0] = &state.CardInstance{Code: codePopCard, Attack: 2000, Position: protocol.PosFaceUpAttack, Public: true}
	prPop := &protocol.SelectYesNoPrompt{PlayerID: 0, Desc: (uint64(codePopCard) << 4) | 0}
	if ScorePromptAction(prPop, yesResp, stEmptyOpp, lookup) >= ScorePromptAction(prPop, noResp, stEmptyOpp, lookup) {
		t.Fatalf("expected YesNo empty-board destroy to prefer No over Yes")
	}

	// 2. Standby Phase Baronne tag-out while ahead -> decline (No > Yes).
	stStandby := state.NewBoardState()
	stStandby.Turn = 2
	stStandby.Phase = protocol.PhaseStandby
	stStandby.Players[0].MZone[0] = &state.CardInstance{Code: codeBaronne, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
	prBaronne := &protocol.SelectYesNoPrompt{PlayerID: 0, Desc: (uint64(codeBaronne) << 4) | 1}
	if ScorePromptAction(prBaronne, yesResp, stStandby, lookup) >= ScorePromptAction(prBaronne, noResp, stStandby, lookup) {
		t.Fatalf("expected YesNo Standby Baronne tag-out to prefer No over Yes")
	}

	// 3. Beneficial optional draw -> accept (Yes > No).
	prDraw := &protocol.SelectYesNoPrompt{PlayerID: 0, Desc: (uint64(codeDrawCard) << 4) | 0}
	if ScorePromptAction(prDraw, yesResp, stEmptyOpp, lookup) <= ScorePromptAction(prDraw, noResp, stEmptyOpp, lookup) {
		t.Fatalf("expected YesNo draw 1 card to prefer Yes over No")
	}

	// 4. Low LP optional pay without lethal -> decline (No > Yes).
	stLowLP := state.NewBoardState()
	stLowLP.Turn = 4
	stLowLP.Players[0].LP = 1600
	stLowLP.Players[1].LP = 8000
	prPay := &protocol.SelectYesNoPrompt{PlayerID: 0, Desc: (uint64(codePayCard) << 4) | 0}
	if ScorePromptAction(prPay, yesResp, stLowLP, lookup) >= ScorePromptAction(prPay, noResp, stLowLP, lookup) {
		t.Fatalf("expected YesNo pay LP at 1600 LP without lethal to prefer No over Yes")
	}

	// 5. Full monster zone optional Special Summon -> decline (No > Yes).
	stFull := state.NewBoardState()
	for i := 0; i < 5; i++ {
		stFull.Players[0].MZone[i] = &state.CardInstance{Code: codeOwnBoss, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
	}
	prSS := &protocol.SelectYesNoPrompt{PlayerID: 0, Desc: (uint64(codeFullSS) << 4) | 0}
	if ScorePromptAction(prSS, yesResp, stFull, lookup) >= ScorePromptAction(prSS, noResp, stFull, lookup) {
		t.Fatalf("expected YesNo Special Summon with 5 monsters to prefer No over Yes")
	}
}

func TestSelectEffectYNChainLinkAwareness(t *testing.T) {
	const (
		codeNegater   = 99000201
		codeTrapNeg   = 99000202
		codeStarter   = 99000203
		codeTrapImmun = 99000204
	)

	negater := &carddb.CardRecord{
		ID:       codeNegater,
		Name:     "Omni Negater",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		ATK:      2800,
		RoleMask: carddb.RoleOmniNegate,
		Desc:     "When a card or effect is activated (Quick Effect): You can negate the activation, and if you do, destroy it.",
	}
	negater.Scores[carddb.IdxOmniNegate] = 0.95

	trapNeg := &carddb.CardRecord{
		ID:       codeTrapNeg,
		Name:     "Trap Negater",
		Type:     protocol.TypeTrap,
		RoleMask: carddb.RoleNegate,
		Desc:     "Target 1 face-up monster your opponent controls; negate its effects.",
	}
	trapNeg.Scores[carddb.IdxNegate] = 0.85

	starter := &carddb.CardRecord{
		ID:       codeStarter,
		Name:     "Combo Starter",
		Type:     protocol.TypeMonster | protocol.TypeEffect,
		ATK:      1800,
		RoleMask: carddb.RoleStarter,
		Desc:     "If this card is Normal Summoned: Add 1 card from your Deck to your hand.",
	}
	starter.Scores[carddb.IdxStarter] = 0.90

	trapImmun := &carddb.CardRecord{
		ID:   codeTrapImmun,
		Name: "Traptrix Sera",
		Type: protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
		ATK:  800,
		Desc: "This Link Summoned card is unaffected by Trap effects.",
	}

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			codeNegater:   negater,
			codeTrapNeg:   trapNeg,
			codeStarter:   starter,
			codeTrapImmun: trapImmun,
		},
	}

	yesResp := encodeInt32Resp(1)
	noResp := encodeInt32Resp(0)

	// 1. Never negate our own chain link via SelectEffectYN.
	stOwnChain := state.NewBoardState()
	stOwnChain.CurrentChain = []state.ChainLink{
		{Code: codeStarter, Controller: 0, Location: uint8(protocol.LocationMZone)},
	}
	prOwn := &protocol.SelectEffectYNPrompt{
		PlayerID: 0,
		Code:     codeNegater,
		Loc:      protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationMZone)},
	}
	if ScorePromptAction(prOwn, yesResp, stOwnChain, lookup) >= ScorePromptAction(prOwn, noResp, stOwnChain, lookup) {
		t.Fatalf("expected SelectEffectYN to decline negating own chain link")
	}

	// 2. Never double-negate an opponent's chain link when we already have a negate on the chain.
	stDouble := state.NewBoardState()
	stDouble.CurrentChain = []state.ChainLink{
		{Code: codeNegater, Controller: 0, Location: uint8(protocol.LocationMZone)},
		{Code: codeStarter, Controller: 1, Location: uint8(protocol.LocationMZone)},
	}
	if ScorePromptAction(prOwn, yesResp, stDouble, lookup) >= ScorePromptAction(prOwn, noResp, stDouble, lookup) {
		t.Fatalf("expected SelectEffectYN to decline double-negating when own negate is already in chain")
	}

	// 3. Never fire a Trap negate at a Trap-immune monster.
	stTrapImm := state.NewBoardState()
	stTrapImm.CurrentChain = []state.ChainLink{
		{Code: codeTrapImmun, Controller: 1, Location: uint8(protocol.LocationMZone)},
	}
	prTrap := &protocol.SelectEffectYNPrompt{
		PlayerID: 0,
		Code:     codeTrapNeg,
		Loc:      protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationSZone)},
	}
	if ScorePromptAction(prTrap, yesResp, stTrapImm, lookup) >= ScorePromptAction(prTrap, noResp, stTrapImm, lookup) {
		t.Fatalf("expected SelectEffectYN to decline Trap negate against Trap-immune monster")
	}

	// 4. Do negate an unnegated opponent starter.
	stOpp := state.NewBoardState()
	stOpp.CurrentChain = []state.ChainLink{
		{Code: codeStarter, Controller: 1, Location: uint8(protocol.LocationMZone)},
	}
	if ScorePromptAction(prOwn, yesResp, stOpp, lookup) <= ScorePromptAction(prOwn, noResp, stOpp, lookup) {
		t.Fatalf("expected SelectEffectYN to accept negating unnegated opponent starter")
	}
}

func TestHasClearBoardLethalEdgeCases(t *testing.T) {
	const (
		codeNoDmgBeater = 99000301
		codeDefAttacker = 99000302
		codeDirectAtk   = 99000303
		codeIndestWall  = 99000304
	)

	noDmg := &carddb.CardRecord{
		ID:   codeNoDmgBeater,
		Name: "Zero Damage Giant",
		Type: protocol.TypeMonster | protocol.TypeEffect,
		ATK:  4000,
		Desc: "Your opponent takes no battle damage from attacks involving this card.",
	}
	defAtk := &carddb.CardRecord{
		ID:   codeDefAttacker,
		Name: "Superheavy Tank",
		Type: protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
		ATK:  1000,
		DEF:  3500,
		Desc: "This card can attack while in face-up Defense Position. If it does, apply its DEF for damage calculation.",
	}
	directAtk := &carddb.CardRecord{
		ID:   codeDirectAtk,
		Name: "Direct Striker",
		Type: protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect,
		ATK:  1500,
		Desc: "This card can attack directly.",
	}
	indestWall := &carddb.CardRecord{
		ID:   codeIndestWall,
		Name: "Indestructible Wall",
		Type: protocol.TypeMonster | protocol.TypeEffect,
		ATK:  300,
		DEF:  3000,
		Desc: "Cannot be destroyed by battle.",
	}

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			codeNoDmgBeater: noDmg,
			codeDefAttacker: defAtk,
			codeDirectAtk:   directAtk,
			codeIndestWall:  indestWall,
		},
	}

	// 1. ProtOpponentNoBattleDamage must NOT be counted as lethal.
	stNoDmg := state.NewBoardState()
	stNoDmg.Players[0].LP = 8000
	stNoDmg.Players[1].LP = 3000
	stNoDmg.Players[0].MZone[0] = &state.CardInstance{Code: codeNoDmgBeater, Attack: 4000, Position: protocol.PosFaceUpAttack, Public: true}
	if hasClearBoardLethal(stNoDmg, 0, lookup) {
		t.Fatalf("expected hasClearBoardLethal=false when sole attacker has ProtOpponentNoBattleDamage")
	}

	// 2. Face-up Defense monster that can attack in Defense (applying DEF=3500) must detect lethal vs 3000 LP.
	stDef := state.NewBoardState()
	stDef.Players[0].LP = 8000
	stDef.Players[1].LP = 3000
	stDef.Players[0].MZone[0] = &state.CardInstance{Code: codeDefAttacker, Attack: 1000, Defense: 3500, Position: protocol.PosFaceUpDefense, Public: true}
	if !hasClearBoardLethal(stDef, 0, lookup) {
		t.Fatalf("expected hasClearBoardLethal=true for face-up Defense attacker with DEF 3500 vs 3000 LP")
	}

	// 3. Direct attacker must detect lethal even when opponent has an indestructible DEF wall.
	stDirect := state.NewBoardState()
	stDirect.Players[0].LP = 8000
	stDirect.Players[1].LP = 1500
	stDirect.Players[0].MZone[0] = &state.CardInstance{Code: codeDirectAtk, Attack: 1500, Position: protocol.PosFaceUpAttack, Public: true}
	stDirect.Players[1].MZone[0] = &state.CardInstance{Code: codeIndestWall, Attack: 300, Defense: 3000, Position: protocol.PosFaceUpDefense, Public: true}
	if !hasClearBoardLethal(stDirect, 0, lookup) {
		t.Fatalf("expected hasClearBoardLethal=true for direct attacker bypassing indestructible wall")
	}
}

func TestBurnBackrowRitualChainThreats(t *testing.T) {
	const (
		codeOmniNeg  = 99000401
		codeRitualSp = 99000402
		codeTrapMon  = 99000403
		codeBurnTrap = 99000404
		codeDrawBait = 99000405
	)

	omniNeg := &carddb.CardRecord{
		ID:       codeOmniNeg,
		Name:     "Solemn Judgment",
		Type:     protocol.TypeTrap | protocol.TypeCounter,
		RoleMask: carddb.RoleOmniNegate,
		Desc:     "When a Spell/Trap Card is activated: Negate the activation, and if you do, destroy that card.",
	}
	omniNeg.Scores[carddb.IdxOmniNegate] = 0.90

	ritualSp := &carddb.CardRecord{
		ID:   codeRitualSp,
		Name: "Chaos Form",
		Type: protocol.TypeSpell | protocol.TypeRitual,
		Desc: "This card can be used to Ritual Summon any Chaos Ritual Monster.",
	}

	trapMon := &carddb.CardRecord{
		ID:   codeTrapMon,
		Name: "Apophis the Swamp Deity",
		Type: protocol.TypeTrap | protocol.TypeContinuous,
		Desc: "During the Main Phase: Special Summon this card as a Normal Monster.",
	}

	burnTrap := &carddb.CardRecord{
		ID:   codeBurnTrap,
		Name: "Secret Barrel",
		Type: protocol.TypeTrap,
		Desc: "Inflict 200 damage to your opponent for each card in their hand and for each card they control.",
	}

	drawBait := &carddb.CardRecord{
		ID:       codeDrawBait,
		Name:     "Upstart Goblin",
		Type:     protocol.TypeSpell,
		RoleMask: carddb.RoleDrawPower,
		Desc:     "Draw 1 card, then your opponent gains 1000 LP.",
	}
	drawBait.Scores[carddb.IdxDrawPower] = 0.70

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			codeOmniNeg:  omniNeg,
			codeRitualSp: ritualSp,
			codeTrapMon:  trapMon,
			codeBurnTrap: burnTrap,
			codeDrawBait: drawBait,
		},
	}

	passResp := encodeInt32Resp(-1)
	chain0Resp := encodeInt32Resp(0)

	prChain := &protocol.SelectChainPrompt{
		PlayerID: 0,
		Chains: []protocol.ChainItem{
			{Code: codeOmniNeg, Loc: protocol.LocInfo{Controller: 0, Location: uint8(protocol.LocationSZone)}},
		},
	}

	// 1. Ritual Spell should be negated (> Pass).
	stRitual := state.NewBoardState()
	stRitual.Turn = 2
	stRitual.Players[0].LP = 8000
	stRitual.CurrentChain = []state.ChainLink{{Code: codeRitualSp, Controller: 1, Location: uint8(protocol.LocationSZone)}}
	if ScorePromptAction(prChain, chain0Resp, stRitual, lookup) <= ScorePromptAction(prChain, passResp, stRitual, lookup) {
		t.Fatalf("expected limited negate to negate opponent Ritual Spell")
	}

	// 2. Trap Monster (Apophis) should be negated (> Pass).
	stApophis := state.NewBoardState()
	stApophis.Turn = 2
	stApophis.Players[0].LP = 8000
	stApophis.CurrentChain = []state.ChainLink{{Code: codeTrapMon, Controller: 1, Location: uint8(protocol.LocationSZone)}}
	if ScorePromptAction(prChain, chain0Resp, stApophis, lookup) <= ScorePromptAction(prChain, passResp, stApophis, lookup) {
		t.Fatalf("expected limited negate to negate opponent Trap Monster")
	}

	// 3. Burn Trap at low LP (2400 LP) should be urgently negated (> Pass).
	stBurn := state.NewBoardState()
	stBurn.Turn = 3
	stBurn.Players[0].LP = 2400
	stBurn.CurrentChain = []state.ChainLink{{Code: codeBurnTrap, Controller: 1, Location: uint8(protocol.LocationSZone)}}
	if ScorePromptAction(prChain, chain0Resp, stBurn, lookup) <= ScorePromptAction(prChain, passResp, stBurn, lookup) {
		t.Fatalf("expected limited negate to negate lethal-range Burn Trap at 2400 LP")
	}

	// 4. Pure draw bait (Upstart Goblin) should still be held (Pass > Negate).
	stBait := state.NewBoardState()
	stBait.Turn = 1
	stBait.Players[0].LP = 8000
	stBait.CurrentChain = []state.ChainLink{{Code: codeDrawBait, Controller: 1, Location: uint8(protocol.LocationSZone)}}
	if ScorePromptAction(prChain, chain0Resp, stBait, lookup) >= ScorePromptAction(prChain, passResp, stBait, lookup) {
		t.Fatalf("expected limited negate to hold against pure draw bait")
	}
}

func TestNormalizedMeanQResistsTerminalOutlier(t *testing.T) {
	// Child A: 1 lucky terminal win (+10000) and 9 terrible rollouts (-20 each).
	// Unnormalized mean is +982.0, which used to hijack LCB!
	// Per-rollout normalized mean is (1.0 + 9*normalizeQ(-20)) / 10 ≈ -0.51.
	childA := &mctsNode{key: "lucky_outlier", visits: 10}
	childA.sumVal = 10000.0 + 9*(-20.0)
	childA.sumNormVal = normalizeQ(10000.0) + 9*normalizeQ(-20.0)
	childA.normVisits = 10

	// Child B: 50 consistent strong rollouts (+25 each).
	childB := &mctsNode{key: "solid_line", visits: 50}
	childB.sumVal = 50 * 25.0
	childB.sumNormVal = 50 * normalizeQ(25.0)
	childB.normVisits = 50

	lcbA := childA.meanNormQ() - 0.35/math.Sqrt(float64(childA.visits))
	lcbB := childB.meanNormQ() - 0.35/math.Sqrt(float64(childB.visits))
	if lcbB <= lcbA {
		t.Fatalf("expected solid line LCB (%.4f) > lucky outlier LCB (%.4f)", lcbB, lcbA)
	}

	// Verify cloneWarmNode preserves normalized mean.
	cloned := cloneWarmNode(childB, nil)
	if cloned.normVisits != cloned.visits || math.Abs(cloned.meanNormQ()-childB.meanNormQ()) > 1e-6 {
		t.Fatalf("cloneWarmNode did not preserve normalized Q: got %.4f want %.4f", cloned.meanNormQ(), childB.meanNormQ())
	}
}

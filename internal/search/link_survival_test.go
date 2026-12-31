package search

import (
	"encoding/binary"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestPendingLethalAndSurvival(t *testing.T) {
	s := state.NewBoardState()
	s.Turn, s.TurnPlayer, s.Phase = 2, 1, protocol.PhaseBattleStep
	s.Players[0].LP = 1500
	s.Players[1].MZone[2] = &state.CardInstance{Code: 11, Position: protocol.PosFaceUpAttack, Attack: 2000}
	s.Players[1].MZone[3] = &state.CardInstance{Code: 12, Position: protocol.PosFaceUpDefense, Attack: 5000}
	l := &CardLookup{Cards: map[uint32]*carddb.CardRecord{
		21: {ID: 21, Type: protocol.TypeTrap, Desc: "You take no battle damage this turn."},
	}}
	s.Players[0].MZone[0] = &state.CardInstance{Code: 13, Position: protocol.PosFaceUpDefense, Defense: 2200}
	if incomingLethal(s, 0, l) {
		t.Fatal("blocked attack or defense monster counted as lethal")
	}
	s.Players[0].MZone[0] = nil
	if !incomingLethal(s, 0, l) {
		t.Fatal("missed open board lethal")
	}
	msg := protocol.RawMsg{Type: protocol.MsgAttack, Body: make([]byte, 20)}
	msg.Body[0], msg.Body[1], msg.Body[2] = 1, uint8(protocol.LocationMZone), 2
	s.ApplyMsg(msg)
	if !incomingLethal(s.Clone(), 0, l) {
		t.Fatal("declaration marked attacker spent before the response window")
	}
	pr := &protocol.SelectChainPrompt{Chains: []protocol.ChainItem{{Code: 21, Loc: protocol.LocInfo{Location: uint8(protocol.LocationSZone)}}}}
	if v := ScorePromptAction(pr, protocol.EncodeI32Response(0), s, l); v < 20 {
		t.Fatalf("survival score %g", v)
	}
	s.ApplyMsg(protocol.RawMsg{Type: protocol.MsgAttackDisabled})
	if incomingLethal(s, 0, l) {
		t.Fatal("counted a stopped attack")
	}
	s.Players[0].MZone[0] = &state.CardInstance{Code: 13, Position: protocol.PosFaceUpAttack, Attack: 1000}
	msg.Body[11] = uint8(protocol.LocationMZone)
	s.ApplyMsg(msg)
	if incomingLethal(s, 0, l) {
		t.Fatal("targeted attack treated as direct")
	}
	s.Players[0].LP = 1000
	if !incomingLethal(s, 0, l) {
		t.Fatal("missed exact damage over target")
	}
	s.ApplyMsg(protocol.RawMsg{Type: protocol.MsgDamageStepEnd})
	if incomingLethal(s, 0, l) {
		t.Fatal("spent attacker counted twice")
	}
}

func TestLinkUsesMaterialsBeforeCountingDamage(t *testing.T) {
	s := state.NewBoardState()
	s.Turn, s.Phase = 2, protocol.PhaseMain1
	s.Players[1].LP = 5500
	for i := 0; i < 2; i++ {
		s.Players[0].MZone[i] = &state.CardInstance{Code: uint32(i + 1), Position: protocol.PosFaceUpAttack, Attack: 2000}
	}
	link := &carddb.CardRecord{ID: 3, Type: protocol.TypeMonster | protocol.TypeLink, Level: 2, ATK: 3000}
	l := &CardLookup{Cards: map[uint32]*carddb.CardRecord{3: link}}
	pr := &protocol.SelectIdleCmdPrompt{CanBP: true, CanEP: true, SpSummonable: []protocol.IdleCard{{Code: 3, Location: uint8(protocol.LocationExtra)}}}
	if p := projectLink(s, 0, link, l); p.lethal || !p.delay {
		t.Fatalf("false lethal %+v", p)
	}
	if ScorePromptAction(pr, protocol.EncodeCmdResponse(1, 0), s, l) >= ScorePromptAction(pr, protocol.EncodeCmdResponse(6, 0), s, l) {
		t.Fatal("preferred losing 1000 damage")
	}
	resps, err := LegalResponsesForSearch(pr, s, l)
	if err != nil || len(resps) != 1 || binary.LittleEndian.Uint16(resps[0]) != 6 {
		t.Fatalf("expected BP: %v %v", resps, err)
	}
	s.Players[0].MZone[1].Attack = 100
	s.Players[1].LP = 3000
	if p := projectLink(s, 0, link, l); !p.lethal || p.delay {
		t.Fatalf("missed lethal %+v", p)
	}
	s.Players[0].MZone[1].Link = 2
	link.Level = 3
	if p := projectLink(s, 0, link, l); !p.lethal {
		t.Fatal("did not count Link-2 as two")
	}
	s.Phase = protocol.PhaseMain2
	pr.CanBP = false
	if resps, err := LegalResponsesForSearch(pr, s, l); err != nil || len(resps) != 2 {
		t.Fatalf("MP2 consolidation filtered: %v %v", resps, err)
	}
}

func TestMalissLinkContinuation(t *testing.T) {
	s := state.NewBoardState()
	s.Turn, s.Phase = 1, protocol.PhaseMain1
	l := &CardLookup{Cards: map[uint32]*carddb.CardRecord{
		whiteBinder:   {ID: whiteBinder, Type: protocol.TypeMonster | protocol.TypeLink, ATK: 2300, Level: 3},
		heartsCrypter: {ID: heartsCrypter, Type: protocol.TypeMonster | protocol.TypeLink, ATK: 2500, Level: 3},
		1:             {ID: 1, Type: protocol.TypeMonster, Name: "Maliss Pawn", Desc: "If this card is banished: You can pay 300 LP; Special Summon it."},
	}}
	for i := 0; i < 3; i++ {
		s.Players[0].MZone[i] = &state.CardInstance{Code: uint32(i + 1), Position: protocol.PosFaceUpAttack}
	}
	pr := &protocol.SelectIdleCmdPrompt{SpSummonable: []protocol.IdleCard{{Code: whiteBinder, Location: uint8(protocol.LocationExtra)}, {Code: heartsCrypter, Location: uint8(protocol.LocationExtra)}}}
	score := func(i uint16) float64 { return ScorePromptAction(pr, protocol.EncodeCmdResponse(1, i), s, l) }
	if score(0) <= score(1) {
		t.Fatal("missed Binder revival line")
	}
	s.Players[0].Removed = []state.CardInstance{{Code: 1, Position: protocol.PosFaceUpAttack}}
	if score(0) >= score(1) {
		t.Fatal("missed live Crypter banish")
	}
	s.CurrentChain = []state.ChainLink{{Code: whiteBinder}}
	item := protocol.SelectCardItem{Code: 1, Loc: protocol.LocInfo{Location: uint8(protocol.LocationGrave)}}
	if scoreSelectItemDelta(item, 0, 1, protocol.HintMsgRemove, s, l) <= 0 {
		t.Fatal("treated a revival as a cost")
	}
	s.Players[0].LP = 300
	if scoreSelectItemDelta(item, 0, 1, protocol.HintMsgRemove, s, l) > 0 {
		t.Fatal("revival would spend last LP")
	}
}

func TestChainRemovalAndCostEconomy(t *testing.T) {
	s := state.NewBoardState()
	s.Turn, s.TurnPlayer, s.Phase = 2, 1, protocol.PhaseMain1
	l := &CardLookup{Cards: map[uint32]*carddb.CardRecord{
		1: {ID: 1, Type: protocol.TypeSpell, Desc: "Draw 1 card."},
		2: {ID: 2, Type: protocol.TypeSpell | protocol.TypeQuickPlay, Desc: "Target 1 Spell/Trap on the field; destroy that target."},
		3: {ID: 3, Type: protocol.TypeMonster, RoleMask: carddb.RoleExtender},
	}}
	s.Players[1].SZone[0] = &state.CardInstance{Code: 1, Position: protocol.PosFaceUpAttack}
	s.CurrentChain = []state.ChainLink{{Code: 1, Controller: 1, Location: uint8(protocol.LocationSZone)}}
	pr := &protocol.SelectChainPrompt{Chains: []protocol.ChainItem{{Code: 2, Loc: protocol.LocInfo{Location: uint8(protocol.LocationSZone)}}}}
	pass := ScorePromptAction(pr, protocol.EncodeI32Response(-1), s, l)
	if sc := ScorePromptAction(pr, protocol.EncodeI32Response(0), s, l); sc >= pass {
		t.Fatalf("treated destruction as negation: %g", sc)
	}
	l.Cards[1].Type |= protocol.TypeContinuous
	if ScorePromptAction(pr, protocol.EncodeI32Response(0), s, l) <= pass {
		t.Fatal("held removal against continuous spell")
	}
	s.Players[0].Hand = []state.CardInstance{{Code: 3}}
	cost := func() float64 {
		return ownSacrificeCost(3, 0, uint8(protocol.LocationHand), 0, protocol.HintMsgDiscard, s, l)
	}
	live := cost()
	s.ActivatedThisTurn[3] = 1
	if live <= cost() {
		t.Fatal("no preference for preserving live extender")
	}
	s.Players[1].MZone[0] = &state.CardInstance{Code: 4, Position: protocol.PosFaceUpAttack, Attack: 2000}
	ir := carddb.EffectIR{LPCost: 500, Flags: carddb.IRDraw}
	cheap := activationRisk(ir, s, 0, l)
	s.Players[0].LP = 2500
	if activationRisk(ir, s, 0, l) < cheap+10 {
		t.Fatal("failed to price newly lethal damage")
	}
}

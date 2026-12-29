package search

import (
	"encoding/binary"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// These cards deliberately have neither English text nor role scores.
func scriptCard(code, kind uint32, lua string) *carddb.CardRecord {
	return &carddb.CardRecord{ID: code, Type: kind, Analysis: carddb.ParseCardScript(lua, code, nil)}
}

const chainNegateLua = `
function s.initial_effect(c)
  local e1=Effect.CreateEffect(c)
  e1:SetType(EFFECT_TYPE_QUICK_O)
  e1:SetCode(EVENT_CHAINING)
  e1:SetRange(LOCATION_MZONE)
  e1:SetCategory(CATEGORY_NEGATE)
  c:RegisterEffect(e1)
end`

func TestCardIRUntranslatedActivations(t *testing.T) {
	const negate, revive, backrow, monster = 91001, 91002, 91003, 91004
	l := &CardLookup{Cards: map[uint32]*carddb.CardRecord{
		negate: scriptCard(negate, protocol.TypeMonster, chainNegateLua),
		revive: scriptCard(revive, protocol.TypeMonster, `
function s.initial_effect(c)
  local e1=Effect.CreateEffect(c)
  e1:SetCode(EVENT_REMOVE)
  e1:SetCategory(CATEGORY_SPECIAL_SUMMON)
  e1:SetType(EFFECT_TYPE_TRIGGER_O)
  e1:SetCost(Cost.PayLP(300))
end`),
		backrow: scriptCard(backrow, protocol.TypeSpell, `
function s.initial_effect(c)
  local e1=Effect.CreateEffect(c)
  e1:SetType(EFFECT_TYPE_ACTIVATE)
  e1:SetCategory(CATEGORY_DESTROY)
  e1:SetTarget(s.tg)
end
function s.tg(e,tp)
  return Duel.IsExistingTarget(Card.IsSpellTrap,tp,LOCATION_ONFIELD,LOCATION_ONFIELD,1,nil)
end`),
		monster: scriptCard(monster, protocol.TypeMonster, `
function s.initial_effect(c)
  local e1=Effect.CreateEffect(c)
  e1:SetType(EFFECT_TYPE_TRIGGER_O)
  e1:SetCategory(CATEGORY_DESTROY)
  e1:SetCode(EVENT_SUMMON_SUCCESS)
  e1:SetTarget(s.tg)
end
function s.tg(e,tp)
  return Duel.IsExistingTarget(Card.IsMonster,tp,LOCATION_MZONE,LOCATION_MZONE,1,nil)
end`),
	}}
	st := state.NewBoardState()
	st.Turn, st.Phase = 1, protocol.PhaseMain1
	accept := func(code, loc uint32) bool {
		p := &protocol.SelectEffectYNPrompt{Code: code, Loc: protocol.LocInfo{Location: uint8(loc)}}
		return ScorePromptAction(p, protocol.EncodeI32Response(1), st, l) > ScorePromptAction(p, protocol.EncodeI32Response(0), st, l)
	}
	st.CurrentChain = []state.ChainLink{{Controller: 0, Code: revive}}
	if accept(negate, protocol.LocationMZone) {
		t.Fatal("would negate our own effect")
	}
	st.CurrentChain = nil
	if !accept(revive, protocol.LocationRemoved) {
		t.Fatal("declined a useful banish trigger")
	}
	st.Players[0].LP = 300
	if accept(revive, protocol.LocationRemoved) {
		t.Fatal("would pay the last 300 LP")
	}
	for _, shift := range []uint{4, 20} {
		p := &protocol.SelectYesNoPrompt{Desc: uint64(revive) << shift}
		if ScorePromptAction(p, protocol.EncodeI32Response(1), st, l) >= ScorePromptAction(p, protocol.EncodeI32Response(0), st, l) {
			t.Fatalf("unsafe payment on %d-bit card string", shift)
		}
	}
	st.Players[0].LP = 8000
	st.Players[1].MZone[0] = &state.CardInstance{Position: protocol.PosFaceUpAttack}
	if accept(backrow, protocol.LocationHand) || !accept(monster, protocol.LocationMZone) {
		t.Fatal("a monster alone should only enable the monster removal")
	}
	st.Players[1].MZone[0] = nil
	st.Players[1].SZone[0] = &state.CardInstance{Position: protocol.PosFaceDown}
	if !accept(backrow, protocol.LocationHand) || accept(monster, protocol.LocationMZone) {
		t.Fatal("a set spell/trap alone should only enable the backrow removal")
	}
	if scoreDeckDumpTarget(l.Get(revive), protocol.HintMsgRemove, st, l) <= scoreDeckDumpTarget(l.Get(monster), protocol.HintMsgRemove, st, l) {
		t.Fatal("deck banish selection ignored the revival trigger")
	}
}

func TestCardIRShadowLimitBelongsToActivatedEffect(t *testing.T) {
	const code = 95000990
	cd := scriptCard(code, protocol.TypeMonster, `
function s.initial_effect(c)
  local e1=Effect.CreateEffect(c)
  e1:SetType(EFFECT_TYPE_TRIGGER_O)
  e1:SetDescription(aux.Stringid(id,0))
  e1:SetCode(EVENT_SUMMON_SUCCESS)
  local e2=e1:Clone()
  e2:SetDescription(aux.Stringid(id,1))
  e2:SetCode(EVENT_REMOVE)
  e2:SetOperation(s.op)
end
function s.op(e,tp)
  local e1=Effect.CreateEffect(e:GetHandler())
  e1:SetCode(EFFECT_CANNOT_SPECIAL_SUMMON)
  e1:SetTargetRange(1,0)
  e1:SetTarget(function(e,c) return c:IsLocation(LOCATION_EXTRA) and not c:IsType(TYPE_FUSION) end)
  Duel.RegisterEffect(e1,tp)
end`)
	l := &CardLookup{Cards: map[uint32]*carddb.CardRecord{code: cd}}
	for _, shift := range []uint{4, 20} {
		st := state.NewBoardState()
		st.ActivatedThisTurn[code] = 1
		key := uint64(code)<<32 | uint64(uint32(code)<<shift)
		st.ActivatedEffectsThisTurn[key] = 1
		if !activeTurnSummonLocks(st, l).isEmpty() {
			t.Fatal("ordinary summon trigger acquired the banish effect's restriction")
		}
		st.ActivatedEffectsThisTurn[key|1] = 1
		lock := activeTurnSummonLocks(st, l)
		if lock.extraAllowedTypes != protocol.TypeFusion || lock.allows(&carddb.CardRecord{Type: protocol.TypeMonster | protocol.TypeLink}) {
			t.Fatalf("missing fusion-only restriction: %+v", lock)
		}
	}
}

func TestCardIRSearchBaitDependsOnRemainingResources(t *testing.T) {
	const searcher, ash = 97001, 14558127
	l := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			ash: {ID: ash, Type: protocol.TypeMonster, RoleMask: carddb.RoleHandTrap | carddb.RoleNegate},
			searcher: scriptCard(searcher, protocol.TypeSpell, `
function s.initial_effect(c)
  local e1=Effect.CreateEffect(c)
  e1:SetType(EFFECT_TYPE_ACTIVATE)
  e1:SetCategory(CATEGORY_SEARCH+CATEGORY_TOHAND)
end`),
		},
		ChokePoints: &ChokePointTable{Cards: map[uint32]*ChokePointRule{searcher: {HoldBait: true}}},
	}
	st := state.NewBoardState()
	st.Turn, st.TurnPlayer, st.Phase = 2, 1, protocol.PhaseMain1
	st.CurrentChain = []state.ChainLink{{Controller: 1, Code: searcher, Location: uint8(protocol.LocationSZone)}}
	pr := &protocol.SelectChainPrompt{Chains: []protocol.ChainItem{{Code: ash, Loc: protocol.LocInfo{Location: uint8(protocol.LocationHand)}}}}
	use := func() bool {
		return ScorePromptAction(pr, protocol.EncodeI32Response(0), st, l) > ScorePromptAction(pr, protocol.EncodeI32Response(-1), st, l)
	}
	if !use() {
		t.Fatal("held a negate against the opponent's last search")
	}
	st.Players[1].Hand = make([]state.CardInstance, 3)
	if use() {
		t.Fatal("ignored the configured bait rule with follow-up cards in hand")
	}
}

func TestBeliefTrackerChoosesNegateOnFifthSummon(t *testing.T) {
	const attacker, negate = 91010, 91011
	const kind = protocol.TypeMonster | protocol.TypeFusion
	l := &CardLookup{Cards: map[uint32]*carddb.CardRecord{
		attacker: {ID: attacker, Type: kind, ATK: 5000},
		negate:   scriptCard(negate, kind, chainNegateLua),
	}}
	l.Cards[negate].ATK = 800
	st := state.NewBoardState()
	st.Turn, st.Phase = 1, protocol.PhaseMain1
	st.Players[1].Hand = make([]state.CardInstance, 5)
	pr := &protocol.SelectIdleCmdPrompt{CanEP: true, SpSummonable: []protocol.IdleCard{
		{Code: attacker, Location: uint8(protocol.LocationExtra)},
		{Code: negate, Location: uint8(protocol.LocationExtra)},
	}}
	choose := func(summons int, cfg Config, prior []uint32) int {
		t.Helper()
		st.SelfSummonsThisTurn = summons
		e := NewEngine(nil, l, cfg)
		e.BeliefTracker().LoadOpponentPriorDeck(prior, l)
		out, err := e.ChooseAction(t.Context(), st, pr, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return int(binary.LittleEndian.Uint32(out.Response))
	}
	if got := choose(4, Config{}, nil); got != 1<<16|1 {
		t.Fatalf("fifth summon should establish a monster negate, got %x", got)
	}
	if choose(3, Config{}, nil) != 1 || choose(4, Config{DisableBeliefTracking: true}, nil) != 1 || choose(4, Config{}, make([]uint32, 40)) != 1 {
		t.Fatal("fifth-summon bonus applied too early, while disabled, or with no Nibiru risk")
	}
	st.Players[1].Hand = nil
	if choose(4, Config{}, nil) != 1 {
		t.Fatal("played around Nibiru with an empty opposing hand")
	}
}

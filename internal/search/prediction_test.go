package search

import (
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestOpeningBaitUsesOnlyOfferedActionsAndPublicEvidence(t *testing.T) {
	const upstart, fusion = 70368879, 44362883
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			upstart: {ID: upstart, Type: protocol.TypeSpell},
			fusion:  {ID: fusion, Type: protocol.TypeSpell},
		},
		ChokePoints: &ChokePointTable{Cards: map[uint32]*ChokePointRule{
			fusion: {MustInterrupt: true, BestHandTraps: []uint32{ashBlossom}},
		}},
	}
	st := state.NewBoardState()
	st.Turn, st.TurnPlayer, st.Phase = 1, 1, protocol.PhaseMain1
	st.Players[1].DeckCount = 35
	pr := &protocol.SelectIdleCmdPrompt{PlayerID: 1, Activatables: []protocol.ActivatableCard{
		{Code: upstart, Controller: 1, Location: uint8(protocol.LocationHand)},
		{Code: fusion, Controller: 1, Location: uint8(protocol.LocationHand)},
	}}
	score := func() float64 { return ScorePromptAction(pr, protocol.EncodeCmdResponse(5, 0), st, lookup) }
	base := score()
	st.Players[0].Hand = []state.CardInstance{{Code: 42}}
	unknown := score()
	st.Players[0].Hand[0].Code = ashBlossom
	if unknown <= base || score() != unknown {
		t.Fatal("private hand identity affected bait scoring or no bonus for a possible interruption")
	}
	st.Players[0].Hand[0].Public = true
	if score() <= unknown {
		t.Fatal("no additional protection for an exposed Ash Blossom")
	}
	st.ActivatedThisTurn[ashBlossom] = 1
	if score() != base {
		t.Fatal("baited an already spent Ash Blossom")
	}
	delete(st.ActivatedThisTurn, ashBlossom)
	st.Turn = 2
	if openingBaitBonus(st, lookup, pr, pr.Activatables[0]) != 0 {
		t.Fatal("bait bonus outside opening turn")
	}
	st.Turn = 1
	pr.Activatables = pr.Activatables[:1]
	if score() != base {
		t.Fatal("baited without an offered payoff")
	}
}

func TestPublicSummonPrediction(t *testing.T) {
	for src, want := range map[string]uint32{
		"LOCATION_DECK": fuwalos, "LOCATION_EXTRA": fuwalos, "LOCATION_HAND": purulia,
		"LOCATION_GRAVE": meowls, "LOCATION_REMOVED": meowls, "LOCATION_HAND+LOCATION_DECK": 0,
	} {
		st := state.NewBoardState()
		st.TurnPlayer, st.Phase = 1, protocol.PhaseMain1
		st.Players[0].DeckCount = 34
		st.CurrentChain = []state.ChainLink{{Code: 123, Controller: 1, Location: uint8(protocol.LocationMZone)}}
		lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{123: scriptCard(123, protocol.TypeMonster, `
function s.initial_effect(c)
  local e1=Effect.CreateEffect(c)
  e1:SetType(EFFECT_TYPE_IGNITION)
  e1:SetRange(LOCATION_MZONE)
  e1:SetCategory(CATEGORY_SPECIAL_SUMMON)
  e1:SetOperation(s.op)
  c:RegisterEffect(e1)
end
function s.op(e,tp)
  local g=Duel.SelectMatchingCard(tp,Card.IsMonster,tp,`+src+`,0,1,1,nil)
  Duel.SpecialSummon(g,0,tp,tp,false,false,POS_FACEUP)
end`)}}
		pr := &protocol.SelectChainPrompt{}
		for _, code := range []uint32{purulia, fuwalos, meowls, maxxC} {
			ch := protocol.ChainItem{Code: code, Loc: protocol.LocInfo{Location: uint8(protocol.LocationHand)}}
			pr.Chains = []protocol.ChainItem{ch}
			if want == 0 {
				if _, ok := predictedChainScore(st, lookup, pr, ch); ok {
					t.Fatal("committed to an ambiguous summon")
				}
				continue
			}
			activate := ScorePromptAction(pr, protocol.EncodeI32Response(0), st, lookup)
			pass := ScorePromptAction(pr, protocol.EncodeI32Response(-1), st, lookup)
			if (activate > pass) != (code == want || code == maxxC) {
				t.Errorf("%s: %d activation %.2f, pass %.2f", src, code, activate, pass)
			}
		}
	}
}

func TestPublicSearchPrediction(t *testing.T) {
	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{}}
	for _, code := range []uint32{111, 222} {
		lookup.Cards[code] = scriptCard(code, protocol.TypeSpell, `
function s.initial_effect(c)
  local e1=Effect.CreateEffect(c)
  e1:SetType(EFFECT_TYPE_ACTIVATE)
  e1:SetCategory(CATEGORY_SEARCH)
  c:RegisterEffect(e1)
end`)
	}
	st := state.NewBoardState()
	st.TurnPlayer, st.Phase = 1, protocol.PhaseMain1
	st.Players[1].Hand = []state.CardInstance{{Code: 111}}
	pr := &protocol.SelectChainPrompt{Chains: []protocol.ChainItem{{Code: droll}}}
	if _, ok := predictedChainScore(st, lookup, pr, pr.Chains[0]); ok {
		t.Fatal("used an unrevealed simulator slot")
	}
	st.OppKnownHand[1] = []uint32{111}
	if score, ok := predictedChainScore(st, lookup, pr, pr.Chains[0]); !ok || score <= 2 {
		t.Fatal("missed a revealed search Spell after a shuffle")
	}
	st.CurrentChain = []state.ChainLink{{Controller: 1, Code: 222, Location: uint8(protocol.LocationMZone)}}
	st.Players[1].MZone[0] = &state.CardInstance{Code: 222, Position: protocol.PosFaceUpAttack}
	lookup.Cards[222].Type = protocol.TypeMonster
	lookup.Cards[222].Analysis.Effects[0].Flags = carddb.IRActivated | carddb.IRSearch
	pr.Chains = []protocol.ChainItem{{Code: veiler}, {Code: ashBlossom}}
	if _, ok := predictedChainScore(st, lookup, pr, pr.Chains[0]); !ok {
		t.Fatal("did not reserve Ash for the next search")
	}
	st.CurrentChain[0].Negated = true
	if _, ok := predictedChainScore(st, lookup, pr, pr.Chains[0]); ok {
		t.Fatal("tried to negate an already negated link")
	}
}

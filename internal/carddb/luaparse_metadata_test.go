package carddb

import "testing"

func TestParseCardScriptEnrichedStaticMetadata(t *testing.T) {
	consts := &LuaConstants{
		Values: map[string]uint64{
			"EFFECT_TYPE_IGNITION":         0x0040,
			"EFFECT_FLAG_CARD_TARGET":      0x0010,
			"CATEGORY_REMOVE":              0x0004,
			"EFFECT_CANNOT_SPECIAL_SUMMON": 63060238,
		},
	}
	src := `
local s,id=GetID()
function s.initial_effect(c)
	local e1=Effect.CreateEffect(c)
	e1:SetType(EFFECT_TYPE_IGNITION)
	e1:SetCategory(CATEGORY_REMOVE)
	e1:SetCountLimit(1,id)
	e1:SetCost(s.rmcost)
	e1:SetTarget(s.rmtg)
	e1:SetOperation(s.rmop)
	c:RegisterEffect(e1)
end
function s.rmcost(e,tp,eg,ep,ev,re,r,rp,chk)
	if chk==0 then return Duel.IsExistingMatchingCard(Card.IsDiscardable,tp,LOCATION_HAND,0,1,nil) end
	Duel.DiscardHand(tp,Card.IsDiscardable,1,1,REASON_COST+REASON_DISCARD)
end
function s.rmtg(e,tp,eg,ep,ev,re,r,rp,chk)
	if chk==0 then return Duel.IsExistingMatchingCard(Card.IsAbleToRemove,tp,0,LOCATION_ONFIELD,1,nil) end
end
function s.rmop(e,tp,eg,ep,ev,re,r,rp)
	Duel.Remove(g,POS_FACEUP,REASON_EFFECT)
	local e2=Effect.CreateEffect(e:GetHandler())
	e2:SetType(EFFECT_TYPE_FIELD)
	e2:SetCode(EFFECT_CANNOT_SPECIAL_SUMMON)
	e2:SetTargetRange(1,0)
	e2:SetTarget(s.splimit)
	Duel.RegisterEffect(e2,tp)
end
function s.splimit(e,c)
	return c:IsLocation(LOCATION_EXTRA)
end
`
	sa := ParseCardScript(src, 12345678, consts)
	if len(sa.Effects) < 2 {
		t.Fatalf("expected at least 2 parsed effects, got %d", len(sa.Effects))
	}
	e1 := sa.Effects[0]
	if e1.TargetsCard {
		t.Fatalf("expected e1 to be non-targeting")
	}
	if !e1.HasCost {
		t.Fatalf("expected e1.HasCost to be true")
	}
	if !e1.IsHOPT {
		t.Fatalf("expected e1.IsHOPT to be true")
	}
	if !e1.NonDestructionRemoval {
		t.Fatalf("expected e1.NonDestructionRemoval to be true")
	}
	foundExtraLock := false
	for _, ef := range sa.Effects {
		if ef.SummonLockType == "extra" {
			foundExtraLock = true
			break
		}
	}
	if !foundExtraLock {
		t.Fatalf("expected SummonLockType == \"extra\" on registered lock effect, got %+v", sa.Effects)
	}
}

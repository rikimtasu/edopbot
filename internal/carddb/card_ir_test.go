package carddb

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"edopbot/internal/protocol"
)

const multiEffectLua = `
function s.initial_effect(c)
  local e1=Effect.CreateEffect(c)
  e1:SetType(EFFECT_TYPE_SINGLE|EFFECT_TYPE_TRIGGER_O)
  e1:SetDescription(aux.Stringid(id,0))
  e1:SetCode(EVENT_SUMMON_SUCCESS)
  e1:SetCategory(CATEGORY_SEARCH|CATEGORY_TOHAND)
  e1:SetCountLimit(1,id)
  e1:SetCost(s.mill)
  c:RegisterEffect(e1)
  local e2=e1:Clone()
  e2:SetDescription(aux.Stringid(id,1))
  e2:SetCode(EVENT_REMOVE)
  e2:SetCategory(CATEGORY_SPECIAL_SUMMON)
  e2:SetCost(Cost.PayLP(300))
  e2:SetOperation(s.revive)
  e2:SetCountLimit(1,{id,1},EFFECT_COUNT_CODE_DUEL)
  c:RegisterEffect(e2)
end
function s.mill(e,tp)
  Duel.DiscardDeck(tp,1,REASON_COST)
end
function s.revive(e,tp)
  Duel.SpecialSummon(e:GetHandler(),0,tp,tp,false,false,POS_FACEUP)
  local e1=Effect.CreateEffect(e:GetHandler())
  e1:SetCode(EFFECT_CANNOT_SPECIAL_SUMMON)
  e1:SetTargetRange(1,0)
  e1:SetTarget(s.filter)
  Duel.RegisterEffect(e1,tp)
end
function s.filter(e,c)
  return c:IsLocation(LOCATION_EXTRA) and not c:IsType(TYPE_LINK)
end`

func TestParseCardScriptEffectIRRoundTrip(t *testing.T) {
	const id = 90345678
	c := CardRecord{ID: id, Analysis: ParseCardScript(multiEffectLua, id, nil)}
	check := func(c *CardRecord) {
		t.Helper()
		if c.Analysis.Flags.Has(IRDeckToGrave) || !c.Analysis.Flags.Has(IRBanishTrigger) {
			t.Fatalf("unexpected card flags (cost counted as effect?): %b", c.Analysis.Flags)
		}
		search := c.EffectFor(id<<4, 0)
		if !search.Flags.Has(IRSearch) || !search.Flags.Has(IRNormalTrigger) || !search.Costs.Has(CostSendDeck) || !search.HasCost || !search.IsHOPT || search.IsOPD || search.LPCost != 0 || search.SummonLimit != nil {
			t.Fatalf("wrong search metadata: %+v", search)
		}
		revive := c.EffectFor(id<<20|1, 0)
		if !revive.Flags.Has(IRSpecialSummon) || revive.LPCost != 300 || !revive.IsOPD || revive.Costs != CostPayLP || revive.SummonLimit == nil || revive.SummonLimit.Types != protocol.TypeLink {
			t.Fatalf("wrong revive metadata: %+v", revive)
		}
		if c.EffectFor(0, uint8(protocol.LocationRemoved)).LPCost != 300 || c.EffectFor(0, 0).LPCost != 0 {
			t.Fatal("ambiguous prompts must not inherit a sibling effect's LP cost")
		}
	}
	check(&c)
	path := filepath.Join(t.TempDir(), "card_index.db")
	if err := WriteIndexDB(path, []CardRecord{c}, nil); err != nil {
		t.Fatal(err)
	}
	idx, err := OpenIndexDB(path)
	if err != nil {
		t.Fatal(err)
	}
	all, err := idx.LoadAllCards()
	if err != nil {
		t.Fatal(err)
	}
	check(all[id])
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
	// Exercise the old, setter-only schema used by existing installations.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("ALTER TABLE card_effects DROP COLUMN effect_ir"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	legacy, err := OpenIndexDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	loaded, err := legacy.GetCard(id)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Analysis.Flags.Has(IRSearch) || !loaded.Analysis.Effects[1].IsOPD || loaded.Analysis.Effects[1].LPCost != 0 {
		t.Fatal("old index must retain available signals without guessing callback details")
	}
}

func TestParseCardScriptEffectIRConditionsAndCosts(t *testing.T) {
	c := ParseCardScript(`
function s.initial_effect(c)
  local e1=Effect.CreateEffect(c)
  e1:SetRange(LOCATION_HAND)
  e1:SetCode(EVENT_CHAINING)
  e1:SetType(EFFECT_TYPE_QUICK_O)
  e1:SetCondition(s.condition)
  e1:SetCost(s.cost)
  e1:SetOperation(s.op)
end
function s.condition(e,tp,eg,ep)
  return ep ~= tp and Duel.IsExistingMatchingCard(nil,tp,LOCATION_DECK,0,1,nil)
end
function s.cost(e,tp)
  Duel.PayLPCost(tp,500)
  Duel.Remove(Duel.GetFieldGroup(tp,LOCATION_GRAVE,0),POS_FACEUP,REASON_COST)
end
function s.op(e,tp,eg,ep,ev)
  Duel.NegateActivation(ev)
end`, 9000, nil)
	f := c.Flags
	if !f.Has(IRHandTrap) || !f.Has(IRChainNegate) || !f.Has(IROpponentOnly) || f.Has(IRDeckEffect|IRGraveAccess) {
		t.Fatalf("wrong response windows: %b", f)
	}
	if ef := c.Effects[0]; ef.LPCost != 500 || !ef.Costs.Has(CostBanishGrave) {
		t.Fatalf("wrong activation costs: %+v", ef.EffectIR)
	}
}

func TestParseCardScriptSelfSetupAndOpponentLock(t *testing.T) {
	sa := ParseCardScript(`
function s.initial_effect(c)
  local e1=Effect.CreateEffect(c)
  e1:SetType(EFFECT_TYPE_IGNITION)
  e1:SetCategory(CATEGORY_DESTROY)
  e1:SetTarget(s.tg)
  e1:SetOperation(s.op)
end
function s.tg(e,tp)
  return Duel.IsExistingTarget(Card.IsMonster,tp,LOCATION_MZONE,0,1,nil)
end
function s.op(e,tp)
  local e1=Effect.CreateEffect(e:GetHandler())
  e1:SetCode(EFFECT_CANNOT_SPECIAL_SUMMON)
  e1:SetTargetRange(0,1)
  e1:SetTarget(function(e,c) return not c:IsType(TYPE_LINK) and c:IsLocation(LOCATION_EXTRA) end)
  Duel.RegisterEffect(e1,tp)
end`, 92001, nil)
	if sa.Flags.Has(IRMonsterOnly) || sa.Effects[0].SummonLimit != nil {
		t.Fatalf("misclassified a deliberate self-target or opponent-only lock: %+v", sa.Effects[0].EffectIR)
	}
}

func TestParseCardScriptDeltaOverlay(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "script")
	delta := filepath.Join(root, "repositories", "delta-bagooska", "script")
	for _, dir := range []string{base, delta} {
		if err := os.MkdirAll(filepath.Join(dir, "official"), 0755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"constant.lua", "official/c1.lua"} {
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(base, "official", "c2.lua"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	idx, err := ScanScripts(delta)
	if err != nil {
		t.Fatal(err)
	}
	if idx.ByCardID[1] != filepath.Join(delta, "official", "c1.lua") || idx.ByCardID[2] != filepath.Join(base, "official", "c2.lua") || idx.ByFileName["constant.lua"] != filepath.Join(delta, "constant.lua") {
		t.Fatalf("wrong overlay precedence: %+v", idx)
	}
	if BaseScriptsDir(filepath.Join(root, "profiles", "ygopro", "script")) != "" {
		t.Fatal("classic profile must stay independent")
	}
}

func TestParseCardScriptClassicCallbackIR(t *testing.T) {
	sa := ParseCardScript(`
function c82001.initial_effect(c)
  local e1=Effect.CreateEffect(c)
  e1:SetDescription(aux.Stringid(82001,2))
  e1:SetType(EFFECT_TYPE_IGNITION)
  e1:SetCost(c82001.cost)
  e1:SetOperation(c82001.op)
  c:RegisterEffect(e1)
end
function c82001.cost(e,tp)
  Duel.PayLPCost(tp,700)
end
function c82001.op(e,tp)
  local e1=Effect.CreateEffect(e:GetHandler())
  e1:SetCode(EFFECT_CANNOT_SPECIAL_SUMMON)
  e1:SetTargetRange(1,0)
  e1:SetTarget(c82001.limit)
  Duel.RegisterEffect(e1,tp)
end
function c82001.limit(e,c)
  return not c:IsType(TYPE_FUSION) and c:IsLocation(LOCATION_EXTRA)
end`, 82001, nil)
	if len(sa.Effects) != 2 {
		t.Fatalf("expected one activation and one registered limit, got %d effects", len(sa.Effects))
	}
	if ir := sa.Effects[0].EffectIR; ir.StringIndex != 3 || ir.LPCost != 700 || ir.SummonLimit == nil || ir.SummonLimit.Types != protocol.TypeFusion {
		t.Fatalf("lost classic callbacks: %+v", ir)
	}
}

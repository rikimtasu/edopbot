package carddb

import (
	"testing"

	"edopbot/internal/protocol"
)

func makeBenchClassifyRecords() []CardRecord {
	return []CardRecord{
		{
			ID:    14558127,
			Name:  "Ash Blossom & Joyous Spring",
			Type:  protocol.TypeMonster | protocol.TypeEffect | protocol.TypeTuner,
			Level: 3,
			ATK:   0,
			DEF:   1800,
			Desc:  "When a card or effect is activated that includes any of these effects (Quick Effect): You can discard this card; negate that effect. ● Add a card from the Deck to the hand. ● Special Summon from the Deck. ● Send a card from the Deck to the GY. You can only use this effect of \"Ash Blossom & Joyous Spring\" once per turn.",
			Analysis: ScriptAnalysis{
				Effects: []ParsedEffect{
					{
						TypeExpr:      "EFFECT_TYPE_QUICK_O",
						CodeExpr:      "EVENT_CHAINING",
						RangeExpr:     "LOCATION_HAND",
						CategoryExpr:  "CATEGORY_DISABLE",
						ConditionBody: "return Duel.IsChainDisablable(ev)",
						CostBody:      "Duel.SendtoGrave(e:GetHandler(),REASON_COST+REASON_DISCARD)",
						TargetBody:    "Duel.SetOperationInfo(0,CATEGORY_DISABLE,eg,1,0,0)",
						OperationBody: "Duel.NegateEffect(ev)",
					},
				},
			},
		},
		{
			ID:   32807846,
			Name: "Reinforcement of the Army",
			Type: protocol.TypeSpell,
			Desc: "Add 1 Level 4 or lower Warrior monster from your Deck to your hand.",
			Analysis: ScriptAnalysis{
				Effects: []ParsedEffect{
					{
						TypeExpr:      "EFFECT_TYPE_ACTIVATE",
						CodeExpr:      "EVENT_FREE_CHAIN",
						CategoryExpr:  "CATEGORY_TOHAND+CATEGORY_SEARCH",
						TargetBody:    "Duel.IsExistingMatchingCard(s.filter,tp,LOCATION_DECK,0,1,nil)",
						OperationBody: "local g=Duel.SelectMatchingCard(tp,s.filter,tp,LOCATION_DECK,0,1,1,nil) Duel.SendtoHand(g,nil,REASON_EFFECT)",
					},
				},
			},
		},
		{
			ID:    84815190,
			Name:  "Baronne de Fleur",
			Type:  protocol.TypeMonster | protocol.TypeEffect | protocol.TypeSynchro,
			Level: 10,
			ATK:   3000,
			DEF:   2400,
			Desc:  "1 Tuner + 1+ non-Tuner monsters\nOnce per turn: You can target 1 card on the field; destroy it. Once while face-up on the field, when a card or effect is activated (Quick Effect): You can negate the activation, and if you do, destroy that card. You can only use the previous effect of \"Baronne de Fleur\" once per turn. Once per turn, during the Standby Phase: You can target 1 Level 9 or lower monster in your GY; return this card to the Extra Deck, and if you do, Special Summon that monster.",
			Analysis: ScriptAnalysis{
				Effects: []ParsedEffect{
					{
						TypeExpr:      "EFFECT_TYPE_IGNITION",
						RangeExpr:     "LOCATION_MZONE",
						CategoryExpr:  "CATEGORY_DESTROY",
						TargetBody:    "Duel.SelectTarget(tp,aux.TRUE,tp,LOCATION_ONFIELD,LOCATION_ONFIELD,1,1,nil)",
						OperationBody: "Duel.Destroy(tc,REASON_EFFECT)",
					},
					{
						TypeExpr:      "EFFECT_TYPE_QUICK_O",
						CodeExpr:      "EVENT_CHAINING",
						RangeExpr:     "LOCATION_MZONE",
						CategoryExpr:  "CATEGORY_NEGATE+CATEGORY_DESTROY",
						ConditionBody: "return not e:GetHandler():IsStatus(STATUS_BATTLE_DESTROYED) and Duel.IsChainNegatable(ev)",
						OperationBody: "if Duel.NegateActivation(ev) and re:GetHandler():IsRelateToEffect(re) then Duel.Destroy(eg,REASON_EFFECT) end",
					},
					{
						TypeExpr:      "EFFECT_TYPE_TRIGGER_O",
						CodeExpr:      "EVENT_PHASE+PHASE_STANDBY",
						RangeExpr:     "LOCATION_MZONE",
						CategoryExpr:  "CATEGORY_SPECIAL_SUMMON",
						TargetBody:    "Duel.SelectTarget(tp,s.spfilter,tp,LOCATION_GRAVE,0,1,1,nil,e,tp)",
						OperationBody: "Duel.SpecialSummon(tc,0,tp,tp,false,false,POS_FACEUP)",
					},
				},
			},
		},
		{
			ID:   12580477,
			Name: "Raigeki",
			Type: protocol.TypeSpell,
			Desc: "Destroy all monsters your opponent controls.",
			Analysis: ScriptAnalysis{
				Effects: []ParsedEffect{
					{
						TypeExpr:      "EFFECT_TYPE_ACTIVATE",
						CodeExpr:      "EVENT_FREE_CHAIN",
						CategoryExpr:  "CATEGORY_DESTROY",
						TargetBody:    "local sg=Duel.GetMatchingGroup(aux.TRUE,tp,0,LOCATION_MZONE,nil)",
						OperationBody: "local sg=Duel.GetMatchingGroup(aux.TRUE,tp,0,LOCATION_MZONE,nil) Duel.Destroy(sg,REASON_EFFECT)",
					},
				},
			},
		},
		{
			ID:   82732705,
			Name: "Skill Drain",
			Type: protocol.TypeTrap | protocol.TypeContinuous,
			Desc: "Activate this card by paying 1000 LP. Negate the effects of all face-up monsters while they are face-up on the field (but their effects can still be activated).",
			Analysis: ScriptAnalysis{
				Effects: []ParsedEffect{
					{
						TypeExpr:    "EFFECT_TYPE_FIELD",
						CodeExpr:    "EFFECT_DISABLE",
						RangeExpr:   "LOCATION_SZONE",
						TargetRange: "LOCATION_MZONE,LOCATION_MZONE",
					},
				},
			},
		},
		{
			ID:    89631139,
			Name:  "Blue-Eyes White Dragon",
			Type:  protocol.TypeMonster | protocol.TypeNormal,
			Level: 8,
			ATK:   3000,
			DEF:   2500,
			Desc:  "This legendary dragon is a powerful engine of destruction. Virtually invincible, very few have faced this awesome creature and lived to tell the tale.",
		},
		{
			ID:    44362883,
			Name:  "Branded Fusion",
			Type:  protocol.TypeSpell,
			Desc:  "Fusion Summon 1 Fusion Monster that mentions \"Fallen of Albaz\" as material from your Extra Deck, using 2 monsters from your hand, Deck, or field as material. You cannot Special Summon monsters from the Extra Deck, except Fusion Monsters, the turn you activate this card. You can only activate 1 \"Branded Fusion\" per turn.",
			Analysis: ScriptAnalysis{
				Effects: []ParsedEffect{
					{
						TypeExpr:       "EFFECT_TYPE_ACTIVATE",
						CodeExpr:       "EVENT_FREE_CHAIN",
						CategoryExpr:   "CATEGORY_SPECIAL_SUMMON+CATEGORY_FUSION_SUMMON",
						LocksExtraDeck: true,
						OperationBody:  "Fusion.SummonEffOP(params)",
					},
				},
			},
		},
		{
			ID:    55144522,
			Name:  "Pot of Greed",
			Type:  protocol.TypeSpell,
			Desc:  "Draw 2 cards.",
			Analysis: ScriptAnalysis{
				Effects: []ParsedEffect{
					{
						TypeExpr:      "EFFECT_TYPE_ACTIVATE",
						CodeExpr:      "EVENT_FREE_CHAIN",
						CategoryExpr:  "CATEGORY_DRAW",
						OperationBody: "Duel.Draw(p,d,REASON_EFFECT)",
					},
				},
			},
		},
	}
}

func BenchmarkClassifyBatch(b *testing.B) {
	records := makeBenchClassifyRecords()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for j := range records {
			Classify(&records[j])
		}
	}
}

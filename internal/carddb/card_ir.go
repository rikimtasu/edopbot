package carddb

import (
	"regexp"
	"strconv"
	"strings"

	"edopbot/internal/protocol"
)

// EffectIR is the part of a parsed Lua effect used during play. Inspired by
// ygo-duel-ai's Card-IR and EDOProMod's use of it for untranslated cards. Keep
// costs, conditions and operations separate: milling as a cost cannot be Ashed.
type EffectIR struct {
	Flags                 EffectFlags  `json:"flags,omitempty"`
	Costs                 CostFlags    `json:"costs,omitempty"`
	LPCost                int32        `json:"lp_cost,omitempty"`
	StringIndex           uint8        `json:"string_index,omitempty"` // 1-based card string, 0 if unknown
	Locations             uint32       `json:"locations,omitempty"`
	SummonSources         uint32       `json:"summon_sources,omitempty"`
	IsPlayerLock          bool         `json:"is_player_lock,omitempty"`
	TargetsCard           bool         `json:"targets_card,omitempty"`
	HasCost               bool         `json:"has_cost,omitempty"`
	IsHOPT                bool         `json:"is_hopt,omitempty"`
	IsOPD                 bool         `json:"is_opd,omitempty"`
	NonDestructionRemoval bool         `json:"non_destruction_removal,omitempty"`
	SummonLockType        string       `json:"summon_lock_type,omitempty"`
	SummonLimit           *SummonLimit `json:"summon_limit,omitempty"`
}

// These bits are stored in card_index.db. Append new entries without reordering.
type EffectFlags uint32

const (
	IRActivated EffectFlags = 1 << iota
	IRSearch
	IRDraw
	IRSpecialSummon
	IRSummonFromDeck
	IRDeckToGrave
	IRGraveAccess
	IRSet
	IRDestroy
	IRBanish
	IRNegate
	IRChainNegate
	IROpponentOnly
	IRMonsterNegate
	IRHandTrap
	IRQuick
	IRBackrowOnly
	IRMonsterOnly
	IRNormalTrigger
	IRSpecialTrigger
	IRBanishTrigger
	IRGraveTrigger
	IRDestroyTrigger
	IRDamage
	IRATKChange
	IRBlockNormal
	IRBlockSpecial
	IRSpellTrapActivation
	IRReflectBattle
)

const IRDeckEffect = IRSearch | IRDraw | IRSummonFromDeck | IRDeckToGrave

func (f EffectFlags) Has(mask EffectFlags) bool { return f&mask != 0 }

func (f EffectFlags) Productive() bool {
	return f.Has(IRDeckEffect|IRSpecialSummon|IRSet) && !f.Has(IRNegate)
}

type CostFlags uint16

const (
	CostPayLP CostFlags = 1 << iota
	CostHalfLP
	CostDiscard
	CostSendHand
	CostSendDeck
	CostSendField
	CostDestroy
	CostTribute
	CostBanish
	CostBanishGrave
	CostDetach
)

func (c CostFlags) Has(mask CostFlags) bool { return c&mask != 0 }

// SummonLimit describes the exception to a self-applied Special Summon lock.
type SummonLimit struct {
	ExtraOnly bool   `json:"extra_only,omitempty"`
	Types     uint32 `json:"types,omitempty"`
	Attrs     uint32 `json:"attributes,omitempty"`
	Races     uint64 `json:"races,omitempty"`
}

var (
	stringIDRE  = regexp.MustCompile(`^(?:aux|Auxiliary)\.Stringid\(\s*(?:id|\d+)\s*,\s*(\d+)\s*\)$`)
	lpCostRE    = regexp.MustCompile(`(?:Duel\.(?:Check|Pay)LPCost\(\s*tp\s*,|Cost\.PayLP\()\s*(\d+)\s*\)`)
	oppOnlyRE   = regexp.MustCompile(`(?:\b[er]p|CHAININFO_TRIGGERING_PLAYER\))\s*~=\s*tp\b|\btp\s*~=\s*[er]p\b`)
	limitRE     = regexp.MustCompile(`\bnot\s+\w+:Is(Type|Attribute|Race)\(\s*([A-Z0-9_+| ]+)\s*\)`)
	selfLockRE  = regexp.MustCompile(`:SetTargetRange\(\s*1\s*,\s*0\s*\)`)
	selfZoneRE  = regexp.MustCompile(`\btp\s*,\s*LOCATION_(?:MZONE|SZONE|ONFIELD)\s*,\s*0\s*[,)]`)
	rangeTokens = map[string]uint32{
		"LOCATION_HAND": protocol.LocationHand, "LOCATION_MZONE": protocol.LocationMZone,
		"LOCATION_SZONE": protocol.LocationSZone, "LOCATION_GRAVE": protocol.LocationGrave,
		"LOCATION_REMOVED": protocol.LocationRemoved, "LOCATION_ONFIELD": protocol.LocationOnField,
		"LOCATION_DECK": protocol.LocationDeck, "LOCATION_EXTRA": protocol.LocationExtra,
		"LOCATION_FZONE": protocol.LocationSZone, "LOCATION_PZONE": protocol.LocationSZone,
	}
)

func costSignals(body string) (CostFlags, int32) {
	var costs CostFlags
	var lp int32
	if body == "" {
		return 0, 0
	}
	if strings.Contains(body, "LPCost(") || strings.Contains(body, "Cost.PayLP") || strings.Contains(body, "Cost.HalfLP") {
		costs |= CostPayLP
		for _, m := range lpCostRE.FindAllStringSubmatch(body, -1) {
			if n, err := strconv.ParseInt(m[1], 10, 32); err == nil {
				lp = max(lp, int32(n))
			}
		}
		if strings.Contains(strings.ReplaceAll(body, " ", ""), "Duel.GetLP(tp)/2") || strings.Contains(body, "Cost.PayLPHalf") || strings.Contains(body, "Cost.HalfLP") {
			costs |= CostHalfLP
		}
	}
	if strings.Contains(body, "Duel.DiscardHand") || strings.Contains(body, "REASON_DISCARD") || strings.Contains(body, "Cost.SelfDiscard") {
		costs |= CostDiscard
	}
	if strings.Contains(body, "Duel.SendtoGrave") {
		if strings.Contains(body, "LOCATION_HAND") {
			costs |= CostSendHand
		}
		if strings.Contains(body, "LOCATION_DECK") {
			costs |= CostSendDeck
		}
		if strings.Contains(body, "LOCATION_ONFIELD") || strings.Contains(body, "LOCATION_MZONE") || strings.Contains(body, "LOCATION_SZONE") {
			costs |= CostSendField
		}
	}
	if strings.Contains(body, "Duel.DiscardDeck") {
		costs |= CostSendDeck
	}
	if strings.Contains(body, "Duel.Destroy") {
		costs |= CostDestroy
	}
	if strings.Contains(body, "Duel.Release") || strings.Contains(body, "Cost.SelfTribute") {
		costs |= CostTribute
	}
	if strings.Contains(body, "Duel.Remove(") || strings.Contains(body, "Cost.SelfBanish") {
		costs |= CostBanish
		if strings.Contains(body, "LOCATION_GRAVE") {
			costs |= CostBanishGrave
		}
	}
	if strings.Contains(body, "RemoveOverlayCard") || strings.Contains(body, "Cost.Detach") {
		costs |= CostDetach
	}
	return costs, lp
}

// Only a registered player restriction in this activation's callbacks can
// constrain subsequent plays. Continuous floodgates and sibling effects cannot.
func summonLimit(body string, consts *LuaConstants) *SummonLimit {
	if !strings.Contains(body, "EFFECT_CANNOT_SPECIAL_SUMMON") || !strings.Contains(body, "Duel.RegisterEffect") || !selfLockRE.MatchString(body) {
		return nil
	}
	m := limitRE.FindStringSubmatch(body)
	if m == nil {
		return nil
	}
	mask, ok := consts.EvalExpr(m[2])
	if !ok {
		// Standalone scripts and small expansion packs may lack constant.lua.
		fallback := LuaConstants{Values: map[string]uint64{
			"TYPE_FUSION": uint64(protocol.TypeFusion), "TYPE_SYNCHRO": uint64(protocol.TypeSynchro),
			"TYPE_XYZ": uint64(protocol.TypeXyz), "TYPE_LINK": uint64(protocol.TypeLink),
			"ATTRIBUTE_DARK": uint64(protocol.AttributeDark), "ATTRIBUTE_LIGHT": uint64(protocol.AttributeLight),
			"ATTRIBUTE_WATER": uint64(protocol.AttributeWater), "ATTRIBUTE_FIRE": uint64(protocol.AttributeFire),
			"ATTRIBUTE_EARTH": uint64(protocol.AttributeEarth), "ATTRIBUTE_WIND": uint64(protocol.AttributeWind),
		}}
		mask, _ = fallback.EvalExpr(m[2])
	}
	if mask == 0 {
		return nil
	}
	limit := &SummonLimit{ExtraOnly: strings.Contains(body, "LOCATION_EXTRA")}
	switch m[1] {
	case "Type":
		if !limit.ExtraOnly || mask & ^uint64(protocol.TypeFusion|protocol.TypeSynchro|protocol.TypeXyz|protocol.TypeLink) != 0 {
			return nil
		}
		limit.Types = uint32(mask)
	case "Attribute":
		limit.Attrs = uint32(mask)
	case "Race":
		limit.Races = mask
	}
	return limit
}

func (ef *ParsedEffect) deriveIR(consts *LuaConstants) {
	var f EffectFlags
	if strings.Contains(ef.TypeExpr, "EFFECT_TYPE_QUICK") {
		f |= IRQuick
	}
	if strings.Contains(ef.TypeExpr, "EFFECT_TYPE_ACTIVATE") {
		f |= IRSpellTrapActivation
	}
	if f.Has(IRQuick|IRSpellTrapActivation) || strings.Contains(ef.TypeExpr, "EFFECT_TYPE_TRIGGER") || strings.Contains(ef.TypeExpr, "EFFECT_TYPE_IGNITION") {
		f |= IRActivated
	}
	for token, loc := range rangeTokens {
		if strings.Contains(ef.RangeExpr, token) {
			ef.Locations |= loc
		}
	}
	switch ef.CodeExpr {
	case "EVENT_SUMMON_SUCCESS":
		f |= IRNormalTrigger
	case "EVENT_SPSUMMON_SUCCESS":
		f |= IRSpecialTrigger
	case "EVENT_REMOVE":
		f |= IRBanishTrigger
	case "EVENT_TO_GRAVE":
		f |= IRGraveTrigger
	case "EVENT_DESTROYED":
		f |= IRDestroyTrigger
	case "EFFECT_REFLECT_BATTLE_DAMAGE":
		f |= IRReflectBattle
	case "EFFECT_CANNOT_SUMMON", "EFFECT_CANNOT_SPECIAL_SUMMON":
		if ef.IsPlayerLock && ef.TargetRange == "1,0" && len(ef.TargetRefs) == 0 {
			if ef.CodeExpr == "EFFECT_CANNOT_SUMMON" {
				f |= IRBlockNormal
			} else {
				f |= IRBlockSpecial
			}
		}
	}
	if ef.Locations&protocol.LocationHand != 0 && (f.Has(IRQuick) || ef.CodeExpr == "EVENT_CHAINING") {
		f |= IRHandTrap
	}
	if ef.Locations&protocol.LocationRemoved != 0 {
		f |= IRBanishTrigger
	}
	if ef.Locations&protocol.LocationGrave != 0 {
		f |= IRGraveTrigger
	}
	ef.Costs, ef.LPCost = costSignals(ef.CostBody)
	ef.IsOPD = strings.Contains(ef.CountLimit, "EFFECT_COUNT_CODE_DUEL")
	ef.IsHOPT = strings.Contains(ef.CountLimit, ",") || ef.IsOPD
	ef.TargetsCard = strings.Contains(ef.PropertyExpr, "EFFECT_FLAG_CARD_TARGET") || strings.Contains(ef.TargetBody, "Duel.SelectTarget") || strings.Contains(ef.TargetBody, "Duel.SetTargetCard")
	if f.Has(IRActivated) {
		ef.SummonLimit = summonLimit(ef.CostBody, consts)
		if ef.SummonLimit == nil {
			ef.SummonLimit = summonLimit(ef.OperationBody, consts)
		}
	}

	// SetOperationInfo in the target callback often carries the source zone.
	op := ef.CategoryExpr + "\n" + ef.TargetBody + "\n" + ef.OperationBody
	has := func(s string) bool { return strings.Contains(op, s) }
	deck, grave := has("LOCATION_DECK"), has("LOCATION_GRAVE")
	add := has("CATEGORY_TOHAND") || has("Duel.SendtoHand")
	if has("CATEGORY_SEARCH") || add && deck {
		f |= IRSearch
	}
	if has("CATEGORY_DRAW") || has("Duel.Draw(") {
		f |= IRDraw
	}
	if has("CATEGORY_SPECIAL_SUMMON") || has("Duel.SpecialSummon") {
		f |= IRSpecialSummon
		// Keep candidate summon origins separate from the activation range
		// and costs. More than one origin may be possible for this effect.
		for token, loc := range rangeTokens {
			if loc&protocol.LocationOnField == 0 && has(token) {
				ef.SummonSources |= loc
			}
		}
		if deck {
			f |= IRSummonFromDeck
		}
	}
	if has("Duel.DiscardDeck") || deck && (has("CATEGORY_TOGRAVE") || has("Duel.SendtoGrave")) {
		f |= IRDeckToGrave
	}
	if has("CATEGORY_SET") || has("CATEGORY_SSET") || has("Duel.SSet(") {
		f |= IRSet
	}
	if has("CATEGORY_DESTROY") || has("Duel.Destroy(") {
		f |= IRDestroy
	}
	if has("CATEGORY_REMOVE") || has("Duel.Remove(") {
		f |= IRBanish
	}
	toDeck := has("CATEGORY_TODECK") || has("Duel.SendtoDeck")
	if grave && (add || toDeck || f.Has(IRBanish|IRSpecialSummon)) {
		f |= IRGraveAccess
	}
	if has("CATEGORY_DAMAGE") || has("Duel.Damage(") {
		f |= IRDamage
	}
	if has("CATEGORY_ATKCHANGE") {
		f |= IRATKChange
	}
	if has("CATEGORY_NEGATE") || has("CATEGORY_DISABLE") || has("Duel.NegateActivation") || has("Duel.NegateEffect") {
		f |= IRNegate
		if ef.CodeExpr == "EVENT_CHAINING" {
			f |= IRChainNegate
			if oppOnlyRE.MatchString(ef.ConditionBody) {
				f |= IROpponentOnly
			}
			cond := ef.ConditionBody
			if strings.Contains(cond, "TYPE_MONSTER") || !(strings.Contains(cond, "TYPE_TRAP") || strings.Contains(cond, "TYPE_SPELL") || strings.Contains(cond, "IsSpellTrap")) {
				f |= IRMonsterNegate
			}
		}
	}
	// Don't mistake a tutor, graveyard setup or deliberate self-destruction
	// for a reason to wait for the opponent to put cards on the field.
	remove := f.Has(IRBanish) || add || toDeck || has("CATEGORY_TOGRAVE") || has("Duel.SendtoGrave")
	if (remove || f.Has(IRDestroy)) && !f.Has(IRDeckEffect|IRSpecialSummon|IRNegate|IRSet) && !deck && !grave &&
		!has("LOCATION_HAND") && !has("IsControler(tp)") && !selfZoneRE.MatchString(op) {
		ef.NonDestructionRemoval = remove && !f.Has(IRDestroy)
		st := has("IsSpellTrap") || has("TYPE_SPELL+TYPE_TRAP") || has("TYPE_SPELL|TYPE_TRAP") || has("LOCATION_SZONE")
		mon := has("IsMonster") || has("TYPE_MONSTER") || has("LOCATION_MZONE")
		if st && !mon {
			f |= IRBackrowOnly
		} else if mon && !st {
			f |= IRMonsterOnly
		}
	}
	ef.Flags = f
}

// EffectFor matches either EDOPro or classic YGOPro string IDs. With no
// description, only use an unambiguous effect in the activation location. A
// card's other effects may have very different costs or target restrictions.
func (c *CardRecord) EffectFor(desc uint64, loc uint8) EffectIR {
	if c == nil {
		return EffectIR{}
	}
	var index uint8
	for _, shift := range [...]uint{20, 4} {
		code, n := uint32(desc>>shift), desc&((1<<shift)-1)
		if code != 0 && (code == c.ID || code == c.Alias) && n < 16 {
			index = uint8(n + 1)
			break
		}
	}
	var chosen *EffectIR
	ambiguous := false
	for i := range c.Analysis.Effects {
		ir := &c.Analysis.Effects[i].EffectIR
		if !ir.Flags.Has(IRActivated) {
			continue
		}
		if index != 0 && ir.StringIndex != 0 {
			if index == ir.StringIndex {
				return *ir
			}
			continue
		}
		if loc != 0 {
			where := ir.Locations
			if where == 0 {
				switch {
				case ir.Flags.Has(IRBanishTrigger):
					where = protocol.LocationRemoved
				case ir.Flags.Has(IRGraveTrigger):
					where = protocol.LocationGrave
				case ir.Flags.Has(IRNormalTrigger | IRSpecialTrigger):
					where = protocol.LocationMZone
				case ir.Flags.Has(IRSpellTrapActivation):
					where = protocol.LocationSZone | protocol.LocationHand
				}
			}
			if where != 0 && where&uint32(loc) == 0 {
				continue
			}
		}
		ambiguous = ambiguous || chosen != nil && *chosen != *ir
		chosen = ir
	}
	if chosen != nil && !ambiguous {
		return *chosen
	}
	return EffectIR{}
}

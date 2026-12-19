package carddb

import (
	"math"
	"regexp"
	"strings"

	"edopbot/internal/protocol"
)

var (
	psctSearchDeck   = regexp.MustCompile(`(?i)\badd\b[^.;]*\bfrom your deck to your hand\b`)
	psctSSFromDeck   = regexp.MustCompile(`(?i)\bspecial summon\b[^.;]*\bfrom your deck\b`)
	psctSSFromGY     = regexp.MustCompile(`(?i)\bspecial summon\b[^.;]*\bfrom (?:your |either )?gy\b`)
	psctSSFromHand   = regexp.MustCompile(`(?i)\bspecial summon (?:this card|1 [^.;]+) from your hand\b`)
	psctOmniNegate   = regexp.MustCompile(`(?i)when (?:a card or effect|a spell/trap card, or monster effect,|a monster\(s\) would be summoned, or when a spell/trap card) is activated`)
	psctNegate       = regexp.MustCompile(`(?i)\bnegate the (?:activation|effects?|summon)\b`)
	psctQuickEffect  = regexp.MustCompile(`(?i)\(quick effect\)`)
	psctHandTrapCost = regexp.MustCompile(`(?i)\b(?:discard this card|send this card from your hand to the gy)\b`)
	psctBoardWipe    = regexp.MustCompile(`(?i)\b(?:destroy|banish|return) all (?:monsters|cards|spells and traps) your opponent controls\b`)
	psctFloodgate    = regexp.MustCompile(`(?i)\b(?:neither player can|your opponent cannot|negate the effects of all face-up|any card sent to the gy is banished instead)\b`)
	psctDraw         = regexp.MustCompile(`(?i)\bdraw [1-9]\d* cards?\b`)
	psctLocksExtra   = regexp.MustCompile(`(?i)you cannot special summon(?: monsters)? from the extra deck`)
)

// Classify evaluates Lua effects + PSCT text to populate RoleScores and RoleMask on rec.
func Classify(rec *CardRecord) {
	var s [NumRoles]float64
	addScore := func(idx int, val float64) {
		if val > s[idx] {
			s[idx] = val
		}
	}
	boostScore := func(idx int, delta float64) {
		s[idx] = math.Min(1.0, s[idx]+delta)
	}

	isMonster := (rec.Type & protocol.TypeMonster) != 0
	isSpell := (rec.Type & protocol.TypeSpell) != 0
	isTrap := (rec.Type & protocol.TypeTrap) != 0
	isQuickPlay := (rec.Type & protocol.TypeQuickPlay) != 0
	isContinuous := (rec.Type & protocol.TypeContinuous) != 0
	isField := (rec.Type & protocol.TypeField) != 0
	isCounter := (rec.Type & protocol.TypeCounter) != 0
	isExtra := (rec.Type & (protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink)) != 0
	isNormalSummonable := isMonster && !isExtra && (rec.Type&protocol.TypeRitual) == 0 && (rec.Type&protocol.TypeSpSummon) == 0 && rec.Level <= 4

	hasTrapInHand := false
	hasBattleOnlyTrap := false
	hasHandQuick := false
	hasSummonNegate := false
	hasActivationNegate := false
	hasSpellTrapFilterOnNegate := false
	hasMonsterFilterOnNegate := false
	hasUnrestrictedChainNegate := false

	for _, ef := range rec.Analysis.Effects {
		allBodies := ef.ConditionBody + "\n" + ef.CostBody + "\n" + ef.TargetBody + "\n" + ef.OperationBody + "\n" + ef.ValueBody

		isActivate := strings.Contains(ef.TypeExpr, "EFFECT_TYPE_ACTIVATE")
		isQuickO := strings.Contains(ef.TypeExpr, "EFFECT_TYPE_QUICK_O") || strings.Contains(ef.TypeExpr, "EFFECT_TYPE_QUICK_F")
		isIgnition := strings.Contains(ef.TypeExpr, "EFFECT_TYPE_IGNITION")
		isTrigger := strings.Contains(ef.TypeExpr, "EFFECT_TYPE_TRIGGER_O") || strings.Contains(ef.TypeExpr, "EFFECT_TYPE_TRIGGER_F")
		isFieldEff := strings.Contains(ef.TypeExpr, "EFFECT_TYPE_FIELD")
		isSingle := strings.Contains(ef.TypeExpr, "EFFECT_TYPE_SINGLE")

		inHand := strings.Contains(ef.RangeExpr, "LOCATION_HAND")
		inGrave := strings.Contains(ef.RangeExpr, "LOCATION_GRAVE")
		onField := strings.Contains(ef.RangeExpr, "LOCATION_MZONE") || strings.Contains(ef.RangeExpr, "LOCATION_SZONE") || strings.Contains(ef.RangeExpr, "LOCATION_FZONE") || strings.Contains(ef.RangeExpr, "LOCATION_ONFIELD")

		isSpellSpeed2 := isQuickO || (isActivate && (isQuickPlay || isTrap))

		catSearch := strings.Contains(ef.CategoryExpr, "CATEGORY_SEARCH") || strings.Contains(ef.CategoryExpr, "CATEGORY_TOHAND")
		catSS := strings.Contains(ef.CategoryExpr, "CATEGORY_SPECIAL_SUMMON")
		catDraw := strings.Contains(ef.CategoryExpr, "CATEGORY_DRAW")
		catNegate := strings.Contains(ef.CategoryExpr, "CATEGORY_NEGATE") || strings.Contains(ef.CategoryExpr, "CATEGORY_DISABLE") || strings.Contains(ef.CategoryExpr, "CATEGORY_DISABLE_SUMMON")
		catRemoval := strings.Contains(ef.CategoryExpr, "CATEGORY_DESTROY") || strings.Contains(ef.CategoryExpr, "CATEGORY_REMOVE") || strings.Contains(ef.CategoryExpr, "CATEGORY_TOGRAVE") || strings.Contains(ef.CategoryExpr, "CATEGORY_TODECK") || strings.Contains(ef.CategoryExpr, "CATEGORY_TOHAND")

		if strings.Contains(ef.CodeExpr, "EFFECT_TRAP_ACT_IN_HAND") {
			hasTrapInHand = true
		}
		if strings.Contains(ef.ConditionBody, "PHASE_BATTLE") {
			hasBattleOnlyTrap = true
		}

		// 1. Starter vs Extender
		searchesDeck := catSearch && strings.Contains(allBodies, "LOCATION_DECK") && (strings.Contains(allBodies, "SendtoHand") || strings.Contains(allBodies, "IsAbleToHand"))
		summonsFromDeck := catSS && strings.Contains(allBodies, "LOCATION_DECK") && (strings.Contains(allBodies, "SpecialSummon") || strings.Contains(allBodies, "Fusion.IsMonsterFilter"))
		normalTrigger := isTrigger && (strings.Contains(ef.CodeExpr, "EVENT_SUMMON_SUCCESS") || strings.Contains(ef.CodeExpr, "EVENT_SPSUMMON_SUCCESS"))

		if searchesDeck || summonsFromDeck {
			if (isSpell && !isContinuous && isActivate) || (isNormalSummonable && (normalTrigger || (isIgnition && onField))) || (inHand && isIgnition) {
				addScore(IdxStarter, 0.85)
			} else if isActivate || normalTrigger {
				addScore(IdxStarter, 0.65)
			} else {
				addScore(IdxExtender, 0.65)
			}
		}

		// Self-SS or GY/Hand Special Summon -> Extender
		if catSS && (strings.Contains(allBodies, "LOCATION_GRAVE") || strings.Contains(allBodies, "LOCATION_HAND")) {
			if strings.Contains(allBodies, "LOCATION_GRAVE") && !strings.Contains(allBodies, "LOCATION_DECK") {
				addScore(IdxExtender, 0.85)
			} else {
				addScore(IdxExtender, 0.65)
			}
		}
		if strings.Contains(ef.CodeExpr, "EFFECT_SPSUMMON_PROC") {
			if strings.Contains(allBodies, "tp,0,LOCATION_MZONE") || strings.Contains(allBodies, "1-tp") || strings.Contains(allBodies, "Release") {
				addScore(IdxBoardBreaker, 0.80)
			} else {
				addScore(IdxExtender, 0.80)
			}
		}

		// 2. HandTrap & QuickDisruption
		handCost := strings.Contains(ef.CostBody, "SelfDiscard") ||
			strings.Contains(ef.CostBody, "SelfRelease") ||
			strings.Contains(ef.CostBody, "IsDiscardable") ||
			(strings.Contains(ef.CostBody, "LOCATION_HAND") && strings.Contains(ef.CostBody, "SendtoGrave"))
		if isQuickO && inHand {
			hasHandQuick = true
			addScore(IdxHandTrap, 0.90)
			addScore(IdxQuickDisruption, 0.75)
		} else if isMonster && inHand && handCost && (isTrigger || strings.Contains(ef.CodeExpr, "EVENT_")) {
			addScore(IdxHandTrap, 0.75)
		}

		// 3. Negate & OmniNegate
		negatesEffectOrAct := strings.Contains(allBodies, "Duel.NegateActivation") || strings.Contains(allBodies, "Duel.NegateEffect")
		negatesSummon := strings.Contains(allBodies, "Duel.NegateSummon") || strings.Contains(ef.CategoryExpr, "CATEGORY_DISABLE_SUMMON")
		appliesDisable := strings.Contains(allBodies, "EFFECT_DISABLE") || strings.Contains(ef.CodeExpr, "EFFECT_DISABLE")

		if negatesSummon {
			hasSummonNegate = true
		}
		if negatesEffectOrAct || (catNegate && (isActivate || isQuickO || isIgnition || isTrigger)) {
			addScore(IdxNegate, 0.85)
			if isSpellSpeed2 {
				addScore(IdxQuickDisruption, 0.80)
			}
			if strings.Contains(ef.CodeExpr, "EVENT_CHAINING") && negatesEffectOrAct {
				hasActivationNegate = true
				narrow := strings.Contains(ef.ConditionBody, "checkfunc(") ||
					strings.Contains(ef.ConditionBody, "IsActiveType") ||
					strings.Contains(ef.ConditionBody, "IsMonsterEffect") ||
					strings.Contains(ef.ConditionBody, "EFFECT_TYPE_ACTIVATE") ||
					strings.Contains(ef.ConditionBody, "IsHasCategory")
				if strings.Contains(ef.ConditionBody, "EFFECT_TYPE_ACTIVATE") || strings.Contains(ef.ConditionBody, "IsSpellTrapEffect") {
					hasSpellTrapFilterOnNegate = true
				}
				if strings.Contains(ef.ConditionBody, "IsMonsterEffect") || strings.Contains(ef.ConditionBody, "IsActiveType(TYPE_MONSTER)") {
					hasMonsterFilterOnNegate = true
				}
				if !narrow {
					hasUnrestrictedChainNegate = true
				}
			}
		} else if appliesDisable && !isFieldEff && !isContinuous {
			addScore(IdxNegate, 0.75)
			if isSpellSpeed2 {
				addScore(IdxQuickDisruption, 0.75)
			}
		}

		// 4. QuickDisruption
		targetsOpponent := strings.Contains(allBodies, ",0,LOCATION_") ||
			strings.Contains(allBodies, "1-tp") ||
			strings.Contains(allBodies, "LOCATION_ONFIELD,LOCATION_ONFIELD")
		if isSpellSpeed2 && (catRemoval || catNegate || strings.Contains(allBodies, "ChangePosition") || strings.Contains(allBodies, "GetControl")) && targetsOpponent {
			addScore(IdxQuickDisruption, 0.80)
		}

		// 5. BoardBreaker (mass opponent field interaction or chain-locked removal)
		massOppQuery := (strings.Contains(allBodies, "GetMatchingGroup") || strings.Contains(allBodies, "GetFieldGroup")) &&
			(strings.Contains(allBodies, ",0,LOCATION_MZONE") ||
				strings.Contains(allBodies, ",0,LOCATION_SZONE") ||
				strings.Contains(allBodies, ",0,LOCATION_ONFIELD"))
		massOppAction := strings.Contains(allBodies, "Duel.Destroy") ||
			strings.Contains(allBodies, "Duel.Remove") ||
			strings.Contains(allBodies, "Duel.SendtoGrave") ||
			strings.Contains(allBodies, "Duel.SendtoHand") ||
			strings.Contains(allBodies, "Duel.SendtoDeck") ||
			strings.Contains(allBodies, "Duel.GetControl") ||
			strings.Contains(allBodies, "EFFECT_DISABLE")
		if massOppQuery && massOppAction {
			if isSpell && !isContinuous && !isField {
				addScore(IdxBoardBreaker, 0.90)
			} else if strings.Contains(ef.ConditionBody, "PHASE_BATTLE") || strings.Contains(allBodies, "SetChainLimit") {
				addScore(IdxBoardBreaker, 0.90)
			} else if !isTrap {
				addScore(IdxBoardBreaker, 0.70)
			}
		}
		if strings.Contains(allBodies, "SetChainLimit") && (catRemoval || catNegate) {
			addScore(IdxBoardBreaker, 0.80)
		}
		if isMonster && strings.Contains(allBodies, "Duel.GetControl") {
			addScore(IdxBoardBreaker, 0.70)
		}

		// 6. Floodgate
		if isFieldEff && (onField || isContinuous || isField) {
			isFloodCode := strings.Contains(ef.CodeExpr, "EFFECT_DISABLE") ||
				strings.Contains(ef.CodeExpr, "EFFECT_CANNOT_SPECIAL_SUMMON") ||
				strings.Contains(ef.CodeExpr, "EFFECT_CANNOT_SUMMON") ||
				strings.Contains(ef.CodeExpr, "EFFECT_CANNOT_ACTIVATE") ||
				strings.Contains(ef.CodeExpr, "EFFECT_CANNOT_ATTACK") ||
				strings.Contains(ef.CodeExpr, "EFFECT_LEAVE_FIELD_REDIRECT") ||
				strings.Contains(ef.CodeExpr, "EFFECT_SUMMON_LIMIT") ||
				strings.Contains(ef.CodeExpr, "EFFECT_SPSUMMON_LIMIT")
			bothOrOpp := strings.Contains(ef.TargetRange, "LOCATION_MZONE,LOCATION_MZONE") ||
				strings.Contains(ef.TargetRange, "LOCATION_ONFIELD,LOCATION_ONFIELD") ||
				strings.Contains(ef.TargetRange, "1,1") ||
				strings.Contains(ef.TargetRange, "0,1") ||
				strings.Contains(ef.TargetRange, "0,LOCATION_")
			if isFloodCode && (bothOrOpp || isContinuous || isField) && !ef.IsPlayerLock {
				addScore(IdxFloodgate, 0.90)
			}
		}
		if strings.Contains(ef.CodeExpr, "EFFECT_CANNOT_") && isSingle && strings.Contains(ef.TargetRange, "0,1") {
			addScore(IdxFloodgate, 0.65)
		}

		// 7. DrawPower
		if catDraw && strings.Contains(allBodies, "Duel.Draw") {
			addScore(IdxDrawPower, 0.85)
		}

		// 8. GYResource
		if inGrave || strings.Contains(ef.CodeExpr, "EVENT_TO_GRAVE") || strings.Contains(ef.CostBody, "SelfBanish") || strings.Contains(ef.CostBody, "AbleToRemoveAsCost") {
			if inGrave || strings.Contains(ef.CodeExpr, "EVENT_TO_GRAVE") {
				addScore(IdxGYResource, 0.80)
			} else {
				addScore(IdxGYResource, 0.55)
			}
		}

		// 9. LocksExtraDeck
		if ef.LocksExtraDeck {
			addScore(IdxLocksExtraDeck, 0.95)
		}
	}

	if hasTrapInHand && !hasBattleOnlyTrap {
		addScore(IdxHandTrap, 0.85)
	}
	if hasHandQuick && s[IdxHandTrap] < 0.50 {
		addScore(IdxHandTrap, 0.80)
	}

	if hasUnrestrictedChainNegate || (hasActivationNegate && hasSummonNegate && (hasSpellTrapFilterOnNegate || hasMonsterFilterOnNegate)) ||
		(hasActivationNegate && hasSpellTrapFilterOnNegate && hasMonsterFilterOnNegate) {
		addScore(IdxOmniNegate, 0.90)
		addScore(IdxNegate, 0.95)
	}

	if rec.Analysis.CustomActLock {
		addScore(IdxLocksExtraDeck, 0.85)
	}

	// PSCT refinement on texts.desc
	desc := rec.Desc
	if psctSearchDeck.MatchString(desc) || psctSSFromDeck.MatchString(desc) {
		if (isSpell && !isContinuous) || isNormalSummonable {
			boostScore(IdxStarter, 0.25)
			if s[IdxStarter] < 0.50 && (isSpell || isNormalSummonable) {
				addScore(IdxStarter, 0.60)
			}
		}
	}
	if psctSSFromGY.MatchString(desc) || psctSSFromHand.MatchString(desc) {
		boostScore(IdxExtender, 0.20)
		if s[IdxExtender] < 0.50 {
			addScore(IdxExtender, 0.55)
		}
	}
	if psctHandTrapCost.MatchString(desc) && psctQuickEffect.MatchString(desc) {
		addScore(IdxHandTrap, 0.85)
	}
	if psctOmniNegate.MatchString(desc) && psctNegate.MatchString(desc) {
		addScore(IdxOmniNegate, 0.90)
		addScore(IdxNegate, 0.90)
	} else if psctNegate.MatchString(desc) {
		boostScore(IdxNegate, 0.15)
		if s[IdxNegate] < 0.50 && !isContinuous {
			addScore(IdxNegate, 0.55)
		}
	}
	if psctBoardWipe.MatchString(desc) {
		addScore(IdxBoardBreaker, 0.85)
	}
	if psctFloodgate.MatchString(desc) && (isContinuous || isField || isMonster) {
		boostScore(IdxFloodgate, 0.20)
		if s[IdxFloodgate] < 0.50 && (isContinuous || isField) {
			addScore(IdxFloodgate, 0.70)
		}
	}
	if psctDraw.MatchString(desc) {
		boostScore(IdxDrawPower, 0.20)
		if s[IdxDrawPower] < 0.50 && isSpell {
			addScore(IdxDrawPower, 0.60)
		}
	}
	if psctLocksExtra.MatchString(desc) {
		addScore(IdxLocksExtraDeck, 0.90)
	}

	// BossPayoff heuristic: high-investment Extra Deck or Level>=7 monster with strong stats + disruption/protection
	if isMonster {
		highExtra := isExtra && (rec.Level >= 7 || rec.LinkMarker != 0 && countSetBits(rec.LinkMarker) >= 3 || rec.ATK >= 2500)
		highMain := !isExtra && rec.Level >= 7 && rec.ATK >= 2500
		if highExtra || highMain {
			score := 0.40
			if rec.ATK >= 2500 {
				score += 0.15
			}
			if s[IdxNegate] >= 0.5 || s[IdxOmniNegate] >= 0.5 || s[IdxQuickDisruption] >= 0.5 || s[IdxBoardBreaker] >= 0.5 || s[IdxFloodgate] >= 0.5 {
				score += 0.30
			}
			lowDesc := strings.ToLower(desc)
			if strings.Contains(lowDesc, "cannot be destroyed") || strings.Contains(lowDesc, "unaffected") ||
				strings.Contains(lowDesc, "cannot be targeted") || strings.Contains(lowDesc, "cannot target this card") ||
				strings.Contains(lowDesc, "opponent cannot target") || strings.Contains(lowDesc, "cannot activate") ||
				strings.Contains(lowDesc, "take control of") || strings.Contains(lowDesc, "sent to the gy is banished instead") {
				score += 0.20
			}
			addScore(IdxBossPayoff, math.Min(1.0, score))
		}
	}

	// Counter traps that negate activations/summons are quick disruption
	if isCounter && s[IdxNegate] >= 0.5 {
		addScore(IdxQuickDisruption, 0.85)
	}

	var mask RoleMask
	for _, r := range AllRoles {
		if s[r.Index] >= 0.50 {
			mask |= r.Mask
		}
	}
	rec.Scores = s
	rec.RoleMask = mask
}

func countSetBits(v uint32) int {
	c := 0
	for v != 0 {
		v &= v - 1
		c++
	}
	return c
}

package carddb

import (
	"math"
	"math/bits"
	"regexp"
	"strings"

	"edopbot/internal/protocol"
)

var (
	psctSearchDeck   = regexp.MustCompile(`\badd\b[^.;]*\bfrom your deck to your hand\b`)
	psctSSFromDeck   = regexp.MustCompile(`\bspecial summon\b[^.;]*\bfrom your deck\b`)
	psctSSFromGY     = regexp.MustCompile(`\bspecial summon\b[^.;]*\bfrom (?:your |either )?gy\b`)
	psctSSFromHand   = regexp.MustCompile(`\bspecial summon (?:this card|1 [^.;]+) from your hand\b`)
	psctNegate       = regexp.MustCompile(`\bnegate the (?:activation|effects?|summon)\b`)
	psctHandTrapCost = regexp.MustCompile(`\b(?:discard this card|send this card from your hand to the gy)\b`)
	psctBoardWipe    = regexp.MustCompile(`\b(?:destroy|banish|return) all (?:monsters|cards|spells and traps) your opponent controls\b`)
	psctFloodgate    = regexp.MustCompile(`\b(?:neither player can|your opponent cannot|negate the effects of all face-up|any card sent to the gy is banished instead)\b`)
	psctDraw         = regexp.MustCompile(`\bdraw [1-9]\d* cards?\b`)
)

func anyBodyContains(ef *ParsedEffect, sub string) bool {
	return strings.Contains(ef.ConditionBody, sub) ||
		strings.Contains(ef.CostBody, sub) ||
		strings.Contains(ef.TargetBody, sub) ||
		strings.Contains(ef.OperationBody, sub) ||
		strings.Contains(ef.ValueBody, sub)
}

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

	for i := range rec.Analysis.Effects {
		ef := &rec.Analysis.Effects[i]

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
		hasLocDeck := false
		hasLocDeckChecked := false
		checkLocDeck := func() bool {
			if !hasLocDeckChecked {
				hasLocDeck = anyBodyContains(ef, "LOCATION_DECK")
				hasLocDeckChecked = true
			}
			return hasLocDeck
		}
		searchesDeck := catSearch && checkLocDeck() && (anyBodyContains(ef, "SendtoHand") || anyBodyContains(ef, "IsAbleToHand"))
		summonsFromDeck := catSS && checkLocDeck() && (anyBodyContains(ef, "SpecialSummon") || anyBodyContains(ef, "Fusion.IsMonsterFilter"))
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
		if catSS {
			hasLocGrave := anyBodyContains(ef, "LOCATION_GRAVE")
			if hasLocGrave || anyBodyContains(ef, "LOCATION_HAND") {
				if hasLocGrave && !checkLocDeck() {
					addScore(IdxExtender, 0.85)
				} else {
					addScore(IdxExtender, 0.65)
				}
			}
		}
		if strings.Contains(ef.CodeExpr, "EFFECT_SPSUMMON_PROC") {
			if anyBodyContains(ef, "tp,0,LOCATION_MZONE") || anyBodyContains(ef, "1-tp") || anyBodyContains(ef, "Release") {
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
		negatesEffectOrAct := anyBodyContains(ef, "Duel.NegateActivation") || anyBodyContains(ef, "Duel.NegateEffect")
		negatesSummon := anyBodyContains(ef, "Duel.NegateSummon") || strings.Contains(ef.CategoryExpr, "CATEGORY_DISABLE_SUMMON")
		appliesDisable := anyBodyContains(ef, "EFFECT_DISABLE") || strings.Contains(ef.CodeExpr, "EFFECT_DISABLE")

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
		if isSpellSpeed2 && (catRemoval || catNegate || anyBodyContains(ef, "ChangePosition") || anyBodyContains(ef, "GetControl")) {
			targetsOpponent := anyBodyContains(ef, ",0,LOCATION_") ||
				anyBodyContains(ef, "1-tp") ||
				anyBodyContains(ef, "LOCATION_ONFIELD,LOCATION_ONFIELD")
			if targetsOpponent {
				addScore(IdxQuickDisruption, 0.80)
			}
		}

		// 5. BoardBreaker (mass opponent field interaction or chain-locked removal)
		massOppQuery := (anyBodyContains(ef, "GetMatchingGroup") || anyBodyContains(ef, "GetFieldGroup")) &&
			(anyBodyContains(ef, ",0,LOCATION_MZONE") ||
				anyBodyContains(ef, ",0,LOCATION_SZONE") ||
				anyBodyContains(ef, ",0,LOCATION_ONFIELD"))
		if massOppQuery {
			massOppAction := anyBodyContains(ef, "Duel.Destroy") ||
				anyBodyContains(ef, "Duel.Remove") ||
				anyBodyContains(ef, "Duel.SendtoGrave") ||
				anyBodyContains(ef, "Duel.SendtoHand") ||
				anyBodyContains(ef, "Duel.SendtoDeck") ||
				anyBodyContains(ef, "Duel.GetControl") ||
				anyBodyContains(ef, "EFFECT_DISABLE")
			if massOppAction {
				if isSpell && !isContinuous && !isField {
					addScore(IdxBoardBreaker, 0.90)
				} else if strings.Contains(ef.ConditionBody, "PHASE_BATTLE") || anyBodyContains(ef, "SetChainLimit") {
					addScore(IdxBoardBreaker, 0.90)
				} else if !isTrap {
					addScore(IdxBoardBreaker, 0.70)
				}
			}
		}
		if (catRemoval || catNegate) && anyBodyContains(ef, "SetChainLimit") {
			addScore(IdxBoardBreaker, 0.80)
		}
		if isMonster && anyBodyContains(ef, "Duel.GetControl") {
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
		if isSingle && strings.Contains(ef.CodeExpr, "EFFECT_CANNOT_") && strings.Contains(ef.TargetRange, "0,1") {
			addScore(IdxFloodgate, 0.65)
		}

		// 7. DrawPower
		if catDraw && anyBodyContains(ef, "Duel.Draw") {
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

	// PSCT refinement on texts.desc (lowercase pre-filtered before regex evaluation)
	lowDesc := rec.LowerDesc()
	if lowDesc != "" {
		hasSpecialSummon := strings.Contains(lowDesc, "special summon")

		if (isSpell && !isContinuous) || isNormalSummonable {
			matchSearch := strings.Contains(lowDesc, "from your deck to your hand") && strings.Contains(lowDesc, "add") && psctSearchDeck.MatchString(lowDesc)
			matchSSDeck := !matchSearch && hasSpecialSummon && strings.Contains(lowDesc, "from your deck") && psctSSFromDeck.MatchString(lowDesc)
			if matchSearch || matchSSDeck {
				boostScore(IdxStarter, 0.25)
				if s[IdxStarter] < 0.50 && (isSpell || isNormalSummonable) {
					addScore(IdxStarter, 0.60)
				}
			}
		}
		if hasSpecialSummon {
			matchSSGY := strings.Contains(lowDesc, "gy") && psctSSFromGY.MatchString(lowDesc)
			matchSSHand := !matchSSGY && strings.Contains(lowDesc, "from your hand") && psctSSFromHand.MatchString(lowDesc)
			if matchSSGY || matchSSHand {
				boostScore(IdxExtender, 0.20)
				if s[IdxExtender] < 0.50 {
					addScore(IdxExtender, 0.55)
				}
			}
		}
		if strings.Contains(lowDesc, "(quick effect)") && strings.Contains(lowDesc, "this card") && psctHandTrapCost.MatchString(lowDesc) {
			addScore(IdxHandTrap, 0.85)
		}
		if strings.Contains(lowDesc, "negate the ") && psctNegate.MatchString(lowDesc) {
			isOmni := strings.Contains(lowDesc, "is activated") &&
				(strings.Contains(lowDesc, "when a card or effect is activated") ||
					strings.Contains(lowDesc, "when a spell/trap card, or monster effect, is activated") ||
					strings.Contains(lowDesc, "when a monster(s) would be summoned, or when a spell/trap card is activated"))
			if isOmni {
				addScore(IdxOmniNegate, 0.90)
				addScore(IdxNegate, 0.90)
			} else {
				boostScore(IdxNegate, 0.15)
				if s[IdxNegate] < 0.50 && !isContinuous {
					addScore(IdxNegate, 0.55)
				}
			}
		}
		if strings.Contains(lowDesc, " your opponent controls") && psctBoardWipe.MatchString(lowDesc) {
			addScore(IdxBoardBreaker, 0.85)
		}
		if (isContinuous || isField || isMonster) &&
			(strings.Contains(lowDesc, "neither player can") ||
				strings.Contains(lowDesc, "your opponent cannot") ||
				strings.Contains(lowDesc, "negate the effects of all face-up") ||
				strings.Contains(lowDesc, "any card sent to the gy is banished instead")) &&
			psctFloodgate.MatchString(lowDesc) {
			boostScore(IdxFloodgate, 0.20)
			if s[IdxFloodgate] < 0.50 && (isContinuous || isField) {
				addScore(IdxFloodgate, 0.70)
			}
		}
		if strings.Contains(lowDesc, "draw ") && strings.Contains(lowDesc, " card") && psctDraw.MatchString(lowDesc) {
			boostScore(IdxDrawPower, 0.20)
			if s[IdxDrawPower] < 0.50 && isSpell {
				addScore(IdxDrawPower, 0.60)
			}
		}
		if strings.Contains(lowDesc, "you cannot special summon from the extra deck") ||
			strings.Contains(lowDesc, "you cannot special summon monsters from the extra deck") {
			addScore(IdxLocksExtraDeck, 0.90)
		}
	}

	// BossPayoff heuristic: high-investment Extra Deck or Level>=7 monster with strong stats + disruption/protection
	if isMonster {
		highExtra := isExtra && (rec.Level >= 7 || rec.LinkMarker != 0 && bits.OnesCount32(rec.LinkMarker) >= 3 || rec.ATK >= 2500)
		highMain := !isExtra && rec.Level >= 7 && rec.ATK >= 2500
		if highExtra || highMain {
			score := 0.40
			if rec.ATK >= 2500 {
				score += 0.15
			}
			if s[IdxNegate] >= 0.5 || s[IdxOmniNegate] >= 0.5 || s[IdxQuickDisruption] >= 0.5 || s[IdxBoardBreaker] >= 0.5 || s[IdxFloodgate] >= 0.5 {
				score += 0.30
			}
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

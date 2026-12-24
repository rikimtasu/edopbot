package search

import (
	"cmp"
	"slices"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// BattleAttack is one step of an exact Battle Phase attack plan.
type BattleAttack struct {
	AttackerSeq       uint8
	AttackerCode      uint32
	TargetSeq         int // -1 for a direct attack
	TargetCode        uint32
	Direct            bool
	Damage            int32 // positive deals damage to opponent, negative is recoil to us
	DestroyedAttacker bool
	DestroyedDefender bool
}

// BattlePlan is the result of SolveBattlePhase.
type BattlePlan struct {
	Lethal  bool
	Damage  int32
	Score   float64
	Attacks []BattleAttack
}

type battleAttacker struct {
	shield        bool
	def           int32
	seq           uint8
	code          uint32
	atk           int32
	direct        bool
	piercing      bool
	reflectDamage bool
	value         float64
	prot          ProtectionMask
}

// Use the same damage-step stats for planning and the follow-up target prompt.
func attackerAt(st *state.BoardState, me, seq uint8, fallback uint32, lookup *CardLookup) (battleAttacker, bool) {
	m := st.Players[me].MZone[seq]
	if m == nil {
		return battleAttacker{}, false
	}
	code := m.Code
	if code == 0 {
		code = fallback
	}
	a := battleAttacker{
		seq: seq, code: code,
		shield:   hasEquip(st, me, uint32(seq), moonMirrorShield),
		atk:      effectiveAttackStat(m, lookup),
		def:      effectiveDEF(m, lookup),
		piercing: hasPiercingBattleDamage(lookup.Get(code)),
		value:    cardRetentionValue(code, me, uint8(protocol.LocationMZone), uint32(seq), st, lookup),
		prot:     lookup.Protection(code),
	}
	a.reflectDamage = a.prot.Has(ProtReflectBattleDamage) || sideHasBattleReflectBackrow(st, me, code, lookup)
	if hasEquip(st, me, uint32(seq), powerOfGuardians) {
		// The new counter is added on declaration, even for a direct attack.
		a.atk += 500
		a.def += 500
		a.prot |= ProtBattleIndestructible
	}
	return a, a.atk > 0 || a.reflectDamage || a.shield
}

func hasPiercingBattleDamage(cd *carddb.CardRecord) bool {
	return cd.HasTextFlag(carddb.TextFlagPiercing)
}

type battleDefender struct {
	shield        bool
	seq           int
	code          uint32
	atk           int32
	def           int32
	faceDown      bool
	isAttack      bool
	prot          ProtectionMask
	reflectDamage bool
	value         float64
	critical      bool
}

type battleOutcome struct {
	damage            int32
	destroyAttacker   bool
	destroyDefender   bool
	valid             bool
	scoreContribution float64
}

const faceDownDefenseEstimate int32 = 1800

// SolveBattlePhase searches all legal attacker -> defender/direct assignments with branch-and-bound
// to find an exact lethal line or the highest-value attack sequence.
func SolveBattlePhase(st *state.BoardState, me uint8, battlePrompt *protocol.SelectBattleCmdPrompt, lookup *CardLookup) BattlePlan {
	if st == nil || battlePrompt == nil || st.Winner >= 0 {
		return BattlePlan{}
	}
	me &= 0x1
	opp := 1 - me

	var attackersBuf [7]battleAttacker
	attackers := attackersBuf[:0]
	for _, ac := range battlePrompt.Attackables {
		if ac.Controller&0x1 != me || uint32(ac.Location) != protocol.LocationMZone || ac.Sequence >= 7 {
			continue
		}
		if st.AttackedThisTurn != nil && st.AttackedThisTurn[(uint32(me)<<8)|uint32(ac.Sequence)] {
			continue
		}
		if a, ok := attackerAt(st, me, ac.Sequence, ac.Code, lookup); ok {
			a.direct = ac.DirectAttackable
			attackers = append(attackers, a)
		}
	}
	if len(attackers) == 0 {
		return BattlePlan{}
	}
	slices.SortStableFunc(attackers, func(a, b battleAttacker) int {
		if c := cmp.Compare(a.atk, b.atk); c != 0 {
			return c
		}
		return cmp.Compare(a.seq, b.seq)
	})
	if len(attackers) > 6 {
		attackers = attackers[len(attackers)-6:]
	}

	var defendersBuf [7]battleDefender
	defenders := defendersBuf[:0]
	for seq, m := range st.Players[opp].MZone {
		if m == nil || seq >= 7 {
			continue
		}
		cd := lookup.Get(m.Code)
		faceUp := (m.Position&protocol.PosFaceDown) == 0 && ((m.Position&protocol.PosFaceUp) != 0 || m.Public)
		faceDown := !faceUp
		isAttack := !faceDown && (m.Position&protocol.PosFaceUpAttack) != 0
		def := effectiveDEF(m, lookup)
		if def <= 0 && faceDown {
			def = faceDownDefenseEstimate
		}
		atk := effectiveATK(m, lookup)
		critical := isCriticalBattleTarget(cd)
		dProt := lookup.Protection(m.Code)
		if hasEquip(st, opp, uint32(seq), powerOfGuardians) {
			atk += 500
			def += 500
			dProt |= ProtBattleIndestructible
		}
		reflectDmg := !faceDown && (dProt.Has(ProtReflectBattleDamage) || sideHasBattleReflectBackrow(st, opp, m.Code, lookup))
		defenders = append(defenders, battleDefender{
			seq:           seq,
			shield:        hasEquip(st, opp, uint32(seq), moonMirrorShield),
			code:          m.Code,
			atk:           atk,
			def:           def,
			faceDown:      faceDown,
			isAttack:      isAttack,
			prot:          dProt,
			reflectDamage: reflectDmg,
			value:         opponentThreatValue(m.Code, opp, uint8(protocol.LocationMZone), uint32(seq), st, lookup),
			critical:      critical,
		})
	}
	slices.SortStableFunc(defenders, func(a, b battleDefender) int {
		if a.critical != b.critical {
			if a.critical {
				return -1
			}
			return 1
		}
		if a.value != b.value {
			if a.value > b.value {
				return -1
			}
			return 1
		}
		iStat := a.atk
		if !a.isAttack {
			iStat = a.def
		}
		jStat := b.atk
		if !b.isAttack {
			jStat = b.def
		}
		return cmp.Compare(jStat, iStat)
	})
	unmodeledDefenders := len(defenders) > 6
	if len(defenders) > 6 {
		defenders = defenders[:6]
	}

	oppLP := st.Players[opp].LP
	if oppLP <= 0 {
		return BattlePlan{Lethal: true}
	}

	nA, nD := len(attackers), len(defenders)
	var outcomes [6][6]battleOutcome
	for ai := 0; ai < nA; ai++ {
		for di := 0; di < nD; di++ {
			outcomes[ai][di] = evaluateBattleOutcome(attackers[ai], defenders[di])
		}
	}

	var bestPlan BattlePlan
	var bestAttacksBuf [6]BattleAttack
	bestAttackLen := 0
	foundLethal := false
	allDefMask := uint32(0)
	if nD > 0 {
		allDefMask = (1 << uint(nD)) - 1
	}

	var currentBuf [6]BattleAttack
	current := currentBuf[:0]
	var dfs func(ai int, aliveMask uint32, curDamage int32, curScore float64, illegalDirectCount int)
	dfs = func(ai int, aliveMask uint32, curDamage int32, curScore float64, illegalDirectCount int) {
		if foundLethal {
			return
		}
		if ai == nA {
			if aliveMask != 0 || unmodeledDefenders {
				if illegalDirectCount > 0 {
					return
				}
			}
			if curDamage >= oppLP {
				bestPlan = BattlePlan{
					Lethal: true,
					Damage: curDamage,
					Score:  curScore,
				}
				bestAttackLen = copy(bestAttacksBuf[:], current)
				foundLethal = true
				return
			}
			if curScore > bestPlan.Score || curScore == bestPlan.Score && curDamage > bestPlan.Damage {
				bestPlan = BattlePlan{
					Damage: curDamage,
					Score:  curScore,
				}
				bestAttackLen = copy(bestAttacksBuf[:], current)
			}
			return
		}
		if illegalDirectCount > 0 && (aliveMask != 0 || unmodeledDefenders) {
			if unmodeledDefenders || !canClearBattleDefenders(ai, nA, nD, aliveMask, &outcomes) {
				return
			}
		}

		// Use a state-dependent upper bound. Normal attackers contribute direct
		// damage only when the remaining attackers can clear every blocker first.
		remDamage, remScore := battleRemainingUpperBoundFast(ai, nD, aliveMask, unmodeledDefenders, attackers, &outcomes)
		upperDamage := curDamage + remDamage
		if upperDamage < oppLP {
			upperScore := curScore + remScore
			if upperScore < bestPlan.Score || upperScore == bestPlan.Score && upperDamage <= bestPlan.Damage {
				return
			}
		}

		a := attackers[ai]
		// Try low-ATK direct attackers first. Direct attacks by monsters without a
		// direct-attack effect are kept only when the other attacks clear every blocker.
		if a.atk > 0 {
			directDamage := a.atk
			if a.prot.Has(ProtOpponentNoBattleDamage) {
				directDamage = 0
			}
			at := BattleAttack{
				AttackerSeq:  a.seq,
				AttackerCode: a.code,
				TargetSeq:    -1,
				Direct:       true,
				Damage:       directDamage,
			}
			current = append(current, at)
			nextIllegalDirect := illegalDirectCount
			if !a.direct {
				nextIllegalDirect++
			}
			dfs(ai+1, aliveMask, curDamage+directDamage, curScore+float64(directDamage)*0.0025, nextIllegalDirect)
			current = current[:len(current)-1]
			if foundLethal {
				return
			}
		}

		// Then attack surviving defenders.
		for di := 0; di < nD; di++ {
			if aliveMask&(1<<uint(di)) == 0 {
				continue
			}
			o := outcomes[ai][di]
			if !o.valid {
				continue
			}
			def := defenders[di]
			at := BattleAttack{
				AttackerSeq:       a.seq,
				AttackerCode:      a.code,
				TargetSeq:         def.seq,
				TargetCode:        def.code,
				Damage:            o.damage,
				DestroyedAttacker: o.destroyAttacker,
				DestroyedDefender: o.destroyDefender,
			}
			nextMask := aliveMask
			if o.destroyDefender {
				nextMask &^= 1 << uint(di)
			}
			current = append(current, at)
			dfs(ai+1, nextMask, curDamage+o.damage, curScore+o.scoreContribution, illegalDirectCount)
			current = current[:len(current)-1]
			if foundLethal {
				return
			}
		}

		// Skipping is always legal and avoids needless crashes.
		dfs(ai+1, aliveMask, curDamage, curScore, illegalDirectCount)
	}

	dfs(0, allDefMask, 0, 0, 0)
	if bestAttackLen > 0 {
		bestPlan.Attacks = orderBattleAttacks(bestAttacksBuf[:bestAttackLen], attackers, defenders)
	}
	return bestPlan
}

func battleRemainingUpperBound(start int, aliveMask uint32, unmodeledDefenders bool, attackers []battleAttacker, outcomes [][]battleOutcome) (int32, float64) {
	var mat [6][6]battleOutcome
	nA := min(len(outcomes), 6)
	nD := 0
	for ai := 0; ai < nA; ai++ {
		if len(outcomes[ai]) > nD {
			nD = min(len(outcomes[ai]), 6)
		}
		copy(mat[ai][:nD], outcomes[ai])
	}
	return battleRemainingUpperBoundFast(start, nD, aliveMask, unmodeledDefenders, attackers, &mat)
}

func battleRemainingUpperBoundFast(start, nD int, aliveMask uint32, unmodeledDefenders bool, attackers []battleAttacker, outcomes *[6][6]battleOutcome) (int32, float64) {
	nA := len(attackers)
	if start >= nA {
		return 0, 0
	}
	remaining := nA - start
	blockers := 0
	for mask := aliveMask; mask != 0; mask &= mask - 1 {
		blockers++
	}
	canDirectNormally := !unmodeledDefenders && (blockers == 0 || (remaining > blockers && canClearBattleDefenders(start, nA, nD, aliveMask, outcomes)))

	var damageBound int32
	var scoreBound float64
	for ai := start; ai < nA; ai++ {
		var bestDamage int32
		var bestScore float64
		for di := 0; di < nD; di++ {
			if aliveMask&(1<<uint(di)) == 0 {
				continue
			}
			outcome := outcomes[ai][di]
			if !outcome.valid {
				continue
			}
			if outcome.damage > bestDamage {
				bestDamage = outcome.damage
			}
			if outcome.scoreContribution > bestScore {
				bestScore = outcome.scoreContribution
			}
		}
		if attackers[ai].direct || canDirectNormally {
			directScore := float64(attackers[ai].atk) * 0.0025
			if attackers[ai].atk > bestDamage {
				bestDamage = attackers[ai].atk
			}
			if directScore > bestScore {
				bestScore = directScore
			}
		}
		damageBound += bestDamage
		scoreBound += bestScore
	}
	return damageBound, scoreBound
}

func augmentBattleDefender(ai, nD int, aliveMask uint32, seen *uint32, matched *[7]int, outcomes *[6][6]battleOutcome) bool {
	for di := 0; di < nD; di++ {
		bit := uint32(1) << uint(di)
		if aliveMask&bit == 0 || *seen&bit != 0 || !outcomes[ai][di].destroyDefender {
			continue
		}
		*seen |= bit
		if matched[di] < 0 || augmentBattleDefender(matched[di], nD, aliveMask, seen, matched, outcomes) {
			matched[di] = ai
			return true
		}
	}
	return false
}

func canClearBattleDefenders(start, nA, nD int, aliveMask uint32, outcomes *[6][6]battleOutcome) bool {
	if aliveMask == 0 {
		return true
	}
	var matched [7]int
	for i := 0; i < nD; i++ {
		matched[i] = -1
	}
	matchedCount := 0
	for ai := start; ai < nA; ai++ {
		seen := uint32(0)
		if augmentBattleDefender(ai, nD, aliveMask, &seen, &matched, outcomes) {
			matchedCount++
		}
	}
	blockerCount := 0
	for mask := aliveMask; mask != 0; mask &= mask - 1 {
		blockerCount++
	}
	return matchedCount == blockerCount
}

func evaluateBattleOutcome(att battleAttacker, def battleDefender) battleOutcome {
	out := evaluateBattleOutcomeByCombat(att, def)
	if out.damage > 0 && (att.prot.Has(ProtOpponentNoBattleDamage) || def.prot.Has(ProtControllerNoBattleDamage)) ||
		out.damage < 0 && (att.prot.Has(ProtControllerNoBattleDamage) || def.prot.Has(ProtOpponentNoBattleDamage)) {
		out.scoreContribution -= float64(out.damage) * 0.0025
		out.damage = 0
	}
	return out
}

func evaluateBattleOutcomeByCombat(att battleAttacker, def battleDefender) battleOutcome {
	a := att.atk
	// Moon Mirror sets the equipped stats only during damage calculation.
	// It never increases a direct attack. A face-down defender flips first.
	if att.shield && !def.shield {
		a = max(def.atk, def.def) + 100
	}
	if def.shield && !att.shield {
		def.atk = max(a, att.def) + 100
		def.def = def.atk
	}
	if !def.isAttack {
		// Defense position (including face-down): compare ATK against DEF.
		d := def.def
		if def.faceDown && d <= 0 {
			d = faceDownDefenseEstimate
		}
		switch {
		case a > d:
			destroyDef := !def.prot.Has(ProtBattleIndestructible)
			dmg := int32(0)
			sc := 0.0
			if att.piercing {
				dmg = a - d
				sc += float64(dmg) * 0.0025
			}
			if destroyDef {
				sc += def.value
			}
			return battleOutcome{
				damage:            dmg,
				destroyDefender:   destroyDef,
				valid:             destroyDef || dmg > 0,
				scoreContribution: sc,
			}
		case a < d:
			// Attacking a higher-DEF monster inflicts recoil damage unless our attacker reflects battle damage to the opponent.
			if att.reflectDamage && !def.reflectDamage {
				dmg := d - a
				sc := float64(dmg) * 0.0025
				return battleOutcome{damage: dmg, destroyAttacker: false, valid: true, scoreContribution: sc}
			}
			sc := -float64(d-a) * 0.0025
			return battleOutcome{damage: -(d - a), destroyAttacker: false, valid: true, scoreContribution: sc}
		default:
			return battleOutcome{valid: false}
		}
	}

	// Attack position: ATK vs ATK, battle damage to the lower side.
	d := def.atk
	switch {
	case a > d:
		destroyDef := !def.prot.Has(ProtBattleIndestructible)
		if def.reflectDamage {
			// Opponent reflects battle damage back to us (e.g. Yubel / Nightmare Pain / Mikanko).
			dmg := -(a - d)
			sc := float64(dmg) * 0.0025
			if destroyDef {
				sc += def.value
			} else {
				// Suiciding LP into an indestructible battle-damage reflector is strictly harmful.
				return battleOutcome{
					damage:            dmg,
					destroyDefender:   false,
					valid:             false,
					scoreContribution: sc - 4.0,
				}
			}
			return battleOutcome{
				damage:            dmg,
				destroyDefender:   destroyDef,
				valid:             true,
				scoreContribution: sc,
			}
		}
		sc := float64(a-d) * 0.0025
		if destroyDef {
			sc += def.value
		}
		return battleOutcome{
			damage:            a - d,
			destroyDefender:   destroyDef,
			valid:             true,
			scoreContribution: sc,
		}
	case a < d:
		destroyAtt := !att.prot.Has(ProtBattleIndestructible)
		if att.reflectDamage && !def.reflectDamage {
			// Our attacker reflects battle damage to the opponent (e.g. Yubel + Nightmare Pain, Mikanko, Loving Defender).
			dmg := d - a
			sc := float64(dmg) * 0.0025
			if destroyAtt {
				sc -= att.value
			}
			return battleOutcome{
				damage:            dmg,
				destroyAttacker:   destroyAtt,
				valid:             true,
				scoreContribution: sc,
			}
		}
		sc := -float64(d-a) * 0.0025
		if destroyAtt {
			sc -= att.value
		}
		return battleOutcome{
			damage:            -(d - a),
			destroyAttacker:   destroyAtt,
			valid:             true,
			scoreContribution: sc,
		}
	default:
		destroyAtt := !att.prot.Has(ProtBattleIndestructible)
		destroyDef := !def.prot.Has(ProtBattleIndestructible)
		valid := destroyDef && (!destroyAtt || def.critical)
		sc := 0.0
		if destroyDef {
			sc += def.value
		}
		if destroyAtt {
			sc -= att.value
		}
		return battleOutcome{
			destroyAttacker:   destroyAtt,
			destroyDefender:   destroyDef,
			valid:             valid,
			scoreContribution: sc,
		}
	}
}

func isCriticalBattleTarget(cd *carddb.CardRecord) bool {
	if cd == nil {
		return false
	}
	return cd.RoleMask.Has(carddb.RoleFloodgate) || cd.RoleMask.Has(carddb.RoleOmniNegate) ||
		cd.RoleMask.Has(carddb.RoleNegate) || cd.RoleMask.Has(carddb.RoleBossPayoff) ||
		cd.Scores[carddb.IdxFloodgate] >= 0.5 || cd.Scores[carddb.IdxOmniNegate] >= 0.5 ||
		cd.Scores[carddb.IdxNegate] >= 0.5 || cd.Scores[carddb.IdxBossPayoff] >= 0.5
}

func orderBattleAttacks(attacks []BattleAttack, attackers []battleAttacker, defenders []battleDefender) []BattleAttack {
	if len(attacks) == 0 {
		return nil
	}
	var atkBySeq [7]int32
	for _, a := range attackers {
		if a.seq < 7 {
			atkBySeq[a.seq] = a.atk
		}
	}
	var defThreat [7]float64
	for _, d := range defenders {
		if d.seq >= 0 && d.seq < 7 {
			defThreat[d.seq] = d.value
		}
	}
	out := make([]BattleAttack, len(attacks))
	copy(out, attacks)
	slices.SortStableFunc(out, func(a, b BattleAttack) int {
		if a.Direct != b.Direct {
			if !a.Direct {
				return -1 // clear blockers first
			}
			return 1
		}
		if !a.Direct {
			var ti, tj float64
			if a.TargetSeq >= 0 && a.TargetSeq < 7 {
				ti = defThreat[a.TargetSeq]
			}
			if b.TargetSeq >= 0 && b.TargetSeq < 7 {
				tj = defThreat[b.TargetSeq]
			}
			if ti != tj {
				if ti > tj {
					return -1
				}
				return 1
			}
		}
		var ai, aj int32
		if a.AttackerSeq < 7 {
			ai = atkBySeq[a.AttackerSeq]
		}
		if b.AttackerSeq < 7 {
			aj = atkBySeq[b.AttackerSeq]
		}
		if ai != aj {
			return cmp.Compare(ai, aj) // lower-ATK attacker first
		}
		return cmp.Compare(a.AttackerSeq, b.AttackerSeq)
	})
	return out
}

package search

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// EvalFeatureIndex enumerates the linear feature vector used by ScoreBoard and Texel tuning.
const (
	FeatLP = iota
	FeatLowLPUrgency
	FeatMonsterBase
	FeatMonsterStat
	FeatMonsterOverlay
	FeatMonsterOmniNegate
	FeatMonsterNegate
	FeatMonsterQuickDisrupt
	FeatMonsterFloodgate
	FeatMonsterBossPayoff
	FeatBackrowBase
	FeatBackrowFaceUpFloodgate
	FeatBackrowFaceUpStarter
	FeatBackrowSetNegate
	FeatBackrowSetOmniNegate
	FeatBackrowSetQuickDisrupt
	FeatBackrowSetFloodgate
	FeatHandBase
	FeatHandTrapReserve
	FeatHandStarter
	FeatHandExtender
	FeatHandBreaker
	FeatGYResource
	FeatDisruptionBucket
	FeatFollowUpBonus
	FeatInteractNegateFollowUp
	FeatInteractBreakerVsBoard
	FeatInteractFloodgateVsBackrow
	FeatInteractLethalPressure
	NumEvalFeatures
)

// EvalFeatureNames provides human-readable names matching EvalFeatureIndex order.
var EvalFeatureNames = [NumEvalFeatures]string{
	"lp",
	"low_lp_urgency",
	"monster_base",
	"monster_stat",
	"monster_overlay",
	"monster_omni_negate",
	"monster_negate",
	"monster_quick_disrupt",
	"monster_floodgate",
	"monster_boss_payoff",
	"backrow_base",
	"backrow_faceup_floodgate",
	"backrow_faceup_starter",
	"backrow_set_negate",
	"backrow_set_omni_negate",
	"backrow_set_quick_disrupt",
	"backrow_set_floodgate",
	"hand_base",
	"hand_trap_reserve",
	"hand_starter",
	"hand_extender",
	"hand_breaker",
	"gy_resource",
	"disruption_bucket",
	"follow_up_bonus",
	"interact_negate_followup",
	"interact_breaker_vs_board",
	"interact_floodgate_vs_backrow",
	"interact_lethal_pressure",
}

// EvalWeights stores offline-tunable linear weights for ScoreBoard.
// Loaded optionally from ./data/eval_weights.json; defaults match the hand-tuned baseline.
type EvalWeights struct {
	Version     int                      `json:"version"`
	GeneratedAt string                   `json:"generated_at,omitempty"`
	Samples     int                      `json:"samples,omitempty"`
	Replays     int                      `json:"replays,omitempty"`
	OptimalK    float64                  `json:"optimal_k,omitempty"`
	BeforeLoss  float64                  `json:"before_loss,omitempty"`
	AfterLoss   float64                  `json:"after_loss,omitempty"`
	Weights     [NumEvalFeatures]float64 `json:"weights"`
}

// DefaultEvalWeights returns the exact baseline weights used by ScoreBoard.
func DefaultEvalWeights() *EvalWeights {
	return &EvalWeights{
		Version:  2,
		OptimalK: 10.0,
		Weights: [NumEvalFeatures]float64{
			FeatLP:                         0.0018,
			FeatLowLPUrgency:               -0.0030,
			FeatMonsterBase:                2.20,
			FeatMonsterStat:                1.0 / 900.0,
			FeatMonsterOverlay:             0.45,
			FeatMonsterOmniNegate:          4.50,
			FeatMonsterNegate:              2.50,
			FeatMonsterQuickDisrupt:        2.40,
			FeatMonsterFloodgate:           3.00,
			FeatMonsterBossPayoff:          2.20,
			FeatBackrowBase:                1.40,
			FeatBackrowFaceUpFloodgate:     3.50,
			FeatBackrowFaceUpStarter:       1.00,
			FeatBackrowSetNegate:           2.40,
			FeatBackrowSetOmniNegate:       3.20,
			FeatBackrowSetQuickDisrupt:     2.00,
			FeatBackrowSetFloodgate:        1.80,
			FeatHandBase:                   1.50,
			FeatHandTrapReserve:            2.20,
			FeatHandStarter:                0.90,
			FeatHandExtender:               0.60,
			FeatHandBreaker:                0.70,
			FeatGYResource:                 0.75,
			FeatDisruptionBucket:           1.20,
			FeatFollowUpBonus:              1.00,
			FeatInteractNegateFollowUp:     1.10,
			FeatInteractBreakerVsBoard:     0.85,
			FeatInteractFloodgateVsBackrow: 1.25,
			FeatInteractLethalPressure:     0.90,
		},
	}
}

var defaultEvalWeightsSingleton = DefaultEvalWeights()

// LoadEvalWeightsIfExists loads ./data/eval_weights.json if present and valid; returns nil otherwise.
// Supports backwards-compatible upgrade from v1 (25-feature) weight files.
func LoadEvalWeightsIfExists(path string) *EvalWeights {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var wire struct {
		Version     int       `json:"version"`
		GeneratedAt string    `json:"generated_at,omitempty"`
		Samples     int       `json:"samples,omitempty"`
		Replays     int       `json:"replays,omitempty"`
		OptimalK    float64   `json:"optimal_k,omitempty"`
		BeforeLoss  float64   `json:"before_loss,omitempty"`
		AfterLoss   float64   `json:"after_loss,omitempty"`
		Weights     []float64 `json:"weights"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil || wire.Version <= 0 || len(wire.Weights) == 0 {
		return nil
	}
	w := DefaultEvalWeights()
	w.Version = wire.Version
	w.GeneratedAt = wire.GeneratedAt
	w.Samples = wire.Samples
	w.Replays = wire.Replays
	if wire.OptimalK > 0 {
		w.OptimalK = wire.OptimalK
	}
	w.BeforeLoss = wire.BeforeLoss
	w.AfterLoss = wire.AfterLoss
	nonZero := false
	for i := 0; i < len(wire.Weights) && i < NumEvalFeatures; i++ {
		v := wire.Weights[i]
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
		w.Weights[i] = v
		if v != 0 {
			nonZero = true
		}
	}
	if !nonZero {
		return nil
	}
	return w
}

// SaveEvalWeights writes EvalWeights as formatted JSON.
func SaveEvalWeights(path string, w *EvalWeights) error {
	if w == nil {
		w = DefaultEvalWeights()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// ExtractBoardFeatures computes the linear feature difference (perspective - opponent)
// plus fixed tactical terms (stranded hand traps, clogged 5th S/T, Nibiru guard, clear-board lethal).
// If st is a terminal win/loss state, terminal=true and fixedBias holds +/-10000 (or 0 for draw).
func ExtractBoardFeatures(st *state.BoardState, perspective uint8, lookup *CardLookup) (feats [NumEvalFeatures]float64, fixedBias float64, terminal bool) {
	if st == nil {
		return feats, 0, true
	}
	me := perspective & 0x1
	opp := 1 - me

	if st.Winner >= 0 {
		if uint8(st.Winner) == me {
			return feats, 10000.0, true
		}
		if uint8(st.Winner) == opp {
			return feats, -10000.0, true
		}
		return feats, 0.0, true
	}

	accumulateSide := func(player uint8, sign float64) {
		ps := &st.Players[player]

		// 1. Life points (non-linear urgency below 2500 LP)
		lp := float64(ps.LP)
		if lp < 0 {
			lp = 0
		}
		feats[FeatLP] += sign * lp
		if lp < 2500 {
			feats[FeatLowLPUrgency] += sign * (2500 - lp)
		}

		// 2. Monster Zone presence
		for _, m := range ps.MZone {
			if m == nil {
				continue
			}
			cd := lookup.Get(m.Code)
			atk := float64(m.Attack)
			def := float64(m.Defense)
			if atk == 0 && cd != nil && cd.ATK > 0 {
				atk = float64(cd.ATK)
			}
			if def == 0 && cd != nil && cd.DEF > 0 {
				def = float64(cd.DEF)
			}
			stat := atk
			if (m.Position & protocol.PosDefense) != 0 {
				stat = def * 0.75
			}
			faceDown := (m.Position&protocol.PosFaceDown) != 0 || ((m.Position&protocol.PosFaceUp) == 0 && !m.Public)
			isToken := (m.Type & protocol.TypeToken) != 0
			if !isToken && cd != nil && (cd.Type&protocol.TypeToken) != 0 {
				isToken = true
			}
			scale := sign
			if faceDown {
				scale *= 0.65
			}
			if isToken {
				// Temporary / bare Tokens (e.g. Battle Eagle Tokens, Swordsoul Token) are combo fodder,
				// not permanent end-board bosses; heavily discount their raw body value.
				scale *= 0.20
			}
			feats[FeatMonsterBase] += scale
			feats[FeatMonsterStat] += scale * stat
			feats[FeatMonsterOverlay] += scale * float64(m.OverlayCount)
			if cd != nil && !faceDown && !isToken {
				isPureHT := (cd.RoleMask.Has(carddb.RoleHandTrap) || cd.Scores[carddb.IdxHandTrap] >= 0.5) &&
					!cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender|carddb.RoleBossPayoff) &&
					cd.Scores[carddb.IdxStarter] < 0.5 && cd.Scores[carddb.IdxExtender] < 0.5 &&
					cd.Scores[carddb.IdxBossPayoff] < 0.5 && cd.ATK <= 1200
				if !isPureHT {
					negMultiplier := 1.0
					bossMultiplier := 1.0
					if (cd.Type&protocol.TypeXyz) != 0 && m.OverlayCount == 0 {
						negMultiplier = 0.35
					}
					// Counter-gated negates (e.g. Jizukiru removing 3 Kaiju Counters) are offline when
					// no counter-generating card is face-up on field.
					counterGated := isCounterGatedNegate(cd)
					if counterGated && !hasFaceUpCounterGenerator(ps, lookup) {
						negMultiplier = 0.0
						bossMultiplier = 0.25
					} else if isAttributeGYGatedNegate(cd, ps, lookup) {
						negMultiplier = 0.0
					}
					omniNeg := cd.Scores[carddb.IdxOmniNegate]
					if omniNeg > 0 && isSpellTrapOnlyNegate(cd) {
						// Spell/Trap-only negates (e.g. Adamancipator Risen - Dragite) already count in FeatMonsterNegate
						// and must not be double-counted as full monster+S/T omni-negates like Baronne de Fleur.
						omniNeg = 0
					}
					effNeg := cd.Scores[carddb.IdxNegate]
					if effNeg < 0.5 && omniNeg < 0.5 && cd.Scores[carddb.IdxQuickDisruption] < 0.5 &&
						!counterGated && cd.HasTextFlag(carddb.TextFlagEffectBecomes) {
						effNeg = 0.85
					}
					feats[FeatMonsterOmniNegate] += scale * omniNeg * negMultiplier
					feats[FeatMonsterNegate] += scale * effNeg * negMultiplier
					feats[FeatMonsterQuickDisrupt] += scale * cd.Scores[carddb.IdxQuickDisruption] * negMultiplier
					feats[FeatMonsterFloodgate] += scale * cd.Scores[carddb.IdxFloodgate]
					feats[FeatMonsterBossPayoff] += scale * cd.Scores[carddb.IdxBossPayoff] * bossMultiplier
					// Credit recurring Standby-Phase Deck summoners (e.g. Kashtira Shangri-Ira) and
					// End-Phase searchers (e.g. Sky Striker Ace - Shizuku) whose triggers fire outside the Main Phase window.
					if cd.HasTextFlag(carddb.TextFlagStandbySummon) {
						fixedBias += scale * 2.2
					} else if st.Turn <= 1 && cd.HasTextFlag(carddb.TextFlagEndPhaseAdd) {
						fixedBias += scale * 2.0
					}
				} else if cd.ATK <= 1000 {
					// Pure hand traps (Ash/Veiler/Purulia/Fuwalos) stranded on field lose their hand-only negate and waste Normal Summon.
					fixedBias -= scale * 3.8
				}
			}
		}
		// Tiny Extra Deck resource conservation tie-breaker (+0.25/card) so MCTS never burns extra
		// Link-1 / Extra Deck slots (e.g. Kagari -> Hayate -> Shizuku on Turn 1) for zero board gain.
		if len(ps.Extra) > 0 {
			ex := len(ps.Extra)
			if ex > 15 {
				ex = 15
			}
			fixedBias += sign * float64(ex) * 0.25
		}

		// 3. Spell/Trap Zone presence (with diminishing returns for duplicate/clogged backrow)
		setCount := 0
		var seenCodes [5]uint32
		seenN := 0
		for _, s := range ps.SZone {
			if s == nil {
				continue
			}
			cd := lookup.Get(s.Code)
			if cd == nil {
				feats[FeatBackrowBase] += sign
				continue
			}
			if (s.Position & protocol.PosFaceUp) != 0 {
				feats[FeatBackrowBase] += sign
				feats[FeatBackrowFaceUpFloodgate] += sign * cd.Scores[carddb.IdxFloodgate]
				feats[FeatBackrowFaceUpStarter] += sign * cd.Scores[carddb.IdxStarter]
			} else {
				setCount++
				if setCount >= 5 {
					// Locking all 5 S/T zones prevents activating Spells.
					fixedBias += sign * (-1.5)
					continue
				}
				mult := sign
				// Returnia cannot be activated alongside a face-down or
				// non-Exosister monster. Don't bank its interruption twice.
				if s.Code == returnia && !sisterOnly(ps) {
					mult *= 0.15
				}
				if s.Code != 0 {
					dup := false
					for i := 0; i < seenN; i++ {
						if seenCodes[i] == s.Code {
							dup = true
							break
						}
					}
					if dup {
						mult *= 0.55
					} else if seenN < len(seenCodes) {
						seenCodes[seenN] = s.Code
						seenN++
					}
				}
				if setCount == 4 {
					mult *= 0.50
				}
				feats[FeatBackrowBase] += mult
				feats[FeatBackrowSetNegate] += mult * cd.Scores[carddb.IdxNegate]
				feats[FeatBackrowSetOmniNegate] += mult * cd.Scores[carddb.IdxOmniNegate]
				setQuick := cd.Scores[carddb.IdxQuickDisruption]
				if (cd.Type & protocol.TypeTrap) != 0 {
					// Engine/summon/tutor Traps (e.g. Welcome Labrynth, Big Welcome, Revolt, Superfactorial,
					// Branded Banishment) are live opponent-turn plays once Set face-down, unlike in hand.
					engineScore := math.Max(cd.Scores[carddb.IdxStarter], math.Max(cd.Scores[carddb.IdxExtender], cd.Scores[carddb.IdxBossPayoff]))
					if engineQuick := 0.85 * engineScore; engineQuick > setQuick {
						setQuick = engineQuick
					}
					if setQuick < 0.35 && cd.Scores[carddb.IdxNegate] < 0.3 && cd.Scores[carddb.IdxOmniNegate] < 0.3 && cd.Scores[carddb.IdxFloodgate] < 0.3 {
						setQuick = 0.35
					}
				}
				feats[FeatBackrowSetQuickDisrupt] += mult * setQuick
				feats[FeatBackrowSetFloodgate] += mult * cd.Scores[carddb.IdxFloodgate]
			}
		}

		// 4. Hand advantage + HandTrap reserve
		for _, h := range ps.Hand {
			cd := lookup.Get(h.Code)
			isUnsetOnlyTrap := cd != nil && (cd.Type&protocol.TypeTrap) != 0 &&
				!cd.RoleMask.Has(carddb.RoleHandTrap) && cd.Scores[carddb.IdxHandTrap] < 0.5 &&
				!strings.Contains(cd.LowerDesc(), "from your hand")
			if isUnsetOnlyTrap {
				// A normal Trap stranded in hand cannot be activated on the opponent's turn until Set.
				feats[FeatHandBase] += sign * 0.65
				continue
			}
			feats[FeatHandBase] += sign
			if cd != nil {
				feats[FeatHandTrapReserve] += sign * cd.Scores[carddb.IdxHandTrap]
				feats[FeatHandStarter] += sign * cd.Scores[carddb.IdxStarter]
				feats[FeatHandExtender] += sign * cd.Scores[carddb.IdxExtender]
				feats[FeatHandBreaker] += sign * cd.Scores[carddb.IdxBoardBreaker]
			}
		}

		// 5. GY resources (capped at raw feature sum 8.0, matching default 6.0 / 0.75)
		gyRaw := 0.0
		hasGYReserve := false
		for _, g := range ps.Grave {
			if cd := lookup.Get(g.Code); cd != nil {
				gyRaw += cd.Scores[carddb.IdxGYResource]
				if cd.Scores[carddb.IdxGYResource] >= 0.5 || lookup.Protection(g.Code).Has(ProtGYFloater) {
					hasGYReserve = true
				}
			}
		}
		if gyRaw > 8.0 {
			gyRaw = 8.0
		}
		feats[FeatGYResource] += sign * gyRaw

		// 6. Interruption diversity
		buckets := countDisruptionBuckets(ps, lookup)
		if buckets > 4 {
			buckets = 4
		}
		feats[FeatDisruptionBucket] += sign * float64(buckets)

		// 7. Turn-3+ follow-up reserve alongside an active board
		if st.Turn >= 3 && hasActiveBoard(ps) {
			hasUnspentStarter := false
			for _, h := range ps.Hand {
				if cd := lookup.Get(h.Code); cd != nil && cd.Scores[carddb.IdxStarter] >= 0.5 && st.ActivatedThisTurn[h.Code] == 0 {
					hasUnspentStarter = true
					break
				}
			}
			switch {
			case hasUnspentStarter && hasGYReserve:
				feats[FeatFollowUpBonus] += sign * 2.0
			case hasUnspentStarter || hasGYReserve:
				feats[FeatFollowUpBonus] += sign * 1.0
			}
		}
	}

	accumulateSide(me, 1.0)
	accumulateSide(opp, -1.0)

	// End-board protection & board-wipe resilience (symmetric for both players).
	fixedBias += endBoardProtectionAndWipeBias(st, me, lookup)
	fixedBias -= endBoardProtectionAndWipeBias(st, opp, lookup)

	// Turn-1 Nibiru over-extension guard: caution against a fifth summon without a monster negate.
	if st.Turn == 1 && st.TurnPlayer == me && st.SelfSummonsThisTurn >= 4 {
		ps := &st.Players[me]
		if !hasLiveMonsterNegate(ps, lookup) {
			if countLiveInterruptions(ps, lookup) >= 2 {
				fixedBias -= 1.5
			}
			if st.SelfSummonsThisTurn >= 5 {
				exposed := 0
				for _, m := range ps.MZone {
					if m != nil && isFaceUpFieldCard(m) && !lookup.Protection(m.Code).Has(ProtUnaffected) {
						exposed++
					}
				}
				if exposed >= 2 {
					fixedBias -= 1.1
				}
			}
		}
	}

	// 8. Nonlinear pairwise interaction features (synergies between disruption, follow-up, breakers, and lethal pressure).
	accumulateInteractions := func(player uint8, sign float64) {
		ps := &st.Players[player]
		oppPS := &st.Players[1-player]
		negates := 0.0
		floodgates := 0.0
		myATKSum := 0.0
		for _, m := range ps.MZone {
			if m == nil || !isFaceUpFieldCard(m) {
				continue
			}
			myATKSum += float64(effectiveATK(m, lookup))
			if cd := lookup.Get(m.Code); cd != nil && !isStrandedFieldHandTrap(cd) {
				negates += cd.Scores[carddb.IdxOmniNegate] + 0.7*cd.Scores[carddb.IdxNegate]
				floodgates += cd.Scores[carddb.IdxFloodgate]
			}
		}
		for _, s := range ps.SZone {
			if s == nil {
				continue
			}
			if cd := lookup.Get(s.Code); cd != nil {
				negates += 0.6 * (cd.Scores[carddb.IdxOmniNegate] + cd.Scores[carddb.IdxNegate])
				if (s.Position & protocol.PosFaceUp) != 0 {
					floodgates += cd.Scores[carddb.IdxFloodgate]
				}
			}
		}
		followUp := 0.0
		breakers := 0.0
		for _, h := range ps.Hand {
			if cd := lookup.Get(h.Code); cd != nil {
				if (cd.Type&protocol.TypeTrap) != 0 && !cd.RoleMask.Has(carddb.RoleHandTrap) &&
					cd.Scores[carddb.IdxHandTrap] < 0.5 && !strings.Contains(cd.LowerDesc(), "from your hand") {
					continue
				}
				followUp += cd.Scores[carddb.IdxStarter] + 0.5*cd.Scores[carddb.IdxExtender]
				breakers += cd.Scores[carddb.IdxBoardBreaker]
			}
		}
		oppMonCount := 0.0
		for _, om := range oppPS.MZone {
			if om != nil {
				oppMonCount++
			}
		}
		oppBackrowCount := 0.0
		for _, os := range oppPS.SZone {
			if os != nil {
				oppBackrowCount++
			}
		}
		// Negates x Follow-Up (capped for stability)
		if negates > 3.0 {
			negates = 3.0
		}
		if followUp > 2.5 {
			followUp = 2.5
		}
		feats[FeatInteractNegateFollowUp] += sign * math.Sqrt(negates*followUp)
		// Board Breakers in hand x Opponent Monster Presence
		if breakers > 2.5 {
			breakers = 2.5
		}
		if oppMonCount > 4.0 {
			oppMonCount = 4.0
		}
		feats[FeatInteractBreakerVsBoard] += sign * math.Sqrt(breakers*oppMonCount)
		// Active Floodgate x Low Opponent Backrow
		if floodgates > 2.0 {
			floodgates = 2.0
		}
		if floodgates > 0 && oppBackrowCount <= 1.0 {
			feats[FeatInteractFloodgateVsBackrow] += sign * floodgates * (1.2 - 0.35*oppBackrowCount)
		}
		// Lethal Pressure: total ATK relative to opponent remaining LP on Turn 2+
		if st.Turn >= 2 && oppPS.LP > 0 && myATKSum > 0 {
			ratio := myATKSum / float64(oppPS.LP)
			if ratio > 1.5 {
				ratio = 1.5
			}
			feats[FeatInteractLethalPressure] += sign * ratio
		}
	}
	accumulateInteractions(me, 1.0)
	accumulateInteractions(opp, -1.0)

	// Lethal board potential: steer MP1/BP rollouts toward assembling exact lethal (and denying opp lethal).
	if st.Turn >= 2 && (st.Phase == protocol.PhaseMain1 || st.Phase == protocol.PhaseBattleStart || st.Phase == protocol.PhaseBattleStep || st.Phase == protocol.PhaseBattle) {
		if st.TurnPlayer == me && hasClearBoardLethal(st, me, lookup) {
			fixedBias += 12.0
		} else if st.TurnPlayer == opp && incomingLethal(st, me, lookup) {
			fixedBias -= 30.0
		}
	}

	return feats, fixedBias, false
}

// endBoardProtectionAndWipeBias rewards resilient end-board protection layers (indestructible,
// untargetable, unaffected, GY floaters, and S/T or Omni-negate anchors) and penalizes
// board-wipe exposure (unprotected ATK-position clusters into Lightning Storm, all-in fragile
// monster boards with zero follow-up, and unprotected 3+ set backrow into Duster/Storm).
func endBoardProtectionAndWipeBias(st *state.BoardState, player uint8, lookup *CardLookup) float64 {
	if st == nil {
		return 0
	}
	ps := &st.Players[player&0x1]
	bias := 0.0

	faceUpMonsters := 0
	fragileMonsters := 0
	exposedATKMonsters := 0
	monsterDisrupt := 0
	hasSTOrOmniNegate := false

	for _, m := range ps.MZone {
		if m == nil || !isFaceUpFieldCard(m) {
			continue
		}
		faceUpMonsters++
		cd := lookup.Get(m.Code)
		prot := lookup.Protection(m.Code)
		eff := lookup.MonsterEffects(m.Code)

		// 1. Self-board protection value per face-up monster.
		pBonus := 0.0
		if prot.Has(ProtUnaffected) {
			pBonus += 1.60
		} else {
			if prot.Has(ProtEffectIndestructible) {
				pBonus += 0.95
			}
			if prot.Has(ProtUntargetable) {
				pBonus += 0.65
			}
			if prot.Has(ProtTrapImmune) {
				pBonus += 0.35
			}
		}
		if prot.Has(ProtGYFloater) {
			pBonus += 0.55
		}
		if eff.Has(EffSelfDodgeTagOut) {
			pBonus += 0.50
		}
		if pBonus > 2.40 {
			pBonus = 2.40
		}
		bias += pBonus

		isWipeResilient := prot.Has(ProtUnaffected) || prot.Has(ProtEffectIndestructible) || prot.Has(ProtGYFloater) || eff.Has(EffSelfDodgeTagOut)
		if !isWipeResilient {
			fragileMonsters++
		}

		isLink := cd != nil && (cd.Type&protocol.TypeLink) != 0
		def := m.Defense
		if def == 0 && cd != nil && cd.DEF > 0 {
			def = cd.DEF
		}
		if !isLink && (m.Position&protocol.PosFaceUpAttack) != 0 && !prot.Has(ProtUnaffected) && !prot.Has(ProtEffectIndestructible) && !eff.Has(EffSelfDodgeTagOut) && def >= 1000 {
			exposedATKMonsters++
		}

		if cd != nil {
			xyzDry := (cd.Type&protocol.TypeXyz) != 0 && m.OverlayCount == 0
			if !xyzDry {
				hasNegate := cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 || eff.Has(EffNegateMonster|EffNegateSpellTrap)
				hasBreak := cd.Scores[carddb.IdxBoardBreaker] >= 0.5 || cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.RoleMask.Has(carddb.RoleBoardBreaker) || eff.Has(EffNonDestructRemoval|EffControlSteal)
				hasOTKBody := effectiveATK(m, lookup) >= 2800 &&
					(cd.Scores[carddb.IdxBossPayoff] >= 0.5 || (cd.Type&(protocol.TypeLink|protocol.TypeSynchro|protocol.TypeXyz|protocol.TypeFusion)) != 0)
				if cd.Scores[carddb.IdxOmniNegate] >= 0.5 || eff.Has(EffNegateSpellTrap) {
					hasSTOrOmniNegate = true
					monsterDisrupt++
				} else if cd.Scores[carddb.IdxNegate] >= 0.5 || cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || eff.Has(EffNegateMonster) {
					monsterDisrupt++
				}
				// Reward complete multi-role boss monsters (negate + board break + OTK finisher body).
				if hasNegate && hasBreak {
					bias += 0.75
				}
				if (hasNegate || hasBreak) && hasOTKBody {
					bias += 0.55
				}
				// Reward effect-activation locks (e.g. Abyss Dweller, Knightmare Gryphon, TY-PHON).
				if prot.Has(ProtActivationLock) {
					bias += 1.15
					monsterDisrupt++
				}
				// Reward summon-lock and Macro-redirect monsters (e.g. Winda, Arise-Heart, Dark Law, Barrier Statues).
				if eff.Has(EffSummonLock) {
					bias += 1.25
					monsterDisrupt++
				}
				if eff.Has(EffMacroRedirect) {
					bias += 1.15
					monsterDisrupt++
				}
				// Reward GY disruption and battle-phase lock/trick monsters on board.
				if eff.Has(EffGYDisruption) {
					bias += 0.55
					monsterDisrupt++
				}
				if eff.Has(EffBattleTrickOrLock) {
					bias += 0.40
				}
				// Reward board-wide destruction shields (e.g. Dingirsu, Stardust Dragon) as wipe protection anchors.
				if prot.Has(ProtBoardDestroyShield) {
					hasSTOrOmniNegate = true
					bias += 0.85
				}
			}
		}
	}

	setBackrow := 0
	totalBackrow := 0
	defensiveBackrowBonus := 0.0
	for _, s := range ps.SZone {
		if s == nil {
			continue
		}
		totalBackrow++
		faceUpST := (s.Position & protocol.PosFaceUp) != 0
		if !faceUpST {
			setBackrow++
		}
		stEff := lookup.MonsterEffects(s.Code)
		if faceUpST {
			stProt := lookup.Protection(s.Code)
			if stProt.Has(ProtActivationLock) {
				bias += 0.95
			}
			if stProt.Has(ProtBoardDestroyShield) || stEff.Has(EffBoardProtectST) {
				hasSTOrOmniNegate = true
				bias += 0.75
			}
			if stEff.Has(EffFloodgateST | EffSummonLock | EffMacroRedirect) {
				bias += 1.05
			}
		} else {
			// Set Spell/Trap backrow anchors (Counter Traps, board-protection traps, battle traps, Quick-Play disruption).
			if stEff.Has(EffCounterNegate) {
				hasSTOrOmniNegate = true
				bias += 0.90
			} else if stEff.Has(EffBoardProtectST) {
				hasSTOrOmniNegate = true
				bias += 0.75
			} else if stEff.Has(EffBattleST | EffBackrowRemoval | EffGYDisruption | EffFloodgateST) {
				defensiveBackrowBonus += 0.35
			}
		}
		if cd := lookup.Get(s.Code); cd != nil {
			if cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 {
				hasSTOrOmniNegate = true
			}
		}
	}
	if defensiveBackrowBonus > 1.05 {
		defensiveBackrowBonus = 1.05
	}
	bias += defensiveBackrowBonus

	// 2. Board-wipe negate / destruction-shield anchor bonus when protecting a multi-card end board.
	if hasSTOrOmniNegate && (faceUpMonsters >= 2 || totalBackrow >= 2) {
		bias += 1.10
	}

	// 3. Lightning Storm (Attack Position) exposure penalty when no Battle Phase remains.
	noBattleWindow := st.TurnPlayer == (player&0x1) && (st.Turn == 1 || st.Phase == protocol.PhaseMain2)
	if noBattleWindow && exposedATKMonsters >= 2 && !hasSTOrOmniNegate {
		pen := 0.65 * float64(exposedATKMonsters-1)
		if pen > 2.20 {
			pen = 2.20
		}
		bias -= pen
	}

	// 4. All-in fragile monster board penalty (Raigeki / Dark Hole / Evenly with zero backup/follow-up).
	hasBackup := false
	handTraps := 0
	for _, h := range ps.Hand {
		if cd := lookup.Get(h.Code); cd != nil {
			if cd.Scores[carddb.IdxHandTrap] >= 0.5 || cd.RoleMask.Has(carddb.RoleHandTrap) {
				handTraps++
				hasBackup = true
			}
			if cd.Scores[carddb.IdxStarter] >= 0.5 || cd.RoleMask.Has(carddb.RoleStarter) {
				hasBackup = true
			}
		}
	}
	if !hasBackup {
		for _, g := range ps.Grave {
			if cd := lookup.Get(g.Code); cd != nil && (cd.Scores[carddb.IdxGYResource] >= 0.5 || lookup.Protection(g.Code).Has(ProtGYFloater)) {
				hasBackup = true
				break
			}
		}
	}
	if fragileMonsters >= 3 && !hasSTOrOmniNegate && !hasBackup {
		bias -= 1.35
	}

	// 5. Backrow-wipe (Harpie's Feather Duster / Lightning Storm S&T) exposure penalty.
	if setBackrow >= 3 && !hasSTOrOmniNegate && monsterDisrupt == 0 && handTraps == 0 {
		bias -= 0.95
	}

	return bias
}

func isCounterGatedNegate(cd *carddb.CardRecord) bool {
	return cd.HasTextFlag(carddb.TextFlagCounterGatedNegate)
}

func isSpellTrapOnlyNegate(cd *carddb.CardRecord) bool {
	if cd == nil || cd.Desc == "" {
		return false
	}
	ld := cd.LowerDesc()
	if strings.Contains(ld, "monster effect") || strings.Contains(ld, "when a card or effect is activated") ||
		strings.Contains(ld, "when your opponent activates a card or effect") {
		return false
	}
	return strings.Contains(ld, "activates a spell/trap") ||
		strings.Contains(ld, "activates a spell card") ||
		strings.Contains(ld, "activates a trap card")
}

// isAttributeGYGatedNegate returns true when a monster's negate explicitly requires a specific
// Attribute monster in its controller's GY (e.g. Dragite requiring a WATER monster in GY) and none is present.
func isAttributeGYGatedNegate(cd *carddb.CardRecord, ps *state.PlayerState, lookup *CardLookup) bool {
	if cd == nil || ps == nil || cd.Desc == "" {
		return false
	}
	ld := cd.LowerDesc()
	var reqAttr uint32
	switch {
	case strings.Contains(ld, "while a water monster is in your gy"):
		reqAttr = protocol.AttributeWater
	case strings.Contains(ld, "while a fire monster is in your gy"):
		reqAttr = protocol.AttributeFire
	case strings.Contains(ld, "while a wind monster is in your gy"):
		reqAttr = protocol.AttributeWind
	case strings.Contains(ld, "while an earth monster is in your gy"):
		reqAttr = protocol.AttributeEarth
	case strings.Contains(ld, "while a light monster is in your gy"):
		reqAttr = protocol.AttributeLight
	case strings.Contains(ld, "while a dark monster is in your gy"):
		reqAttr = protocol.AttributeDark
	default:
		return false
	}
	for _, g := range ps.Grave {
		if (g.Attribute & reqAttr) != 0 {
			return false
		}
		if lookup != nil && g.Code != 0 {
			if gcd := lookup.Get(g.Code); gcd != nil && (gcd.Type&protocol.TypeMonster) != 0 && (gcd.Attribute&reqAttr) != 0 {
				return false
			}
		}
	}
	return true
}

func hasFaceUpCounterGenerator(ps *state.PlayerState, lookup *CardLookup) bool {
	if ps == nil || lookup == nil {
		return false
	}
	for _, m := range ps.MZone {
		if m != nil && m.Code != 0 && isFaceUpFieldCard(m) && lookup.Get(m.Code).HasTextFlag(carddb.TextFlagCounterGenerator) {
			return true
		}
	}
	for _, s := range ps.SZone {
		if s != nil && s.Code != 0 && isFaceUpFieldCard(s) && lookup.Get(s.Code).HasTextFlag(carddb.TextFlagCounterGenerator) {
			return true
		}
	}
	return false
}

// taperedFeatureMultiplier returns a smooth phase-conditioned multiplier for feature idx
// across Turn-1 setup, Turn-2/3 board-breaking, and Turn-4+ grind/late game.
func taperedFeatureMultiplier(turn int, idx int) float64 {
	if turn <= 1 {
		switch idx {
		case FeatMonsterOmniNegate, FeatMonsterNegate, FeatMonsterQuickDisrupt,
			FeatBackrowSetNegate, FeatBackrowSetOmniNegate, FeatHandTrapReserve, FeatDisruptionBucket:
			return 1.12
		case FeatLP, FeatLowLPUrgency:
			return 0.85
		}
	} else if turn == 2 || turn == 3 {
		switch idx {
		case FeatHandBreaker, FeatInteractBreakerVsBoard, FeatMonsterStat, FeatInteractLethalPressure:
			return 1.15
		}
	} else if turn >= 4 {
		switch idx {
		case FeatHandBase, FeatGYResource, FeatFollowUpBonus, FeatInteractNegateFollowUp, FeatLP, FeatLowLPUrgency:
			return 1.15
		}
	}
	return 1.0
}

// ScoreBoardWithWeights evaluates st using explicit EvalWeights (or DefaultEvalWeights if w is nil).
func ScoreBoardWithWeights(st *state.BoardState, perspective uint8, lookup *CardLookup, w *EvalWeights) float64 {
	feats, fixedBias, terminal := ExtractBoardFeatures(st, perspective, lookup)
	if terminal {
		return fixedBias
	}
	if w == nil {
		w = defaultEvalWeightsSingleton
	}
	turn := 1
	if st != nil && st.Turn > 0 {
		turn = st.Turn
	}
	score := fixedBias
	for i := 0; i < NumEvalFeatures; i++ {
		score += feats[i] * w.Weights[i] * taperedFeatureMultiplier(turn, i)
	}
	return score
}

// ScoreBoardWithWeightsAndBelief blends the 29-weight linear board evaluator with the optional
// Phase 4 pure-Go GBDT leaf evaluator: V(s) = (1 - alpha)*V_linear(s) + alpha*V_GBDT(s).
// Terminal states always return +/-10000 immediately. Never inspects unrevealed opponent cards.
func ScoreBoardWithWeightsAndBelief(
	st *state.BoardState,
	perspective uint8,
	lookup *CardLookup,
	w *EvalWeights,
	belief *BeliefTracker,
	gbdtBlend float64,
) float64 {
	feats, fixedBias, terminal := ExtractBoardFeatures(st, perspective, lookup)
	if terminal {
		return fixedBias
	}
	if w == nil {
		w = defaultEvalWeightsSingleton
	}
	turn := 1
	if st != nil && st.Turn > 0 {
		turn = st.Turn
	}
	linear := fixedBias
	for i := 0; i < NumEvalFeatures; i++ {
		linear += feats[i] * w.Weights[i] * taperedFeatureMultiplier(turn, i)
	}
	if lookup == nil || lookup.GBDTModel == nil || gbdtBlend < 0 {
		return linear
	}
	alpha := gbdtBlend
	if alpha == 0 {
		alpha = defaultGBDTBlend
	}
	if alpha > 1.0 {
		alpha = 1.0
	}
	gFeats := ExtractVisibleGBDTFeatures(st, perspective, lookup, belief)
	gbdtScore := lookup.GBDTModel.PredictScore(&gFeats)
	// Preserve exact anti-symmetry on public/open boards (when neither player has private hand cards).
	if st != nil && len(st.Players[0].Hand) == 0 && len(st.Players[1].Hand) == 0 && belief == nil {
		oppFeats := ExtractVisibleGBDTFeatures(st, 1-(perspective&0x1), lookup, nil)
		gbdtScore = 0.5 * (gbdtScore - lookup.GBDTModel.PredictScore(&oppFeats))
	}
	return (1.0-alpha)*linear + alpha*gbdtScore
}

// EvalSample is one labeled board snapshot extracted from a completed replay for Texel tuning.
type EvalSample struct {
	Features  [NumEvalFeatures]float64
	FixedBias float64
	Outcome   float64 // 1.0 = perspective won, 0.0 = perspective lost, 0.5 = draw
}

// TuneConfig configures offline Texel-style logistic weight optimization.
type TuneConfig struct {
	Epochs    int     // Number of gradient-descent passes (default 400)
	LearnRate float64 // Base step size for normalized updates (default 0.08)
	L2Anchor  float64 // L2 pull toward DefaultEvalWeights to prevent overfitting (default 0.02)
	MinScale  float64 // Minimum multiplier relative to default weight magnitude (default 0.25)
	MaxScale  float64 // Maximum multiplier relative to default weight magnitude (default 2.50)
}

func sigmoid(x float64) float64 {
	if x >= 40 {
		return 1.0
	}
	if x <= -40 {
		return 0.0
	}
	return 1.0 / (1.0 + math.Exp(-x))
}

func brierLoss(samples []EvalSample, w [NumEvalFeatures]float64, k float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	invK := 1.0 / k
	var sum float64
	for i := range samples {
		s := samples[i].FixedBias
		for j := 0; j < NumEvalFeatures; j++ {
			s += samples[i].Features[j] * w[j]
		}
		p := sigmoid(s * invK)
		diff := p - samples[i].Outcome
		sum += diff * diff
	}
	return sum / float64(len(samples))
}

// findOptimalK performs a coarse-to-fine 1D search for the logistic scale K minimizing Brier loss.
func findOptimalK(samples []EvalSample, w [NumEvalFeatures]float64) float64 {
	bestK := 10.0
	bestLoss := brierLoss(samples, w, bestK)
	for _, cand := range []float64{2.0, 4.0, 6.0, 8.0, 10.0, 14.0, 18.0, 25.0, 35.0} {
		if l := brierLoss(samples, w, cand); l < bestLoss {
			bestLoss = l
			bestK = cand
		}
	}
	step := bestK * 0.25
	for iter := 0; iter < 12; iter++ {
		improved := false
		for _, delta := range []float64{-step, step} {
			cand := bestK + delta
			if cand < 0.5 {
				continue
			}
			if l := brierLoss(samples, w, cand); l < bestLoss {
				bestLoss = l
				bestK = cand
				improved = true
			}
		}
		if !improved {
			step *= 0.5
		}
	}
	return bestK
}

// TuneEvalWeights optimizes EvalWeights via L2-regularized Texel tuning (Brier loss on sigmoid(score/K)).
// Runs 100% offline on CPU in pure Go with zero external dependencies.
func TuneEvalWeights(samples []EvalSample, replays int, cfg TuneConfig) *EvalWeights {
	base := DefaultEvalWeights()
	if len(samples) == 0 {
		return base
	}
	if cfg.Epochs <= 0 {
		cfg.Epochs = 400
	}
	if cfg.LearnRate <= 0 {
		cfg.LearnRate = 0.08
	}
	if cfg.L2Anchor < 0 {
		cfg.L2Anchor = 0.02
	}
	if cfg.MinScale <= 0 {
		cfg.MinScale = 0.25
	}
	if cfg.MaxScale <= 0 {
		cfg.MaxScale = 2.50
	}

	w0 := base.Weights
	k := findOptimalK(samples, w0)
	beforeLoss := brierLoss(samples, w0, k)

	// Optimize in dimensionless relative coordinates u[j] = w[j] / w0[j] (so LP=0.0018 and Monster=2.2 share scale).
	var u [NumEvalFeatures]float64
	for j := 0; j < NumEvalFeatures; j++ {
		u[j] = 1.0
	}

	// Precompute RMS feature magnitude scaled by w0[j] for stable per-coordinate step sizes.
	var featRMS [NumEvalFeatures]float64
	for i := range samples {
		for j := 0; j < NumEvalFeatures; j++ {
			v := samples[i].Features[j] * w0[j]
			featRMS[j] += v * v
		}
	}
	for j := 0; j < NumEvalFeatures; j++ {
		featRMS[j] = math.Sqrt(featRMS[j]/float64(len(samples))) + 1e-6
	}

	invN := 1.0 / float64(len(samples))
	invK := 1.0 / k

	bestU := u
	bestLoss := beforeLoss

	for epoch := 0; epoch < cfg.Epochs; epoch++ {
		var grad [NumEvalFeatures]float64
		for i := range samples {
			s := samples[i].FixedBias
			for j := 0; j < NumEvalFeatures; j++ {
				s += samples[i].Features[j] * w0[j] * u[j]
			}
			p := sigmoid(s * invK)
			// d/ds [(p - y)^2] = 2 * (p - y) * p * (1 - p) / K
			dScore := 2.0 * (p - samples[i].Outcome) * p * (1.0 - p) * invK
			for j := 0; j < NumEvalFeatures; j++ {
				grad[j] += dScore * samples[i].Features[j] * w0[j]
			}
		}
		lr := cfg.LearnRate / (1.0 + float64(epoch)*0.005)
		for j := 0; j < NumEvalFeatures; j++ {
			g := grad[j]*invN + 2.0*cfg.L2Anchor*(u[j]-1.0)
			step := lr * g / featRMS[j]
			if step > 0.15 {
				step = 0.15
			} else if step < -0.15 {
				step = -0.15
			}
			u[j] -= step
			if u[j] < cfg.MinScale {
				u[j] = cfg.MinScale
			} else if u[j] > cfg.MaxScale {
				u[j] = cfg.MaxScale
			}
		}
		var cand [NumEvalFeatures]float64
		for j := 0; j < NumEvalFeatures; j++ {
			cand[j] = w0[j] * u[j]
		}
		if l := brierLoss(samples, cand, k); l < bestLoss {
			bestLoss = l
			bestU = u
		}
	}

	out := &EvalWeights{
		Version:     1,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Samples:     len(samples),
		Replays:     replays,
		OptimalK:    math.Round(k*1000) / 1000,
		BeforeLoss:  math.Round(beforeLoss*1e6) / 1e6,
		AfterLoss:   math.Round(bestLoss*1e6) / 1e6,
	}
	for j := 0; j < NumEvalFeatures; j++ {
		out.Weights[j] = w0[j] * bestU[j]
	}
	return out
}

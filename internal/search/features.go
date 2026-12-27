package search

import (
	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// NumGBDTFeatures is the fixed-width strictly player-visible feature vector length for Phase 4 GBDT evaluation.
const NumGBDTFeatures = 52

// GBDTFeatureNames lists human-readable names matching ExtractVisibleGBDTFeatures indices 0..51.
var GBDTFeatureNames = [NumGBDTFeatures]string{
	// Global (0..11)
	"turn",
	"is_turn_player",
	"going_first",
	"phase_mp1",
	"phase_bp",
	"phase_mp2",
	"phase_other",
	"own_lp_norm",
	"opp_lp_norm",
	"lp_diff_norm",
	"own_low_lp_urgency",
	"lethal_on_board",
	// Own board & resources (12..31)
	"own_monster_count",
	"own_faceup_atk_sum",
	"own_max_atk",
	"own_def_wall_count",
	"own_set_st_count",
	"own_faceup_st_count",
	"own_hand_size",
	"own_field_negates",
	"own_field_disrupts",
	"own_hand_traps",
	"own_hand_starters",
	"own_hand_extenders",
	"own_hand_breakers",
	"own_gy_count",
	"own_gy_trigger_count",
	"own_banished_trigger_count",
	"own_deck_count",
	"own_normal_summon_avail",
	"own_self_summons_turn",
	"own_boss_count",
	// Opponent visible board & belief summaries (32..45)
	"opp_faceup_monster_count",
	"opp_facedown_monster_count",
	"opp_max_atk",
	"opp_total_atk",
	"opp_set_st_count",
	"opp_faceup_st_count",
	"opp_hand_size",
	"opp_gy_count",
	"opp_visible_disrupts",
	"opp_deck_count",
	"belief_ash_threat",
	"belief_imperm_veiler_threat",
	"belief_nibiru_threat",
	"belief_maxxc_threat",
	// Interaction ratios & composites (46..51)
	"max_atk_diff",
	"disrupt_vs_opp_hand",
	"resource_diff",
	"board_vs_hand_tempo",
	"combo_followup_score",
	"threat_weighted_board",
}

// ExtractVisibleGBDTFeatures computes the 52 strictly player-visible float32 features from perspective.
// Information boundary invariant: it NEVER reads unrevealed opponent hand cards, face-down opponent
// field cards, or face-down banished opponent cards.
func ExtractVisibleGBDTFeatures(
	st *state.BoardState,
	perspective uint8,
	lookup *CardLookup,
	belief *BeliefTracker,
) [NumGBDTFeatures]float32 {
	var f [NumGBDTFeatures]float32
	if st == nil {
		return f
	}
	me := perspective & 0x1
	opp := 1 - me
	selfPS := &st.Players[me]
	oppPS := &st.Players[opp]

	// --- Global (0..11) ---
	turn := st.Turn
	if turn < 1 {
		turn = 1
	}
	if turn > 20 {
		turn = 20
	}
	isTurnPlayer := (st.TurnPlayer & 0x1) == me
	goingFirst := (turn%2 == 1) == isTurnPlayer

	f[0] = float32(turn)
	if isTurnPlayer {
		f[1] = 1
	}
	if goingFirst {
		f[2] = 1
	}
	switch st.Phase {
	case protocol.PhaseMain1:
		f[3] = 1
	case protocol.PhaseBattleStart, protocol.PhaseBattleStep, protocol.PhaseDamage, protocol.PhaseDamageCal, protocol.PhaseBattle:
		f[4] = 1
	case protocol.PhaseMain2:
		f[5] = 1
	default:
		f[6] = 1
	}

	ownLP := float32(selfPS.LP)
	if ownLP < 0 {
		ownLP = 0
	}
	oppLP := float32(oppPS.LP)
	if oppLP < 0 {
		oppLP = 0
	}
	f[7] = ownLP / 8000.0
	f[8] = oppLP / 8000.0
	f[9] = (ownLP - oppLP) / 8000.0
	if ownLP < 2500 {
		f[10] = (2500.0 - ownLP) / 2500.0
	}

	// --- Own board & resources (12..31) ---
	var (
		ownMonCount      float32
		ownFaceUpATKSum  float32
		ownMaxATK        float32
		ownDefWalls      float32
		ownSetST         float32
		ownFaceUpST      float32
		ownFieldNegates  float32
		ownFieldDisrupts float32
		ownBossCount     float32
	)
	for _, m := range selfPS.MZone {
		if m == nil {
			continue
		}
		ownMonCount++
		atk := float32(m.Attack)
		def := float32(m.Defense)
		var cd *carddb.CardRecord
		if lookup != nil && m.Code != 0 {
			cd = lookup.Get(m.Code)
			if atk == 0 && cd != nil && cd.ATK > 0 {
				atk = float32(cd.ATK)
			}
			if def == 0 && cd != nil && cd.DEF > 0 {
				def = float32(cd.DEF)
			}
		}
		if (m.Position & protocol.PosDefense) != 0 {
			if def >= 1800 {
				ownDefWalls++
			}
		} else {
			ownFaceUpATKSum += atk
			if atk > ownMaxATK {
				ownMaxATK = atk
			}
		}
		if cd != nil {
			if cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleNegate) {
				ownFieldNegates++
			}
			if cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate) {
				ownFieldDisrupts++
			}
			if cd.RoleMask.Has(carddb.RoleBossPayoff) || cd.RoleMask.Has(carddb.RoleOmniNegate) || atk >= 2800 {
				ownBossCount++
			}
		}
	}
	for _, s := range selfPS.SZone {
		if s == nil {
			continue
		}
		isSet := (s.Position & protocol.PosFaceDown) != 0
		if isSet {
			ownSetST++
		} else {
			ownFaceUpST++
		}
		if lookup != nil && s.Code != 0 {
			if cd := lookup.Get(s.Code); cd != nil {
				if cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleNegate) {
					ownFieldNegates++
				}
				if cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate) {
					ownFieldDisrupts++
				}
			}
		}
	}

	var (
		ownHandTraps     float32
		ownHandStarters  float32
		ownHandExtenders float32
		ownHandBreakers  float32
	)
	for _, h := range selfPS.Hand {
		if lookup == nil || h.Code == 0 {
			continue
		}
		cd := lookup.Get(h.Code)
		if cd == nil {
			continue
		}
		if cd.RoleMask.Has(carddb.RoleHandTrap) || cd.Scores[carddb.IdxHandTrap] >= 0.55 {
			ownHandTraps++
		}
		if cd.RoleMask.Has(carddb.RoleStarter) || cd.Scores[carddb.IdxStarter] >= 0.55 {
			ownHandStarters++
		}
		if cd.RoleMask.Has(carddb.RoleExtender) || cd.Scores[carddb.IdxExtender] >= 0.55 {
			ownHandExtenders++
		}
		if cd.RoleMask.Has(carddb.RoleBoardBreaker) || cd.Scores[carddb.IdxBoardBreaker] >= 0.55 {
			ownHandBreakers++
		}
	}

	var ownGYTriggers float32
	for _, g := range selfPS.Grave {
		if lookup == nil || g.Code == 0 {
			continue
		}
		if cd := lookup.Get(g.Code); cd != nil {
			if cd.Scores[carddb.IdxGYResource] >= 0.45 || cd.RoleMask.Has(carddb.RoleExtender) || cd.RoleMask.Has(carddb.RoleGYResource) {
				ownGYTriggers++
			}
		}
	}
	var ownBanishedTriggers float32
	for _, r := range selfPS.Removed {
		if lookup == nil || r.Code == 0 {
			continue
		}
		if cd := lookup.Get(r.Code); cd != nil {
			if cd.RoleMask.Has(carddb.RoleExtender) || cd.RoleMask.Has(carddb.RoleGYResource) || cd.Scores[carddb.IdxGYResource] >= 0.45 {
				ownBanishedTriggers++
			}
		}
	}

	ownHandSize := float32(len(selfPS.Hand))
	f[12] = ownMonCount
	f[13] = ownFaceUpATKSum / 4000.0
	f[14] = ownMaxATK / 4000.0
	f[15] = ownDefWalls
	f[16] = ownSetST
	f[17] = ownFaceUpST
	f[18] = ownHandSize
	f[19] = ownFieldNegates
	f[20] = ownFieldDisrupts
	f[21] = ownHandTraps
	f[22] = ownHandStarters
	f[23] = ownHandExtenders
	f[24] = ownHandBreakers
	f[25] = float32(len(selfPS.Grave)) / 10.0
	f[26] = ownGYTriggers
	f[27] = ownBanishedTriggers
	f[28] = float32(selfPS.DeckCount) / 40.0
	if isTurnPlayer && st.SelfSummonsThisTurn == 0 {
		f[29] = 1
	}
	f[30] = float32(st.SelfSummonsThisTurn)
	f[31] = ownBossCount

	// --- Opponent strictly visible board & belief summaries (32..45) ---
	var (
		oppFaceUpMon    float32
		oppFaceDownMon  float32
		oppMaxATK       float32
		oppTotalATK     float32
		oppSetST        float32
		oppFaceUpST     float32
		oppVisDisrupts  float32
		oppVisibleBlock float32
	)
	for _, m := range oppPS.MZone {
		if m == nil {
			continue
		}
		faceUp := (m.Position&protocol.PosFaceUp) != 0 && (m.Position&protocol.PosFaceDown) == 0
		if !faceUp {
			oppFaceDownMon++
			continue
		}
		oppFaceUpMon++
		atk := float32(m.Attack)
		var cd *carddb.CardRecord
		if lookup != nil && m.Code != 0 {
			cd = lookup.Get(m.Code)
			if atk == 0 && cd != nil && cd.ATK > 0 {
				atk = float32(cd.ATK)
			}
		}
		if (m.Position & protocol.PosAttack) != 0 {
			oppTotalATK += atk
			if atk > oppMaxATK {
				oppMaxATK = atk
			}
			oppVisibleBlock += atk
		} else {
			if atk > oppMaxATK {
				oppMaxATK = atk
			}
		}
		if cd != nil {
			if cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleNegate) ||
				cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate) {
				oppVisDisrupts++
			}
		}
	}
	for _, s := range oppPS.SZone {
		if s == nil {
			continue
		}
		faceUp := (s.Position&protocol.PosFaceUp) != 0 && (s.Position&protocol.PosFaceDown) == 0
		if !faceUp {
			oppSetST++
			continue
		}
		oppFaceUpST++
		if lookup != nil && s.Code != 0 {
			if cd := lookup.Get(s.Code); cd != nil {
				if cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleNegate) ||
					cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate) {
					oppVisDisrupts++
				}
			}
		}
	}

	// Count opponent hidden hand slots WITHOUT reading unrevealed card codes.
	oppHandSize := float32(len(oppPS.Hand))
	oppHiddenCount := 0
	for _, h := range oppPS.Hand {
		if !h.Public {
			oppHiddenCount++
		}
	}
	ashT, impT, nibT, maxxT := 0.0, 0.0, 0.0, 0.0
	if belief != nil {
		ashT, impT, nibT, maxxT = belief.HandTrapThreatSummary(oppHiddenCount)
	} else if oppHiddenCount > 0 {
		// Mild stateless baseline threat when no BeliefTracker is attached.
		hf := float64(oppHiddenCount) / 5.0
		if hf > 1.2 {
			hf = 1.2
		}
		ashT = 0.35 * hf
		impT = 0.30 * hf
		nibT = 0.22 * hf
		maxxT = 0.30 * hf
	}

	// Lethal-on-board indicator (feature 11).
	if oppLP > 0 {
		if oppFaceUpMon == 0 && oppFaceDownMon == 0 && ownFaceUpATKSum >= oppLP {
			f[11] = 1
		} else if oppFaceDownMon == 0 && ownFaceUpATKSum-oppVisibleBlock >= oppLP && ownMaxATK > oppMaxATK {
			f[11] = 1
		}
	}

	f[32] = oppFaceUpMon
	f[33] = oppFaceDownMon
	f[34] = oppMaxATK / 4000.0
	f[35] = oppTotalATK / 4000.0
	f[36] = oppSetST
	f[37] = oppFaceUpST
	f[38] = oppHandSize
	f[39] = float32(len(oppPS.Grave)) / 10.0
	f[40] = oppVisDisrupts
	f[41] = float32(oppPS.DeckCount) / 40.0
	f[42] = float32(ashT)
	f[43] = float32(impT)
	f[44] = float32(nibT)
	f[45] = float32(maxxT)

	// --- Interaction ratios & composites (46..51) ---
	ownTotalRes := ownHandSize + ownMonCount + ownSetST + ownFaceUpST
	oppTotalRes := oppHandSize + oppFaceUpMon + oppFaceDownMon + oppSetST + oppFaceUpST
	threatSum := float32(ashT + impT + nibT + maxxT)

	f[46] = (ownMaxATK - oppMaxATK) / 4000.0
	f[47] = (ownFieldNegates + ownFieldDisrupts + ownHandTraps) - oppHandSize
	f[48] = ownTotalRes - oppTotalRes
	f[49] = (ownMonCount + ownSetST) - ownHandSize
	f[50] = ownHandStarters + ownHandExtenders + 0.5*ownGYTriggers + 0.5*ownBanishedTriggers
	f[51] = (ownFieldNegates + ownFieldDisrupts) - threatSum
	return f
}

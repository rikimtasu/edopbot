package search

import (
	"encoding/binary"
	"math"
	"path/filepath"
	"sort"
	"strings"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// ProtectionMask captures common card-text immunity/protection flags parsed from card descriptions.
type ProtectionMask uint16

const (
	ProtUntargetable ProtectionMask = 1 << iota
	ProtEffectIndestructible
	ProtBattleIndestructible
	ProtUnaffected
	ProtGYFloater
	ProtTrapImmune
)

const (
	linkMarkerBottomLeft  uint32 = 0x001
	linkMarkerBottom      uint32 = 0x002
	linkMarkerBottomRight uint32 = 0x004
	linkMarkerLeft        uint32 = 0x008
	linkMarkerRight       uint32 = 0x020
	linkMarkerTopLeft     uint32 = 0x040
	linkMarkerTop         uint32 = 0x080
	linkMarkerTopRight    uint32 = 0x100
)

func (m ProtectionMask) Has(flag ProtectionMask) bool { return m&flag != 0 }

// CardProtections parses zero-migration protection flags directly from card text.
func CardProtections(cd *carddb.CardRecord) ProtectionMask {
	if cd == nil {
		return 0
	}
	text := strings.ToLower(cd.Desc)
	var mask ProtectionMask
	if strings.Contains(text, "cannot be targeted by") || strings.Contains(text, "neither player can target") {
		mask |= ProtUntargetable
	}
	if strings.Contains(text, "cannot be destroyed by card effects") || strings.Contains(text, "cannot be destroyed by card effect") {
		mask |= ProtEffectIndestructible
	}
	if strings.Contains(text, "cannot be destroyed by battle") {
		mask |= ProtBattleIndestructible
	}
	if strings.Contains(text, "unaffected by trap") {
		mask |= ProtTrapImmune
	}
	if strings.Contains(text, "unaffected by") || strings.Contains(text, "is unaffected") {
		mask |= ProtUnaffected
	}
	if strings.Contains(text, "if this card is sent to the gy") || strings.Contains(text, "if this card is destroyed") {
		mask |= ProtGYFloater
	}
	return mask
}

// CardLookup provides lock-free in-memory lookup of card metadata, RoleMask/Scores, and synergy weights.
type CardLookup struct {
	Cards        map[uint32]*carddb.CardRecord
	SynergyAdj   map[uint32]map[uint32]float64
	Protections  map[uint32]ProtectionMask
	BySetcode    map[uint16][]uint32 // setcode (exact and base 12-bit) -> Main Deck non-token card IDs
	Declarable   []protocol.DeclarableCard
	ReplayPriors *ReplayPriors
	EvalWeights  *EvalWeights
	SearchConfig *TunedSearchConfig
}

func (l *CardLookup) Weights() *EvalWeights {
	if l != nil && l.EvalWeights != nil {
		return l.EvalWeights
	}
	return defaultEvalWeightsSingleton
}

func (l *CardLookup) Protection(code uint32) ProtectionMask {
	if l == nil || l.Protections == nil || code == 0 {
		return 0
	}
	return l.Protections[code]
}

// CardsBySetcode returns Main Deck non-token card IDs matching setcode (exact or base 12-bit).
func (l *CardLookup) CardsBySetcode(sc uint16) []uint32 {
	if l == nil || l.BySetcode == nil || sc == 0 {
		return nil
	}
	if ids := l.BySetcode[sc]; len(ids) > 0 {
		return ids
	}
	if base := sc & 0x0fff; base != 0 && base != sc {
		return l.BySetcode[base]
	}
	return nil
}

// LoadCardLookup loads card_index.db into memory for zero-allocation search scoring.
func LoadCardLookup(indexDBPath string) (*CardLookup, error) {
	db, err := carddb.OpenIndexDB(indexDBPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	cards, err := db.LoadAllCards()
	if err != nil {
		return nil, err
	}
	adj, err := db.LoadSynergyAdj()
	if err != nil {
		return nil, err
	}
	decl := make([]protocol.DeclarableCard, 0, len(cards))
	for _, c := range cards {
		decl = append(decl, protocol.DeclarableCard{
			Code:      c.ID,
			Alias:     c.Alias,
			Setcodes:  c.Setcodes,
			Type:      c.Type,
			Attribute: c.Attribute,
			Race:      c.Race,
		})
	}
	prots := make(map[uint32]ProtectionMask, len(cards))
	bySetcode := make(map[uint16][]uint32, 512)
	const nonMainMask = protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink | protocol.TypeToken
	for code, cd := range cards {
		if m := CardProtections(cd); m != 0 {
			prots[code] = m
		}
		if cd != nil && (cd.Type&nonMainMask) == 0 && len(cd.Setcodes) > 0 {
			addedSC := make(map[uint16]bool, len(cd.Setcodes)*2)
			for _, sc := range cd.Setcodes {
				if sc == 0 {
					continue
				}
				if !addedSC[sc] {
					addedSC[sc] = true
					bySetcode[sc] = append(bySetcode[sc], code)
				}
				if base := sc & 0x0fff; base != 0 && !addedSC[base] {
					addedSC[base] = true
					bySetcode[base] = append(bySetcode[base], code)
				}
			}
		}
	}
	for sc, list := range bySetcode {
		sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })
		bySetcode[sc] = list
	}
	priorsPath := filepath.Join(filepath.Dir(indexDBPath), "replay_priors.json")
	weightsPath := filepath.Join(filepath.Dir(indexDBPath), "eval_weights.json")
	searchCfgPath := filepath.Join(filepath.Dir(indexDBPath), "search_config.json")
	return &CardLookup{
		Cards:        cards,
		SynergyAdj:   adj,
		Protections:  prots,
		BySetcode:    bySetcode,
		Declarable:   decl,
		ReplayPriors: LoadReplayPriorsIfExists(priorsPath),
		EvalWeights:  LoadEvalWeightsIfExists(weightsPath),
		SearchConfig: LoadSearchConfigIfExists(searchCfgPath),
	}, nil
}

func (l *CardLookup) Get(code uint32) *carddb.CardRecord {
	if l == nil || code == 0 {
		return nil
	}
	return l.Cards[code]
}

// HasNonTargetingRemoval reports whether any parsed Lua effect on code removes cards without targeting.
func (l *CardLookup) HasNonTargetingRemoval(code uint32) bool {
	cd := l.Get(code)
	if cd == nil {
		return false
	}
	for _, ef := range cd.Analysis.Effects {
		if ef.NonDestructionRemoval && !ef.TargetsCard {
			return true
		}
	}
	return false
}

// HasNonDestructionRemoval reports whether any parsed Lua effect removes cards without destroying them.
func (l *CardLookup) HasNonDestructionRemoval(code uint32) bool {
	cd := l.Get(code)
	if cd == nil {
		return false
	}
	for _, ef := range cd.Analysis.Effects {
		if ef.NonDestructionRemoval {
			return true
		}
	}
	return false
}

// HasEffectCost reports whether any parsed Lua effect on code declares an explicit activation cost.
func (l *CardLookup) HasEffectCost(code uint32) bool {
	cd := l.Get(code)
	if cd == nil {
		return false
	}
	for _, ef := range cd.Analysis.Effects {
		if ef.HasCost {
			return true
		}
	}
	return false
}

// IsHardOncePerTurn reports whether code has at least one HOPT/OPD restriction in its Lua script.
func (l *CardLookup) IsHardOncePerTurn(code uint32) bool {
	cd := l.Get(code)
	if cd == nil {
		return false
	}
	for _, ef := range cd.Analysis.Effects {
		if ef.IsHOPT {
			return true
		}
	}
	return false
}

// SummonLockKind returns the strongest summon-lock category extracted from code's Lua script (or "").
func (l *CardLookup) SummonLockKind(code uint32) string {
	cd := l.Get(code)
	if cd == nil {
		return ""
	}
	for _, ef := range cd.Analysis.Effects {
		if ef.SummonLockType != "" {
			return ef.SummonLockType
		}
	}
	return ""
}

// ScoreBoard evaluates a visible board state from perspective (0 or 1).
// Higher is better for perspective; terminal wins/losses return +/- 10000.
func ScoreBoard(st *state.BoardState, perspective uint8, lookup *CardLookup) float64 {
	return ScoreBoardWithWeights(st, perspective, lookup, lookup.Weights())
}

func isFaceUpFieldCard(c *state.CardInstance) bool {
	if c == nil {
		return false
	}
	if (c.Position & protocol.PosFaceDown) != 0 {
		return false
	}
	return (c.Position&protocol.PosFaceUp) != 0 || c.Public
}

func hasActiveBoard(ps *state.PlayerState) bool {
	if ps == nil {
		return false
	}
	for _, m := range ps.MZone {
		if m != nil {
			return true
		}
	}
	for _, s := range ps.SZone {
		if s != nil {
			return true
		}
	}
	return false
}

func countDisruptionBuckets(ps *state.PlayerState, lookup *CardLookup) int {
	if ps == nil {
		return 0
	}
	var omni, negate, quick, backrow, handtrap bool
	for _, m := range ps.MZone {
		if m == nil || !isFaceUpFieldCard(m) {
			continue
		}
		cd := lookup.Get(m.Code)
		if cd == nil {
			continue
		}
		if cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.RoleMask.Has(carddb.RoleOmniNegate) {
			omni = true
		}
		if cd.Scores[carddb.IdxNegate] >= 0.5 || cd.RoleMask.Has(carddb.RoleNegate) {
			negate = true
		}
		if cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.RoleMask.Has(carddb.RoleQuickDisruption) {
			quick = true
		}
	}
	for _, s := range ps.SZone {
		if s == nil {
			continue
		}
		cd := lookup.Get(s.Code)
		if cd == nil {
			continue
		}
		if (s.Position & protocol.PosFaceUp) != 0 {
			if cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.RoleMask.Has(carddb.RoleOmniNegate) {
				omni = true
			}
			if cd.Scores[carddb.IdxNegate] >= 0.5 || cd.RoleMask.Has(carddb.RoleNegate) {
				negate = true
			}
			if cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.RoleMask.Has(carddb.RoleQuickDisruption) {
				quick = true
			}
		} else if cd.Scores[carddb.IdxNegate] >= 0.5 || cd.Scores[carddb.IdxOmniNegate] >= 0.5 ||
			cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.Scores[carddb.IdxFloodgate] >= 0.5 ||
			cd.RoleMask.Has(carddb.RoleNegate) || cd.RoleMask.Has(carddb.RoleOmniNegate) ||
			cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate) {
			backrow = true
		}
	}
	for _, h := range ps.Hand {
		if cd := lookup.Get(h.Code); cd != nil && (cd.Scores[carddb.IdxHandTrap] >= 0.5 || cd.RoleMask.Has(carddb.RoleHandTrap)) {
			handtrap = true
			break
		}
	}
	count := 0
	for _, ok := range []bool{omni, negate, quick, backrow, handtrap} {
		if ok {
			count++
		}
	}
	return count
}

func hasLiveMonsterNegate(ps *state.PlayerState, lookup *CardLookup) bool {
	if ps == nil {
		return false
	}
	for _, m := range ps.MZone {
		if m == nil || !isFaceUpFieldCard(m) {
			continue
		}
		if cd := lookup.Get(m.Code); cd != nil {
			if cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
				cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleNegate) {
				return true
			}
		}
	}
	return false
}

func countLiveInterruptions(ps *state.PlayerState, lookup *CardLookup) int {
	if ps == nil {
		return 0
	}
	count := 0
	for _, m := range ps.MZone {
		if m == nil || !isFaceUpFieldCard(m) {
			continue
		}
		if cd := lookup.Get(m.Code); cd != nil {
			if cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
				cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.Scores[carddb.IdxFloodgate] >= 0.5 ||
				cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleNegate) ||
				cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate) {
				count++
			}
		}
	}
	for _, s := range ps.SZone {
		if s == nil {
			continue
		}
		if cd := lookup.Get(s.Code); cd != nil {
			if cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
				cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.Scores[carddb.IdxFloodgate] >= 0.5 ||
				cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleNegate) ||
				cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate) {
				count++
			}
		}
	}
	return count
}

// ScorePromptAction assigns a deck-agnostic tactical heuristic prior to one legal response.
func ScorePromptAction(p protocol.Prompt, resp []byte, st *state.BoardState, lookup *CardLookup) float64 {
	me := p.Player() & 0x1
	opp := 1 - me

	var myMonsters, oppMonsters int
	var maxMyATK, minOppATK, maxOppATK int32
	if st != nil {
		minOppATK = 1 << 30
		for _, m := range st.Players[me].MZone {
			if m == nil {
				continue
			}
			myMonsters++
			atk := effectiveATK(m, lookup)
			if atk > maxMyATK {
				maxMyATK = atk
			}
		}
		for _, m := range st.Players[opp].MZone {
			if m == nil {
				continue
			}
			oppMonsters++
			atk := effectiveATK(m, lookup)
			if (m.Position & protocol.PosFaceUpAttack) != 0 {
				if atk > maxOppATK {
					maxOppATK = atk
				}
				if atk < minOppATK {
					minOppATK = atk
				}
			} else if (m.Position & protocol.PosFaceUpDefense) != 0 {
				def := effectiveDEF(m, lookup)
				if def < minOppATK {
					minOppATK = def
				}
			} else {
				// Face-down defense unknown; treat as ~1200 DEF
				if 1200 < minOppATK {
					minOppATK = 1200
				}
			}
		}
		if oppMonsters == 0 {
			minOppATK = 0
		}
	}

	switch pr := p.(type) {
	case *protocol.SelectIdleCmdPrompt:
		if len(resp) < 4 {
			return 0
		}
		v := binary.LittleEndian.Uint32(resp[:4])
		cmdType := v & 0xffff
		idx := int(v >> 16)
		alreadyLethal := pr.CanBP && (st == nil || st.Turn != 1) && hasClearBoardLethal(st, me, lookup)
		capIfLethal := func(sc float64) float64 {
			if alreadyLethal && sc > 13.5 {
				return 13.5 // Never link away or over-extend past guaranteed lethal (To BP = 18.0)
			}
			return sc
		}
		switch cmdType {
		case 0: // Normal Summon
			if idx < len(pr.Summonable) {
				cd := lookup.Get(pr.Summonable[idx].Code)
				sc := 6.0
				if cd != nil {
					sc += cd.Scores[carddb.IdxStarter]*4.0 + cd.Scores[carddb.IdxExtender]*2.0 + float64(cd.ATK)/1000.0
					// Never waste a pure hand trap (e.g. Mulcharmy Purulia, Ash, Veiler) on a pointless Normal Summon.
					isPureHT := (cd.RoleMask.Has(carddb.RoleHandTrap) || cd.Scores[carddb.IdxHandTrap] >= 0.5) && !cd.RoleMask.Has(carddb.RoleStarter)
					if isPureHT && cd.ATK <= 1000 {
						inMP2 := st != nil && st.Phase == protocol.PhaseMain2
						canSynchroFollowUp := (cd.Type&protocol.TypeTuner) != 0 && myMonsters > 0 && !inMP2
						if inMP2 || (!canSynchroFollowUp && len(pr.SpSummonable) == 0) {
							sc -= 7.0 // strictly below To End Phase (1.2)
						} else {
							sc -= 4.5
						}
					} else if isPureHT && (cd.Level&0xff) >= 5 && myMonsters > 0 {
						// Never Tribute Summon a high-Level hand trap (e.g. Nibiru) over an established board.
						sc -= 8.0
					}
					if hasOpponentDisruption(st, me, lookup) && cd.Scores[carddb.IdxStarter] >= 0.55 {
						// Preserve the Normal Summon until expendable effects have drawn negates.
						sc -= 1.5
					}
					if !alreadyLethal && pr.CanBP && st != nil && st.Turn >= 2 && st.Phase == protocol.PhaseMain1 && wouldUnlockLethalBySummon(st, me, cd.ATK, lookup) {
						sc += 4.0 // Normal Summon completes exact lethal
					}
				}
				if lookup != nil && lookup.ReplayPriors != nil {
					turn := 1
					if st != nil && st.Turn > 0 {
						turn = st.Turn
					}
					sc += lookup.ReplayPriors.OpenerPriorBonus(pr.Summonable[idx].Code, turn)
				}
				return capIfLethal(sc)
			}
		case 1: // Special Summon (Extra Deck / inherent SS)
			if idx < len(pr.SpSummonable) {
				cd := lookup.Get(pr.SpSummonable[idx].Code)
				sc := 8.5
				if cd != nil {
					sc += cd.Scores[carddb.IdxBossPayoff]*4.5 + cd.Scores[carddb.IdxOmniNegate]*4.0 + cd.Scores[carddb.IdxExtender]*2.5 + float64(cd.ATK)/900.0
					if isBoardBreaker(cd) && hasOpponentDisruption(st, me, lookup) && (st == nil || st.SelfBoardBreakersUsed == 0) {
						sc += 6.0
					}
					// On Turn 1 Going 1st, avoid burning 2+ engine bodies on a Going-2nd Extra Deck beatstick
					// (e.g. Hraesvelgr / Borrelsword) that adds zero Turn-1 disruption or combo extension.
					if st != nil && st.Turn == 1 && st.TurnPlayer == me && myMonsters >= 2 {
						isExtra := (cd.Type & (protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink)) != 0
						hasT1Disrupt := cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
							cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.Scores[carddb.IdxFloodgate] >= 0.5 ||
							cd.RoleMask.Has(carddb.RoleOmniNegate|carddb.RoleNegate|carddb.RoleQuickDisruption|carddb.RoleFloodgate)
						hasCombo := cd.Scores[carddb.IdxStarter] >= 0.5 || cd.Scores[carddb.IdxExtender] >= 0.5 ||
							cd.Scores[carddb.IdxDrawPower] >= 0.5 || cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender|carddb.RoleDrawPower)
						if isExtra && !hasT1Disrupt && !hasCombo {
							sc -= 5.5
						}
					}
					// On Turn 2+ Main Phase 1 when pushing for OTK, prioritize high-ATK / multi-attack closers.
					if !alreadyLethal && pr.CanBP && st != nil && st.Turn >= 2 && st.Phase == protocol.PhaseMain1 {
						if isOTKCloser(cd) {
							sc += 3.0
						}
						if wouldUnlockLethalBySummon(st, me, cd.ATK, lookup) {
							sc += 3.5
						}
					}
					sc -= selfHarmActivationPenalty(cd, st, me, lookup)
				}
				if lookup != nil && lookup.ReplayPriors != nil {
					turn := 1
					if st != nil && st.Turn > 0 {
						turn = st.Turn
					}
					sc += lookup.ReplayPriors.OpenerPriorBonus(pr.SpSummonable[idx].Code, turn)
				}
				return capIfLethal(sc)
			}
		case 2: // Reposition
			if idx < len(pr.Reposable) {
				rc := pr.Reposable[idx]
				cd := lookup.Get(rc.Code)
				var curPos uint32
				var atk, def int32
				if st != nil && int(rc.Sequence) < 7 && st.Players[me].MZone[rc.Sequence] != nil {
					m := st.Players[me].MZone[rc.Sequence]
					curPos = m.Position
					atk = effectiveATK(m, lookup)
					def = effectiveDEF(m, lookup)
				} else if cd != nil {
					atk, def = cd.ATK, cd.DEF
				}
				inMP1 := st == nil || st.Phase == protocol.PhaseMain1
				inMP2 := st != nil && st.Phase == protocol.PhaseMain2
				if (curPos & protocol.PosDefense) != 0 { // Defense -> Attack
					if inMP1 && pr.CanBP && (st == nil || st.Turn >= 2) {
						if !alreadyLethal && wouldUnlockLethalByAttack(st, me, int(rc.Sequence), lookup) {
							return 19.0 // Flip Defense monster to Attack to unlock immediate lethal
						}
						if atk >= 1000 && (oppMonsters == 0 || atk >= minOppATK) {
							return capIfLethal(4.5 + math.Min(float64(atk), 4000.0)/1500.0)
						}
					}
					return 0.5
				}
				if (curPos & protocol.PosFaceUpAttack) != 0 { // Attack -> Defense
					if inMP2 && def >= atk+500 && atk <= 1800 {
						return 3.8 // Protect low-ATK/high-DEF monster in MP2
					}
					if inMP1 && !alreadyLethal && def >= atk+800 && oppMonsters > 0 && atk < minOppATK {
						return 2.4
					}
					return 0.3
				}
				if cd != nil && atk >= 1500 && inMP1 {
					return capIfLethal(3.5)
				}
				return 0.8
			}
		case 3: // Monster Set
			if idx < len(pr.MSetable) {
				cd := lookup.Get(pr.MSetable[idx].Code)
				sc := 2.0
				if cd != nil {
					if (cd.RoleMask.Has(carddb.RoleHandTrap) || cd.Scores[carddb.IdxHandTrap] >= 0.5) && !cd.RoleMask.Has(carddb.RoleStarter) {
						return -1.5 // Keep hand traps in hand rather than setting them face-down
					}
					if cd.DEF > cd.ATK && cd.DEF >= 1500 {
						sc = 3.5
					}
				}
				return sc
			}
		case 4: // Spell/Trap Set
			if idx < len(pr.SSetable) {
				code := pr.SSetable[idx].Code
				cd := lookup.Get(code)
				sc := 2.5
				mySZone := 0
				dupSet := 0
				if st != nil {
					for _, s := range st.Players[me].SZone {
						if s != nil {
							mySZone++
							if s.Code == code && (s.Position&protocol.PosFaceUp) == 0 {
								dupSet++
							}
						}
					}
				}
				if cd != nil {
					if (cd.Type & protocol.TypeTrap) != 0 {
						sc = 5.5 + cd.Scores[carddb.IdxNegate]*2.5 + cd.Scores[carddb.IdxQuickDisruption]*2.0 + cd.Scores[carddb.IdxFloodgate]*2.5
					} else if (cd.Type & protocol.TypeQuickPlay) != 0 {
						isQPDisrupt := cd.RoleMask.Has(carddb.RoleQuickDisruption|carddb.RoleNegate|carddb.RoleOmniNegate) ||
							cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5
						isQPStarter := cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender|carddb.RoleDrawPower) ||
							cd.Scores[carddb.IdxStarter] >= 0.5 || cd.Scores[carddb.IdxExtender] >= 0.5
						if isQPStarter && !isQPDisrupt {
							// Keep Quick-Play starters (e.g. Purrely Memories) in hand instead of clogging backrow.
							sc = 0.8
						} else {
							sc = 4.2 + cd.Scores[carddb.IdxQuickDisruption]*2.0
						}
					} else {
						// Avoid setting Normal Spells unnecessarily
						sc = 0.2
					}
					// Never lock out the 5th S/T zone unless setting a critical floodgate/omni-negate.
					if mySZone >= 4 && !cd.RoleMask.Has(carddb.RoleFloodgate|carddb.RoleOmniNegate) {
						return 0.4
					}
					if dupSet == 1 {
						sc -= 2.5
					} else if dupSet >= 2 {
						sc -= 6.5 // Never set a 3rd copy of the same Trap (e.g. 3x Imperm)
					}
				}
				// Defer setting backrow in MP1 until after live combo starters/summons are executed.
				if (st == nil || st.Phase == protocol.PhaseMain1) && hasLiveMainPhaseCombo(pr, lookup) {
					sc -= 3.5
				}
				return capIfLethal(sc)
			}
		case 5: // Activate
			if idx < len(pr.Activatables) {
				cd := lookup.Get(pr.Activatables[idx].Code)
				sc := 6.5
				if lookup != nil && lookup.ReplayPriors != nil {
					turn := 1
					if st != nil && st.Turn > 0 {
						turn = st.Turn
					}
					sc += lookup.ReplayPriors.OpenerPriorBonus(pr.Activatables[idx].Code, turn)
				}
				if cd != nil {
					// Never activate pure opponent-turn hand traps (e.g. Mulcharmy Fuwalos/Purulia, Maxx "C")
					// during our own Main Phase — hold them in hand for the opponent's turn.
					isPureOwnTurnHT := (cd.RoleMask.Has(carddb.RoleHandTrap) || cd.Scores[carddb.IdxHandTrap] >= 0.5) &&
						!cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender) &&
						cd.Scores[carddb.IdxStarter] < 0.5 && cd.Scores[carddb.IdxExtender] < 0.5
					if isPureOwnTurnHT && (st == nil || st.TurnPlayer == me) {
						return -4.0
					}
					sc += cd.Scores[carddb.IdxDrawPower]*5.0 +
						cd.Scores[carddb.IdxStarter]*4.8 +
						cd.Scores[carddb.IdxExtender]*3.2 +
						cd.Scores[carddb.IdxBossPayoff]*2.0
					// Execute search/draw/field Spells before committing Normal Summon when uncontested
					// (when opponent has live disruption, keep cheap extenders ahead of primary starters as negate bait).
					if !hasOpponentDisruption(st, me, lookup) && (cd.Type&protocol.TypeSpell) != 0 && len(pr.Summonable) > 0 &&
						(cd.Scores[carddb.IdxStarter] >= 0.5 || cd.Scores[carddb.IdxDrawPower] >= 0.5 || (cd.Type&protocol.TypeField) != 0) {
						sc += 2.0
					}
					if isBoardBreaker(cd) {
						if oppMonsters > 0 || (st != nil && countSZone(st.Players[opp]) > 0) {
							sc += 4.5
						} else {
							sc -= 6.0 // Do not waste Raigeki/Duster on empty board
						}
						if hasOpponentDisruption(st, me, lookup) && (st == nil || st.SelfBoardBreakersUsed == 0) {
							sc += 6.0
						}
					}
					if hasOpponentDisruption(st, me, lookup) &&
						cd.Scores[carddb.IdxExtender] >= 0.5 && cd.Scores[carddb.IdxStarter] < 0.5 {
						// Cheap extender activations are useful negate bait before a primary starter.
						sc += 4.0
					}
					// Avoid activating Skill Drain / floodgates when we have strong effect bosses unless opponent has board
					if cd.RoleMask.Has(carddb.RoleFloodgate) {
						if oppMonsters > myMonsters {
							sc += 3.0
						} else {
							sc += 0.5
						}
					}
					// Static Lua metadata adjustments: prefer non-targeting/non-destruction removal against protected threats,
					// avoid paying heavy costs first into live negates, and sequence summon locks later.
					if lookup != nil && st != nil {
						oppHasUntargetable := false
						oppHasIndesOrFloater := false
						for _, om := range st.Players[opp].MZone {
							if om == nil || !isFaceUpFieldCard(om) {
								continue
							}
							p := lookup.Protection(om.Code)
							if p.Has(ProtUntargetable) {
								oppHasUntargetable = true
							}
							if p.Has(ProtEffectIndestructible) || p.Has(ProtGYFloater) {
								oppHasIndesOrFloater = true
							}
						}
						if oppHasUntargetable && lookup.HasNonTargetingRemoval(cd.ID) {
							sc += 2.8
						}
						if oppHasIndesOrFloater && lookup.HasNonDestructionRemoval(cd.ID) {
							sc += 1.8
						}
						if hasOpponentDisruption(st, me, lookup) && lookup.HasEffectCost(cd.ID) && !isBoardBreaker(cd) {
							sc -= 1.2
						}
						if lockKind := lookup.SummonLockKind(cd.ID); lockKind != "" && len(pr.Activatables) > 1 && !isBoardBreaker(cd) {
							sc -= 1.4
						}
					}
					sc -= selfHarmActivationPenalty(cd, st, me, lookup)
				}
				return capIfLethal(sc)
			}
		case 6: // To Battle Phase
			if alreadyLethal {
				return 18.0
			}
			if myMonsters > 0 && (oppMonsters == 0 || maxMyATK >= minOppATK) {
				return 5.0
			}
			return 0.3
		case 7: // To End Phase
			return 1.2
		case 8: // Shuffle Hand
			return -10.0 // Never waste steps shuffling hand
		}

	case *protocol.SelectBattleCmdPrompt:
		if len(resp) < 4 {
			return 0
		}
		v := binary.LittleEndian.Uint32(resp[:4])
		cmdType := v & 0xffff
		idx := int(v >> 16)
		switch cmdType {
		case 0: // Activate in BP
			if idx < len(pr.Activatables) {
				cd := lookup.Get(pr.Activatables[idx].Code)
				sc := 5.0
				if cd != nil {
					if isBoardBreaker(cd) && hasOpponentDisruption(st, me, lookup) && (st == nil || st.SelfBoardBreakersUsed == 0) {
						sc += 6.0
					}
					sc -= selfHarmActivationPenalty(cd, st, me, lookup)
				}
				return sc
			}
			return 5.0
		case 1: // Attack
			if idx < len(pr.Attackables) {
				atkCard := pr.Attackables[idx]
				if st != nil {
					plan := SolveBattlePhase(st, me, pr, lookup)
					if len(plan.Attacks) > 0 {
						for attackIdx, planned := range plan.Attacks {
							if planned.AttackerSeq != atkCard.Sequence {
								continue
							}
							if attackIdx == 0 {
								if plan.Lethal {
									return 16.0 + math.Min(float64(plan.Damage), 8000.0)/8000.0
								}
								return 13.0 + math.Max(-2.0, math.Min(plan.Score, 3.0))*0.25
							}
							if plan.Lethal {
								return 14.5
							}
							return 7.0
						}
						return -3.0 // the solver omitted a crash or otherwise harmful attack
					}
				}
				cd := lookup.Get(atkCard.Code)
				myATK := int32(0)
				if st != nil && int(atkCard.Sequence) < 7 && st.Players[me].MZone[atkCard.Sequence] != nil {
					myATK = effectiveATK(st.Players[me].MZone[atkCard.Sequence], lookup)
				} else if cd != nil {
					myATK = cd.ATK
				}
				if myATK <= 0 {
					return 1.0
				}
				if oppMonsters == 0 || atkCard.DirectAttackable {
					// Prefer the lowest-ATK direct attacker first to play around battle traps.
					return 14.0 - math.Min(float64(myATK), 8000.0)/2000.0
				}
				if myATK >= minOppATK {
					return 11.0 - math.Min(float64(myATK-minOppATK), 6000.0)/6000.0
				}
				return -3.0
			}
		case 2: // To Main Phase 2
			return 2.5
		case 3: // To End Phase
			return 1.5
		}

	case *protocol.SelectChainPrompt:
		if len(resp) < 4 {
			return 0
		}
		choice := int32(binary.LittleEndian.Uint32(resp[:4]))
		var topLink *state.ChainLink
		topIsOpponent := false
		if st != nil && len(st.CurrentChain) > 0 {
			topLink = &st.CurrentChain[len(st.CurrentChain)-1]
			topIsOpponent = (topLink.Controller & 0x1) == opp
		}
		ownOptionalTriggers := 0
		for _, ch := range pr.Chains {
			if ch.Loc.Controller&0x1 == me {
				ownOptionalTriggers++
			}
		}
		preferAshableChainOne := st != nil && !pr.Forced && len(st.CurrentChain) == 0 && ownOptionalTriggers >= 2
		preferChainBlock := st != nil && !pr.Forced && len(st.CurrentChain) == 1 && !topIsOpponent
		if choice < 0 {
			// Pass chain: good if top chain link is our own card!
			if topLink != nil && !topIsOpponent {
				return 8.0
			}
			return 2.0
		}
		if int(choice) < len(pr.Chains) {
			ch := pr.Chains[choice]
			cd := lookup.Get(ch.Code)
			if cd == nil {
				return 3.0
			}
			isOwnTrigger := ch.Loc.Controller&0x1 == me
			if isOwnTrigger && preferAshableChainOne && isAshableDeckTrigger(cd) {
				return 14.0 + cd.Scores[carddb.IdxStarter]
			}
			isNegate := cd.RoleMask.Has(carddb.RoleNegate) || cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleHandTrap) ||
				cd.Scores[carddb.IdxNegate] >= 0.5 || cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxHandTrap] >= 0.5
			isDisrupt := isNegate || cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.Scores[carddb.IdxQuickDisruption] >= 0.5
			if isDisrupt {
				if isNegate && topLink != nil && !topIsOpponent {
					// Never negate our own effect!
					return -8.0
				}
				isTrapDisrupt := (cd.Type & protocol.TypeTrap) != 0
				if topIsOpponent {
					topCard := lookup.Get(topLink.Code)
					if isTrapDisrupt && topCard != nil && (topCard.Type&protocol.TypeMonster) != 0 {
						prot := CardProtections(topCard)
						if lookup != nil {
							prot |= lookup.Protection(topLink.Code)
						}
						if prot.Has(ProtTrapImmune) || prot.Has(ProtUnaffected) {
							// Do not waste Trap negates (e.g. Impermanence) on Trap-immune monsters like Traptrix Sera.
							return -4.0
						}
					}
					// Avoid double-negating the same chain unless the opponent chained a counter-negate on top.
					topIsOppNegate := topCard != nil && (topCard.RoleMask.Has(carddb.RoleNegate) || topCard.RoleMask.Has(carddb.RoleOmniNegate) ||
						topCard.Scores[carddb.IdxNegate] >= 0.5 || topCard.Scores[carddb.IdxOmniNegate] >= 0.5)
					if isNegate && !topIsOppNegate && hasOwnNegateInChain(st, me, lookup) {
						return -6.0
					}
					threat := chokePointThreat(topCard, st)
					if lookup != nil && lookup.ReplayPriors != nil {
						threat = math.Max(0, math.Min(2.8, threat+lookup.ReplayPriors.ChokePointThreatBonus(topLink.Code)))
					}
					// Urgency boost against board wipes or when opponent already threatens lethal on board.
					urgent := false
					if topCard != nil && (topCard.RoleMask.Has(carddb.RoleBoardBreaker) || topCard.Scores[carddb.IdxBoardBreaker] >= 0.6) {
						threat += 0.65
						urgent = true
					}
					if st != nil && st.Players[me].LP > 0 && oppTotalATK(st, opp, lookup) >= st.Players[me].LP {
						threat += 0.55
						urgent = true
					}
					isLimitedNegate := cd.RoleMask.Has(carddb.RoleHandTrap) || cd.RoleMask.Has(carddb.RoleOmniNegate) ||
						cd.Scores[carddb.IdxHandTrap] >= 0.5 || cd.Scores[carddb.IdxOmniNegate] >= 0.5
					if isLimitedNegate && !urgent && threat < 0.35 {
						// Hold limited HandTrap / OmniNegate against low-value or bait effects (below Pass = 2.0).
						return 0.5 + threat*3.0
					}
					// Disruption economy: spend on-field OPT/narrow negates before single-use hand traps or omni-negates.
					economyBonus := 0.0
					if uint32(ch.Loc.Location)&protocol.LocationOnField != 0 {
						economyBonus += 0.8
					}
					if !(cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.Scores[carddb.IdxOmniNegate] >= 0.5) {
						economyBonus += 0.6
					}
					return 2.5 + threat*7.5 + economyBonus + cd.Scores[carddb.IdxNegate]*1.0
				}
				if st != nil && st.TurnPlayer == opp && (oppMonsters > 0 || countSZone(st.Players[opp]) > 0) {
					// On an empty chain, avoid firing Trap disruptions when all opponent monsters are Trap-immune,
					// and hold non-draw monster negates (Imperm/Veiler) until an effect actually activates.
					isLingerDrawHT := cd.RoleMask.Has(carddb.RoleHandTrap) && (cd.RoleMask.Has(carddb.RoleDrawPower) || cd.Scores[carddb.IdxDrawPower] >= 0.5)
					if isTrapDisrupt && oppMonsters > 0 && allOppMonstersTrapImmune(st, opp, lookup) {
						return -2.0
					}
					if isNegate && !isLingerDrawHT && !hasOppContinuousOrBossThreat(st, opp, lookup) {
						return 1.0 // Below Pass (2.0): wait for an activated choke-point effect
					}
					return 6.5
				}
				return 0.5
			}
			// Proactive chainable starters/extenders/triggers
			if isOwnTrigger && preferChainBlock {
				return 11.0 + cd.Scores[carddb.IdxStarter]*2.0 + cd.Scores[carddb.IdxExtender]
			}
			return 5.5 + cd.Scores[carddb.IdxStarter]*2.0 + cd.Scores[carddb.IdxExtender]*1.5 + cd.Scores[carddb.IdxDrawPower]*2.5
		}

	case *protocol.SelectEffectYNPrompt:
		if len(resp) < 4 {
			return 0
		}
		yes := int32(binary.LittleEndian.Uint32(resp[:4])) == 1
		cd := lookup.Get(pr.Code)
		if yes {
			if cd != nil && (cd.RoleMask.Has(carddb.RoleStarter) || cd.RoleMask.Has(carddb.RoleExtender) || cd.RoleMask.Has(carddb.RoleDrawPower) || cd.RoleMask.Has(carddb.RoleGYResource)) {
				return 7.0 - selfHarmActivationPenalty(cd, st, me, lookup)
			}
			return 4.5 - selfHarmActivationPenalty(cd, st, me, lookup)
		}
		return 2.5

	case *protocol.SelectYesNoPrompt:
		if len(resp) < 4 {
			return 0
		}
		if int32(binary.LittleEndian.Uint32(resp[:4])) == 1 {
			return 4.0
		}
		return 3.0

	case *protocol.SelectPositionPrompt:
		if len(resp) < 4 {
			return 0
		}
		pos := binary.LittleEndian.Uint32(resp[:4])
		cd := lookup.Get(pr.Code)
		atk, def := int32(1500), int32(1000)
		if cd != nil {
			atk, def = cd.ATK, cd.DEF
		}
		turn1GoingFirst := st != nil && st.Turn == 1 && st.TurnPlayer == me
		canPushDamage := st != nil && st.Turn >= 2 && st.TurnPlayer == me && st.Phase == protocol.PhaseMain1
		lethalInAttack := canPushDamage && atk > 0 && wouldUnlockLethalBySummon(st, me, atk, lookup)
		if pos == protocol.PosFaceUpAttack {
			if lethalInAttack {
				return 9.0 // Summon in Attack to complete lethal
			}
			if turn1GoingFirst {
				// On Turn 1 (no Battle Phase), prefer Defense to play around Lightning Storm & Turn-2 recoil.
				if def >= 1000 && atk <= 2200 {
					return 3.2
				}
				if atk >= def {
					return 5.8
				}
				return 2.8
			}
			if atk >= def || (canPushDamage && (atk >= 1400 || (oppMonsters == 0 && atk >= 1000))) {
				return 6.5
			}
			return 3.0
		}
		if pos == protocol.PosFaceUpDefense {
			if lethalInAttack {
				return 2.5
			}
			if turn1GoingFirst && (def >= atk || (def >= 1000 && atk <= 2200)) {
				return 6.5
			}
			if def > atk {
				return 6.0
			}
			return 3.5
		}
		return 2.0

	case *protocol.SelectPlacePrompt:
		return scorePlaceSelection(pr, resp, me, st, lookup)

	case *protocol.SelectCardPrompt:
		if len(resp) == 4 && int32(binary.LittleEndian.Uint32(resp[:4])) == -1 {
			return 0.5
		}
		if len(resp) >= 8 {
			cnt := int(binary.LittleEndian.Uint32(resp[4:8]))
			hint := uint64(0)
			if st != nil {
				hint = st.LastSelectHint[me]
			}
			sc := 10.0
			for i := 0; i < cnt && 8+4*(i+1) <= len(resp); i++ {
				idx := int(binary.LittleEndian.Uint32(resp[8+4*i : 12+4*i]))
				if idx < 0 || idx >= len(pr.Cards) {
					continue
				}
				sc += scoreSelectItemDelta(pr.Cards[idx], me, opp, hint, st, lookup)
			}
			return sc
		}

	case *protocol.SelectTributePrompt:
		if len(resp) == 4 && int32(binary.LittleEndian.Uint32(resp[:4])) == -1 {
			return 0.5
		}
		if len(resp) >= 8 {
			cnt := int(binary.LittleEndian.Uint32(resp[4:8]))
			sc := 10.0
			for i := 0; i < cnt && 8+4*(i+1) <= len(resp); i++ {
				idx := int(binary.LittleEndian.Uint32(resp[8+4*i : 12+4*i]))
				if idx < 0 || idx >= len(pr.Cards) {
					continue
				}
				item := pr.Cards[idx]
				ctrl := item.Controller & 0x1
				if ctrl == opp {
					sc += 8.0 + opponentThreatValue(item.Code, ctrl, item.Location, item.Sequence, st, lookup)
				} else {
					sc -= ownSacrificeCost(item.Code, ctrl, item.Location, item.Sequence, protocol.HintMsgRelease, st, lookup)
				}
			}
			return sc
		}

	case *protocol.SelectSumPrompt:
		if len(resp) >= 8 {
			cnt := int(binary.LittleEndian.Uint32(resp[4:8]))
			hint := protocol.HintMsgSMaterial
			if st != nil && st.LastSelectHint[me] != 0 {
				hint = st.LastSelectHint[me]
			}
			sc := 10.0
			var totalSum uint32
			for _, m := range pr.MustCards {
				totalSum += minSumParam(m.SumParam)
			}
			for i := 0; i < cnt && 8+4*(i+1) <= len(resp); i++ {
				idx := int(binary.LittleEndian.Uint32(resp[8+4*i : 12+4*i]))
				if idx < 0 || idx >= len(pr.SelectCards) {
					continue
				}
				item := pr.SelectCards[idx]
				totalSum += minSumParam(item.SumParam)
				ctrl := item.Loc.Controller & 0x1
				if ctrl == opp {
					sc += 8.0 + opponentThreatValue(item.Code, ctrl, item.Loc.Location, item.Loc.Sequence, st, lookup)
				} else {
					sc -= ownSacrificeCost(item.Code, ctrl, item.Loc.Location, item.Loc.Sequence, hint, st, lookup)
				}
			}
			target := pr.TargetSum & 0xffff
			if totalSum > target {
				sc -= float64(totalSum-target) * 0.15
			}
			return sc
		}

	case *protocol.SelectUnselectCardPrompt:
		if len(resp) == 4 && int32(binary.LittleEndian.Uint32(resp[:4])) == -1 {
			if pr.Finishable {
				return 1.0
			}
			return -10.0
		}
		if len(resp) >= 8 {
			idx := int(int32(binary.LittleEndian.Uint32(resp[4:8])))
			hint := uint64(0)
			if st != nil {
				hint = st.LastSelectHint[me]
			}
			if idx >= 0 && idx < len(pr.SelectCards) {
				return scoreSelectItemDelta(pr.SelectCards[idx], me, opp, hint, st, lookup)
			}
			uIdx := idx - len(pr.SelectCards)
			if uIdx >= 0 && uIdx < len(pr.UnselectCards) {
				// Strongly discourage unselecting to prevent select/unselect loops;
				// use a tiny tie-breaker so unselecting a worse pick is preferred if forced.
				undo := scoreSelectItemDelta(pr.UnselectCards[uIdx], me, opp, hint, st, lookup)
				return -40.0 - 0.01*undo
			}
		}
	}

	return 1.0
}

func isAshableDeckTrigger(cd *carddb.CardRecord) bool {
	if cd == nil {
		return false
	}
	text := strings.ToLower(cd.Desc)
	fromDeck := strings.Contains(text, "from your deck") || strings.Contains(text, "from the deck")
	if !fromDeck {
		return false
	}
	return cd.Scores[carddb.IdxStarter] >= 0.5 || strings.Contains(text, "add 1") || strings.Contains(text, "special summon")
}

func scorePlaceSelection(pr *protocol.SelectPlacePrompt, resp []byte, me uint8, st *state.BoardState, lookup *CardLookup) float64 {
	if pr == nil || pr.Type == protocol.MsgSelectDisfield || len(resp) == 0 || len(resp)%3 != 0 {
		return 1.0
	}
	me &= 0x1
	code := uint32(0)
	if st != nil {
		code = st.LastHintCardCode
	}
	cd := lookup.Get(code)
	isLink := cd != nil && (cd.Type&protocol.TypeLink) != 0
	var score float64
	for off := 0; off+3 <= len(resp); off += 3 {
		player := resp[off] & 0x1
		location := resp[off+1]
		seq := int(resp[off+2])
		if player != me {
			continue
		}
		switch uint32(location) {
		case protocol.LocationSZone:
			if seq <= 4 {
				score += scoreBackrowColumnPlacement(me, seq, st)
			}
		case protocol.LocationMZone:
			if isLink && (seq == 5 || seq == 6) {
				score += scoreLinkExtraMonsterZone(seq, cd.LinkMarker, me, st)
			} else if !isLink && seq <= 4 {
				score += scoreMainMonsterZonePlacement(seq, me, cd, st, lookup)
			}
		}
	}
	return score
}

func scoreBackrowColumnPlacement(me uint8, seq int, st *state.BoardState) float64 {
	if st == nil || seq < 0 || seq > 4 {
		return 0
	}
	opp := 1 - (me & 0x1)
	mirror := 4 - seq
	opponentSet := st.Players[opp].SZone[mirror]
	hasSetCard := opponentSet != nil && !isFaceUpFieldCard(opponentSet)
	columnCards := 0
	if st.Players[me].MZone[seq] != nil {
		columnCards++
	}
	if st.Players[me].SZone[seq] != nil {
		columnCards++
	}
	if st.Players[opp].MZone[mirror] != nil {
		columnCards++
	}
	if st.Players[opp].SZone[mirror] != nil {
		columnCards++
	}
	if hasSetCard || columnCards >= 2 {
		return -4.0
	}
	return 1.0 // prefer an uncontested column
}

func scoreLinkExtraMonsterZone(seq int, marker uint32, me uint8, st *state.BoardState) float64 {
	if seq != 5 && seq != 6 {
		return 0
	}
	openOwn := 0
	if st != nil {
		for _, zone := range linkOwnMZoneTargets(seq, marker) {
			if zone >= 0 && st.Players[me&0x1].MZone[zone] == nil {
				openOwn++
			}
		}
	}
	oppArrows := linkOpponentMZoneArrowCount(seq, marker)
	return 1.0 + float64(openOwn)*1.5 - float64(oppArrows)
}

func cardNeedsCenterMMZ(cd *carddb.CardRecord) bool {
	if cd == nil || cd.Desc == "" {
		return false
	}
	return strings.Contains(strings.ToLower(cd.Desc), "center main monster zone")
}

func boardHasCenterMMZSynergy(me uint8, st *state.BoardState, lookup *CardLookup) bool {
	if st == nil || lookup == nil {
		return false
	}
	p := &st.Players[me&0x1]
	for _, m := range p.MZone {
		if m != nil && isFaceUpFieldCard(m) && cardNeedsCenterMMZ(lookup.Get(m.Code)) {
			return true
		}
	}
	for _, s := range p.SZone {
		if s != nil && isFaceUpFieldCard(s) && cardNeedsCenterMMZ(lookup.Get(s.Code)) {
			return true
		}
	}
	for _, c := range p.Hand {
		if c.Code != 0 && cardNeedsCenterMMZ(lookup.Get(c.Code)) {
			return true
		}
	}
	for _, c := range p.Grave {
		if c.Code != 0 && cardNeedsCenterMMZ(lookup.Get(c.Code)) {
			return true
		}
	}
	return false
}

func scoreMainMonsterZonePlacement(seq int, me uint8, cd *carddb.CardRecord, st *state.BoardState, lookup *CardLookup) float64 {
	if st == nil || seq < 0 || seq > 4 {
		return 0
	}
	opp := 1 - (me & 0x1)
	mirror := 4 - seq
	opponentSet := st.Players[opp].SZone[mirror]
	score := 0.75 // open column without a set opposing backrow card
	if opponentSet != nil && !isFaceUpFieldCard(opponentSet) {
		score = -2.0 // keep a monster out of a likely Infinite Impermanence column
	}
	// Archetypes like Elfnote require monsters in the center Main Monster Zone (seq=2) to unlock effects.
	if cardNeedsCenterMMZ(cd) {
		if seq == 2 {
			score += 5.0
		} else {
			score -= 1.5
		}
	} else if seq == 2 && boardHasCenterMMZSynergy(me, st, lookup) {
		score += 2.5
	}
	if !ownLinkPointsToMZone(seq, me, st, lookup) {
		return score
	}
	score += 1.5
	openArrowZones, openUnpointedZones := 0, 0
	for zone := 0; zone < 5; zone++ {
		if st.Players[me&0x1].MZone[zone] != nil {
			continue
		}
		if ownLinkPointsToMZone(zone, me, st, lookup) {
			openArrowZones++
		} else {
			openUnpointedZones++
		}
	}
	if openArrowZones == 1 && openUnpointedZones > 0 {
		score -= 2.5 // preserve the last open Link-arrow zone when another zone is available
	}
	return score
}

func ownLinkPointsToMZone(target int, me uint8, st *state.BoardState, lookup *CardLookup) bool {
	if st == nil || target < 0 || target > 4 {
		return false
	}
	for seq, link := range st.Players[me&0x1].MZone {
		if link == nil || !isFaceUpFieldCard(link) {
			continue
		}
		cd := lookup.Get(link.Code)
		if cd == nil || (cd.Type&protocol.TypeLink) == 0 {
			continue
		}
		for _, zone := range linkOwnMZoneTargets(seq, cd.LinkMarker) {
			if zone == target {
				return true
			}
		}
	}
	return false
}

func linkOwnMZoneTargets(seq int, marker uint32) [3]int {
	zones := [3]int{-1, -1, -1}
	i := 0
	add := func(zone int) {
		if i < len(zones) {
			zones[i] = zone
			i++
		}
	}
	switch {
	case seq >= 0 && seq <= 4:
		if seq > 0 && marker&linkMarkerLeft != 0 {
			add(seq - 1)
		}
		if seq < 4 && marker&linkMarkerRight != 0 {
			add(seq + 1)
		}
	case seq == 5:
		if marker&linkMarkerBottomLeft != 0 {
			add(0)
		}
		if marker&linkMarkerBottom != 0 {
			add(1)
		}
		if marker&linkMarkerBottomRight != 0 {
			add(2)
		}
	case seq == 6:
		if marker&linkMarkerBottomLeft != 0 {
			add(2)
		}
		if marker&linkMarkerBottom != 0 {
			add(3)
		}
		if marker&linkMarkerBottomRight != 0 {
			add(4)
		}
	}
	return zones
}

func linkOpponentMZoneArrowCount(seq int, marker uint32) int {
	if seq != 5 && seq != 6 {
		return 0
	}
	count := 0
	for _, flag := range []uint32{linkMarkerTopLeft, linkMarkerTop, linkMarkerTopRight} {
		if marker&flag != 0 {
			count++
		}
	}
	return count
}

func isCostOrRemovalHint(hint uint64) bool {
	switch hint {
	case protocol.HintMsgRelease,
		protocol.HintMsgDiscard,
		protocol.HintMsgDestroy,
		protocol.HintMsgRemove,
		protocol.HintMsgToGrave,
		protocol.HintMsgToDeck,
		protocol.HintMsgFMaterial,
		protocol.HintMsgSMaterial,
		protocol.HintMsgXMaterial,
		protocol.HintMsgRemoveXyz,
		protocol.HintMsgDesReplace,
		protocol.HintMsgConfirm,
		protocol.HintMsgTribute,
		protocol.HintMsgDeattachFrom,
		protocol.HintMsgLMaterial,
		protocol.HintMsgNegate,
		protocol.HintMsgRToGrave:
		return true
	default:
		return false
	}
}

func isBeneficialHint(hint uint64) bool {
	switch hint {
	case protocol.HintMsgRToHand,
		protocol.HintMsgAToHand,
		protocol.HintMsgSummon,
		protocol.HintMsgSpSummon,
		protocol.HintMsgSet,
		protocol.HintMsgFaceUp,
		protocol.HintMsgEquip,
		protocol.HintMsgControl,
		protocol.HintMsgFaceUpAttack,
		protocol.HintMsgFaceUpDefense,
		protocol.HintMsgToField:
		return true
	default:
		return false
	}
}

func isGYBoundHint(hint uint64) bool {
	switch hint {
	case protocol.HintMsgRemove,
		protocol.HintMsgToDeck,
		protocol.HintMsgConfirm:
		return false
	default:
		return true
	}
}

func cardRetentionValue(code uint32, con, loc uint8, seq uint32, st *state.BoardState, lookup *CardLookup) float64 {
	cd := lookup.Get(code)
	atk := float64(0)
	cardType := uint32(0)
	if st != nil && uint32(loc) == protocol.LocationMZone && seq < 7 {
		if m := st.Players[con&0x1].MZone[seq]; m != nil {
			if m.Attack > 0 {
				atk = float64(m.Attack)
			}
			cardType = m.Type
		}
	}
	if cd != nil {
		if atk == 0 && cd.ATK > 0 {
			atk = float64(cd.ATK)
		}
		if cardType == 0 {
			cardType = cd.Type
		}
	}
	ret := 0.5 + atk/1200.0
	if cd != nil {
		ret += cd.Scores[carddb.IdxOmniNegate]*5.0 +
			cd.Scores[carddb.IdxBossPayoff]*4.5 +
			cd.Scores[carddb.IdxStarter]*4.0 +
			cd.Scores[carddb.IdxHandTrap]*3.5 +
			cd.Scores[carddb.IdxNegate]*3.0 +
			cd.Scores[carddb.IdxDrawPower]*3.0 +
			cd.Scores[carddb.IdxBoardBreaker]*2.5 +
			cd.Scores[carddb.IdxFloodgate]*2.5 +
			cd.Scores[carddb.IdxExtender]*2.0 +
			cd.Scores[carddb.IdxQuickDisruption]*2.0
		if cd.RoleMask == 0 && (cd.Type&protocol.TypeNormal) != 0 {
			ret *= 0.6
		}
	}
	if (cardType & protocol.TypeToken) != 0 {
		ret *= 0.25
	}
	return ret
}

func ownSacrificeCost(code uint32, con, loc uint8, seq uint32, hint uint64, st *state.BoardState, lookup *CardLookup) float64 {
	cd := lookup.Get(code)
	ret := cardRetentionValue(code, con, loc, seq, st, lookup)
	cost := 4.0 + ret
	cardType := uint32(0)
	if cd != nil {
		cardType = cd.Type
	}
	var fieldCard *state.CardInstance
	if st != nil && uint32(loc) == protocol.LocationMZone && seq < 7 {
		fieldCard = st.Players[con&0x1].MZone[seq]
		if fieldCard != nil && fieldCard.Type != 0 {
			cardType = fieldCard.Type
		}
	}

	switch {
	case (cardType & protocol.TypeToken) != 0:
		cost = 0.0
	case fieldCard != nil && wasAttackedThisTurn(st, con, seq):
		cost = 0.6
	case fieldCard != nil && (cardType&protocol.TypeXyz) != 0 && fieldCard.OverlayCount == 0:
		cost = 0.8
	case cd != nil && (cd.Type&protocol.TypeMonster) != 0 && (cd.Type&protocol.TypeNormal) != 0 && cd.RoleMask == 0:
		cost = 1.0
	case cd != nil && cd.Scores[carddb.IdxGYResource] >= 0.5 && isGYBoundHint(hint):
		cost = 2.0
	case isDuplicateActivatedCardInHand(code, con, loc, st):
		cost = 2.5
	}

	if hint == protocol.HintMsgDiscard && cd != nil && cd.Scores[carddb.IdxStarter] >= 0.5 && isSoleUnactivatedStarterInHand(code, con, st, lookup) {
		cost += 12.0
	}
	if protection := activeMonsterSacrificePenalty(code, con, loc, seq, st, lookup); protection > 0 {
		cost += protection
	}
	return cost
}

func wasAttackedThisTurn(st *state.BoardState, controller uint8, sequence uint32) bool {
	if st == nil || st.AttackedThisTurn == nil {
		return false
	}
	key := (uint32(controller&0x1) << 8) | sequence
	return st.AttackedThisTurn[key]
}

func isDuplicateActivatedCardInHand(code uint32, controller, location uint8, st *state.BoardState) bool {
	if st == nil || location != uint8(protocol.LocationHand) || code == 0 || st.ActivatedThisTurn[code] == 0 {
		return false
	}
	for _, card := range st.Players[controller&0x1].Hand {
		if card.Code == code {
			return true
		}
	}
	return false
}

func isSoleUnactivatedStarterInHand(code uint32, controller uint8, st *state.BoardState, lookup *CardLookup) bool {
	if st == nil {
		return false
	}
	count := 0
	for _, card := range st.Players[controller&0x1].Hand {
		cd := lookup.Get(card.Code)
		if cd != nil && cd.Scores[carddb.IdxStarter] >= 0.5 && st.ActivatedThisTurn[card.Code] == 0 {
			count++
		}
	}
	cd := lookup.Get(code)
	return count == 1 && cd != nil && cd.Scores[carddb.IdxStarter] >= 0.5 && st.ActivatedThisTurn[code] == 0
}

func activeMonsterSacrificePenalty(code uint32, controller, location uint8, sequence uint32, st *state.BoardState, lookup *CardLookup) float64 {
	if st == nil || uint32(location) != protocol.LocationMZone || sequence >= 7 {
		return 0
	}
	monster := st.Players[controller&0x1].MZone[sequence]
	if monster == nil || (monster.Position&protocol.PosFaceUp) == 0 {
		return 0
	}
	card := lookup.Get(code)
	threat := protectedMonsterThreat(card)
	if threat == 0 || sacrificeAdvancesThreat(st, controller&0x1, sequence, threat, lookup) {
		return 0
	}
	penalty := 12.0 + 6.0*math.Min(threat, 1.0)
	return math.Min(penalty, 18.0)
}

func protectedMonsterThreat(card *carddb.CardRecord) float64 {
	if card == nil {
		return 0
	}
	threat := math.Max(card.Scores[carddb.IdxOmniNegate], card.Scores[carddb.IdxNegate])
	threat = math.Max(threat, card.Scores[carddb.IdxFloodgate])
	threat = math.Max(threat, card.Scores[carddb.IdxBossPayoff])
	if threat == 0 && (card.RoleMask.Has(carddb.RoleOmniNegate) || card.RoleMask.Has(carddb.RoleNegate) || card.RoleMask.Has(carddb.RoleFloodgate) || card.RoleMask.Has(carddb.RoleBossPayoff)) {
		threat = 0.75
	}
	return threat
}

func sacrificeAdvancesThreat(st *state.BoardState, player uint8, sequence uint32, protectedThreat float64, lookup *CardLookup) bool {
	if sequence < 7 {
		remaining := *st
		remaining.Players[player].MZone[sequence] = nil
		if hasClearBoardLethal(&remaining, player, lookup) {
			return true
		}
	}
	if len(st.CurrentChain) == 0 {
		return false
	}
	top := st.CurrentChain[len(st.CurrentChain)-1]
	if top.Controller&0x1 != player {
		return false
	}
	return protectedMonsterThreat(lookup.Get(top.Code)) >= protectedThreat+0.2
}

func isBoardBreaker(card *carddb.CardRecord) bool {
	return card != nil && (card.RoleMask.Has(carddb.RoleBoardBreaker) || card.Scores[carddb.IdxBoardBreaker] >= 0.5)
}

func hasOpponentDisruption(st *state.BoardState, me uint8, lookup *CardLookup) bool {
	if st == nil {
		return false
	}
	opp := 1 - (me & 0x1)
	for _, monster := range st.Players[opp].MZone {
		if monster == nil || (monster.Position&protocol.PosFaceUp) == 0 {
			continue
		}
		card := lookup.Get(monster.Code)
		if card != nil && (card.RoleMask.Has(carddb.RoleOmniNegate) || card.RoleMask.Has(carddb.RoleNegate) || card.RoleMask.Has(carddb.RoleQuickDisruption) ||
			card.Scores[carddb.IdxOmniNegate] >= 0.5 || card.Scores[carddb.IdxNegate] >= 0.5 || card.Scores[carddb.IdxQuickDisruption] >= 0.5) {
			return true
		}
	}
	setBackrow := 0
	for _, card := range st.Players[opp].SZone {
		if card != nil && (card.Position&protocol.PosFaceUp) == 0 {
			setBackrow++
		}
	}
	return setBackrow >= 2
}

func selfHarmActivationPenalty(card *carddb.CardRecord, st *state.BoardState, me uint8, lookup *CardLookup) float64 {
	if card == nil || st == nil || !hasBoardAdvantage(st, me, lookup) {
		return 0
	}
	text := strings.ToLower(card.Name + " " + card.Desc)
	destructive := strings.Contains(text, "destroy") || strings.Contains(text, "banish") || strings.Contains(text, "remove from the field") ||
		strings.Contains(text, "raigeki") || strings.Contains(text, "dark hole") || strings.Contains(text, "feather duster") ||
		strings.Contains(text, "lightning storm") || strings.Contains(text, "evenly matched")
	if !destructive {
		return 0
	}
	opp := 1 - (me & 0x1)
	oppMonsters := countMZone(st.Players[opp])
	oppBackrow := countSZone(st.Players[opp])
	needsMonsters := strings.Contains(text, "monster")
	needsBackrow := strings.Contains(text, "spell") || strings.Contains(text, "trap")
	switch {
	case needsMonsters && needsBackrow:
		if oppMonsters > 0 || oppBackrow > 0 {
			return 0
		}
	case needsMonsters:
		if oppMonsters > 0 {
			return 0
		}
	case needsBackrow:
		if oppBackrow > 0 {
			return 0
		}
	default:
		if oppMonsters > 0 || oppBackrow > 0 {
			return 0
		}
	}
	return 12.0
}

func hasBoardAdvantage(st *state.BoardState, me uint8, lookup *CardLookup) bool {
	opp := 1 - (me & 0x1)
	boardValue := func(player uint8) float64 {
		value := 0.0
		for _, monster := range st.Players[player].MZone {
			if monster == nil {
				continue
			}
			value += 1.0 + float64(effectiveATK(monster, lookup))/6000.0
			if card := lookup.Get(monster.Code); card != nil {
				value += protectedMonsterThreat(card)
			}
		}
		for _, card := range st.Players[player].SZone {
			if card != nil {
				value += 0.75
			}
		}
		return value
	}
	return boardValue(me&0x1) > boardValue(opp)
}

func countMZone(ps state.PlayerState) int {
	n := 0
	for _, card := range ps.MZone {
		if card != nil {
			n++
		}
	}
	return n
}

func chokePointThreat(card *carddb.CardRecord, st *state.BoardState) float64 {
	threat := chainLinkThreat(card)
	if card == nil {
		return threat
	}
	isExtraDeck := (card.Type & (protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink)) != 0
	if isExtraDeck {
		threat += 0.35
	}
	if card.Scores[carddb.IdxStarter] >= 0.5 {
		threat += 0.4
	}
	if st != nil && st.OppNormalSummoned {
		threat += 0.3
	}
	otherImpact := math.Max(card.Scores[carddb.IdxStarter], card.Scores[carddb.IdxExtender])
	otherImpact = math.Max(otherImpact, card.Scores[carddb.IdxBoardBreaker])
	otherImpact = math.Max(otherImpact, card.Scores[carddb.IdxBossPayoff])
	otherImpact = math.Max(otherImpact, card.Scores[carddb.IdxNegate])
	otherImpact = math.Max(otherImpact, card.Scores[carddb.IdxOmniNegate])
	otherImpact = math.Max(otherImpact, card.Scores[carddb.IdxFloodgate])
	otherImpact = math.Max(otherImpact, card.Scores[carddb.IdxQuickDisruption])
	if card.Scores[carddb.IdxDrawPower] >= 0.5 && otherImpact < 0.3 && !isExtraDeck {
		return math.Min(threat, 0.15)
	}
	return math.Min(threat, 2.5)
}

func hasOwnNegateInChain(st *state.BoardState, me uint8, lookup *CardLookup) bool {
	if st == nil || len(st.CurrentChain) == 0 {
		return false
	}
	for _, link := range st.CurrentChain {
		if (link.Controller & 0x1) != (me & 0x1) {
			continue
		}
		cd := lookup.Get(link.Code)
		if cd == nil {
			continue
		}
		if cd.RoleMask.Has(carddb.RoleNegate) || cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleHandTrap) ||
			cd.Scores[carddb.IdxNegate] >= 0.5 || cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxHandTrap] >= 0.5 {
			return true
		}
	}
	return false
}

func oppTotalATK(st *state.BoardState, opp uint8, lookup *CardLookup) int32 {
	if st == nil {
		return 0
	}
	var total int32
	for _, m := range st.Players[opp&0x1].MZone {
		if m == nil || m.Code == 0 || (m.Position&protocol.PosFaceDown) != 0 {
			continue
		}
		atk := effectiveATK(m, lookup)
		if atk > 0 {
			total += atk
		}
	}
	return total
}

func opponentThreatValue(code uint32, con, loc uint8, seq uint32, st *state.BoardState, lookup *CardLookup) float64 {
	cd := lookup.Get(code)
	atk := float64(0)
	if st != nil && uint32(loc) == protocol.LocationMZone && seq < 7 {
		if m := st.Players[con&0x1].MZone[seq]; m != nil && m.Attack > 0 {
			atk = float64(m.Attack)
		}
	}
	if atk == 0 && cd != nil && cd.ATK > 0 {
		atk = float64(cd.ATK)
	}
	val := 1.5 + atk/1500.0
	if cd != nil {
		val += cd.Scores[carddb.IdxOmniNegate]*7.5 +
			cd.Scores[carddb.IdxFloodgate]*6.5 +
			cd.Scores[carddb.IdxBossPayoff]*3.8 +
			cd.Scores[carddb.IdxNegate]*3.0 +
			cd.Scores[carddb.IdxQuickDisruption]*2.5 +
			cd.Scores[carddb.IdxStarter]*2.0 +
			cd.Scores[carddb.IdxExtender]*1.2
		if uint32(loc) == protocol.LocationGrave {
			val += cd.Scores[carddb.IdxGYResource] * 2.5
		}
	}
	if (uint32(loc) & protocol.LocationOnField) != 0 {
		val *= 1.4
		if isActiveFloodgate(code, cd, con, loc, seq, st) {
			val += 12.0
		}
	}
	return val
}

func isActiveFloodgate(code uint32, cd *carddb.CardRecord, con, loc uint8, seq uint32, st *state.BoardState) bool {
	var fieldCard *state.CardInstance
	if st != nil {
		switch uint32(loc) {
		case protocol.LocationMZone:
			if seq < 7 {
				fieldCard = st.Players[con&0x1].MZone[seq]
			}
		case protocol.LocationSZone:
			if seq < 8 {
				fieldCard = st.Players[con&0x1].SZone[seq]
			}
		}
	}
	if !isFaceUpFieldCard(fieldCard) {
		return false
	}
	if cd != nil && (cd.RoleMask.Has(carddb.RoleFloodgate) || cd.Scores[carddb.IdxFloodgate] >= 0.5) {
		return true
	}
	switch code {
	case 82732705, // Skill Drain
		53334471, // Gozen Match
		90846359, // Rivalry of Warlords
		24207889, // There Can Be Only One
		30241314, // Macro Cosmos
		58921041, // Anti-Spell Fragrance
		81674782: // Dimensional Fissure
		return true
	default:
		return false
	}
}

func cardAcquireValue(cd *carddb.CardRecord, loc uint8, hint uint64) float64 {
	if cd == nil {
		return 1.5
	}
	atk := float64(0)
	if cd.ATK > 0 {
		atk = float64(cd.ATK)
	}
	switch hint {
	case protocol.HintMsgSpSummon, protocol.HintMsgSummon, protocol.HintMsgToField,
		protocol.HintMsgFaceUp, protocol.HintMsgFaceUpAttack, protocol.HintMsgFaceUpDefense:
		return 1.5 +
			cd.Scores[carddb.IdxOmniNegate]*4.5 +
			cd.Scores[carddb.IdxBossPayoff]*4.0 +
			cd.Scores[carddb.IdxStarter]*3.2 +
			cd.Scores[carddb.IdxFloodgate]*3.0 +
			cd.Scores[carddb.IdxExtender]*2.5 +
			cd.Scores[carddb.IdxNegate]*2.5 +
			atk/1200.0
	case protocol.HintMsgSet:
		return 1.5 +
			cd.Scores[carddb.IdxOmniNegate]*3.5 +
			cd.Scores[carddb.IdxNegate]*3.0 +
			cd.Scores[carddb.IdxFloodgate]*3.0 +
			cd.Scores[carddb.IdxQuickDisruption]*2.5 +
			cd.Scores[carddb.IdxStarter]*2.0 +
			cd.Scores[carddb.IdxBoardBreaker]*2.0
	default:
		val := 1.5 +
			cd.Scores[carddb.IdxStarter]*4.0 +
			cd.Scores[carddb.IdxDrawPower]*3.5 +
			cd.Scores[carddb.IdxOmniNegate]*3.0 +
			cd.Scores[carddb.IdxExtender]*2.8 +
			cd.Scores[carddb.IdxBossPayoff]*2.8 +
			cd.Scores[carddb.IdxHandTrap]*2.5 +
			cd.Scores[carddb.IdxBoardBreaker]*2.2 +
			cd.Scores[carddb.IdxNegate]*2.0 +
			atk/1500.0
		if uint32(loc) == protocol.LocationGrave {
			val += cd.Scores[carddb.IdxBossPayoff] * 0.8
		}
		return val
	}
}

func scoreSelectItemDelta(item protocol.SelectCardItem, me, opp uint8, hint uint64, st *state.BoardState, lookup *CardLookup) float64 {
	ctrl := item.Loc.Controller & 0x1
	if ctrl == opp {
		if hint == protocol.HintMsgAttackTarget {
			return scoreBattleTarget(item, me, st, lookup)
		}
		return 6.0 + opponentThreatValue(item.Code, ctrl, item.Loc.Location, item.Loc.Sequence, st, lookup) -
			opponentProtectionPenalty(item.Code, hint, lookup)
	}
	if isCostOrRemovalHint(hint) {
		return -ownSacrificeCost(item.Code, ctrl, item.Loc.Location, item.Loc.Sequence, hint, st, lookup)
	}
	if isBeneficialHint(hint) {
		return cardAcquireValue(lookup.Get(item.Code), item.Loc.Location, hint)
	}
	switch uint32(item.Loc.Location) {
	case protocol.LocationHand:
		return -ownSacrificeCost(item.Code, ctrl, item.Loc.Location, item.Loc.Sequence, hint, st, lookup)
	case protocol.LocationDeck, protocol.LocationGrave, protocol.LocationExtra, protocol.LocationRemoved:
		return cardAcquireValue(lookup.Get(item.Code), item.Loc.Location, hint)
	default:
		return cardAcquireValue(lookup.Get(item.Code), item.Loc.Location, hint) * 0.5
	}
}

func opponentProtectionPenalty(code uint32, hint uint64, lookup *CardLookup) float64 {
	protection := lookup.Protection(code)
	if protection == 0 {
		return 0
	}
	penalty := 0.0
	if isEffectRemovalHint(hint) {
		if protection.Has(ProtUntargetable) {
			penalty += 14.0
		}
		if protection.Has(ProtUnaffected) {
			penalty += 14.0
		}
	}
	if hint == protocol.HintMsgDestroy {
		if protection.Has(ProtEffectIndestructible) && !protection.Has(ProtUnaffected) {
			penalty += 12.0
		}
		if protection.Has(ProtGYFloater) {
			penalty += 5.0
		}
	}
	return penalty
}

func isEffectRemovalHint(hint uint64) bool {
	switch hint {
	case protocol.HintMsgDestroy, protocol.HintMsgRemove, protocol.HintMsgToGrave,
		protocol.HintMsgToDeck, protocol.HintMsgRToHand, protocol.HintMsgAToHand,
		protocol.HintMsgTarget:
		return true
	default:
		return false
	}
}

func scoreBattleTarget(item protocol.SelectCardItem, me uint8, st *state.BoardState, lookup *CardLookup) float64 {
	ctrl := item.Loc.Controller & 0x1
	threat := opponentThreatValue(item.Code, ctrl, item.Loc.Location, item.Loc.Sequence, st, lookup)
	if st == nil || uint32(item.Loc.Location) != protocol.LocationMZone || item.Loc.Sequence >= 7 {
		return 6.0 + threat
	}
	defCard := st.Players[ctrl].MZone[item.Loc.Sequence]
	position := item.Loc.Position
	if defCard != nil {
		position = defCard.Position
	}
	faceDown := (position&protocol.PosFaceDown) != 0 || (position&protocol.PosFaceUp) == 0 && (defCard == nil || !defCard.Public)
	def := battleDefender{
		seq:      int(item.Loc.Sequence),
		code:     item.Code,
		faceDown: faceDown,
		isAttack: !faceDown && (position&protocol.PosFaceUpAttack) != 0,
		prot:     lookup.Protection(item.Code),
		value:    threat,
		critical: isCriticalBattleTarget(lookup.Get(item.Code)),
	}
	if defCard != nil {
		def.atk = effectiveATK(defCard, lookup)
		def.def = effectiveDEF(defCard, lookup)
	} else if cd := lookup.Get(item.Code); cd != nil {
		def.atk, def.def = cd.ATK, cd.DEF
	}
	if faceDown && def.def <= 0 {
		def.def = faceDownDefenseEstimate
	}

	best := math.Inf(-1)
	if st.ActiveAttackerSeq >= 0 && st.ActiveAttackerSeq < 7 {
		if monster := st.Players[me&0x1].MZone[st.ActiveAttackerSeq]; monster != nil {
			atk := effectiveATK(monster, lookup)
			if atk > 0 {
				attacker := battleAttacker{
					seq:   uint8(st.ActiveAttackerSeq),
					code:  monster.Code,
					atk:   atk,
					value: cardRetentionValue(monster.Code, me, uint8(protocol.LocationMZone), uint32(st.ActiveAttackerSeq), st, lookup),
					prot:  lookup.Protection(monster.Code),
				}
				if out := evaluateBattleOutcome(attacker, def); out.valid {
					return 7.0 + out.scoreContribution + math.Min(threat, 10.0)*0.15
				}
				return 5.0 + math.Min(threat, 8.0)*0.1
			}
		}
	}
	for seq, monster := range st.Players[me&0x1].MZone {
		if monster == nil || (monster.Position&protocol.PosFaceUpAttack) == 0 || wasAttackedThisTurn(st, me, uint32(seq)) {
			continue
		}
		atk := effectiveATK(monster, lookup)
		if atk <= 0 {
			continue
		}
		attacker := battleAttacker{
			seq:   uint8(seq),
			code:  monster.Code,
			atk:   atk,
			value: cardRetentionValue(monster.Code, me, uint8(protocol.LocationMZone), uint32(seq), st, lookup),
			prot:  lookup.Protection(monster.Code),
		}
		if out := evaluateBattleOutcome(attacker, def); out.valid && out.scoreContribution > best {
			best = out.scoreContribution
		}
	}
	if math.IsInf(best, -1) {
		return 5.0 + math.Min(threat, 8.0)*0.1
	}
	return 7.0 + best + math.Min(threat, 10.0)*0.15
}

func chainLinkThreat(cd *carddb.CardRecord) float64 {
	if cd == nil {
		return 0.55
	}
	weights := []float64{
		cd.Scores[carddb.IdxBoardBreaker] * 1.20,
		cd.Scores[carddb.IdxDrawPower] * 1.15,
		cd.Scores[carddb.IdxStarter] * 1.10,
		cd.Scores[carddb.IdxOmniNegate] * 1.05,
		cd.Scores[carddb.IdxBossPayoff] * 0.95,
		cd.Scores[carddb.IdxFloodgate] * 0.90,
		cd.Scores[carddb.IdxExtender] * 0.75,
		cd.Scores[carddb.IdxNegate] * 0.65,
		cd.Scores[carddb.IdxQuickDisruption] * 0.55,
	}
	maxW := 0.0
	sumW := 0.0
	for _, w := range weights {
		if w > maxW {
			maxW = w
		}
		sumW += w
	}
	threat := maxW + 0.20*(sumW-maxW)

	if (cd.Type & protocol.TypeMonster) != 0 {
		if cd.ATK > 0 {
			threat += math.Min(float64(cd.ATK)/8000.0, 0.45)
		}
		if (cd.Type & (protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink)) != 0 {
			threat += 0.25
		}
	} else if (cd.Type & protocol.TypeCounter) != 0 {
		threat += 0.45
	} else if threat == 0 {
		threat = 0.10
	}

	if threat > 1.8 {
		threat = 1.8
	}
	return threat
}

func minSumParam(op uint32) uint32 {
	o1 := op & 0xffff
	o2 := op >> 16
	if o2 != 0 && (o1 == 0 || o2 < o1) {
		return o2
	}
	return o1
}

func effectiveATK(c *state.CardInstance, lookup *CardLookup) int32 {
	if c == nil {
		return 0
	}
	if c.Attack > 0 {
		return c.Attack
	}
	if cd := lookup.Get(c.Code); cd != nil && cd.ATK > 0 {
		return cd.ATK
	}
	return 0
}

func effectiveDEF(c *state.CardInstance, lookup *CardLookup) int32 {
	if c == nil {
		return 0
	}
	if c.Defense > 0 {
		return c.Defense
	}
	if cd := lookup.Get(c.Code); cd != nil && cd.DEF > 0 {
		return cd.DEF
	}
	return 0
}

func countSZone(ps state.PlayerState) int {
	n := 0
	for _, s := range ps.SZone {
		if s != nil {
			n++
		}
	}
	return n
}

// hasClearBoardLethal reports whether me's face-up Attack monsters have guaranteed lethal damage
// through opp's visible Monster Zone blockers (conservatively returning false if opp has face-down
// or unknown monsters).
func isOTKCloser(cd *carddb.CardRecord) bool {
	if cd == nil {
		return false
	}
	if cd.ATK >= 2800 {
		return true
	}
	text := strings.ToLower(cd.Desc)
	return strings.Contains(text, "second attack") ||
		strings.Contains(text, "attack twice") ||
		strings.Contains(text, "attack all") ||
		strings.Contains(text, "double any battle damage") ||
		strings.Contains(text, "piercing battle damage")
}

func hasLiveMainPhaseCombo(pr *protocol.SelectIdleCmdPrompt, lookup *CardLookup) bool {
	if pr == nil {
		return false
	}
	if len(pr.SpSummonable) > 0 {
		return true
	}
	for _, s := range pr.Summonable {
		cd := lookup.Get(s.Code)
		if cd == nil {
			return true
		}
		isPureHT := (cd.RoleMask.Has(carddb.RoleHandTrap) || cd.Scores[carddb.IdxHandTrap] >= 0.5) && !cd.RoleMask.Has(carddb.RoleStarter)
		if !isPureHT || cd.ATK > 1000 {
			return true
		}
	}
	for _, a := range pr.Activatables {
		cd := lookup.Get(a.Code)
		if cd == nil {
			continue
		}
		if cd.Scores[carddb.IdxStarter] >= 0.5 || cd.Scores[carddb.IdxExtender] >= 0.5 || cd.Scores[carddb.IdxDrawPower] >= 0.5 ||
			cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender|carddb.RoleDrawPower) {
			return true
		}
	}
	return false
}

func wouldUnlockLethalByAttack(st *state.BoardState, me uint8, seq int, lookup *CardLookup) bool {
	if st == nil || seq < 0 || seq >= 7 {
		return false
	}
	me &= 0x1
	m := st.Players[me].MZone[seq]
	if m == nil || (m.Position&protocol.PosDefense) == 0 {
		return false
	}
	cloned := *st
	mCopy := *m
	mCopy.Position = protocol.PosFaceUpAttack
	cloned.Players[me].MZone[seq] = &mCopy
	return hasClearBoardLethal(&cloned, me, lookup)
}

func wouldUnlockLethalBySummon(st *state.BoardState, me uint8, atk int32, lookup *CardLookup) bool {
	if st == nil || atk <= 0 {
		return false
	}
	me &= 0x1
	if hasClearBoardLethal(st, me, lookup) {
		return false
	}
	cloned := *st
	slot := -1
	for i := 0; i < 5; i++ {
		if cloned.Players[me].MZone[i] == nil {
			slot = i
			break
		}
	}
	if slot < 0 {
		return false
	}
	cloned.Players[me].MZone[slot] = &state.CardInstance{Attack: atk, Position: protocol.PosFaceUpAttack, Public: true}
	return hasClearBoardLethal(&cloned, me, lookup)
}

func hasClearBoardLethal(st *state.BoardState, me uint8, lookup *CardLookup) bool {
	if st == nil {
		return false
	}
	me &= 0x1
	opp := 1 - me
	oppLP := st.Players[opp].LP
	if oppLP <= 0 {
		return false // Never skip MP1 if LP is 0 due to desync or cannot-lose-LP effect
	}

	type lethalAttacker struct {
		atk      int32
		piercing bool
	}
	attackers := make([]lethalAttacker, 0, 7)
	for seq, m := range st.Players[me].MZone {
		if m == nil || (m.Position&protocol.PosFaceUpAttack) == 0 {
			continue
		}
		if st.AttackedThisTurn != nil && st.AttackedThisTurn[(uint32(me)<<8)|uint32(seq)] {
			continue
		}
		if atk := effectiveATK(m, lookup); atk > 0 {
			attackers = append(attackers, lethalAttacker{
				atk:      atk,
				piercing: hasPiercingBattleDamage(lookup.Get(m.Code)),
			})
		}
	}
	if len(attackers) == 0 {
		return false
	}
	sort.Slice(attackers, func(i, j int) bool { return attackers[i].atk < attackers[j].atk })

	type blocker struct {
		stat           int32
		isAttack       bool
		indestructible bool
	}
	blockers := make([]blocker, 0, 7)
	anyIndestructible := false
	for _, m := range st.Players[opp].MZone {
		if m == nil {
			continue
		}
		// Conservatively treat face-down or unknown opponent monsters as potential battle threats.
		if (m.Position&protocol.PosFaceDown) != 0 || (m.Position&protocol.PosFaceUp) == 0 || (!m.Public && m.Code == 0) {
			return false
		}
		prot := CardProtections(lookup.Get(m.Code))
		if lookup != nil {
			prot |= lookup.Protection(m.Code)
		}
		ind := prot.Has(ProtBattleIndestructible)
		if ind {
			anyIndestructible = true
		}
		if (m.Position & protocol.PosFaceUpAttack) != 0 {
			blockers = append(blockers, blocker{stat: effectiveATK(m, lookup), isAttack: true, indestructible: ind})
		} else {
			blockers = append(blockers, blocker{stat: effectiveDEF(m, lookup), isAttack: false, indestructible: ind})
		}
	}

	// Check A: Greedy full blocker clear (assign lowest-ATK attacker that beats each blocker) + direct attacks.
	if !anyIndestructible {
		sort.Slice(blockers, func(i, j int) bool {
			if blockers[i].stat != blockers[j].stat {
				return blockers[i].stat > blockers[j].stat
			}
			// Defense blockers require strict '>' so assign them before equal-stat Attack blockers.
			return !blockers[i].isAttack && blockers[j].isAttack
		})

		used := make([]bool, len(attackers))
		var totalDmg int64
		clearedAll := true
		for _, b := range blockers {
			chosen := -1
			for i, a := range attackers {
				if !used[i] && a.atk > b.stat {
					chosen = i
					break
				}
			}
			if chosen < 0 && b.isAttack && b.stat > 0 {
				for i, a := range attackers {
					if !used[i] && a.atk == b.stat {
						chosen = i
						break
					}
				}
			}
			if chosen < 0 {
				clearedAll = false
				break
			}
			used[chosen] = true
			if b.isAttack || attackers[chosen].piercing {
				totalDmg += int64(attackers[chosen].atk - b.stat)
			}
		}
		if clearedAll {
			for i, a := range attackers {
				if !used[i] {
					totalDmg += int64(a.atk)
				}
			}
			if totalDmg >= int64(oppLP) {
				return true
			}
		}
	}

	// Check B: Lethal battle overflow on Attack-position (or piercing vs Defense) blockers.
	atkBlockers := make([]int32, 0, len(blockers))
	defBlockers := make([]int32, 0, len(blockers))
	for _, b := range blockers {
		if b.isAttack {
			atkBlockers = append(atkBlockers, b.stat)
		} else {
			defBlockers = append(defBlockers, b.stat)
		}
	}
	if len(atkBlockers) > 0 || len(defBlockers) > 0 {
		sort.Slice(atkBlockers, func(i, j int) bool { return atkBlockers[i] < atkBlockers[j] })
		sort.Slice(defBlockers, func(i, j int) bool { return defBlockers[i] < defBlockers[j] })
		var overflowDmg int64
		biAtk, biDef := 0, 0
		for ai := len(attackers) - 1; ai >= 0; ai-- {
			bestHit := int32(0)
			useDef := false
			if biAtk < len(atkBlockers) && attackers[ai].atk > atkBlockers[biAtk] {
				bestHit = attackers[ai].atk - atkBlockers[biAtk]
			}
			if attackers[ai].piercing && biDef < len(defBlockers) && attackers[ai].atk > defBlockers[biDef] {
				if d := attackers[ai].atk - defBlockers[biDef]; d > bestHit {
					bestHit = d
					useDef = true
				}
			}
			if bestHit <= 0 {
				continue
			}
			overflowDmg += int64(bestHit)
			if useDef {
				biDef++
			} else {
				biAtk++
			}
		}
		if overflowDmg >= int64(oppLP) {
			return true
		}
	}

	return false
}

func allOppMonstersTrapImmune(st *state.BoardState, opp uint8, lookup *CardLookup) bool {
	if st == nil || lookup == nil {
		return false
	}
	seen := 0
	for _, m := range st.Players[opp&0x1].MZone {
		if m == nil || m.Code == 0 || !isFaceUpFieldCard(m) {
			continue
		}
		seen++
		cd := lookup.Get(m.Code)
		prot := CardProtections(cd) | lookup.Protection(m.Code)
		if !prot.Has(ProtTrapImmune) && !prot.Has(ProtUnaffected) {
			return false
		}
	}
	return seen > 0
}

func hasOppContinuousOrBossThreat(st *state.BoardState, opp uint8, lookup *CardLookup) bool {
	if st == nil || lookup == nil {
		return false
	}
	for _, m := range st.Players[opp&0x1].MZone {
		if m == nil || m.Code == 0 || !isFaceUpFieldCard(m) {
			continue
		}
		cd := lookup.Get(m.Code)
		if cd == nil {
			continue
		}
		if cd.RoleMask.Has(carddb.RoleFloodgate) ||
			cd.RoleMask.Has(carddb.RoleOmniNegate) ||
			cd.RoleMask.Has(carddb.RoleNegate) ||
			cd.RoleMask.Has(carddb.RoleBossPayoff) ||
			cd.Scores[carddb.IdxFloodgate] >= 0.5 ||
			cd.Scores[carddb.IdxOmniNegate] >= 0.5 ||
			cd.Scores[carddb.IdxNegate] >= 0.5 ||
			cd.Scores[carddb.IdxBossPayoff] >= 0.5 {
			return true
		}
	}
	return false
}

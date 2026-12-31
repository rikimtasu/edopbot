package search

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

const (
	// Canonical Nibiru, the Primal Being passcode.
	codeNibiru uint32 = 27204311
)

// ChokePointRule captures hand-trap interruption guidance for a specific opponent card,
// loaded from data/chokepoints.json.
type ChokePointRule struct {
	Name           string   `json:"name,omitempty"`
	Archetype      string   `json:"archetype,omitempty"`
	Priority       float64  `json:"priority,omitempty"`         // Additive threat delta [-1.5, +2.0]
	BestHandTraps  []uint32 `json:"best_hand_traps,omitempty"`  // Hand traps that shine against this target
	AvoidHandTraps []uint32 `json:"avoid_hand_traps,omitempty"` // Hand traps to hold against this target
	HoldBait       bool     `json:"hold_bait,omitempty"`        // Hold limited hand traps (bait / low-value draw)
	MustInterrupt  bool     `json:"must_interrupt,omitempty"`   // Game-deciding choke point (marks urgent)
	Note           string   `json:"note,omitempty"`
}

// NibiruTimingRule controls when edopbot holds vs. drops Nibiru, the Primal Being.
type NibiruTimingRule struct {
	Code                   uint32 `json:"code,omitempty"`
	MinOppMonsters         int    `json:"min_opp_monsters,omitempty"`
	MinOppTotalATK         int32  `json:"min_opp_total_atk,omitempty"`
	HoldIfOwnBoardStronger bool   `json:"hold_if_own_board_stronger,omitempty"`
}

// ChokePointTable holds parsed choke-point interruption rules indexed by canonical card passcode.
type ChokePointTable struct {
	Version int                        `json:"version"`
	Nibiru  *NibiruTimingRule          `json:"nibiru,omitempty"`
	Cards   map[uint32]*ChokePointRule `json:"-"`
}

type chokePointsFile struct {
	Version int                        `json:"version"`
	Nibiru  *NibiruTimingRule          `json:"nibiru,omitempty"`
	Cards   map[string]*ChokePointRule `json:"cards"`
}

// ChokePointEval summarizes how ChokePointTable adjusts chain scoring for a (handTrap, target) pair.
type ChokePointEval struct {
	Matched       bool
	ThreatDelta   float64
	ChainBonus    float64
	HoldBait      bool
	MustInterrupt bool
	AvoidedHT     bool
}

// LoadChokePoints parses a chokepoints.json file from disk.
func LoadChokePoints(path string) (*ChokePointTable, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc chokePointsFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse chokepoints %q: %w", path, err)
	}
	out := &ChokePointTable{
		Version: doc.Version,
		Nibiru:  doc.Nibiru,
		Cards:   make(map[uint32]*ChokePointRule, len(doc.Cards)),
	}
	for k, rule := range doc.Cards {
		if rule == nil {
			continue
		}
		id64, err := strconv.ParseUint(k, 10, 32)
		if err != nil || id64 == 0 {
			continue
		}
		out.Cards[uint32(id64)] = rule
	}
	return out, nil
}

// LoadChokePointsIfExists loads chokepoints.json if present and valid; returns nil otherwise.
func LoadChokePointsIfExists(path string) *ChokePointTable {
	if path == "" {
		return nil
	}
	cp, err := LoadChokePoints(path)
	if err != nil || (len(cp.Cards) == 0 && cp.Nibiru == nil) {
		return nil
	}
	return cp
}

// canonicalCode resolves alternate-art passcodes to their canonical passcode via CardRecord.Alias.
func canonicalCode(code uint32, lookup *CardLookup) uint32 {
	if code == 0 || lookup == nil {
		return code
	}
	if cd := lookup.Get(code); cd != nil && cd.Alias != 0 {
		return cd.Alias
	}
	return code
}

// Get returns the ChokePointRule for targetCode (checking exact and canonical alias passcode).
func (ct *ChokePointTable) Get(targetCode uint32, lookup *CardLookup) *ChokePointRule {
	if ct == nil || ct.Cards == nil || targetCode == 0 {
		return nil
	}
	if rule := ct.Cards[targetCode]; rule != nil {
		return rule
	}
	if canon := canonicalCode(targetCode, lookup); canon != targetCode {
		return ct.Cards[canon]
	}
	return nil
}

// EvaluateChain scores a candidate hand trap or quick disruption against an opponent's top chain link.
func (ct *ChokePointTable) EvaluateChain(handTrapCode, targetCode uint32, lookup *CardLookup) ChokePointEval {
	rule := ct.Get(targetCode, lookup)
	if rule == nil {
		return ChokePointEval{}
	}
	eval := ChokePointEval{
		Matched:       true,
		ThreatDelta:   math.Max(-1.5, math.Min(2.0, rule.Priority)),
		HoldBait:      rule.HoldBait,
		MustInterrupt: rule.MustInterrupt,
	}
	canonHT := canonicalCode(handTrapCode, lookup)
	for _, avoid := range rule.AvoidHandTraps {
		if avoid == handTrapCode || avoid == canonHT {
			eval.AvoidedHT = true
			eval.ChainBonus -= 2.5
			break
		}
	}
	if !eval.AvoidedHT {
		for _, best := range rule.BestHandTraps {
			if best == handTrapCode || best == canonHT {
				eval.ChainBonus += 1.4
				break
			}
		}
	}
	return eval
}

func (ct *ChokePointTable) nibiruConfig() NibiruTimingRule {
	cfg := NibiruTimingRule{
		Code:                   codeNibiru,
		MinOppMonsters:         2,
		MinOppTotalATK:         3500,
		HoldIfOwnBoardStronger: true,
	}
	if ct != nil && ct.Nibiru != nil {
		if ct.Nibiru.Code != 0 {
			cfg.Code = ct.Nibiru.Code
		}
		if ct.Nibiru.MinOppMonsters > 0 {
			cfg.MinOppMonsters = ct.Nibiru.MinOppMonsters
		}
		if ct.Nibiru.MinOppTotalATK > 0 {
			cfg.MinOppTotalATK = ct.Nibiru.MinOppTotalATK
		}
		cfg.HoldIfOwnBoardStronger = ct.Nibiru.HoldIfOwnBoardStronger
	}
	return cfg
}

// EvaluateNibiru applies hold-vs-drop timing discipline when Nibiru, the Primal Being is chainable.
// Returns (score, true) when chCode is Nibiru; otherwise (0, false).
func (ct *ChokePointTable) EvaluateNibiru(
	chCode uint32,
	st *state.BoardState,
	me, opp uint8,
	topLink *state.ChainLink,
	topIsOpponent bool,
	lookup *CardLookup,
) (float64, bool) {
	cfg := ct.nibiruConfig()
	canon := canonicalCode(chCode, lookup)
	if chCode != cfg.Code && canon != cfg.Code {
		return 0, false
	}
	if st == nil {
		return 0, false
	}

	oppMonsters := countNonNilMonsters(st.Players[opp].MZone[:])
	if oppMonsters == 0 {
		return 0.2, true // Below Pass (2.0): never drop Nibiru on an empty board
	}

	myMonsters := countNonNilMonsters(st.Players[me].MZone[:])
	boardATK := func(side uint8) (total int32) {
		for _, m := range st.Players[side].MZone {
			if isFaceUpFieldCard(m) {
				total += effectiveATK(m, lookup)
			}
		}
		return total
	}
	oppATK, myATK := boardATK(opp), boardATK(me)
	oppLethal := incomingLethal(st, me, lookup)

	inLateOppPhase := st.TurnPlayer == opp && (st.Phase == protocol.PhaseBattleStart ||
		st.Phase == protocol.PhaseBattleStep || st.Phase == protocol.PhaseBattle || st.Phase == protocol.PhaseEnd)
	hasBossOrThreat := hasOppContinuousOrBossThreat(st, opp, lookup)

	// Detect if opponent's current chain link is about to establish a negate or must-interrupt payoff.
	topSetsUpThreat := false
	if topIsOpponent && topLink != nil {
		if rule := ct.Get(topLink.Code, lookup); rule != nil && (rule.MustInterrupt || rule.Priority >= 0.9) {
			topSetsUpThreat = true
		}
		if topCard := lookup.Get(topLink.Code); topCard != nil {
			if topCard.RoleMask.Has(carddb.RoleOmniNegate|carddb.RoleNegate|carddb.RoleBossPayoff) ||
				topCard.Scores[carddb.IdxOmniNegate] >= 0.5 || topCard.Scores[carddb.IdxBossPayoff] >= 0.7 {
				topSetsUpThreat = true
			}
		}
	}

	// Avoid wiping our own superior board unless opponent is threatening lethal or a boss/negate.
	if cfg.HoldIfOwnBoardStronger && myMonsters >= 2 && myATK > oppATK+1000 && !oppLethal && !hasBossOrThreat && !topSetsUpThreat {
		return 0.8, true // Below Pass (2.0): preserve our own stronger board
	}

	// During opponent's Main Phase, hold Nibiru on a small board (e.g. 1 low-ATK monster)
	// so opponent commits more bodies before we drop the rock.
	if !inLateOppPhase && !oppLethal && !hasBossOrThreat && !topSetsUpThreat &&
		oppMonsters < cfg.MinOppMonsters && oppATK < cfg.MinOppTotalATK {
		return 1.1, true // Below Pass (2.0): hold for bigger Nibiru value
	}

	// High-value Nibiru window: 2+ monsters / high ATK / boss threat / late phase / lethal.
	score := 8.2 + float64(min(oppMonsters, 5))*0.65
	if topSetsUpThreat || hasBossOrThreat {
		score += 1.5
	}
	if oppLethal || inLateOppPhase {
		score += 1.2
	}
	return score, true
}

func countNonNilMonsters(slots []*state.CardInstance) int {
	n := 0
	for _, c := range slots {
		if c != nil {
			n++
		}
	}
	return n
}

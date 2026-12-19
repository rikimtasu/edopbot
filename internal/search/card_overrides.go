package search

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// CardOverride captures declarative per-card tactical overrides loaded from data/card_overrides.json.
// Inspired by WindBot's ShouldNotBeTarget, ShouldBeDisabledBeforeItUseEffect, and sequencing rules,
// while remaining 100% data-driven and zero-migration.
type CardOverride struct {
	Name                   string   `json:"name,omitempty"`
	Note                   string   `json:"note,omitempty"`
	AvoidTargeting         bool     `json:"avoid_targeting,omitempty"`
	MustNegateBeforeEffect bool     `json:"must_negate_before_effect,omitempty"`
	HoldForOppChain        bool     `json:"hold_for_opp_chain,omitempty"`
	ThreatBonus            float64  `json:"threat_bonus,omitempty"`
	IdlePriorityBonus      float64  `json:"idle_priority_bonus,omitempty"`
	ChainPriorityBonus     float64  `json:"chain_priority_bonus,omitempty"`
	SacrificeCostBonus     float64  `json:"sacrifice_cost_bonus,omitempty"`
	PreferBefore           []uint32 `json:"prefer_before,omitempty"`
	PreferAfter            []uint32 `json:"prefer_after,omitempty"`
}

// CardOverrides holds parsed per-card overrides indexed by card passcode.
type CardOverrides struct {
	Version int                      `json:"version"`
	Cards   map[uint32]*CardOverride `json:"-"`
}

type cardOverridesFile struct {
	Version int                      `json:"version"`
	Cards   map[string]*CardOverride `json:"cards"`
}

// LoadCardOverrides parses a card_overrides.json file from disk.
func LoadCardOverrides(path string) (*CardOverrides, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc cardOverridesFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse card_overrides %q: %w", path, err)
	}
	out := &CardOverrides{
		Version: doc.Version,
		Cards:   make(map[uint32]*CardOverride, len(doc.Cards)),
	}
	for k, ov := range doc.Cards {
		if ov == nil {
			continue
		}
		id64, err := strconv.ParseUint(k, 10, 32)
		if err != nil || id64 == 0 {
			continue
		}
		out.Cards[uint32(id64)] = ov
	}
	return out, nil
}

// LoadCardOverridesIfExists loads card_overrides.json if present, returning nil silently if absent or invalid.
func LoadCardOverridesIfExists(path string) *CardOverrides {
	if path == "" {
		return nil
	}
	ov, err := LoadCardOverrides(path)
	if err != nil || len(ov.Cards) == 0 {
		return nil
	}
	return ov
}

// Get returns the override for code, or nil if none is configured.
func (co *CardOverrides) Get(code uint32) *CardOverride {
	if co == nil || co.Cards == nil || code == 0 {
		return nil
	}
	return co.Cards[code]
}

// IdleAdjustment returns the additive score delta for activating or summoning code in SelectIdleCmd.
func (co *CardOverrides) IdleAdjustment(code uint32, me uint8, st *state.BoardState) float64 {
	ov := co.Get(code)
	if ov == nil {
		return 0
	}
	delta := ov.IdlePriorityBonus
	if ov.HoldForOppChain && (st == nil || len(st.CurrentChain) == 0) {
		delta -= 5.0
	}
	if st != nil {
		if len(ov.PreferBefore) > 0 && hasAnyUnactivatedCard(st, me, ov.PreferBefore) {
			delta += 3.0
		}
		if len(ov.PreferAfter) > 0 && hasAnyUnactivatedCard(st, me, ov.PreferAfter) {
			delta -= 3.5
		}
	}
	return delta
}

// ChainAdjustment returns the additive score delta for chaining code in SelectChain.
func (co *CardOverrides) ChainAdjustment(code uint32, topLink *state.ChainLink, topIsOpponent bool, isDisrupt bool) float64 {
	if co == nil {
		return 0
	}
	var delta float64
	if ov := co.Get(code); ov != nil {
		delta += ov.ChainPriorityBonus
		if ov.HoldForOppChain && !topIsOpponent {
			delta -= 6.0
		}
	}
	if topIsOpponent && topLink != nil && isDisrupt {
		if oppOv := co.Get(topLink.Code); oppOv != nil && oppOv.MustNegateBeforeEffect {
			delta += 5.5
		}
	}
	return delta
}

// TargetPenalty returns a negative preference penalty when considering an opponent card marked avoid_targeting.
func (co *CardOverrides) TargetPenalty(code uint32) float64 {
	if ov := co.Get(code); ov != nil && ov.AvoidTargeting {
		return 12.0
	}
	return 0
}

// ThreatDelta returns the additive threat adjustment for an opponent card.
func (co *CardOverrides) ThreatDelta(code uint32) float64 {
	ov := co.Get(code)
	if ov == nil {
		return 0
	}
	delta := ov.ThreatBonus
	if ov.MustNegateBeforeEffect {
		delta += 6.0
	}
	return delta
}

// SacrificeDelta returns the additive sacrifice-cost adjustment for our own card.
func (co *CardOverrides) SacrificeDelta(code uint32) float64 {
	if ov := co.Get(code); ov != nil {
		return ov.SacrificeCostBonus
	}
	return 0
}

func hasAnyUnactivatedCard(st *state.BoardState, me uint8, codes []uint32) bool {
	if st == nil || len(codes) == 0 {
		return false
	}
	p := st.Players[me&0x1]
	for _, want := range codes {
		if want == 0 {
			continue
		}
		if st.ActivatedThisTurn != nil && st.ActivatedThisTurn[want] > 0 {
			continue
		}
		for _, c := range p.Hand {
			if c.Code == want {
				return true
			}
		}
		for _, m := range p.MZone {
			if m != nil && m.Code == want {
				return true
			}
		}
		for _, s := range p.SZone {
			if s != nil && s.Code == want && (s.Position&protocol.PosFaceDown) == 0 {
				return true
			}
		}
	}
	return false
}

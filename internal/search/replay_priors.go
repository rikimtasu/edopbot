package search

import (
	"encoding/json"
	"math"
	"os"
)

// ChokePointPrior stores empirical disruption statistics mined from offline replays
// for a single card's effect activation.
type ChokePointPrior struct {
	Code         uint32  `json:"c"`
	NegatedWins  int     `json:"nw"` // Disruptor wins when this card's activation was negated/disabled
	NegatedTotal int     `json:"nt"` // Total times this card's activation was negated/disabled
	ResolvedWins int     `json:"rw"` // Activator wins when this card's activation resolved
	ResolvedTot  int     `json:"rt"` // Total times this card's activation resolved
	ThreatBoost  float64 `json:"tb"` // Clamped empirical threat delta [-0.40 .. +1.20]
}

// OpenerPrior stores empirical Turn-1/Turn-2 opening action strength mined from offline replays.
type OpenerPrior struct {
	Code       uint32  `json:"c"`
	Turn1Wins  int     `json:"w"`
	Turn1Total int     `json:"t"`
	FirstPlays int     `json:"fp"` // Times played as one of the first 2 actions of Turn 1/2
	PriorBonus float64 `json:"pb"` // Clamped ISMCTS action-prior delta [-1.0 .. +2.5]
}

// ReplayPriors holds offline static lookup tables mined from .yrpX/.yrp replays.
// Loaded optionally at startup for O(1) runtime lookups with zero neural-network overhead.
type ReplayPriors struct {
	GeneratedAt  string                     `json:"generated_at"`
	ReplaysCount int                        `json:"replays_count"`
	ChokePoints  map[uint32]ChokePointPrior `json:"choke_points,omitempty"`
	Openers      map[uint32]OpenerPrior     `json:"openers,omitempty"`
}

// LoadReplayPriors loads a replay_priors.json file from disk.
func LoadReplayPriors(path string) (*ReplayPriors, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var p ReplayPriors
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// LoadReplayPriorsIfExists loads replay_priors.json if present on disk, returning nil otherwise.
func LoadReplayPriorsIfExists(path string) *ReplayPriors {
	if path == "" {
		return nil
	}
	p, err := LoadReplayPriors(path)
	if err != nil {
		return nil
	}
	return p
}

// ChokePointThreatBonus returns the empirical threat adjustment for negating/disrupting
// an opponent's card activation, clamped to [-0.40, +1.20].
func (p *ReplayPriors) ChokePointThreatBonus(code uint32) float64 {
	if p == nil || code == 0 || len(p.ChokePoints) == 0 {
		return 0
	}
	cp, ok := p.ChokePoints[code]
	if !ok {
		return 0
	}
	if cp.NegatedTotal < 2 && cp.ResolvedTot < 3 {
		return 0
	}
	return math.Max(-0.40, math.Min(1.20, cp.ThreatBoost))
}

// OpenerPriorBonus returns the empirical opening-line ISMCTS prior adjustment for a card,
// strongest on Turns 1-2, decayed on Turns 3-4, and 0 on later turns.
func (p *ReplayPriors) OpenerPriorBonus(code uint32, turn int) float64 {
	if p == nil || code == 0 || len(p.Openers) == 0 {
		return 0
	}
	if turn > 4 {
		return 0
	}
	op, ok := p.Openers[code]
	if !ok || op.Turn1Total < 3 {
		return 0
	}
	bonus := math.Max(-1.0, math.Min(2.5, op.PriorBonus))
	if turn >= 3 {
		bonus *= 0.35
	}
	return bonus
}

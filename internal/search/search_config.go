package search

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"time"
)

// TunedSearchConfig stores offline-tuned ISMCTS/RHEA search hyperparameters
// auto-loaded from ./data/search_config.json by LoadCardLookup and applied as defaults in NewEngine.
type TunedSearchConfig struct {
	Version           int     `json:"version"`
	GeneratedAt       string  `json:"generated_at,omitempty"`
	Optimizer         string  `json:"optimizer,omitempty"`
	BestWinRate       float64 `json:"best_win_rate,omitempty"`
	ExplorationC      float64 `json:"exploration_c,omitempty"`
	PWConstant        float64 `json:"pw_constant,omitempty"`
	PWExponent        float64 `json:"pw_exponent,omitempty"`
	BeamWidth         int     `json:"beam_width,omitempty"`
	SmoothUCTGamma    float64 `json:"smooth_uct_gamma,omitempty"`
	SmoothUCTD        float64 `json:"smooth_uct_d,omitempty"`
	GRAVERefThreshold int     `json:"grave_ref_threshold,omitempty"`
	RHEAGenerations   int     `json:"rhea_generations,omitempty"`
	RHEAPopulation    int     `json:"rhea_population,omitempty"`
	RHEAMaxDepth      int     `json:"rhea_max_depth,omitempty"`
}

// TunedConfigFromSearch constructs a serializable TunedSearchConfig from a search.Config.
func TunedConfigFromSearch(cfg Config, optimizer string, bestWinRate float64) *TunedSearchConfig {
	return &TunedSearchConfig{
		Version:           1,
		GeneratedAt:       time.Now().UTC().Format(time.RFC3339),
		Optimizer:         optimizer,
		BestWinRate:       bestWinRate,
		ExplorationC:      cfg.ExplorationC,
		PWConstant:        cfg.PWConstant,
		PWExponent:        cfg.PWExponent,
		BeamWidth:         cfg.BeamWidth,
		SmoothUCTGamma:    cfg.SmoothUCTGamma,
		SmoothUCTD:        cfg.SmoothUCTD,
		GRAVERefThreshold: cfg.GRAVERefThreshold,
		RHEAGenerations:   cfg.RHEAGenerations,
		RHEAPopulation:    cfg.RHEAPopulation,
		RHEAMaxDepth:      cfg.RHEAMaxDepth,
	}
}

// LoadSearchConfigIfExists loads ./data/search_config.json if present and valid; returns nil otherwise.
func LoadSearchConfigIfExists(path string) *TunedSearchConfig {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var tc TunedSearchConfig
	if err := json.Unmarshal(raw, &tc); err != nil || tc.Version <= 0 {
		return nil
	}
	floats := []float64{tc.ExplorationC, tc.PWConstant, tc.PWExponent, tc.SmoothUCTGamma, tc.SmoothUCTD}
	for _, f := range floats {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil
		}
	}
	if tc.ExplorationC == 0 && tc.PWConstant == 0 && tc.PWExponent == 0 &&
		tc.BeamWidth == 0 && tc.SmoothUCTGamma == 0 && tc.SmoothUCTD == 0 &&
		tc.GRAVERefThreshold == 0 && tc.RHEAGenerations == 0 &&
		tc.RHEAPopulation == 0 && tc.RHEAMaxDepth == 0 {
		return nil
	}
	return &tc
}

// SaveSearchConfig writes TunedSearchConfig as formatted JSON.
func SaveSearchConfig(path string, tc *TunedSearchConfig) error {
	if tc == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(tc, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// ApplyDefaultsTo populates zero-valued fields in cfg from tc without overriding explicit caller settings.
func (tc *TunedSearchConfig) ApplyDefaultsTo(cfg *Config) {
	if tc == nil || cfg == nil {
		return
	}
	if cfg.ExplorationC == 0 && tc.ExplorationC > 0 {
		cfg.ExplorationC = tc.ExplorationC
	}
	if cfg.PWConstant == 0 && tc.PWConstant != 0 {
		cfg.PWConstant = tc.PWConstant
	}
	if cfg.PWExponent == 0 && tc.PWExponent != 0 {
		cfg.PWExponent = tc.PWExponent
	}
	if cfg.BeamWidth == 0 && tc.BeamWidth != 0 {
		cfg.BeamWidth = tc.BeamWidth
	}
	if cfg.SmoothUCTGamma == 0 && tc.SmoothUCTGamma != 0 {
		cfg.SmoothUCTGamma = tc.SmoothUCTGamma
	}
	if cfg.SmoothUCTD == 0 && tc.SmoothUCTD > 0 {
		cfg.SmoothUCTD = tc.SmoothUCTD
	}
	if cfg.GRAVERefThreshold == 0 && tc.GRAVERefThreshold > 0 {
		cfg.GRAVERefThreshold = tc.GRAVERefThreshold
	}
	if cfg.RHEAGenerations == 0 && tc.RHEAGenerations != 0 {
		cfg.RHEAGenerations = tc.RHEAGenerations
	}
	if cfg.RHEAPopulation == 0 && tc.RHEAPopulation > 0 {
		cfg.RHEAPopulation = tc.RHEAPopulation
	}
	if cfg.RHEAMaxDepth == 0 && tc.RHEAMaxDepth > 0 {
		cfg.RHEAMaxDepth = tc.RHEAMaxDepth
	}
}

package search

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
)

// GBDTTree stores one decision tree in compact flat parallel slices for cache-friendly,
// zero-allocation pure-Go inference. A node i is a leaf when FeatureIdx[i] < 0.
type GBDTTree struct {
	FeatureIdx []int16   `json:"feature_idx"`
	Threshold  []float32 `json:"threshold"`
	LeftChild  []int16   `json:"left_child"`
	RightChild []int16   `json:"right_child"`
	LeafVal    []float32 `json:"leaf_val"`
}

// GBDTModel is an offline-trained shallow gradient-boosted tree ensemble loaded from data/eval_gbdt.json.
// Supports both logit-space (LightGBM binary/cross_entropy) and probability-space (sklearn Brier GBDT) models.
type GBDTModel struct {
	Version     int        `json:"version"`
	GeneratedAt string     `json:"generated_at,omitempty"`
	Trainer     string     `json:"trainer,omitempty"`
	NumFeatures int        `json:"num_features"`
	Samples     int        `json:"samples,omitempty"`
	BaseMargin  float64    `json:"base_margin"`
	ScoreScale  float64    `json:"score_scale,omitempty"` // scales centered (2*p - 1) to EDOPBot ScoreBoard units (default 24.0)
	ProbSpace   bool       `json:"prob_space,omitempty"`  // true if tree outputs sum directly to probability p in [0,1]; false if log-odds
	CVBrier     float64    `json:"cv_brier,omitempty"`
	CVAuc       float64    `json:"cv_auc,omitempty"`
	Trees       []GBDTTree `json:"trees"`
}

const (
	defaultGBDTScoreScale = 24.0
	defaultGBDTBlend      = 0.35
)

// LoadGBDTModelIfExists loads data/eval_gbdt.json if present and valid; returns nil otherwise.
func LoadGBDTModelIfExists(path string) *GBDTModel {
	if path == "" || path == "none" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var m GBDTModel
	if err := json.Unmarshal(raw, &m); err != nil || m.Version <= 0 || len(m.Trees) == 0 {
		return nil
	}
	if m.NumFeatures <= 0 || m.NumFeatures > NumGBDTFeatures {
		return nil
	}
	if math.IsNaN(m.BaseMargin) || math.IsInf(m.BaseMargin, 0) {
		return nil
	}
	if m.ScoreScale <= 0 || math.IsNaN(m.ScoreScale) || math.IsInf(m.ScoreScale, 0) {
		m.ScoreScale = defaultGBDTScoreScale
	}
	for _, t := range m.Trees {
		n := len(t.FeatureIdx)
		if n == 0 || len(t.Threshold) != n || len(t.LeftChild) != n || len(t.RightChild) != n || len(t.LeafVal) != n {
			return nil
		}
		for i := 0; i < n; i++ {
			fi := int(t.FeatureIdx[i])
			if fi >= m.NumFeatures {
				return nil
			}
			if fi >= 0 {
				l, r := int(t.LeftChild[i]), int(t.RightChild[i])
				if l <= i || l >= n || r <= i || r >= n {
					return nil
				}
			}
		}
	}
	return &m
}

// SaveGBDTModel writes GBDTModel to path as compact JSON.
func SaveGBDTModel(path string, m *GBDTModel) error {
	if m == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// PredictProb evaluates all trees with zero heap allocations and returns win probability in [0, 1].
func (m *GBDTModel) PredictProb(feats *[NumGBDTFeatures]float32) float64 {
	if m == nil || feats == nil || len(m.Trees) == 0 {
		return 0.5
	}
	sum := m.BaseMargin
	trees := m.Trees
	for i := range trees {
		t := &trees[i]
		fIdx := t.FeatureIdx
		thresh := t.Threshold
		left := t.LeftChild
		right := t.RightChild
		node := int16(0)
		for {
			fi := fIdx[node]
			if fi < 0 {
				sum += float64(t.LeafVal[node])
				break
			}
			if feats[fi] <= thresh[node] {
				node = left[node]
			} else {
				node = right[node]
			}
		}
	}
	if m.ProbSpace {
		if sum < 0.005 {
			return 0.005
		}
		if sum > 0.995 {
			return 0.995
		}
		return sum
	}
	// Log-odds -> sigmoid
	if sum > 20.0 {
		return 1.0
	}
	if sum < -20.0 {
		return 0.0
	}
	return 1.0 / (1.0 + math.Exp(-sum))
}

// PredictScore maps PredictProb into centered EDOPBot ScoreBoard units: ScoreScale * (2*p - 1).
func (m *GBDTModel) PredictScore(feats *[NumGBDTFeatures]float32) float64 {
	if m == nil {
		return 0
	}
	scale := m.ScoreScale
	if scale <= 0 {
		scale = defaultGBDTScoreScale
	}
	p := m.PredictProb(feats)
	return scale * (2.0*p - 1.0)
}

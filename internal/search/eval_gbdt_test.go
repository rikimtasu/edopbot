package search

import (
	"math"
	"path/filepath"
	"testing"

	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func makeSyntheticGBDTModel(numTrees int) *GBDTModel {
	trees := make([]GBDTTree, numTrees)
	for i := 0; i < numTrees; i++ {
		// Depth-3 synthetic tree with 7 nodes (3 internal, 4 leaves).
		trees[i] = GBDTTree{
			FeatureIdx: []int16{int16(i % NumGBDTFeatures), 9, 48, -1, -1, -1, -1},
			Threshold:  []float32{0.5, 0.0, 0.0, 0, 0, 0, 0},
			LeftChild:  []int16{1, 3, 5, 0, 0, 0, 0},
			RightChild: []int16{2, 4, 6, 0, 0, 0, 0},
			LeafVal:    []float32{0, 0, 0, -0.02, 0.01, -0.01, 0.03},
		}
	}
	return &GBDTModel{
		Version:     1,
		Trainer:     "test",
		NumFeatures: NumGBDTFeatures,
		BaseMargin:  0.0,
		ScoreScale:  24.0,
		ProbSpace:   false,
		Trees:       trees,
	}
}

func TestExtractVisibleGBDTFeaturesZeroLeakage(t *testing.T) {
	lookup := loadTestLookup(t)
	bt := NewBeliefTracker()

	stA := state.NewBoardState()
	stA.Turn = 3
	stA.TurnPlayer = 0
	stA.SelfPlayer = 0
	stA.Phase = protocol.PhaseMain1
	stA.Players[0].LP = 7200
	stA.Players[1].LP = 6400
	stA.Players[0].MZone[0] = &state.CardInstance{Code: fixBaronne, Attack: 3000, Defense: 2400, Position: protocol.PosFaceUpAttack, Public: true}
	stA.Players[0].Hand = []state.CardInstance{{Code: fixAshBlossom}, {Code: fixMalissDormouse}}
	// Opponent has hidden hand cards, a face-down monster, and a face-down S/T.
	stA.Players[1].Hand = []state.CardInstance{
		{Code: fixAshBlossom, Public: false},
		{Code: fixNibiru, Public: false},
		{Code: fixImperm, Public: false},
	}
	stA.Players[1].MZone[0] = &state.CardInstance{Code: fixTraptrixSera, Attack: 800, Position: protocol.PosFaceDownDefense, Public: false}
	stA.Players[1].SZone[0] = &state.CardInstance{Code: fixImperm, Position: protocol.PosFaceDown, Public: false}
	stA.Players[1].Removed = []state.CardInstance{{Code: fixMalissWhiteRabbit, Position: protocol.PosFaceDown, Public: false}}

	// Mutate EVERY hidden opponent card in stB to completely different passcodes & stats.
	stB := stA.Clone()
	stB.Players[1].Hand = []state.CardInstance{
		{Code: 89631133, Public: false},
		{Code: 89631133, Public: false},
		{Code: 89631133, Public: false},
	}
	stB.Players[1].MZone[0] = &state.CardInstance{Code: fixBaronne, Attack: 3000, Defense: 2400, Position: protocol.PosFaceDownDefense, Public: false}
	stB.Players[1].SZone[0] = &state.CardInstance{Code: fixBrandedFusion, Position: protocol.PosFaceDown, Public: false}
	stB.Players[1].Removed = []state.CardInstance{{Code: fixBaronne, Position: protocol.PosFaceDown, Public: false}}

	fA := ExtractVisibleGBDTFeatures(stA, 0, lookup, bt)
	fB := ExtractVisibleGBDTFeatures(stB, 0, lookup, bt)
	for i := 0; i < NumGBDTFeatures; i++ {
		if math.Float32bits(fA[i]) != math.Float32bits(fB[i]) {
			t.Fatalf("HIDDEN INFO LEAKAGE in feature %d (%s): A=%v B=%v", i, GBDTFeatureNames[i], fA[i], fB[i])
		}
	}
}

func TestGBDTModelSaveLoadAndZeroAllocInference(t *testing.T) {
	m := makeSyntheticGBDTModel(80)
	path := filepath.Join(t.TempDir(), "eval_gbdt.json")
	if err := SaveGBDTModel(path, m); err != nil {
		t.Fatalf("SaveGBDTModel: %v", err)
	}
	loaded := LoadGBDTModelIfExists(path)
	if loaded == nil || len(loaded.Trees) != 80 {
		t.Fatalf("LoadGBDTModelIfExists failed: %+v", loaded)
	}
	var feats [NumGBDTFeatures]float32
	feats[9] = 0.5
	feats[48] = 2.0
	p := loaded.PredictProb(&feats)
	if p <= 0 || p >= 1 {
		t.Fatalf("unexpected probability: %v", p)
	}
	allocs := testing.AllocsPerRun(100, func() {
		_ = loaded.PredictScore(&feats)
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs/op for PredictScore, got %.2f", allocs)
	}
}

func BenchmarkEvalGBDT(b *testing.B) {
	m := LoadGBDTModelIfExists(filepath.Join("..", "..", "data", "eval_gbdt.json"))
	if m == nil {
		m = makeSyntheticGBDTModel(80)
	}
	var feats [NumGBDTFeatures]float32
	feats[0] = 3
	feats[7] = 1.0
	feats[8] = 0.75
	feats[9] = 0.25
	feats[12] = 2
	feats[19] = 2
	feats[48] = 3
	b.ReportAllocs()
	b.ResetTimer()
	sink := 0.0
	for i := 0; i < b.N; i++ {
		sink += m.PredictScore(&feats)
	}
	if math.IsNaN(sink) {
		b.Fatal("NaN")
	}
}

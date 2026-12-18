package search

import (
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestLGRFRecordsAndForgetsOnLoss(t *testing.T) {
	tbl := newLGRTable()
	tbl.Record(0, "opp:ash", "self:called_by", 0.8)
	got, ok := tbl.Lookup(0, "opp:ash")
	if !ok || got != "self:called_by" {
		t.Fatalf("expected LGRF reply self:called_by, got (%q, %v)", got, ok)
	}
	// Negative outcome for the same reply immediately forgets it.
	tbl.Record(0, "opp:ash", "self:called_by", -0.6)
	if _, ok := tbl.Lookup(0, "opp:ash"); ok {
		t.Fatalf("expected LGRF to forget failed reply self:called_by")
	}
}

func TestGRAVEAncestorFallbackAndBlend(t *testing.T) {
	root := &mctsNode{key: "root", visits: 30}
	recordAMAFOnNodeLocked(root, []string{"act:starter", "act:extender"}, 0.75)
	leaf := &mctsNode{parent: root, key: "child", visits: 2}

	v, q := graveLookupLocked(leaf, "act:starter", 16)
	if v != 1 || math.Abs(q-0.75) > 1e-9 {
		t.Fatalf("expected GRAVE ancestor lookup (1, 0.75), got (%d, %.4f)", v, q)
	}
	beta := raveBeta(2, 10, defaultGRAVEBiasB)
	if beta <= 0.1 || beta > 0.65 {
		t.Fatalf("unexpected raveBeta=%.4f", beta)
	}
}

func TestSmoothUCTAndMOISMCTSSelection(t *testing.T) {
	var mu sync.Mutex
	root := &mctsNode{
		key:    "root",
		visits: 20,
		children: map[string]*mctsNode{
			"a": {key: "a", visits: 18, availVisits: 20, sumVal: 180.0, prior: 0.7},
			"b": {key: "b", visits: 2, availVisits: 20, sumVal: -20.0, prior: 0.3},
		},
	}
	edges := []legalEdge{
		{key: "a", prob: 0.7},
		{key: "b", prob: 0.3},
	}
	mo := newMOObserverTable()
	mo.Record(1, 0x1234, 1, "b", 0.9)
	mo.Record(1, 0x1234, 1, "b", 0.9)

	rng := rand.New(rand.NewSource(42))
	pickedA, pickedB := 0, 0
	for i := 0; i < 40; i++ {
		ch, _, expanded, ok := selectOrExpandChild(&mu, root, 0, edges, 0, 1.414, childSelectionContext{
			promptType:     1,
			stateHash:      0x1234,
			smoothGamma:    0.50,
			smoothD:        0.35,
			moLookup:       mo.Lookup,
			graveRefThresh: 16,
			enableGRAVE:    true,
			rng:            rng,
		})
		if !ok || expanded || ch == nil {
			t.Fatalf("expected existing child selection, got ok=%v expanded=%v", ok, expanded)
		}
		ch.inFlight--
		if ch.key == "a" {
			pickedA++
		} else {
			pickedB++
		}
	}
	if pickedA == 0 {
		t.Fatalf("expected Smooth-UCT to predominantly select high-visit child a, got a=%d b=%d", pickedA, pickedB)
	}
}

func TestBeliefTrackerPassWindowDecayAndWeightedSampling(t *testing.T) {
	bt := NewBeliefTracker()
	ash := uint32(14558127)
	nib := uint32(27204311)

	if w := bt.Weight(ash); w != 1.0 {
		t.Fatalf("expected initial weight 1.0, got %.2f", w)
	}
	bt.RecordOpponentPassWindow(PassWindowSearch)
	bt.RecordOpponentPassWindow(PassWindowFifthSummon)

	if bt.Weight(ash) >= 1.0 {
		t.Fatalf("expected Ash weight to decay after PassWindowSearch, got %.3f", bt.Weight(ash))
	}
	if bt.Weight(nib) > 0.30 {
		t.Fatalf("expected Nibiru weight to strongly decay after PassWindowFifthSummon, got %.3f", bt.Weight(nib))
	}
	if p := bt.HandTrapInjectionProb(0.45); p >= 0.45 {
		t.Fatalf("expected scaled hand-trap injection prob < 0.45, got %.3f", p)
	}

	rng := rand.New(rand.NewSource(7))
	other := uint32(99999999)
	otherHits := 0
	for i := 0; i < 200; i++ {
		if bt.SampleWeighted([]uint32{nib, other}, nil, rng) == other {
			otherHits++
		}
	}
	if otherHits < 120 {
		t.Fatalf("expected unweighted card to be sampled far more often than decayed Nibiru, got %d/200", otherHits)
	}
}

func TestTaperedEvalAndBackwardsCompatibleV1WeightsLoad(t *testing.T) {
	// Verify v1 (25-feature) JSON file loads cleanly and backfills v2 interaction defaults.
	tmp := filepath.Join(t.TempDir(), "eval_v1.json")
	v1JSON := `{"version":1,"optimal_k":10,"weights":[0.0018,-0.003,2.2,0.0011,0.45,4.5,2.5,2.4,3.0,2.2,1.4,3.5,1.0,2.4,3.2,2.0,1.8,1.5,2.2,0.9,0.6,0.7,0.75,1.2,1.0]}`
	if err := os.WriteFile(tmp, []byte(v1JSON), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	loaded := LoadEvalWeightsIfExists(tmp)
	if loaded == nil || loaded.Weights[FeatInteractNegateFollowUp] <= 0 {
		t.Fatalf("expected valid interaction weights in loaded EvalWeights, got %+v", loaded)
	}

	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			1001: {ID: 1001, ATK: 3000, Type: protocol.TypeMonster | protocol.TypeEffect, Scores: [carddb.NumRoles]float64{carddb.IdxOmniNegate: 1.0}},
			1002: {ID: 1002, Type: protocol.TypeSpell, Scores: [carddb.NumRoles]float64{carddb.IdxStarter: 1.0}},
		},
	}
	st := state.NewBoardState()
	st.Turn = 1
	st.Players[0].LP = 8000
	st.Players[1].LP = 8000
	st.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].Hand = []state.CardInstance{{Code: 1002, Public: true}}

	feats, _, terminal := ExtractBoardFeatures(st, 0, lookup)
	if terminal {
		t.Fatalf("expected non-terminal state")
	}
	if feats[FeatInteractNegateFollowUp] <= 0 {
		t.Fatalf("expected positive FeatInteractNegateFollowUp for negate + starter in hand, got %.4f", feats[FeatInteractNegateFollowUp])
	}
}

func TestSPSAAndNTBEAOptimizersImproveSyntheticObjective(t *testing.T) {
	// Synthetic concave objective peaking near ExplorationC=1.85, PWConstant=3.2.
	obj := func(cfg Config, _ *EvalWeights) float64 {
		d1 := cfg.ExplorationC - 1.85
		d2 := cfg.PWConstant - 3.20
		v := 1.0 - 0.15*d1*d1 - 0.08*d2*d2
		if v < 0 {
			return 0
		}
		return v
	}
	base := Config{ExplorationC: 0.8, PWConstant: 1.5, PWExponent: 0.5, SmoothUCTGamma: 0.15}
	baseScore := obj(base, nil)

	spsaRes := OptimizeSPSA(base, DefaultEvalWeights(), SPSAConfig{Iterations: 20, Seed: 11}, obj)
	if spsaRes.BestScore <= baseScore {
		t.Fatalf("expected SPSA to improve objective: base=%.4f best=%.4f", baseScore, spsaRes.BestScore)
	}

	ntRes := OptimizeNTBEA(base, DefaultEvalWeights(), NTBEAConfig{Iterations: 20, Seed: 11}, obj)
	if ntRes.BestScore <= baseScore {
		t.Fatalf("expected NTBEA to improve objective: base=%.4f best=%.4f", baseScore, ntRes.BestScore)
	}
}

func TestSearchConfigSaveLoadAndAutoApplyDefaults(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "search_config.json")
	tc := TunedConfigFromSearch(Config{
		ExplorationC:    0.80,
		PWConstant:      2.50,
		PWExponent:      0.50,
		BeamWidth:       3,
		SmoothUCTGamma:  0.15,
		RHEAGenerations: 6,
	}, "ntbea", 0.50)
	if err := SaveSearchConfig(tmp, tc); err != nil {
		t.Fatalf("SaveSearchConfig: %v", err)
	}
	loaded := LoadSearchConfigIfExists(tmp)
	if loaded == nil || math.Abs(loaded.ExplorationC-0.80) > 1e-9 || loaded.BeamWidth != 3 {
		t.Fatalf("unexpected loaded SearchConfig: %+v", loaded)
	}

	lookup := &CardLookup{SearchConfig: loaded}
	engAuto := NewEngine(nil, lookup, Config{})
	if math.Abs(engAuto.cfg.ExplorationC-0.80) > 1e-9 {
		t.Fatalf("expected NewEngine to auto-apply ExplorationC=0.80, got %.3f", engAuto.cfg.ExplorationC)
	}
	// Explicit caller override must win over auto-loaded SearchConfig.
	engOverride := NewEngine(nil, lookup, Config{ExplorationC: 1.95})
	if math.Abs(engOverride.cfg.ExplorationC-1.95) > 1e-9 {
		t.Fatalf("expected explicit ExplorationC=1.95 to override SearchConfig, got %.3f", engOverride.cfg.ExplorationC)
	}
}

package search

import (
	"math"
	"path/filepath"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestEvalWeightsBaselineAndRoundTrip(t *testing.T) {
	lookup := &CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			1001: {
				ID:     1001,
				ATK:    3000,
				DEF:    2500,
				Type:   protocol.TypeMonster | protocol.TypeSynchro | protocol.TypeEffect,
				Scores: [carddb.NumRoles]float64{carddb.IdxOmniNegate: 1.0, carddb.IdxBossPayoff: 0.8},
			},
			1002: {
				ID:       1002,
				ATK:      0,
				DEF:      1800,
				Type:     protocol.TypeMonster | protocol.TypeEffect,
				RoleMask: carddb.RoleHandTrap,
				Scores:   [carddb.NumRoles]float64{carddb.IdxHandTrap: 1.0},
			},
		},
	}

	st := state.NewBoardState()
	st.Turn = 1
	st.TurnPlayer = 0
	st.Players[0].LP = 8000
	st.Players[1].LP = 8000
	st.Players[0].MZone[0] = &state.CardInstance{Code: 1001, Attack: 3000, Position: protocol.PosFaceUpAttack, Public: true}
	st.Players[0].Hand = []state.CardInstance{{Code: 1002, Public: true}}

	scDefault := ScoreBoard(st, 0, lookup)
	scExplicit := ScoreBoardWithWeights(st, 0, lookup, DefaultEvalWeights())
	if math.Abs(scDefault-scExplicit) > 1e-9 {
		t.Fatalf("expected ScoreBoard (%.6f) to match ScoreBoardWithWeights(Default) (%.6f)", scDefault, scExplicit)
	}
	if scDefault <= 10.0 {
		t.Fatalf("expected strong positive board score for omni-negate boss + handtrap, got %.2f", scDefault)
	}

	// Verify SaveEvalWeights / LoadEvalWeightsIfExists round-trip.
	tmpPath := filepath.Join(t.TempDir(), "eval_weights.json")
	w := DefaultEvalWeights()
	w.Weights[FeatMonsterOmniNegate] = 5.25
	if err := SaveEvalWeights(tmpPath, w); err != nil {
		t.Fatalf("SaveEvalWeights: %v", err)
	}
	loaded := LoadEvalWeightsIfExists(tmpPath)
	if loaded == nil || math.Abs(loaded.Weights[FeatMonsterOmniNegate]-5.25) > 1e-9 {
		t.Fatalf("expected round-tripped OmniNegate weight 5.25, got %+v", loaded)
	}
}

func TestTexelTuneEvalWeightsReducesLossAndRespectsBounds(t *testing.T) {
	// Build synthetic samples where baseline weights overvalue LP/raw bodies and undervalue
	// omni-negates + hand-trap reserve, giving non-zero initial Brier loss for Texel tuning to reduce.
	var samples []EvalSample
	for i := 0; i < 40; i++ {
		var upsetWin, upsetLose [NumEvalFeatures]float64
		upsetWin[FeatMonsterOmniNegate] = 1.0
		upsetWin[FeatHandTrapReserve] = 1.5
		upsetWin[FeatMonsterBase] = -1.0
		upsetWin[FeatLP] = -5000 // Winner paid heavy LP / board size for live disruption

		upsetLose[FeatMonsterOmniNegate] = -1.0
		upsetLose[FeatHandTrapReserve] = -1.5
		upsetLose[FeatMonsterBase] = 1.0
		upsetLose[FeatLP] = 5000

		var normalWin, normalLose [NumEvalFeatures]float64
		normalWin[FeatMonsterOmniNegate] = 1.0
		normalWin[FeatHandTrapReserve] = 1.0
		normalWin[FeatMonsterBase] = 1.0
		normalWin[FeatLP] = 1000

		normalLose[FeatMonsterOmniNegate] = -1.0
		normalLose[FeatHandTrapReserve] = -1.0
		normalLose[FeatMonsterBase] = -1.0
		normalLose[FeatLP] = -1000

		samples = append(samples,
			EvalSample{Features: upsetWin, Outcome: 1.0},
			EvalSample{Features: upsetLose, Outcome: 0.0},
			EvalSample{Features: normalWin, Outcome: 1.0},
			EvalSample{Features: normalLose, Outcome: 0.0},
		)
	}

	tuned := TuneEvalWeights(samples, 30, TuneConfig{
		Epochs:   300,
		L2Anchor: 0.01,
		MinScale: 0.25,
		MaxScale: 2.50,
	})
	if tuned.AfterLoss >= tuned.BeforeLoss {
		t.Fatalf("expected Texel tuning to reduce Brier loss: before=%.6f after=%.6f", tuned.BeforeLoss, tuned.AfterLoss)
	}

	base := DefaultEvalWeights()
	for j := 0; j < NumEvalFeatures; j++ {
		ratio := tuned.Weights[j] / base.Weights[j]
		if ratio < 0.249 || ratio > 2.501 {
			t.Fatalf("weight %s ratio %.3f out of safe bounds [0.25, 2.50]", EvalFeatureNames[j], ratio)
		}
	}
}

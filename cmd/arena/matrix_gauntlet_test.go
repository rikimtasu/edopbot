package main

import (
	"testing"

	"edopbot/internal/search"
)

func TestCloneLookupWithWeightsIsolatesCandidateWeights(t *testing.T) {
	base := &search.CardLookup{EvalWeights: search.DefaultEvalWeights()}
	a := cloneLookupWithWeights(base, "")
	b := cloneLookupWithWeights(base, "")
	if a == base || b == base || a == b {
		t.Fatal("candidate lookups must be distinct shallow copies")
	}
	original := base.EvalWeights
	candidate := search.DefaultEvalWeights()
	a.EvalWeights = candidate
	if base.EvalWeights != original || b.EvalWeights != original {
		t.Fatal("changing candidate A weights leaked into the baseline lookup")
	}
}

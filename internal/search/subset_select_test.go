package search

import (
	"bytes"
	"testing"

	"edopbot/internal/protocol"
)

func TestSmartSelectTributeSubsetsFallsBackWhenOnlyCancelFound(t *testing.T) {
	// Card 0 (own controller=0) has the only valid tribute weight (100), so it sorts
	// behind the 12 opponent cards (controller=1, weight=1, higher score).
	// Backtracking over the 12 opponent cards exhausts smartSubsetMaxNodes (2048)
	// before reaching card 0; LegalResponsesForSearch must fall back to
	// protocol.LegalResponses instead of returning Cancel-only.
	cards := make([]protocol.TributeCardItem, 13)
	cards[0] = protocol.TributeCardItem{
		Code:         1000,
		Controller:   0,
		Location:     uint8(protocol.LocationMZone),
		Sequence:     0,
		ReleaseParam: 100,
	}
	for i := 1; i < len(cards); i++ {
		cards[i] = protocol.TributeCardItem{
			Code:         uint32(2000 + i),
			Controller:   1,
			Location:     uint8(protocol.LocationMZone),
			Sequence:     uint32(i),
			ReleaseParam: 1,
		}
	}

	pr := &protocol.SelectTributePrompt{
		PlayerID:   0,
		Cancelable: true,
		Min:        100,
		Max:        100,
		Cards:      cards,
	}

	if smart := smartSelectTributeSubsets(pr, nil, nil); len(smart) != 0 {
		t.Fatalf("expected smartSelectTributeSubsets to return empty when 0 tribute subsets found, got %d responses", len(smart))
	}

	resps, err := LegalResponsesForSearch(pr, nil, nil)
	if err != nil {
		t.Fatalf("LegalResponsesForSearch: %v", err)
	}
	wantTrib := protocol.EncodeCardListResponse([]uint32{0})
	found := false
	for _, r := range resps {
		if bytes.Equal(r, wantTrib) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected fallback LegalResponsesForSearch to include tribute [0], got %d responses", len(resps))
	}
}

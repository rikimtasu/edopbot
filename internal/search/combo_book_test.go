package search

import (
	"path/filepath"
	"testing"

	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestComboBookSaveLoadAndLookup(t *testing.T) {
	book := &ComboBook{
		Version:  1,
		DeckName: "TestCombo",
		Lines: []ComboLine{
			{
				RequiredCards: []uint32{1001, 1002},
				Actions:       []string{"idle:act:1001", "idle:sum:1002", "idle:sp:2001"},
				EndboardScore: 42.5,
				Hits:          4,
			},
		},
	}

	tmp := filepath.Join(t.TempDir(), "combo_book.json")
	if err := SaveComboBook(tmp, book); err != nil {
		t.Fatalf("SaveComboBook failed: %v", err)
	}
	loaded, err := LoadComboBook(tmp)
	if err != nil {
		t.Fatalf("LoadComboBook failed: %v", err)
	}
	if len(loaded.Lines) != 1 || loaded.DeckName != "TestCombo" {
		t.Fatalf("unexpected loaded book: %+v", loaded)
	}

	st := state.NewBoardState()
	st.Turn = 1
	st.Phase = protocol.PhaseMain1
	st.Players[0].Hand = []state.CardInstance{{Code: 1001}, {Code: 1002}, {Code: 9999}}

	// Step 0 matches starter cards -> strong positive bonus.
	b0 := loaded.LookupActionBonus(st, 0, 1, nil, "idle:act:1001")
	if b0 < 2.5 {
		t.Fatalf("expected strong step-0 combo book bonus >= 2.5, got %.2f", b0)
	}
	// Wrong action gets 0.
	if bWrong := loaded.LookupActionBonus(st, 0, 1, nil, "idle:sum:9999"); bWrong != 0 {
		t.Fatalf("expected 0 bonus for non-matching action, got %.2f", bWrong)
	}
	// Missing required card on step 0 gets 0.
	stMissing := state.NewBoardState()
	stMissing.Players[0].Hand = []state.CardInstance{{Code: 1001}}
	if bMiss := loaded.LookupActionBonus(stMissing, 0, 1, nil, "idle:act:1001"); bMiss != 0 {
		t.Fatalf("expected 0 bonus when required starter card missing, got %.2f", bMiss)
	}
	// Step 1 continuation after prefix ["idle:act:1001"] -> strong bonus.
	b1 := loaded.LookupActionBonus(st, 0, 1, []string{"idle:act:1001"}, "idle:sum:1002")
	if b1 < 2.5 {
		t.Fatalf("expected step-1 continuation bonus >= 2.5, got %.2f", b1)
	}
	// Mid-chain should return 0 (don't blindly force Main Phase book while resolving chain).
	st.CurrentChain = []state.ChainLink{{Code: 14558127, Controller: 1}}
	if bChain := loaded.LookupActionBonus(st, 0, 1, nil, "idle:act:1001"); bChain != 0 {
		t.Fatalf("expected 0 bonus mid-chain, got %.2f", bChain)
	}
}

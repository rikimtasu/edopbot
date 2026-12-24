package deckbuilder

import "testing"

func BenchmarkCalculateComboOdds(b *testing.B) {
	d, lookup := buildBenchDeckAndLookup()
	zero := 0
	groups := []ComboGroup{
		{ID: "starters", Name: "Starters", Copies: 12},
		{ID: "extenders", Name: "Extenders", Copies: 9},
		{ID: "handtraps", Name: "Hand Traps", Copies: 12},
		{ID: "bricks", Name: "Bricks", Copies: 3},
	}
	rules := []ComboRule{
		{Name: "Clean Combo", Conditions: []GroupCondition{{GroupID: "starters", Min: 1}, {GroupID: "bricks", Min: 0, Max: &zero}}},
		{Name: "Play Through", Conditions: []GroupCondition{{GroupID: "starters", Min: 1}, {GroupID: "extenders", Min: 1}}},
		{Name: "Combo + HT", Conditions: []GroupCondition{{GroupID: "starters", Min: 1}, {GroupID: "handtraps", Min: 1}}},
		{Name: "Double HT + Starter", Conditions: []GroupCondition{{GroupID: "starters", Min: 1}, {GroupID: "handtraps", Min: 2}}},
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = CalculateComboOdds(d, groups, rules, lookup)
	}
}

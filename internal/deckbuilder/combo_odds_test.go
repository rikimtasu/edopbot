package deckbuilder

import (
	"context"
	"math"
	"math/big"
	"strings"
	"testing"
	"time"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

func ratRatio(num, den *big.Int) float64 {
	f, _ := new(big.Rat).SetFrac(num, den).Float64()
	return f
}

func TestCalculateComboOddsExactMultivariateAndOR(t *testing.T) {
	// Construct a 40-card deck: 9 Starters (3x3), 6 Extenders (3x2), 2 Garnets (2x1), 23 Others.
	deck := &Deck{Name: "math_test"}
	starterCodes := []uint32{101, 102, 103}
	extenderCodes := []uint32{201, 202}
	garnetCodes := []uint32{301}
	for _, c := range starterCodes {
		deck.Main = append(deck.Main, c, c, c)
	}
	for _, c := range extenderCodes {
		deck.Main = append(deck.Main, c, c, c)
	}
	deck.Main = append(deck.Main, 301, 301)
	for i := uint32(401); len(deck.Main) < 40; i++ {
		deck.Main = append(deck.Main, i)
	}

	groups := []ComboGroup{
		{ID: "starters", Name: "Starters", Codes: starterCodes},
		{ID: "extenders", Name: "Extenders", Codes: extenderCodes},
		{ID: "garnets", Name: "Garnets", Codes: garnetCodes},
	}

	rules := []ComboRule{
		{
			Name: ">=1 Starter AND >=1 Extender AND ==0 Garnet",
			Conditions: []GroupCondition{
				{GroupID: "starters", Min: 1},
				{GroupID: "extenders", Min: 1},
				{GroupID: "garnets", Min: 0, Max: intPtr(0)},
			},
		},
		{
			Name: ">=2 Starters AND ==0 Garnet",
			Conditions: []GroupCondition{
				{GroupID: "starters", Min: 2},
				{GroupID: "garnets", Min: 0, Max: intPtr(0)},
			},
		},
	}

	res := CalculateComboOdds(deck, groups, rules, nil)
	if res.DeckSize != 40 {
		t.Fatalf("DeckSize=%d, want 40", res.DeckSize)
	}
	if len(res.PerRule) != 2 {
		t.Fatalf("len(PerRule)=%d, want 2", len(res.PerRule))
	}
	if len(res.Warnings) != 0 {
		t.Errorf("unexpected warnings: %v", res.Warnings)
	}

	// Exact analytical values for K=5 and K=6:
	// Rule 1: Ways(K) = C(38,K) - C(29,K) - C(32,K) + C(23,K)
	// OR(Rule 1, Rule 2) among G=0: Ways(K) = C(38,K) - C(29,K) - 9*C(23,K-1)
	checkK := func(k int, gotR1, gotR2, gotOR float64) {
		den := Comb(40, k)
		wantR1Num := new(big.Int).Set(Comb(38, k))
		wantR1Num.Sub(wantR1Num, Comb(29, k))
		wantR1Num.Sub(wantR1Num, Comb(32, k))
		wantR1Num.Add(wantR1Num, Comb(23, k))
		wantR1 := ratRatio(wantR1Num, den)

		// Rule 2: S >= 2 and G == 0 => C(38,K) - C(29,K) - 9*C(29,K-1)
		s1Term := new(big.Int).Mul(big.NewInt(9), Comb(29, k-1))
		wantR2Num := new(big.Int).Set(Comb(38, k))
		wantR2Num.Sub(wantR2Num, Comb(29, k))
		wantR2Num.Sub(wantR2Num, s1Term)
		wantR2 := ratRatio(wantR2Num, den)

		// Exact OR union: C(38,K) - C(29,K) - 9*C(23,K-1)
		s1e0Term := new(big.Int).Mul(big.NewInt(9), Comb(23, k-1))
		wantORNum := new(big.Int).Set(Comb(38, k))
		wantORNum.Sub(wantORNum, Comb(29, k))
		wantORNum.Sub(wantORNum, s1e0Term)
		wantOR := ratRatio(wantORNum, den)

		if math.Abs(gotR1-wantR1) > 1e-12 {
			t.Errorf("K=%d Rule1 = %.12f, want %.12f", k, gotR1, wantR1)
		}
		if math.Abs(gotR2-wantR2) > 1e-12 {
			t.Errorf("K=%d Rule2 = %.12f, want %.12f", k, gotR2, wantR2)
		}
		if math.Abs(gotOR-wantOR) > 1e-12 {
			t.Errorf("K=%d AnyRule(OR) = %.12f, want %.12f", k, gotOR, wantOR)
		}
		if gotOR >= gotR1+gotR2 {
			t.Errorf("K=%d overlapping OR %.6f should be strictly less than sum %.6f", k, gotOR, gotR1+gotR2)
		}
	}

	checkK(5, res.PerRule[0].GoingFirst5, res.PerRule[1].GoingFirst5, res.AnyRule5)
	checkK(6, res.PerRule[0].GoingSecond6, res.PerRule[1].GoingSecond6, res.AnyRule6)

	// Verify overlapping card between two groups is deduplicated with a clear warning.
	dupRes := CalculateComboOdds(deck, []ComboGroup{
		{ID: "g1", Name: "Group A", Codes: []uint32{101}},
		{ID: "g2", Name: "Group B", Codes: []uint32{101, 201}},
	}, []ComboRule{{Name: "A", Conditions: []GroupCondition{{GroupID: "g1", Min: 1}}}}, nil)
	if len(dupRes.Warnings) == 0 {
		t.Fatalf("expected overlap warning when card 101 appears in two groups")
	}
	if dupRes.Groups[0].Copies != 3 || dupRes.Groups[1].Copies != 3 {
		t.Fatalf("expected deduplicated group copies (3, 3), got (%d, %d)", dupRes.Groups[0].Copies, dupRes.Groups[1].Copies)
	}
}

func TestIsSmallWorldBridgeAndAnalyzeSmallWorld(t *testing.T) {
	// Stat layout:
	// RevealA:  FIRE / Zombie / Lv3 / 0 / 1800
	// BridgeIn: FIRE / Warrior / Lv4 / 1500 / 1200  (shares ONLY Attribute=FIRE with RevealA; shares ONLY Level=4 with Target)
	// Target:   DARK / Dragon / Lv4 / 1800 / 1000   (Starter)
	// Unbridged:WATER / Aqua / Lv2 / 500 / 500      (0 matches with BridgeIn & Target)
	// ExtGood:  WATER / Dragon / Lv8 / 2800 / 2200  (shares ONLY Attribute=WATER with Unbridged, ONLY Race=Dragon with Target!)
	// ExtTwoMatch: WATER / Dragon / Lv4 / 500 / 1000 (shares 2+ stats with Target: Race+Level+DEF -> NOT a valid bridge!)
	// ExtZeroMatch: WIND / Insect / Lv9 / 3000 / 2500 (0 matches with Target)
	// UnknownATK1/2: ATK=-2, DEF=-2 should NOT count as matching ATK/DEF
	revealA := &carddb.CardRecord{
		ID: 1001, Name: "Reveal Ash", Type: protocol.TypeMonster | protocol.TypeEffect,
		Attribute: protocol.AttributeFire, Race: 0x10, Level: 3, ATK: 0, DEF: 1800, OT: 3, RoleMask: carddb.RoleHandTrap,
	}
	bridgeIn := &carddb.CardRecord{
		ID: 1002, Name: "InDeck Bridge", Type: protocol.TypeMonster | protocol.TypeEffect,
		Attribute: protocol.AttributeFire, Race: 0x1, Level: 4, ATK: 1500, DEF: 1200, OT: 3,
	}
	target := &carddb.CardRecord{
		ID: 1003, Name: "Target Starter", Type: protocol.TypeMonster | protocol.TypeEffect,
		Attribute: protocol.AttributeDark, Race: 0x2000, Level: 4, ATK: 1800, DEF: 1000, OT: 3, RoleMask: carddb.RoleStarter,
	}
	unbridged := &carddb.CardRecord{
		ID: 1004, Name: "Lonely Aqua", Type: protocol.TypeMonster | protocol.TypeEffect,
		Attribute: protocol.AttributeWater, Race: 0x40, Level: 2, ATK: 500, DEF: 500, OT: 3,
	}
	extGood := &carddb.CardRecord{
		ID: 2001, Name: "Perfect External Bridge", Type: protocol.TypeMonster | protocol.TypeEffect,
		Attribute: protocol.AttributeWater, Race: 0x2000, Level: 8, ATK: 2800, DEF: 2200, OT: 3, RoleMask: carddb.RoleHandTrap,
	}
	extTwoMatch := &carddb.CardRecord{
		ID: 2002, Name: "TwoMatch Decoy", Type: protocol.TypeMonster | protocol.TypeEffect,
		Attribute: protocol.AttributeWater, Race: 0x2000, Level: 4, ATK: 500, DEF: 1000, OT: 3,
	}
	extZeroMatch := &carddb.CardRecord{
		ID: 2003, Name: "ZeroMatch Decoy", Type: protocol.TypeMonster | protocol.TypeEffect,
		Attribute: protocol.AttributeWind, Race: 0x800, Level: 9, ATK: 3000, DEF: 2500, OT: 3,
	}
	unkA := &carddb.CardRecord{
		ID: 2004, Name: "Unknown A", Type: protocol.TypeMonster | protocol.TypeEffect,
		Attribute: protocol.AttributeEarth, Race: 0x100, Level: 1, ATK: -2, DEF: -2, OT: 3,
	}
	unkB := &carddb.CardRecord{
		ID: 2005, Name: "Unknown B", Type: protocol.TypeMonster | protocol.TypeEffect,
		Attribute: protocol.AttributeLight, Race: 0x2, Level: 5, ATK: -2, DEF: -2, OT: 3,
	}
	extraLink := &carddb.CardRecord{
		ID: 2006, Name: "Link Monster", Type: protocol.TypeMonster | protocol.TypeLink,
		Attribute: protocol.AttributeFire, Race: 0x1, Level: 2, ATK: 1500, DEF: 0, OT: 3,
	}

	// Verify exact 1-stat bridge rules
	if !IsSmallWorldBridge(revealA, bridgeIn) {
		t.Fatalf("expected RevealA <-> BridgeIn (FIRE only) to be a valid bridge")
	}
	if !IsSmallWorldBridge(bridgeIn, target) {
		t.Fatalf("expected BridgeIn <-> Target (Lv4 only) to be a valid bridge")
	}
	if IsSmallWorldBridge(revealA, revealA) {
		t.Fatalf("card must not bridge to itself")
	}
	if IsSmallWorldBridge(extTwoMatch, target) {
		t.Fatalf("2+ shared stats must NOT be a Small World bridge")
	}
	if IsSmallWorldBridge(extZeroMatch, target) {
		t.Fatalf("0 shared stats must NOT be a Small World bridge")
	}
	if IsSmallWorldBridge(unkA, unkB) {
		t.Fatalf("unknown ATK/DEF (-2) must NOT count as a matching stat")
	}
	if IsSmallWorldBridge(revealA, extraLink) {
		t.Fatalf("Extra Deck monster must NOT be a Small World bridge")
	}

	lookup := &search.CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			1001: revealA,
			1002: bridgeIn,
			1003: target,
			1004: unbridged,
			2001: extGood,
			2002: extTwoMatch,
			2003: extZeroMatch,
			2004: unkA,
			2005: unkB,
			2006: extraLink,
		},
	}

	deck := &Deck{
		Name: "sw_test",
		Main: []uint32{1001, 1001, 1002, 1003, 1004}, // 5 Main monsters: 2x RevealA (reachable), 1x BridgeIn, 1x Target, 1x Unbridged
	}

	rep := AnalyzeSmallWorld(deck, nil, lookup, UnlimitedBanlist(), 10)
	if len(rep.Targets) != 1 || rep.Targets[0].Code != 1003 {
		t.Fatalf("expected auto-default Starter target 1003, got %+v", rep.Targets)
	}
	if len(rep.InDeckPaths) != 1 {
		t.Fatalf("expected 1 in-deck path (RevealA -> BridgeIn -> Target), got %d: %+v", len(rep.InDeckPaths), rep.InDeckPaths)
	}
	if rep.TotalMainMonsters != 5 || rep.ReachableCopies != 2 {
		t.Fatalf("expected 2/5 reachable copies, got %d/%d", rep.ReachableCopies, rep.TotalMainMonsters)
	}
	if len(rep.ExternalBridges) != 1 || rep.ExternalBridges[0].Card.Code != 2001 {
		t.Fatalf("expected ExtGood (2001) as sole valid external bridge, got %+v", rep.ExternalBridges)
	}
	if rep.ExternalBridges[0].NewRevealsUnlocked != 1 {
		t.Errorf("expected ExtGood to unlock 1 new reveal (Lonely Aqua), got %d", rep.ExternalBridges[0].NewRevealsUnlocked)
	}
}

func TestPreviewSplashEngineAndLockWarnings(t *testing.T) {
	lookup, catalog, banlists, _ := loadTestRandomizerDeps(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Build a clean legal Sky Striker deck in TCG, then add Dominus Impulse (locks LIGHT/EARTH/WIND)
	// and preview splashing Fiendsmith (LIGHT Fiend) to verify Main/Extra additions, lock conflict warning, and legal YDK.
	built, err := AutoBuildDeck(ctx, lookup, catalog, banlists, nil, AutoBuildConfig{
		DeckType:       "Sky Striker",
		Format:         FormatTCG,
		TargetMainSize: 40,
		TargetSideSize: 15,
		Seed:           42,
	})
	if err != nil {
		t.Fatalf("AutoBuildDeck: %v", err)
	}
	deck := built.Deck
	origMainLen := len(deck.Main)
	// Inject 1x Dominus Impulse (40366667) if not present to verify attribute lock detection.
	hasImpulse := false
	for _, c := range deck.Main {
		if c == codeDominusImpulse {
			hasImpulse = true
			break
		}
	}
	if !hasImpulse && len(deck.Main) < 60 {
		deck.Main = append(deck.Main, codeDominusImpulse)
		origMainLen = len(deck.Main)
	}

	tcgBL := banlists.Get(FormatTCG)
	prev := PreviewSplashEngine(deck, "Fiendsmith", lookup, catalog, tcgBL)

	if len(deck.Main) != origMainLen {
		t.Fatalf("PreviewSplashEngine mutated input deck Main length: got %d, want %d", len(deck.Main), origMainLen)
	}
	if len(prev.MainAdded) == 0 {
		t.Fatalf("expected non-empty MainAdded for Fiendsmith splash")
	}
	if len(prev.ExtraAdded) == 0 || prev.ExtraSlotsNeeded == 0 {
		t.Fatalf("expected non-empty ExtraAdded for Fiendsmith splash")
	}
	if len(prev.LockConflicts) == 0 {
		t.Fatalf("expected LockConflicts warning for Dominus Impulse + LIGHT Fiendsmith splash")
	}
	foundImpulseWarn := false
	for _, w := range prev.LockConflicts {
		if strings.Contains(strings.ToLower(w), "dominus impulse") {
			foundImpulseWarn = true
			break
		}
	}
	if !foundImpulseWarn {
		t.Errorf("expected Dominus Impulse conflict warning, got: %v", prev.LockConflicts)
	}
	if len(prev.ValidationIssues) != 0 {
		t.Errorf("expected 0 validation issues on preview deck, got: %v", prev.ValidationIssues)
	}
	if strings.TrimSpace(prev.PreviewYDK) == "" {
		t.Fatalf("expected non-empty PreviewYDK")
	}
	parsedPrev, err := ParseYDK(strings.NewReader(prev.PreviewYDK))
	if err != nil {
		t.Fatalf("ParseYDK(PreviewYDK): %v", err)
	}
	if issues := ValidateWithBanlist(parsedPrev, lookup, tcgBL); len(issues) != 0 {
		t.Errorf("parsed PreviewYDK has TCG banlist issues: %v", issues)
	}
}

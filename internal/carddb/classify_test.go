package carddb

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testDataPaths(t *testing.T) (string, string) {
	t.Helper()
	return filepath.Join("..", "..", "data", "cards.cdb"), filepath.Join("..", "..", "third_party", "scripts")
}

func TestMatchesSetcode(t *testing.T) {
	// SET_HERO = 0x8, SET_ELEMENTAL_HERO = 0x3008, SET_DESTINY_HERO = 0xc008
	if !MatchesSetcode(0x3008, 0x8) {
		t.Fatalf("Elemental HERO (0x3008) should match HERO (0x8)")
	}
	if !MatchesSetcode(0x3008, 0x3008) {
		t.Fatalf("Elemental HERO (0x3008) should match Elemental HERO (0x3008)")
	}
	if MatchesSetcode(0x3008, 0xc008) {
		t.Fatalf("Elemental HERO (0x3008) must NOT match Destiny HERO (0xc008)")
	}
	if MatchesSetcode(0x8, 0x3008) {
		t.Fatalf("Base HERO (0x8) must NOT match sub-archetype Elemental HERO (0x3008)")
	}
	if MatchesSetcode(0, 0x8) || MatchesSetcode(0x8, 0) {
		t.Fatalf("Zero setcode must never match")
	}
}

func TestAliasFallbackAndUnpacking(t *testing.T) {
	cdb, scripts := testDataPaths(t)
	cards, err := LoadCardsCDB(cdb)
	if err != nil {
		t.Fatalf("LoadCardsCDB: %v", err)
	}
	if len(cards) < 13000 {
		t.Fatalf("expected > 13000 cards, got %d", len(cards))
	}

	byID := make(map[uint32]CardRecord, len(cards))
	for _, c := range cards {
		byID[c.ID] = c
	}

	// Accesscode Talker (86066372) is a Link-4 monster with link_marker in def
	acc, ok := byID[86066372]
	if !ok {
		t.Fatalf("Accesscode Talker (86066372) not found")
	}
	if acc.LinkMarker == 0 || acc.DEF != 0 || acc.Level != 4 {
		t.Fatalf("unexpected Accesscode Talker unpacking: level=%d def=%d link_marker=%#x", acc.Level, acc.DEF, acc.LinkMarker)
	}

	// Verify alias script resolution
	idx, err := ScanScripts(scripts)
	if err != nil {
		t.Fatalf("ScanScripts: %v", err)
	}
	var foundAliasCard bool
	for _, c := range cards {
		if c.Alias != 0 {
			p, viaAlias, ok := idx.ResolveCardScript(c.ID, c.Alias)
			if ok && viaAlias {
				if !strings.Contains(filepath.Base(p), "c") {
					t.Fatalf("unexpected script path %s", p)
				}
				foundAliasCard = true
				break
			}
		}
	}
	if !foundAliasCard {
		t.Fatalf("expected at least one alt-art/alias card resolving via alias")
	}
}

func TestCloneAndCallbackResolution(t *testing.T) {
	_, scripts := testDataPaths(t)
	idx, err := ScanScripts(scripts)
	if err != nil {
		t.Fatalf("ScanScripts: %v", err)
	}
	consts, err := LoadLuaConstants(idx)
	if err != nil {
		t.Fatalf("LoadLuaConstants: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(scripts, "official", "c41420027.lua"))
	if err != nil {
		t.Fatalf("read Solemn Judgment script: %v", err)
	}
	sa := ParseCardScript(string(raw), 41420027, consts)
	if len(sa.Effects) < 4 {
		t.Fatalf("expected >=4 effects on Solemn Judgment (e1, e2=Clone, e3=Clone, e4), got %d", len(sa.Effects))
	}
	if sa.Effects[1].ClonedFrom != "e1" || !strings.Contains(sa.Effects[1].OperationBody, "Duel.NegateSummon") {
		t.Fatalf("e2 clone failed to inherit e1 operation body: %+v", sa.Effects[1])
	}
	if !strings.Contains(sa.Effects[3].OperationBody, "Duel.NegateActivation") {
		t.Fatalf("e4 failed to follow activate2 callback: %q", sa.Effects[3].OperationBody)
	}
}

func TestBenchmarkCardClassificationsAndStore(t *testing.T) {
	cdb, scripts := testDataPaths(t)
	cards, edges, err := BuildIndex(cdb, scripts, 0)
	if err != nil {
		t.Fatalf("BuildIndex: %v", err)
	}

	byID := make(map[uint32]CardRecord, len(cards))
	for _, c := range cards {
		byID[c.ID] = c
	}

	assertHas := func(id uint32, want RoleMask, forbid RoleMask) {
		t.Helper()
		c, ok := byID[id]
		if !ok {
			t.Fatalf("card %d missing", id)
		}
		if (c.RoleMask & want) != want {
			t.Errorf("%s (%d): got roles [%s], want all of [%s] (scores=%v)",
				c.Name, id, c.RoleMask.String(), want.String(), c.Scores)
		}
		if (c.RoleMask & forbid) != 0 {
			t.Errorf("%s (%d): got roles [%s], forbidden [%s] present (scores=%v)",
				c.Name, id, c.RoleMask.String(), (c.RoleMask & forbid).String(), c.Scores)
		}
	}

	// Required benchmark cards
	assertHas(14558127, RoleHandTrap|RoleNegate|RoleQuickDisruption, RoleOmniNegate) // Ash Blossom
	assertHas(10045474, RoleHandTrap|RoleNegate|RoleQuickDisruption, RoleOmniNegate) // Infinite Impermanence
	assertHas(32807846, RoleStarter, RoleHandTrap|RoleFloodgate)                     // Reinforcement of the Army
	assertHas(83764718, RoleExtender, RoleStarter|RoleHandTrap)                      // Monster Reborn
	assertHas(12580477, RoleBoardBreaker, RoleHandTrap|RoleFloodgate)                // Raigeki
	assertHas(15693423, RoleBoardBreaker, RoleStarter)                               // Evenly Matched
	assertHas(82732705, RoleFloodgate, RoleStarter|RoleBoardBreaker)                 // Skill Drain

	// Positive control assertions for OmniNegate & LocksExtraDeck
	assertHas(84815190, RoleOmniNegate|RoleNegate|RoleQuickDisruption|RoleBossPayoff, 0) // Baronne de Fleur
	assertHas(41420027, RoleOmniNegate|RoleNegate|RoleQuickDisruption, 0)                // Solemn Judgment
	assertHas(44362883, RoleLocksExtraDeck, 0)                                           // Branded Fusion

	// Round-trip SQLite write + read check
	tmpDB := filepath.Join(t.TempDir(), "test_index.db")
	if err := WriteIndexDB(tmpDB, cards, edges); err != nil {
		t.Fatalf("WriteIndexDB: %v", err)
	}
	idxDB, err := OpenIndexDB(tmpDB)
	if err != nil {
		t.Fatalf("OpenIndexDB: %v", err)
	}
	defer idxDB.Close()

	ash, err := idxDB.GetCard(14558127)
	if err != nil {
		t.Fatalf("GetCard(14558127): %v", err)
	}
	if !ash.RoleMask.Has(RoleHandTrap | RoleNegate) {
		t.Fatalf("reloaded Ash Blossom lost roles: %s", ash.RoleMask.String())
	}
	neighbors, err := idxDB.SynergyNeighbors(44362883)
	if err != nil || len(neighbors) == 0 {
		t.Fatalf("expected Branded Fusion synergy neighbors (Fallen of Albaz), got %d (err=%v)", len(neighbors), err)
	}
}

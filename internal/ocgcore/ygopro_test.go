//go:build windows

package ocgcore

import (
	"database/sql"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"edopbot/internal/protocol"

	_ "modernc.org/sqlite"
)

func TestYGOProRevealsDoNotRequireInput(t *testing.T) {
	for _, msg := range []uint8{protocol.MsgHint, protocol.MsgConfirmCards, protocol.MsgConfirmDeckTop, protocol.MsgConfirmExtraTop} {
		if translateYGOProProcessStatus(ygoProcessorWaiting, msg) != StatusContinue {
			t.Fatalf("classic reveal %d interrupted play", msg)
		}
	}
	if translateYGOProProcessStatus(ygoProcessorWaiting, protocol.MsgSelectCard) != StatusAwaiting {
		t.Fatal("ignored an actual prompt")
	}
}

func TestYGOCardDataABILayout(t *testing.T) {
	if got := unsafe.Sizeof(ygoCardData{}); got != 80 {
		t.Fatalf("sizeof(ygoCardData) = %d, want 80 (Fluorohydride card_data.h 64-bit ABI)", got)
	}
	var cd ygoCardData
	if off := unsafe.Offsetof(cd.Setcode); off != 8 {
		t.Fatalf("offsetof(Setcode) = %d, want 8", off)
	}
	if off := unsafe.Offsetof(cd.Type); off != 40 {
		t.Fatalf("offsetof(Type) = %d, want 40", off)
	}
	if off := unsafe.Offsetof(cd.RuleCode); off != 76 {
		t.Fatalf("offsetof(RuleCode) = %d, want 76", off)
	}
}

func TestParseCoreKind(t *testing.T) {
	cases := []struct {
		in   string
		want CoreKind
		ok   bool
	}{
		{"", CoreEDOPro, true},
		{"edopro", CoreEDOPro, true},
		{"Ignis", CoreEDOPro, true},
		{"ygopro", CoreYGOPro, true},
		{"fluorohydride", CoreYGOPro, true},
		{"SrvPro", CoreYGOPro, true},
		{"invalid", "", false},
	}
	for _, tc := range cases {
		got, err := ParseCoreKind(tc.in)
		if tc.ok {
			if err != nil || got != tc.want {
				t.Errorf("ParseCoreKind(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
			}
		} else if err == nil {
			t.Errorf("ParseCoreKind(%q) expected error, got %q", tc.in, got)
		}
	}
}

func TestTranslateFlagsToYGOPro(t *testing.T) {
	if got := translateFlagsToYGOPro(0); got != 5<<16 {
		t.Fatalf("flags=0 -> 0x%x, want 0x%x", got, uint32(5<<16))
	}
	// EDOPro DUEL_MODE_MR5 (0x2e800) maps cleanly to Fluorohydride MR5 (5 << 16).
	if got := translateFlagsToYGOPro(0x2e800); got != 5<<16 {
		t.Fatalf("flags=0x2e800 -> 0x%x, want 0x%x", got, uint32(5<<16))
	}
	// Low option flags (e.g. DUEL_PSEUDO_SHUFFLE = 0x10) are preserved.
	if got := translateFlagsToYGOPro(0x2e810); got != (5<<16)|0x10 {
		t.Fatalf("flags=0x2e810 -> 0x%x, want 0x%x", got, uint32((5<<16)|0x10))
	}
	// Classic MR3 mask (3 << 16) is preserved.
	if got := translateFlagsToYGOPro(3 << 16); got != 3<<16 {
		t.Fatalf("flags=0x30000 -> 0x%x, want 0x%x", got, uint32(3<<16))
	}
}

func TestLoadYGOCardDBAndScripts(t *testing.T) {
	tmp := t.TempDir()
	cdbPath := filepath.Join(tmp, "cards.cdb")
	db, err := sql.Open("sqlite", cdbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	_, err = db.Exec(`
		CREATE TABLE datas (
			id INTEGER PRIMARY KEY,
			ot INTEGER,
			alias INTEGER,
			setcode INTEGER,
			type INTEGER,
			atk INTEGER,
			def INTEGER,
			level INTEGER,
			race INTEGER,
			attribute INTEGER,
			category INTEGER
		);
		INSERT INTO datas (id, ot, alias, setcode, type, atk, def, level, race, attribute, category)
		VALUES
			(89631139, 3, 0, 221, 17, 3000, 2500, 8, 8192, 16, 0),
			(10000001, 3, 0, 0, 67108897, 2300, 5, 3, 16777216, 32, 0),
			(20000002, 3, 0, 65537, 16777233, 1800, 1200, 134480900, 1, 1, 0);
	`)
	if err != nil {
		_ = db.Close()
		t.Fatalf("seed sqlite: %v", err)
	}
	_ = db.Close()

	cards, err := loadYGOCardDB(cdbPath)
	if err != nil {
		t.Fatalf("loadYGOCardDB: %v", err)
	}
	if len(cards) != 3 {
		t.Fatalf("len(cards) = %d, want 3", len(cards))
	}
	bewd := cards[89631139]
	if bewd.Attack != 3000 || bewd.Defense != 2500 || bewd.Level != 8 || bewd.Setcode[0] != 221 {
		t.Fatalf("unexpected Blue-Eyes card_data: %+v", bewd)
	}
	link := cards[10000001]
	if link.LinkMarker != 5 || link.Defense != 0 {
		t.Fatalf("link monster should move def->LinkMarker and zero Defense: %+v", link)
	}
	pend := cards[20000002]
	// 134480900 = (8 << 24) | (4 << 16) | 4
	if pend.Level != 4 || pend.LScale != 8 || pend.RScale != 4 {
		t.Fatalf("pendulum level/scales mismatch: level=%d lscale=%d rscale=%d", pend.Level, pend.LScale, pend.RScale)
	}

	// Verify script indexing and UTF-8 BOM stripping.
	scriptsDir := filepath.Join(tmp, "scripts")
	if err := os.MkdirAll(filepath.Join(scriptsDir, "official"), 0o755); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}
	bomScript := append([]byte{0xEF, 0xBB, 0xBF}, []byte("-- test\nfunction c89631139.initial_effect(c) end\n")...)
	if err := os.WriteFile(filepath.Join(scriptsDir, "official", "c89631139.lua"), bomScript, 0o644); err != nil {
		t.Fatalf("write script: %v", err)
	}
	idx, err := indexYGOScripts(scriptsDir)
	if err != nil {
		t.Fatalf("indexYGOScripts: %v", err)
	}
	env := &ygoEnv{scriptPaths: idx, scriptCache: map[string][]byte{}}
	raw := env.readScript("script/c89631139.lua")
	if string(raw) != "-- test\nfunction c89631139.initial_effect(c) end\n" {
		t.Fatalf("readScript BOM strip / lookup failed: %q", string(raw))
	}
}

func TestConvertClassicFieldInfoToCanonical(t *testing.T) {
	// Build a minimal classic query_field_info buffer (MSG_RELOAD_FIELD, rule=5, 2 players).
	var classic []byte
	classic = append(classic, protocol.MsgReloadField, 5)
	for p := 0; p < 2; p++ {
		lp := uint32(8000 - p*1500)
		classic = binary.LittleEndian.AppendUint32(classic, lp)
		// 7 MZone slots: slot 0 occupied for player 0 with pos=1, overlay=2
		for i := 0; i < 7; i++ {
			if p == 0 && i == 0 {
				classic = append(classic, 1, 1, 2)
			} else {
				classic = append(classic, 0)
			}
		}
		// 8 SZone slots: empty
		for i := 0; i < 8; i++ {
			classic = append(classic, 0)
		}
		// deck, hand, grave, removed, extra, extra_p
		classic = append(classic, byte(35-p), 5, 1, 0, 15, 0)
	}

	canon := convertClassicFieldInfoToCanonical(classic)
	if len(canon) < 8 {
		t.Fatalf("convertClassicFieldInfoToCanonical returned short buffer (%d bytes)", len(canon))
	}
	if opts := binary.LittleEndian.Uint32(canon[0:4]); opts != 5<<16 {
		t.Fatalf("duel_options = 0x%x, want 0x%x", opts, uint32(5<<16))
	}
	if lp0 := binary.LittleEndian.Uint32(canon[4:8]); lp0 != 8000 {
		t.Fatalf("player 0 LP = %d, want 8000", lp0)
	}
}

func TestAppendFramedYGOMsgRoundTrip(t *testing.T) {
	var buf []byte
	buf = appendFramedYGOMsg(buf, []byte{protocol.MsgWin, 0, 1})
	buf = appendFramedYGOMsg(buf, []byte{protocol.MsgRetry})

	frames, err := protocol.SplitCoreBatch(buf)
	if err != nil {
		t.Fatalf("SplitCoreBatch: %v", err)
	}
	if len(frames) != 2 {
		t.Fatalf("len(frames) = %d, want 2", len(frames))
	}
	if frames[0].Type != protocol.MsgWin || len(frames[0].Body) != 2 || frames[0].Body[0] != 0 || frames[0].Body[1] != 1 {
		t.Fatalf("unexpected frame 0: %+v", frames[0])
	}
	if frames[1].Type != protocol.MsgRetry {
		t.Fatalf("unexpected frame 1: %+v", frames[1])
	}
}

func TestFindYGOProCoreDLLExplicitAndEnv(t *testing.T) {
	tmp := t.TempDir()
	fakeDLL := filepath.Join(tmp, "ocgcore_ygopro64.dll")
	if err := os.WriteFile(fakeDLL, []byte("stub"), 0o644); err != nil {
		t.Fatalf("write fake dll: %v", err)
	}
	if got := FindYGOProCoreDLL(fakeDLL); got != fakeDLL {
		t.Fatalf("FindYGOProCoreDLL(explicit) = %q, want %q", got, fakeDLL)
	}
	t.Setenv("YGO_OCGCORE_DLL", fakeDLL)
	if got := FindYGOProCoreDLL(""); got != fakeDLL {
		t.Fatalf("FindYGOProCoreDLL(env) = %q, want %q", got, fakeDLL)
	}
}

func TestYGOProShadowExtraDeck(t *testing.T) {
	ygoDir := `d:\Video_Game\Stand Alone Games\EDOProMod\profiles\ygopro`
	dllPath := filepath.Join(ygoDir, "ocgcore_ygopro64.dll")
	cdbPath := filepath.Join(ygoDir, "cards.cdb")
	scriptsDir := filepath.Join(ygoDir, "script")
	if _, err := os.Stat(dllPath); err != nil {
		t.Skip("local ygopro profile not available")
	}

	env, err := NewEnvWithOptions(cdbPath, scriptsDir, EnvOptions{
		Core:        CoreYGOPro,
		CoreDLLPath: dllPath,
	})
	if err != nil {
		t.Fatalf("NewEnvWithOptions: %v", err)
	}
	defer env.Close()

	// Case 1: Maliss board (White Rabbit + Dormouse on MZone, Link Decoder + Linguriboh + S:P in Extra)
	cfg := StateConfig{
		Seed:  [4]uint64{1, 2, 3, 4},
		Flags: protocol.DuelModeMR5 | protocol.DuelAttackFirstTurn,
		LP:    [2]uint32{8000, 8000},
		Cards: []PlacedCard{
			{Code: 69272449, Owner: 0, Con: 0, Loc: protocol.LocationMZone, Seq: 0, Pos: protocol.PosFaceUpAttack},
			{Code: 32061192, Owner: 0, Con: 0, Loc: protocol.LocationMZone, Seq: 2, Pos: protocol.PosFaceUpAttack},
			{Code: 30342076, Owner: 0, Con: 0, Loc: protocol.LocationExtra, Seq: 0, Pos: protocol.PosFaceDownDefense},
			{Code: 24842059, Owner: 0, Con: 0, Loc: protocol.LocationExtra, Seq: 0, Pos: protocol.PosFaceDownDefense},
			{Code: 29301450, Owner: 0, Con: 0, Loc: protocol.LocationExtra, Seq: 0, Pos: protocol.PosFaceDownDefense},
			// Add some deck cards so deck-out doesn't trigger
			{Code: 69272449, Owner: 0, Con: 0, Loc: protocol.LocationDeck, Seq: 0, Pos: protocol.PosFaceDownDefense},
			{Code: 32061192, Owner: 0, Con: 0, Loc: protocol.LocationDeck, Seq: 0, Pos: protocol.PosFaceDownDefense},
			{Code: 69272449, Owner: 1, Con: 1, Loc: protocol.LocationDeck, Seq: 0, Pos: protocol.PosFaceDownDefense},
			{Code: 32061192, Owner: 1, Con: 1, Loc: protocol.LocationDeck, Seq: 0, Pos: protocol.PosFaceDownDefense},
		},
	}
	duel, err := env.NewDuelFromState(cfg)
	if err != nil {
		t.Fatalf("NewDuelFromState: %v", err)
	}
	defer duel.Close()

	res, err := duel.Step()
	if err != nil {
		t.Fatalf("Step: %v", err)
	}
	frames, err := protocol.SplitCoreBatch(res.Messages)
	if err != nil {
		t.Fatalf("SplitCoreBatch: %v", err)
	}
	var idle *protocol.SelectIdleCmdPrompt
	for i := len(frames) - 1; i >= 0; i-- {
		if frames[i].Type == protocol.MsgSelectIdleCmd {
			pr, err := protocol.DecodePromptWithDialect(frames[i], duel.ProtocolDialect())
			if err != nil {
				t.Fatalf("DecodePromptWithDialect: %v", err)
			}
			idle = pr.(*protocol.SelectIdleCmdPrompt)
			break
		}
	}
	if idle == nil {
		t.Fatalf("did not reach SelectIdleCmdPrompt, status=%v lastMsg=%d", res.Status, res.LastMsgType)
	}
	t.Logf("Maliss Idle SpSummonable (%d): %+v", len(idle.SpSummonable), idle.SpSummonable)
	if len(idle.SpSummonable) < 3 {
		t.Fatalf("expected all 3 Link summons (S:P, Linguriboh, Link Decoder) in Maliss shadow SelectIdleCmdPrompt, got %d: %+v", len(idle.SpSummonable), idle.SpSummonable)
	}

	// Case 2: Yummy board (Cupsy☆Yummy + Yummy★Snatchy on MZone -> Cupsy★Yummy Way Synchro-2 + another Snatchy Link-1)
	yummyCfg := StateConfig{
		Seed:  [4]uint64{5, 6, 7, 8},
		Flags: protocol.DuelModeMR5 | protocol.DuelAttackFirstTurn,
		LP:    [2]uint32{8000, 8000},
		Cards: []PlacedCard{
			{Code: 31425736, Owner: 0, Con: 0, Loc: protocol.LocationMZone, Seq: 0, Pos: protocol.PosFaceUpAttack},    // Cupsy☆Yummy
			{Code: 30581601, Owner: 0, Con: 0, Loc: protocol.LocationMZone, Seq: 5, Pos: protocol.PosFaceUpAttack},    // Yummy★Snatchy in EMZ
			{Code: 31603289, Owner: 0, Con: 0, Loc: protocol.LocationExtra, Seq: 0, Pos: protocol.PosFaceDownDefense}, // Cupsy★Yummy Way (Synchro)
			{Code: 30581601, Owner: 0, Con: 0, Loc: protocol.LocationExtra, Seq: 0, Pos: protocol.PosFaceDownDefense}, // Yummy★Snatchy (Link-1)
			{Code: 31425736, Owner: 0, Con: 0, Loc: protocol.LocationDeck, Seq: 0, Pos: protocol.PosFaceDownDefense},
			{Code: 31425736, Owner: 1, Con: 1, Loc: protocol.LocationDeck, Seq: 0, Pos: protocol.PosFaceDownDefense},
		},
	}
	yDuel, err := env.NewDuelFromState(yummyCfg)
	if err != nil {
		t.Fatalf("NewDuelFromState (Yummy): %v", err)
	}
	defer yDuel.Close()
	yRes, err := yDuel.Step()
	if err != nil {
		t.Fatalf("Step (Yummy): %v", err)
	}
	yFrames, err := protocol.SplitCoreBatch(yRes.Messages)
	if err != nil {
		t.Fatalf("SplitCoreBatch (Yummy): %v", err)
	}
	var yIdle *protocol.SelectIdleCmdPrompt
	for i := len(yFrames) - 1; i >= 0; i-- {
		if yFrames[i].Type == protocol.MsgSelectIdleCmd {
			pr, err := protocol.DecodePromptWithDialect(yFrames[i], yDuel.ProtocolDialect())
			if err != nil {
				t.Fatalf("DecodePromptWithDialect (Yummy): %v", err)
			}
			yIdle = pr.(*protocol.SelectIdleCmdPrompt)
			break
		}
	}
	if yIdle == nil {
		t.Fatalf("Yummy shadow did not reach SelectIdleCmdPrompt")
	}
	foundSynchro := false
	for _, sp := range yIdle.SpSummonable {
		if sp.Code == 31603289 {
			foundSynchro = true
		}
	}
	t.Logf("Yummy Idle SpSummonable (%d): %+v", len(yIdle.SpSummonable), yIdle.SpSummonable)
	if !foundSynchro {
		t.Fatalf("expected Cupsy★Yummy Way (31603289) Synchro Summon in Yummy shadow SelectIdleCmdPrompt, got %+v", yIdle.SpSummonable)
	}
}

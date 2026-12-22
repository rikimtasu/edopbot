package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"edopbot/internal/deckbuilder"
	"edopbot/internal/protocol"
	"edopbot/internal/replay"
	"edopbot/internal/search"
)

func TestMorganiteControlOCG(t *testing.T) {
	d, err := deckbuilder.LoadYDK("../../decks/morganite_control_ocg.ydk")
	if err != nil {
		t.Fatal(err)
	}
	lookup, err := search.LoadCardLookup("../../data/card_index.db")
	if err != nil {
		t.Fatal(err)
	}
	lists, err := deckbuilder.LoadBanlistCatalog("../../data/lflists")
	if err != nil {
		t.Fatal(err)
	}
	ocg := lists.Get(deckbuilder.FormatOCG)
	if len(d.Main) != 40 || len(d.Extra) != 15 || len(d.Side) != 0 || ocg.Format != deckbuilder.FormatOCG {
		t.Fatal("expected a fixed OCG list with 40 main and 15 extra cards")
	}
	if issues := deckbuilder.ValidateWithBanlist(d, lookup, ocg); len(issues) > 0 {
		t.Fatalf("%s: %v", ocg.Name, issues)
	}
}

func TestIndependentDeterministicHands(t *testing.T) {
	seed := duelSeed(2468, "Albaz", 1)
	if seed != duelSeed(2468, "Albaz", 1) || seed == duelSeed(2468, "Albaz", 2) || seed == duelSeed(2468, "Brave", 1) {
		t.Fatal("seed must depend on the executor and pair, not schedule order")
	}
	main := make([]uint32, 40)
	for i := range main {
		main[i] = uint32(i + 1)
	}
	a := deckbuilder.ShuffledMain(main, seed[0], seed[1])
	b := deckbuilder.ShuffledMain(main, seed[2], seed[3])
	if slices.Equal(a[:5], b[:5]) || !slices.Equal(a, deckbuilder.ShuffledMain(main, seed[0], seed[1])) {
		t.Fatal("hands should be independent and reproducible")
	}
	slices.Sort(a)
	slices.Sort(b)
	if !slices.Equal(a, main) || !slices.Equal(b, main) || !slices.IsSorted(main) {
		t.Fatal("shuffle changed the cards or modified the source deck")
	}
}

func TestUploadedDeckMustMatch(t *testing.T) {
	d := &deckbuilder.Deck{Main: []uint32{9, 7, 9}, Extra: []uint32{5}}
	upload := func(cards ...uint32) []byte {
		b := binary.LittleEndian.AppendUint32(nil, uint32(len(cards)))
		b = binary.LittleEndian.AppendUint32(b, 0)
		for _, id := range cards {
			b = binary.LittleEndian.AppendUint32(b, id)
		}
		return b
	}
	if err := checkUpload(upload(9, 9, 5, 7), d); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{nil, upload(9, 7, 9), upload(9, 7, 5, 7), upload(9, 7, 9, 5)[:23]} {
		if err := checkUpload(bad, d); err == nil {
			t.Fatalf("accepted different deck %x", bad)
		}
	}
	if d.Main[0] != 9 || d.Main[1] != 7 {
		t.Fatal("verification reordered source deck")
	}
}

func TestViewerMasksPrivateMessages(t *testing.T) {
	le := binary.LittleEndian
	draw := []byte{1, 2, 0, 0, 0}
	for _, v := range []uint32{345, protocol.PosFaceDownDefense, 123, protocol.PosFaceUpAttack} {
		draw = le.AppendUint32(draw, v)
	}
	move := make([]byte, 28)
	le.PutUint32(move, 345)
	move[14], move[15] = 1, byte(protocol.LocationMZone)
	le.PutUint32(move[20:], protocol.PosFaceDownDefense)
	for _, tc := range []struct {
		msg    byte
		body   []byte
		offset int
	}{
		{protocol.MsgDraw, draw, 5},
		{protocol.MsgShuffleHand, []byte{1, 1, 0, 0, 0, 1, 2, 3, 4}, 5},
		{protocol.MsgMove, move, 0},
	} {
		original := bytes.Clone(tc.body)
		msg := protocol.RawMsg{Type: tc.msg, Body: tc.body}
		hidden, ok := protocol.ViewerMessage(msg, 0)
		if !ok || le.Uint32(hidden.Body[tc.offset:]) != 0 {
			t.Fatalf("leaked %d", tc.msg)
		}
		owner, ok := protocol.ViewerMessage(msg, 1)
		if !ok || !bytes.Equal(owner.Body, original) || !bytes.Equal(msg.Body, original) {
			t.Fatalf("changed owner/observer frame %d", tc.msg)
		}
		if tc.msg == protocol.MsgDraw && le.Uint32(hidden.Body[13:]) != 123 {
			t.Fatal("lost public draw")
		}
	}
	le.PutUint32(move[20:], protocol.PosFaceUpAttack)
	visible, _ := protocol.ViewerMessage(protocol.RawMsg{Type: protocol.MsgMove, Body: move}, 0)
	if le.Uint32(visible.Body) != 345 {
		t.Fatal("lost public monster")
	}
	hint := protocol.RawMsg{Type: protocol.MsgHint, Body: []byte{protocol.HintSelectMsg, 1}}
	if _, ok := protocol.ViewerMessage(hint, 0); ok {
		t.Fatal("leaked selection hint")
	}
	q := &protocol.SelectCardPrompt{PlayerID: 1, Cards: []protocol.SelectCardItem{
		{Code: 123, Loc: protocol.LocInfo{Controller: 0, Location: byte(protocol.LocationHand), Sequence: 3}},
		{Code: 789, Loc: protocol.LocInfo{Controller: 1}},
	}}
	protocol.MaskSelection(q)
	if q.Cards[0].Code != 0 || q.Cards[0].Loc.Sequence != 3 || q.Cards[1].Code != 789 {
		t.Fatalf("bad mask %+v", q)
	}
}

func TestClassicEffectIdentifier(t *testing.T) {
	const card = 14532163
	q := &protocol.SelectOptionPrompt{Options: []uint64{1068, card<<20 | 1}}
	b, err := encodeClassicPrompt(q)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != 10 || binary.LittleEndian.Uint32(b[2:]) != 1068 || binary.LittleEndian.Uint32(b[6:]) != card<<4|1 {
		t.Fatalf("invalid option descriptions: %x", b)
	}
}

func TestSourceRosterRequiresExactExecutorAndDeck(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "Game", "AI", "Decks")
	release := filepath.Join(root, "release")
	for _, dir := range []string{src, release, filepath.Join(root, "Decks")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write(src, "Executor.cs", `[Deck("Blue-Eyes", "AI_BlueEyes")]
[Deck("MathMech", "AI_Mathmech", "Normal")]
[Deck("Test", "AI_Test", "Test")]`)
	for _, f := range []string{"AI_BlueEyes.ydk", "AI_Mathmech.ydk"} {
		write(filepath.Join(root, "Decks"), f, "#main\n123\n")
		write(release, f, "#main\r\n123\r\n")
	}
	m, err := sourceRoster(root, release)
	if err != nil || len(m) != 2 || m["Blue-Eyes"] == nil || m["MathMech"] == nil {
		t.Fatalf("roster %v: %v", m, err)
	}
	write(release, "AI_BlueEyes.ydk", "#main\n789\n")
	if _, err := sourceRoster(root, release); err == nil {
		t.Fatal("accepted a changed opponent")
	}
}

func TestReplayAuditRequiresActualOutcome(t *testing.T) {
	le := binary.LittleEndian
	seed := duelSeed(99, "Albaz", 1)
	d := &deckbuilder.Deck{Main: []uint32{1, 2, 3, 4, 5}}
	decks := [2]*deckbuilder.Deck{d, d}
	start := make([]byte, 17)
	packets := []replay.Packet{{Message: protocol.MsgStart, Body: start}}
	for p := range 2 {
		le.PutUint32(start[1+4*p:], 8000)
		le.PutUint16(start[9+4*p:], 5)
		draw := []byte{byte(p), 5, 0, 0, 0}
		for _, code := range deckbuilder.ShuffledMain(d.Main, seed[p*2], seed[p*2+1]) {
			draw = le.AppendUint32(draw, code)
			draw = le.AppendUint32(draw, protocol.PosFaceDownDefense)
		}
		packets = append(packets, replay.Packet{Message: protocol.MsgDraw, Body: draw})
	}
	packets = append(packets, replay.Packet{Message: protocol.MsgNewTurn, Body: []byte{0}})
	record := func() []byte {
		t.Helper()
		path := filepath.Join(t.TempDir(), "duel.yrpX")
		meta := replay.YRPXMeta{Seed: seed, Player0: "WindBot", Player1: "EDOPBot"}
		if err := replay.WriteYRPXWithMeta(path, meta, packets); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if r, err := auditReplay(record(), seed, 1, decks); err != nil || r.tag != "ERROR" {
		t.Fatalf("incomplete: %+v %v", r, err)
	}
	packets = append(packets, replay.Packet{Message: protocol.MsgDamage, Body: le.AppendUint32([]byte{0}, 8000)}, replay.Packet{Message: protocol.MsgWin, Body: []byte{1, 1}})
	raw := record()
	if r, err := auditReplay(raw, seed, 1, decks); err != nil || r.tag != "EDOPBot" || r.lp != [2]int{0, 8000} {
		t.Fatalf("unexpected result %+v %v", r, err)
	}
	if _, err := auditReplay(raw, seed, 0, decks); err == nil {
		t.Fatal("accepted seat swap")
	}
	if _, err := auditReplay(raw[:len(raw)-1], seed, 1, decks); err == nil {
		t.Fatal("accepted truncation")
	}
	packets[1].Body[5] = 9
	if _, err := auditReplay(record(), seed, 1, decks); err == nil {
		t.Fatal("accepted wrong hand")
	}
}

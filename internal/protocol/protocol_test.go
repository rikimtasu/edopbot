package protocol

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func buildFrame(msgType uint8, body []byte) []byte {
	var out []byte
	out = binary.LittleEndian.AppendUint32(out, uint32(1+len(body)))
	out = append(out, msgType)
	out = append(out, body...)
	return out
}

func appendLocInfo(b []byte, loc LocInfo) []byte {
	b = append(b, loc.Controller, loc.Location)
	b = binary.LittleEndian.AppendUint32(b, loc.Sequence)
	b = binary.LittleEndian.AppendUint32(b, loc.Position)
	return b
}

func TestSplitCoreBatchAndIdleCmd(t *testing.T) {
	var idle []byte
	idle = append(idle, 0) // player 0
	// summonable: 1 card
	idle = binary.LittleEndian.AppendUint32(idle, 1)
	idle = binary.LittleEndian.AppendUint32(idle, 32807846)
	idle = append(idle, 0, uint8(LocationHand))
	idle = binary.LittleEndian.AppendUint32(idle, 2)
	// spsummon, repos, mset, sset = 0
	for i := 0; i < 4; i++ {
		idle = binary.LittleEndian.AppendUint32(idle, 0)
	}
	// activate: 1 card
	idle = binary.LittleEndian.AppendUint32(idle, 1)
	idle = binary.LittleEndian.AppendUint32(idle, 14558127)
	idle = append(idle, 0, uint8(LocationHand))
	idle = binary.LittleEndian.AppendUint32(idle, 0)
	idle = binary.LittleEndian.AppendUint64(idle, 999)
	idle = append(idle, 0)
	// toBP, toEP, canShuffle
	idle = append(idle, 1, 1, 0)

	batch := append(buildFrame(MsgNewTurn, []byte{0}), buildFrame(MsgSelectIdleCmd, idle)...)
	frames, err := SplitCoreBatch(batch)
	if err != nil {
		t.Fatalf("SplitCoreBatch: %v", err)
	}
	if len(frames) != 2 {
		t.Fatalf("expected 2 frames, got %d", len(frames))
	}
	p, err := ParsePrompt(frames[1])
	if err != nil {
		t.Fatalf("ParsePrompt: %v", err)
	}
	ic := p.(*SelectIdleCmdPrompt)
	if ic.Player() != 0 || len(ic.Summonable) != 1 || len(ic.Activatables) != 1 || !ic.CanBP || !ic.CanEP {
		t.Fatalf("unexpected idle prompt: %+v", ic)
	}
	resps, err := LegalResponses(ic, nil)
	if err != nil {
		t.Fatalf("LegalResponses: %v", err)
	}
	// summon(1) + activate(1) + toBP(1) + toEP(1) = 4
	if len(resps) != 4 {
		t.Fatalf("expected 4 legal responses, got %d", len(resps))
	}
	if !bytes.Equal(resps[0], EncodeCmdResponse(0, 0)) || !bytes.Equal(resps[1], EncodeCmdResponse(5, 0)) {
		t.Fatalf("unexpected encoded cmd responses: %x, %x", resps[0], resps[1])
	}
}

func TestSelectCardAndUnselectEncoding(t *testing.T) {
	var body []byte
	body = append(body, 1, 1) // player 1, cancelable
	body = binary.LittleEndian.AppendUint32(body, 1)
	body = binary.LittleEndian.AppendUint32(body, 2)
	body = binary.LittleEndian.AppendUint32(body, 2) // 2 cards
	body = binary.LittleEndian.AppendUint32(body, 111)
	body = appendLocInfo(body, LocInfo{1, uint8(LocationHand), 0, PosFaceUp})
	body = binary.LittleEndian.AppendUint32(body, 222)
	body = appendLocInfo(body, LocInfo{1, uint8(LocationHand), 1, PosFaceUp})

	p, err := ParsePrompt(RawMsg{Type: MsgSelectCard, Body: body})
	if err != nil {
		t.Fatalf("ParsePrompt: %v", err)
	}
	resps, err := LegalResponses(p, nil)
	if err != nil {
		t.Fatalf("LegalResponses: %v", err)
	}
	// cancel(-1), [0], [0,1], [1] => 4
	if len(resps) != 4 {
		t.Fatalf("expected 4 responses, got %d", len(resps))
	}
	if !bytes.Equal(resps[0], EncodeI32Response(-1)) {
		t.Fatalf("expected cancel -1 first, got %x", resps[0])
	}
	if !bytes.Equal(resps[1], EncodeCardListResponse([]uint32{0})) {
		t.Fatalf("expected [0,1,0] encoding, got %x", resps[1])
	}

	// SelectUnselectCard
	var ub []byte
	ub = append(ub, 0, 1, 0) // player 0, finishable, not cancelable
	ub = binary.LittleEndian.AppendUint32(ub, 1)
	ub = binary.LittleEndian.AppendUint32(ub, 3)
	ub = binary.LittleEndian.AppendUint32(ub, 1)
	ub = binary.LittleEndian.AppendUint32(ub, 333)
	ub = appendLocInfo(ub, LocInfo{0, uint8(LocationGrave), 0, PosFaceUp})
	ub = binary.LittleEndian.AppendUint32(ub, 1)
	ub = binary.LittleEndian.AppendUint32(ub, 444)
	ub = appendLocInfo(ub, LocInfo{0, uint8(LocationMZone), 1, PosFaceUpAttack})

	up, err := ParsePrompt(RawMsg{Type: MsgSelectUnselectCard, Body: ub})
	if err != nil {
		t.Fatalf("ParsePrompt unselect: %v", err)
	}
	uresps, err := LegalResponses(up, nil)
	if err != nil {
		t.Fatalf("LegalResponses unselect: %v", err)
	}
	if len(uresps) != 3 || !bytes.Equal(uresps[0], EncodeI32Response(-1)) || !bytes.Equal(uresps[2], EncodeUnselectCardResponse(1)) {
		t.Fatalf("unexpected unselect responses: %x", uresps)
	}
}

func TestSelectSumAndPlaceAndAnnounceCard(t *testing.T) {
	// SelectSum: target 8, min 1, max 2, 1 must (lv4), 2 select (lv4, lv2)
	var sb []byte
	sb = append(sb, 0, 0) // player 0, mode 0 (exact)
	sb = binary.LittleEndian.AppendUint32(sb, 8)
	sb = binary.LittleEndian.AppendUint32(sb, 1)
	sb = binary.LittleEndian.AppendUint32(sb, 2)
	sb = binary.LittleEndian.AppendUint32(sb, 1) // 1 must
	sb = binary.LittleEndian.AppendUint32(sb, 10)
	sb = appendLocInfo(sb, LocInfo{0, uint8(LocationMZone), 0, PosFaceUpAttack})
	sb = binary.LittleEndian.AppendUint32(sb, 4)
	sb = binary.LittleEndian.AppendUint32(sb, 2) // 2 select
	sb = binary.LittleEndian.AppendUint32(sb, 20)
	sb = appendLocInfo(sb, LocInfo{0, uint8(LocationMZone), 1, PosFaceUpAttack})
	sb = binary.LittleEndian.AppendUint32(sb, 4)
	sb = binary.LittleEndian.AppendUint32(sb, 30)
	sb = appendLocInfo(sb, LocInfo{0, uint8(LocationMZone), 2, PosFaceUpAttack})
	sb = binary.LittleEndian.AppendUint32(sb, 2)

	sp, err := ParsePrompt(RawMsg{Type: MsgSelectSum, Body: sb})
	if err != nil {
		t.Fatalf("ParsePrompt sum: %v", err)
	}
	sresps, err := LegalResponses(sp, nil)
	if err != nil {
		t.Fatalf("LegalResponses sum: %v", err)
	}
	if len(sresps) != 1 || !bytes.Equal(sresps[0], EncodeCardListResponse([]uint32{0})) {
		t.Fatalf("expected only select index 0, got %x", sresps)
	}

	// SelectPlace: only self MZONE seq 2 open (bit 2 == 0, all others 1)
	flag := ^uint32(1 << 2)
	var pb []byte
	pb = append(pb, 0, 1)
	pb = binary.LittleEndian.AppendUint32(pb, flag)
	pp, err := ParsePrompt(RawMsg{Type: MsgSelectPlace, Body: pb})
	if err != nil {
		t.Fatalf("ParsePrompt place: %v", err)
	}
	presps, err := LegalResponses(pp, nil)
	if err != nil {
		t.Fatalf("LegalResponses place: %v", err)
	}
	if len(presps) != 1 || !bytes.Equal(presps[0], []byte{0, uint8(LocationMZone), 2}) {
		t.Fatalf("unexpected place response: %x", presps)
	}

	// AnnounceCard RPN: TypeMonster & !Alias
	cards := []DeclarableCard{
		{Code: 100, Alias: 0, Type: TypeMonster | TypeEffect},
		{Code: 101, Alias: 100, Type: TypeMonster | TypeEffect},
		{Code: 102, Alias: 0, Type: TypeSpell},
	}
	ops := []uint64{uint64(TypeMonster), OpcodeIsType}
	if !IsDeclarable(cards[0], ops) || IsDeclarable(cards[1], ops) || IsDeclarable(cards[2], ops) {
		t.Fatalf("unexpected RPN declarable evaluation")
	}
}

func TestParseLocationQueryTLV(t *testing.T) {
	var body []byte
	// Slot 0: empty
	body = binary.LittleEndian.AppendUint16(body, 0)
	// Slot 1: code + race (u64) + QUERY_END
	// chunk 1: QueryCode (u32) -> size 8
	body = binary.LittleEndian.AppendUint16(body, 8)
	body = binary.LittleEndian.AppendUint32(body, QueryCode)
	body = binary.LittleEndian.AppendUint32(body, 14558127)
	// chunk 2: QueryRace (u64) -> size 12
	body = binary.LittleEndian.AppendUint16(body, 12)
	body = binary.LittleEndian.AppendUint32(body, QueryRace)
	body = binary.LittleEndian.AppendUint64(body, 0x10)
	// chunk 3: QueryEnd -> size 4
	body = binary.LittleEndian.AppendUint16(body, 4)
	body = binary.LittleEndian.AppendUint32(body, QueryEnd)

	full := binary.LittleEndian.AppendUint32(nil, uint32(len(body)))
	full = append(full, body...)

	cards, err := ParseLocationQuery(full)
	if err != nil {
		t.Fatalf("ParseLocationQuery: %v", err)
	}
	if len(cards) != 2 || !cards[0].Empty || cards[1].Code != 14558127 || cards[1].Race != 0x10 {
		t.Fatalf("unexpected parsed query: %+v", cards)
	}
}

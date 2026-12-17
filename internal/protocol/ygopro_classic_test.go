package protocol

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"reflect"
	"testing"
	"time"
)

func classicU32(b []byte, v uint32) []byte { return binary.LittleEndian.AppendUint32(b, v) }
func classicU16(b []byte, v uint16) []byte { return binary.LittleEndian.AppendUint16(b, v) }

func classicLoc(b []byte, con, loc, seq, pos uint8) []byte {
	return append(b, con, loc, seq, pos)
}

func classicCardEntry(b []byte, code uint32, con, loc, seq, pos uint8) []byte {
	b = classicU32(b, code)
	return classicLoc(b, con, loc, seq, pos)
}

func TestClassicPacketLayouts(t *testing.T) {
	join := EncodeJoinGameClassic(0, 0x12345678, "秘密")
	if len(join) != 48 {
		t.Fatalf("classic join length=%d, want 48", len(join))
	}
	if got := binary.LittleEndian.Uint16(join[:2]); got != 0x1360 {
		t.Fatalf("default classic version=%#x, want 0x1360", got)
	}
	if join[2] != 0 || join[3] != 0 || binary.LittleEndian.Uint32(join[4:8]) != 0x12345678 {
		t.Fatalf("classic join padding or game id mismatch: %x", join[:8])
	}
	if got := DecodeUTF16Fixed(join[8:]); got != "秘密" {
		t.Fatalf("classic UTF-16LE pass=%q", got)
	}
	join = EncodeJoinGameClassic(0x1372, 7, "pass")
	if binary.LittleEndian.Uint16(join[:2]) != 0x1372 {
		t.Fatal("classic version override was not serialized")
	}
	if cli := NewClient(ClientConfig{Protocol: DialectYGOPro, GameID: 0x12345678}, ClientHandlers{}); cli.cfg.GameID != 0x12345678 {
		t.Fatalf("classic client discarded explicit game id: %#x", cli.cfg.GameID)
	}
	if cli := NewClient(ClientConfig{Protocol: DialectYGOPro}, ClientHandlers{}); cli.cfg.GameID != 0 {
		t.Fatalf("classic random-queue default game id=%#x, want 0", cli.cfg.GameID)
	}

	info := DefaultClassicHostInfo()
	info.LFList = 0x12345678
	info.StartLP = 4000
	info.DuelFlag = 0xabcdef01
	info.ForbiddenTypes = 0xdeadbeef
	info.ExtraRules = 0x2345
	encoded := EncodeClassicHostInfo(info)
	if len(encoded) != 32 {
		t.Fatalf("classic HostInfo length=%d, want 32", len(encoded))
	}
	if binary.LittleEndian.Uint32(encoded[0:4]) != info.LFList ||
		binary.LittleEndian.Uint32(encoded[12:16]) != info.StartLP ||
		binary.LittleEndian.Uint32(encoded[20:24]) != info.DuelFlag ||
		binary.LittleEndian.Uint32(encoded[24:28]) != info.ForbiddenTypes ||
		binary.LittleEndian.Uint16(encoded[28:30]) != info.ExtraRules {
		t.Fatalf("classic HostInfo offsets mismatch: %x", encoded)
	}
	decoded, err := DecodeClassicHostInfo(encoded)
	if err != nil || decoded != info {
		t.Fatalf("classic HostInfo round trip=%+v, err=%v; want %+v", decoded, err, info)
	}
	// Standard 20-byte Fluorohydride/srvpro STOC_JOIN_GAME HostInfo must also decode cleanly.
	decoded20, err := DecodeClassicHostInfo(encoded[:20])
	if err != nil || decoded20.LFList != info.LFList || decoded20.StartLP != info.StartLP || decoded20.TimeLimit != info.TimeLimit {
		t.Fatalf("20-byte srvpro HostInfo decode=%+v, err=%v", decoded20, err)
	}
	// Trimmed srvpro STOC_Chat frame: [u16 player][UTF-16LE message].
	chatPayload := append([]byte{0x10, 0x00}, EncodeUTF16Fixed("Welcome to srvpro", 18)...)
	if got := decodeChatNotice(chatPayload); got != "Welcome to srvpro" {
		t.Fatalf("decodeChatNotice trimmed srvpro=%q, want %q", got, "Welcome to srvpro")
	}
	create := EncodeCreateGameClassic(info, "Room", "M#room")
	if len(create) != 112 || !reflect.DeepEqual(create[:32], encoded) || DecodeUTF16Fixed(create[32:72]) != "Room" || DecodeUTF16Fixed(create[72:112]) != "M#room" {
		t.Fatalf("classic create-game payload mismatch: len=%d", len(create))
	}
}

func TestDecodeClassicPromptLayouts(t *testing.T) {
	newIdle := func() []byte {
		b := []byte{0}
		for i := 0; i < 5; i++ {
			b = append(b, 0)
		}
		b = append(b, 1) // activatable count
		b = classicU32(b, 1001)
		b = append(b, 0, byte(LocationMZone), 2)
		b = classicU32(b, 0x1234)
		return append(b, 1, 0, 1)
	}
	newBattle := func() []byte {
		b := []byte{0, 1}
		b = classicU32(b, 1002)
		b = append(b, 0, byte(LocationMZone), 1)
		b = classicU32(b, 0x2345)
		b = append(b, 1)
		b = classicU32(b, 1003)
		b = append(b, 1, byte(LocationMZone), 3, 1)
		return append(b, 1, 0)
	}
	newSelectCard := func() []byte {
		b := []byte{0, 1, 1, 2, 1}
		return classicCardEntry(b, 2001, 1, byte(LocationMZone), 4, uint8(PosFaceDownDefense))
	}
	newTribute := func() []byte {
		b := []byte{0, 0, 1, 1, 1}
		b = classicU32(b, 2002)
		return append(b, 0, byte(LocationMZone), 2, 3)
	}
	newUnselect := func() []byte {
		b := []byte{0, 1, 0, 0, 1, 1}
		b = classicCardEntry(b, 2003, 0, byte(LocationHand), 0, uint8(PosFaceUpAttack))
		b = append(b, 1)
		return classicCardEntry(b, 2004, 1, byte(LocationMZone), 3, uint8(PosFaceUpDefense))
	}
	newChain := func(forced byte) []byte {
		// player, count, spe_count, hint_self, hint_oppo
		b := []byte{0, 1, 5}
		b = classicU32(b, 11)
		b = classicU32(b, 22)
		// entry: operation flag, forced, code, location (con/loc/seq/pos), desc
		b = append(b, 0, forced)
		b = classicU32(b, 3001)
		b = classicLoc(b, 1, byte(LocationSZone), 2, 3)
		b = classicU32(b, 0x3456)
		return b
	}
	newSum := func() []byte {
		b := []byte{0, 0}
		b = classicU32(b, 6)
		b = append(b, 1, 2, 1) // min, max, must count
		b = classicU32(b, 4001)
		b = append(b, 0, byte(LocationMZone), 0)
		b = classicU32(b, 3)
		b = append(b, 1) // selectable count
		b = classicU32(b, 4002)
		b = append(b, 0, byte(LocationHand), 1)
		return classicU32(b, 6)
	}
	newEffectYN := func() []byte {
		b := []byte{1}
		b = classicU32(b, 5001)
		b = classicLoc(b, 1, byte(LocationGrave), 4, 2)
		return classicU32(b, 0x4567)
	}
	newOption := func() []byte {
		b := []byte{1, 2}
		b = classicU32(b, 0x1111)
		return classicU32(b, 0x2222)
	}

	tests := []struct {
		name  string
		typ   uint8
		body  []byte
		check func(*testing.T, Prompt)
	}{
		{"idle", MsgSelectIdleCmd, newIdle(), func(t *testing.T, p Prompt) {
			v := p.(*SelectIdleCmdPrompt)
			if len(v.Activatables) != 1 || v.Activatables[0].Code != 1001 || v.Activatables[0].Desc != 0x1234 || !v.CanBP || v.CanEP || !v.CanShuffle {
				t.Fatalf("unexpected idle prompt: %+v", v)
			}
		}},
		{"battle", MsgSelectBattleCmd, newBattle(), func(t *testing.T, p Prompt) {
			v := p.(*SelectBattleCmdPrompt)
			if len(v.Activatables) != 1 || v.Activatables[0].Desc != 0x2345 || len(v.Attackables) != 1 || !v.Attackables[0].DirectAttackable || !v.CanM2 || v.CanEP {
				t.Fatalf("unexpected battle prompt: %+v", v)
			}
		}},
		{"card", MsgSelectCard, newSelectCard(), func(t *testing.T, p Prompt) {
			v := p.(*SelectCardPrompt)
			if !v.Cancelable || v.Min != 1 || v.Max != 2 || len(v.Cards) != 1 || v.Cards[0].Loc.Sequence != 4 || v.Cards[0].Loc.Position != PosFaceDownDefense {
				t.Fatalf("unexpected select-card prompt: %+v", v)
			}
		}},
		{"tribute", MsgSelectTribute, newTribute(), func(t *testing.T, p Prompt) {
			v := p.(*SelectTributePrompt)
			if v.Cancelable || v.Min != 1 || len(v.Cards) != 1 || v.Cards[0].ReleaseParam != 3 || v.Cards[0].Sequence != 2 {
				t.Fatalf("unexpected tribute prompt: %+v", v)
			}
		}},
		{"unselect", MsgSelectUnselectCard, newUnselect(), func(t *testing.T, p Prompt) {
			v := p.(*SelectUnselectCardPrompt)
			if !v.Finishable || len(v.SelectCards) != 1 || len(v.UnselectCards) != 1 || v.UnselectCards[0].Code != 2004 {
				t.Fatalf("unexpected unselect prompt: %+v", v)
			}
		}},
		{"chain 14-byte entry", MsgSelectChain, newChain(1), func(t *testing.T, p Prompt) {
			v := p.(*SelectChainPrompt)
			if v.SpeCount != 5 || !v.Forced || v.HintSelf != 11 || v.HintOppo != 22 || len(v.Chains) != 1 || v.Chains[0].Code != 3001 || v.Chains[0].Loc.Controller != 1 || v.Chains[0].Loc.Position != 3 || v.Chains[0].Desc != 0x3456 {
				t.Fatalf("unexpected chain prompt: %+v", v)
			}
		}},
		{"chain 15-byte entry", MsgSelectChain, append(append([]byte{}, newChain(0)...), 2), func(t *testing.T, p Prompt) {
			v := p.(*SelectChainPrompt)
			if v.Forced || len(v.Chains) != 1 || v.Chains[0].Code != 3001 || v.Chains[0].ClientMode != 2 || v.Chains[0].Desc != 0x3456 {
				t.Fatalf("unexpected 15-byte chain prompt: %+v", v)
			}
		}},
		{"chain 12-byte header layout", MsgSelectChain, func() []byte {
			// player, spe_count, forced, hint0, hint1, count, then 14B entry
			b := []byte{0, 3, 1}
			b = classicU32(b, 100)
			b = classicU32(b, 200)
			b = append(b, 1, 0, 1)
			b = classicU32(b, 3002)
			b = classicLoc(b, 0, byte(LocationHand), 1, 0)
			return classicU32(b, 0x789a)
		}(), func(t *testing.T, p Prompt) {
			v := p.(*SelectChainPrompt)
			if v.SpeCount != 3 || !v.Forced || v.HintSelf != 100 || v.HintOppo != 200 || len(v.Chains) != 1 || v.Chains[0].Code != 3002 || v.Chains[0].Desc != 0x789a {
				t.Fatalf("unexpected 12-byte-header chain prompt: %+v", v)
			}
		}},
		{"sum", MsgSelectSum, newSum(), func(t *testing.T, p Prompt) {
			v := p.(*SelectSumPrompt)
			if v.SelectMode != 0 || v.TargetSum != 6 || len(v.MustCards) != 1 || len(v.SelectCards) != 1 || v.SelectCards[0].SumParam != 6 {
				t.Fatalf("unexpected sum prompt: %+v", v)
			}
		}},
		{"effect yes no", MsgSelectEffectYN, newEffectYN(), func(t *testing.T, p Prompt) {
			v := p.(*SelectEffectYNPrompt)
			if v.PlayerID != 1 || v.Code != 5001 || v.Loc.Sequence != 4 || v.Loc.Position != 2 || v.Desc != 0x4567 {
				t.Fatalf("unexpected effect yes/no: %+v", v)
			}
		}},
		{"option", MsgSelectOption, newOption(), func(t *testing.T, p Prompt) {
			v := p.(*SelectOptionPrompt)
			if len(v.Options) != 2 || v.Options[1] != 0x2222 {
				t.Fatalf("unexpected option prompt: %+v", v)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prompt, err := DecodePromptWithDialect(RawMsg{Type: tc.typ, Body: tc.body}, DialectYGOPro)
			if err != nil {
				t.Fatalf("DecodePromptWithDialect: %v", err)
			}
			tc.check(t, prompt)
		})
	}
}

func TestDecodeClassicPromptRemainingLayouts(t *testing.T) {
	placeBody := append([]byte{1, 2}, classicU32(nil, 0x0000ff11)...)
	posBody := append([]byte{0}, classicU32(nil, 4001)...)
	posBody = append(posBody, uint8(PosFaceUpAttack|PosFaceUpDefense))
	counterBody := []byte{1, 0x34, 0x12, 0x02, 0x00, 0x01}
	counterBody = classicU32(counterBody, 5001)
	counterBody = append(counterBody, 1, byte(LocationMZone), 3, 0x03, 0x00)
	sortBody := []byte{0, 1}
	sortBody = classicU32(sortBody, 6001)
	sortBody = append(sortBody, 1, byte(LocationSZone), 4)
	raceBody := append([]byte{1, 1}, classicU32(nil, 0x00001234)...)
	cardBody := append([]byte{0, 2}, classicU32(nil, 0x10)...)
	cardBody = append(cardBody, classicU32(nil, 0x20)...)
	numBody := append([]byte{1, 2}, classicU32(nil, 3)...)
	numBody = append(numBody, classicU32(nil, 5)...)
	yesNoBody := append([]byte{0}, classicU32(nil, 0x777)...)

	tests := []struct {
		name  string
		typ   uint8
		body  []byte
		check func(*testing.T, Prompt)
	}{
		{"select place", MsgSelectPlace, placeBody, func(t *testing.T, p Prompt) {
			v := p.(*SelectPlacePrompt)
			if v.Type != MsgSelectPlace || v.PlayerID != 1 || v.Count != 2 || v.Flag != 0x0000ff11 {
				t.Fatalf("unexpected place prompt: %+v", v)
			}
		}},
		{"select disfield", MsgSelectDisfield, placeBody, func(t *testing.T, p Prompt) {
			v := p.(*SelectPlacePrompt)
			if v.Type != MsgSelectDisfield {
				t.Fatalf("unexpected disfield prompt: %+v", v)
			}
		}},
		{"select position", MsgSelectPosition, posBody, func(t *testing.T, p Prompt) {
			v := p.(*SelectPositionPrompt)
			if v.PlayerID != 0 || v.Code != 4001 || v.Positions != uint8(PosFaceUpAttack|PosFaceUpDefense) {
				t.Fatalf("unexpected position prompt: %+v", v)
			}
		}},
		{"select counter", MsgSelectCounter, counterBody, func(t *testing.T, p Prompt) {
			v := p.(*SelectCounterPrompt)
			if v.PlayerID != 1 || v.CounterType != 0x1234 || v.Count != 2 || len(v.Cards) != 1 || v.Cards[0].Code != 5001 || v.Cards[0].CounterCount != 3 {
				t.Fatalf("unexpected counter prompt: %+v", v)
			}
		}},
		{"sort card", MsgSortCard, sortBody, func(t *testing.T, p Prompt) {
			v := p.(*SortCardPrompt)
			if v.Type != MsgSortCard || v.PlayerID != 0 || len(v.Cards) != 1 || v.Cards[0].Code != 6001 || v.Cards[0].Location != uint32(LocationSZone) || v.Cards[0].Sequence != 4 {
				t.Fatalf("unexpected sort prompt: %+v", v)
			}
		}},
		{"sort chain", MsgSortChain, sortBody, func(t *testing.T, p Prompt) {
			v := p.(*SortCardPrompt)
			if v.Type != MsgSortChain {
				t.Fatalf("unexpected sort-chain prompt: %+v", v)
			}
		}},
		{"announce race", MsgAnnounceRace, raceBody, func(t *testing.T, p Prompt) {
			v := p.(*AnnounceRacePrompt)
			if v.PlayerID != 1 || v.Count != 1 || v.Available != 0x1234 {
				t.Fatalf("unexpected race prompt: %+v", v)
			}
		}},
		{"announce attrib", MsgAnnounceAttrib, raceBody, func(t *testing.T, p Prompt) {
			v := p.(*AnnounceAttribPrompt)
			if v.PlayerID != 1 || v.Count != 1 || v.Available != 0x1234 {
				t.Fatalf("unexpected attrib prompt: %+v", v)
			}
		}},
		{"announce card", MsgAnnounceCard, cardBody, func(t *testing.T, p Prompt) {
			v := p.(*AnnounceCardPrompt)
			if v.PlayerID != 0 || len(v.Opcodes) != 2 || v.Opcodes[0] != 0x10 || v.Opcodes[1] != 0x20 {
				t.Fatalf("unexpected announce-card prompt: %+v", v)
			}
		}},
		{"announce card classic 32-bit RPN opcodes", MsgAnnounceCard, func() []byte {
			b := []byte{0, 2}
			b = classicU32(b, 14558127)
			b = classicU32(b, 0x40000100) // classic OPCODE_ISCODE
			return b
		}(), func(t *testing.T, p Prompt) {
			v := p.(*AnnounceCardPrompt)
			if len(v.Opcodes) != 2 || v.Opcodes[0] != 14558127 || v.Opcodes[1] != OpcodeIsCode {
				t.Fatalf("classic 32-bit opcodes not promoted: %+v", v.Opcodes)
			}
			if !IsDeclarable(DeclarableCard{Code: 14558127}, v.Opcodes) {
				t.Fatal("IsDeclarable failed on translated classic OPCODE_ISCODE")
			}
		}},
		{"announce number", MsgAnnounceNumber, numBody, func(t *testing.T, p Prompt) {
			v := p.(*AnnounceNumberPrompt)
			if v.PlayerID != 1 || len(v.Options) != 2 || v.Options[0] != 3 || v.Options[1] != 5 {
				t.Fatalf("unexpected announce-number prompt: %+v", v)
			}
		}},
		{"rock paper scissors", MsgRockPaperScissors, []byte{1}, func(t *testing.T, p Prompt) {
			v := p.(*RockPaperScissorsPrompt)
			if v.PlayerID != 1 {
				t.Fatalf("unexpected RPS prompt: %+v", v)
			}
		}},
		{"select yes no", MsgSelectYesNo, yesNoBody, func(t *testing.T, p Prompt) {
			v := p.(*SelectYesNoPrompt)
			if v.PlayerID != 0 || v.Desc != 0x777 {
				t.Fatalf("unexpected yes/no prompt: %+v", v)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prompt, err := DecodePromptWithDialect(RawMsg{Type: tc.typ, Body: tc.body}, DialectYGOPro)
			if err != nil {
				t.Fatalf("DecodePromptWithDialect: %v", err)
			}
			tc.check(t, prompt)
		})
	}
}

func TestParseLocationQueryClassic(t *testing.T) {
	if cards, err := ParseLocationQueryClassic(nil); err != nil || len(cards) != 0 {
		t.Fatalf("empty classic query = %v, %v; want no cards", cards, err)
	}
	// Card 1: code, packed position, type, u32 owner, counters.
	card1 := classicU32(nil, QueryCode|QueryPosition|QueryType|QueryOwner|QueryCounters)
	card1 = classicU32(card1, 8888)
	card1 = classicU32(card1, uint32(1)|uint32(LocationMZone)<<8|3<<16|uint32(PosFaceUpDefense)<<24)
	card1 = classicU32(card1, TypeMonster|TypeEffect)
	card1 = classicU32(card1, 1)          // one counter
	card1 = classicU32(card1, 0x00020001) // packed counter type/count
	card1 = classicU32(card1, 1)          // QUERY_OWNER is int32 in classic
	block1 := classicU32(nil, uint32(4+len(card1)))
	block1 = append(block1, card1...)
	// Empty zone uses LEN_EMPTY = 4 (length only); unchanged card uses LEN_HEADER = 8 (flags = 0).
	empty := classicU32(nil, 4)
	unchanged := append(classicU32(nil, 8), classicU32(nil, 0)...)
	// Card 4: code with 4-byte u32 public flag (classic int32_t layout).
	card3 := classicU32(nil, QueryCode|QueryIsPublic)
	card3 = classicU32(card3, 9999)
	card3 = classicU32(card3, 1)
	block3 := classicU32(nil, uint32(4+len(card3)))
	block3 = append(block3, card3...)

	raw := append(append(append(append([]byte{}, block1...), empty...), unchanged...), block3...)
	cards, err := ParseLocationQueryClassic(raw)
	if err != nil || len(cards) != 4 {
		t.Fatalf("ParseLocationQueryClassic = %d cards, err %v", len(cards), err)
	}
	if cards[0].Code != 8888 || cards[0].Position != PosFaceUpDefense || cards[0].Owner != 1 || len(cards[0].Counters) != 1 || cards[0].Counters[0] != 0x00020001 {
		t.Fatalf("classic card 1 mismatch: %+v", cards[0])
	}
	if !cards[1].Empty {
		t.Fatalf("classic card 2 should be empty: %+v", cards[1])
	}
	if cards[2].Empty || cards[2].Flags != 0 {
		t.Fatalf("classic card 3 (LEN_HEADER flags=0) should be present with zero flags: %+v", cards[2])
	}
	if cards[3].Code != 9999 || cards[3].IsPublic != 1 {
		t.Fatalf("classic card 4 mismatch: %+v", cards[3])
	}
}

func TestClassicHandRefreshWithQueryIsPublic(t *testing.T) {
	// Classic RefreshHand block with QueryCode | QueryPosition | QueryIsPublic (all u32 fields).
	makeHandBlock := func(code uint32, seq uint8, isPublic uint32) []byte {
		body := classicU32(nil, QueryCode|QueryPosition|QueryIsPublic)
		body = classicU32(body, code)
		packedPos := uint32(1) | (uint32(LocationHand) << 8) | (uint32(seq) << 16) | (uint32(PosFaceUpAttack) << 24)
		body = classicU32(body, packedPos)
		body = classicU32(body, isPublic)
		block := classicU32(nil, uint32(4+len(body)))
		return append(block, body...)
	}
	payload := append(makeHandBlock(14558127, 0, 1), makeHandBlock(0, 1, 0)...)
	cards, err := ParseLocationQueryClassic(payload)
	if err != nil {
		t.Fatalf("ParseLocationQueryClassic hand refresh with QueryIsPublic failed: %v", err)
	}
	if len(cards) != 2 {
		t.Fatalf("expected 2 hand cards, got %d", len(cards))
	}
	if cards[0].Code != 14558127 || cards[0].Position != PosFaceUpAttack || cards[0].IsPublic != 1 {
		t.Fatalf("revealed hand card mismatch: %+v", cards[0])
	}
	if cards[1].Code != 0 || cards[1].IsPublic != 0 {
		t.Fatalf("hidden hand card mismatch: %+v", cards[1])
	}
}

func TestTranslateClassicResponses(t *testing.T) {
	cardPrompt := &SelectCardPrompt{}
	classic := TranslateResponseForDialect(cardPrompt, EncodeCardListResponse([]uint32{2, 1}), DialectYGOPro)
	if !reflect.DeepEqual(classic, []byte{2, 2, 1}) {
		t.Fatalf("classic card response=%v", classic)
	}
	for name, prompt := range map[string]Prompt{"tribute": &SelectTributePrompt{}, "sum": &SelectSumPrompt{}} {
		got := TranslateResponseForDialect(prompt, EncodeCardListResponse([]uint32{3}), DialectYGOPro)
		if !reflect.DeepEqual(got, []byte{1, 3}) {
			t.Errorf("%s classic response=%v", name, got)
		}
	}
	// SelectSum with 1 mandatory MustCard prepends placeholder index 0 and increments total count.
	sumWithMust := &SelectSumPrompt{MustCards: []SumCardItem{{Code: 4001, SumParam: 3}}}
	if got := TranslateResponseForDialect(sumWithMust, EncodeCardListResponse([]uint32{2}), DialectYGOPro); !reflect.DeepEqual(got, []byte{2, 0, 2}) {
		t.Fatalf("classic sum-with-must response=%v, want [2 0 2]", got)
	}
	if got := TranslateResponseForDialect(cardPrompt, EncodeI32Response(-1), DialectYGOPro); !reflect.DeepEqual(got, []byte{0xff, 0xff, 0xff, 0xff}) {
		t.Fatalf("classic cancel response=%x", got)
	}
	if got := TranslateResponseForDialect(&SelectUnselectCardPrompt{}, EncodeUnselectCardResponse(7), DialectYGOPro); !reflect.DeepEqual(got, []byte{1, 7}) {
		t.Fatalf("classic unselect response=%v", got)
	}
	if got := TranslateResponseForDialect(&SelectUnselectCardPrompt{}, EncodeI32Response(-1), DialectYGOPro); len(got) != 4 || int32(binary.LittleEndian.Uint32(got)) != -1 {
		t.Fatalf("classic unselect finish=%x", got)
	}
	sortResp := []byte{2, 0, 1}
	if got := TranslateResponseForDialect(&SortCardPrompt{}, sortResp, DialectYGOPro); !reflect.DeepEqual(got, sortResp) {
		t.Fatalf("classic sort response should be unchanged, got %v", got)
	}
	if got := TranslateResponseForDialect(&AnnounceRacePrompt{}, appendU64(nil, 0x0000002000000001), DialectYGOPro); !reflect.DeepEqual(got, []byte{1, 0, 0, 0}) {
		t.Fatalf("classic announce race response=%x", got)
	}
	place := []byte{0, byte(LocationSZone), 2}
	if got := TranslateResponseForDialect(&SelectPlacePrompt{}, place, DialectYGOPro); !reflect.DeepEqual(got, place) {
		t.Fatalf("classic place response=%v", got)
	}
	unchanged := EncodeI32Response(9)
	if got := TranslateResponseForDialect(&SelectYesNoPrompt{}, unchanged, DialectYGOPro); !reflect.DeepEqual(got, unchanged) {
		t.Fatalf("classic scalar response=%v", got)
	}
	if got := TranslateResponseForDialect(cardPrompt, unchanged, DialectEDOPro); len(got) != len(unchanged) || &got[0] != &unchanged[0] {
		t.Fatal("EDOPro dialect should return the original response bytes")
	}
}

func TestClassicTCPVersionLobbyPromptAndSiding(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()
	serverErr := make(chan error, 1)
	const negotiated uint16 = 0x1371
	mainDeck := make([]uint32, 40)
	for i := range mainDeck {
		mainDeck[i] = uint32(10000 + i)
	}
	go func() {
		fail := func(err error) { serverErr <- err }
		conn1, err := listener.Accept()
		if err != nil {
			fail(err)
			return
		}
		_, _, err = ReadFrame(conn1)
		if err != nil {
			conn1.Close()
			fail(err)
			return
		}
		kind, join, err := ReadFrame(conn1)
		if err != nil || kind != CTOSJoinGame || len(join) != 48 || binary.LittleEndian.Uint16(join[:2]) != 0x1360 {
			conn1.Close()
			fail(fmt.Errorf("first classic join mismatch: proto=%d len=%d err=%v", kind, len(join), err))
			return
		}
		verErr := make([]byte, 8)
		verErr[0] = ErrTypeVer
		binary.LittleEndian.PutUint32(verErr[4:], uint32(negotiated))
		_ = WriteFrame(conn1, STOCErrorMsg, verErr)
		conn1.Close()

		conn, err := listener.Accept()
		if err != nil {
			fail(err)
			return
		}
		defer conn.Close()
		if p, _, e := ReadFrame(conn); e != nil || p != CTOSPlayerInfo {
			fail(fmt.Errorf("retry player info proto=%d err=%v", p, e))
			return
		}
		p, join, err := ReadFrame(conn)
		if err != nil || p != CTOSJoinGame || len(join) != 48 || binary.LittleEndian.Uint16(join[:2]) != negotiated || DecodeUTF16Fixed(join[8:]) != "M#room" {
			fail(fmt.Errorf("negotiated classic join mismatch proto=%d len=%d err=%v", p, len(join), err))
			return
		}
		_ = WriteFrame(conn, STOCJoinGame, EncodeClassicHostInfo(DefaultClassicHostInfo())[:20])
		_ = WriteFrame(conn, STOCChat, append([]byte{0x10, 0x00}, EncodeUTF16Fixed("Room ready", 12)...))
		_ = WriteFrame(conn, STOCWatchChange, []byte{0x02, 0x00})
		// Place bot as observer first -> expect CTOS_HS_TO_DUELIST, then grant host seat 0x10.
		_ = WriteFrame(conn, STOCTypeChange, []byte{7})
		p, _, err = ReadFrame(conn)
		if err != nil || p != CTOSHSToDuelist {
			fail(fmt.Errorf("classic observer to duelist proto=%d err=%v", p, err))
			return
		}
		_ = WriteFrame(conn, STOCTypeChange, []byte{0x10}) // host, player seat zero
		p, deck, err := ReadFrame(conn)
		if err != nil || p != CTOSUpdateDeck || len(deck) != 8+len(mainDeck)*4 {
			fail(fmt.Errorf("classic deck upload proto=%d len=%d err=%v", p, len(deck), err))
			return
		}
		p, _, err = ReadFrame(conn)
		if err != nil || p != CTOSHSReady {
			fail(fmt.Errorf("classic ready proto=%d err=%v", p, err))
			return
		}
		_ = WriteFrame(conn, STOCPlayerChange, []byte{PlayerChangeReady})
		_ = WriteFrame(conn, STOCPlayerChange, []byte{0x10 | PlayerChangeReady})
		p, _, err = ReadFrame(conn)
		if err != nil || p != CTOSHSStart {
			fail(fmt.Errorf("classic host start proto=%d err=%v", p, err))
			return
		}
		_ = WriteFrame(conn, STOCDuelStart, nil)
		_ = WriteFrame(conn, STOCTimeLimit, []byte{0, 0, 0xf0, 0x00})
		p, _, err = ReadFrame(conn)
		if err != nil || p != CTOSTimeConfirm {
			fail(fmt.Errorf("classic time confirm proto=%d err=%v", p, err))
			return
		}
		// A classic idle command has five u8 list counts, an empty activation list, then flags.
		idle := []byte{MsgSelectIdleCmd, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0}
		_ = WriteFrame(conn, STOCGameMsg, idle)
		p, response, err := ReadFrame(conn)
		if err != nil || p != CTOSResponse || !reflect.DeepEqual(response, EncodeCmdResponse(7, 0)) {
			fail(fmt.Errorf("classic prompt response proto=%d bytes=%x err=%v", p, response, err))
			return
		}
		_ = WriteFrame(conn, STOCChangeSide, nil)
		p, sideDeck, err := ReadFrame(conn)
		if err != nil || p != CTOSUpdateDeck || len(sideDeck) != len(deck) {
			fail(fmt.Errorf("classic side deck update proto=%d len=%d err=%v", p, len(sideDeck), err))
			return
		}
		_ = WriteFrame(conn, STOCReplay, []byte{0x59, 0x52, 0x50})
		_ = WriteFrame(conn, STOCDuelEnd, nil)
		serverErr <- nil
	}()

	addr := listener.Addr().(*net.TCPAddr)
	var promptSeen, sideSeen bool
	cli := NewClient(ClientConfig{
		Protocol:    DialectYGOPro,
		Host:        "127.0.0.1",
		Port:        addr.Port,
		Name:        "ClassicBot",
		Pass:        "M#room",
		MainDeck:    mainDeck,
		AutoRematch: true,
	}, ClientHandlers{
		OnPrompt: func(_ context.Context, p Prompt) ([]byte, error) {
			if _, ok := p.(*SelectIdleCmdPrompt); !ok {
				return nil, fmt.Errorf("prompt type=%T, want classic idle", p)
			}
			promptSeen = true
			return EncodeCmdResponse(7, 0), nil
		},
		OnChangeSide: func(_ bool, _ []uint32, main, extra, side []uint32) ([]uint32, []uint32, []uint32) {
			sideSeen = true
			return main, extra, side
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cli.Run(ctx); err != nil {
		t.Fatalf("classic Client.Run: %v", err)
	}
	if err := <-serverErr; err != nil {
		t.Fatalf("classic mock server: %v", err)
	}
	if !promptSeen || !sideSeen {
		t.Fatalf("classic handlers not called: prompt=%v side=%v", promptSeen, sideSeen)
	}
}

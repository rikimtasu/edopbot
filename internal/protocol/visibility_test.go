package protocol

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestClassicViewerMessagesPreserveReplayAndPublicCards(t *testing.T) {
	for _, tc := range []struct {
		kind uint8
		body []byte
		at   int
	}{
		{MsgDraw, []byte{1, 2, 9, 8, 7, 6, 5, 4, 3, 0x80}, 2},
		{MsgShuffleHand, []byte{1, 1, 9, 8, 7, 6}, 2},
		{MsgMove, []byte{9, 8, 7, 6, 1, 1, 0, 0, 1, byte(LocationHand), 0, 0, 0, 0, 0, 0}, 0},
		{MsgSpSummoning, []byte{9, 8, 7, 6, 1, byte(LocationMZone), 0, byte(PosFaceDownDefense)}, 0},
		{MsgSwap, []byte{1, 2, 3, 4, 0, 4, 0, 1, 9, 8, 7, 6, 1, byte(LocationMZone), 1, byte(PosFaceDownDefense)}, 8},
	} {
		original := bytes.Clone(tc.body)
		frame := RawMsg{Type: tc.kind, Body: tc.body}
		other, ok := ViewerMessageWithDialect(frame, 0, DialectYGOPro)
		want := bytes.Clone(original)
		clear(want[tc.at : tc.at+4])
		if !ok || !bytes.Equal(other.Body, want) {
			t.Fatalf("message %d: expected only private code masked, got %v", tc.kind, other.Body)
		}
		owner, ok := ViewerMessageWithDialect(frame, 1, DialectYGOPro)
		if !ok || !bytes.Equal(frame.Body, original) || !bytes.Equal(owner.Body, original) {
			t.Fatalf("message %d: modified owner or replay", tc.kind)
		}
	}
}

func TestViewerMessagesHidePrivateDeckInspections(t *testing.T) {
	for _, tc := range []struct {
		dialect ProtocolDialect
		header  []byte
		width   int
	}{
		{DialectEDOPro, []byte{1, 1, 0, 0, 0}, 10},
		{DialectYGOPro, []byte{1, 1}, 7},
		{DialectYGOPro, []byte{1, 0, 1}, 7},
	} {
		card := make([]byte, tc.width)
		binary.LittleEndian.PutUint32(card, 1234)
		card[4], card[5] = 1, uint8(LocationDeck)
		msg := RawMsg{Type: MsgConfirmCards, Body: append(tc.header, card...)}
		if _, ok := ViewerMessageWithDialect(msg, 0, tc.dialect); ok {
			t.Fatalf("private deck inspection leaked: %v", tc)
		}
		if _, ok := ViewerMessageWithDialect(msg, 1, tc.dialect); !ok {
			t.Fatalf("viewer did not receive deck inspection: %v", tc)
		}
	}
}

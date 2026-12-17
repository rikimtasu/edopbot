package replay

import (
	"os"
	"path/filepath"
	"testing"

	"edopbot/internal/protocol"
)

func TestWriteYRPXRoundTrip(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "selfplay.yrpX")
	pkts := []Packet{
		{Message: protocol.MsgNewTurn, Body: []byte{0}},
		{Message: protocol.MsgChaining, Body: makeChainingBody(45536531, 0)},
		{Message: protocol.MsgChainEnd, Body: nil},
		{Message: protocol.MsgWin, Body: []byte{0, 1}},
	}
	if err := WriteYRPX(path, pkts, [4]uint64{1, 2, 3, 4}, 1700000000); err != nil {
		t.Fatalf("WriteYRPX: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	got, hdr, err := ReadYRPXPackets(raw)
	if err != nil {
		t.Fatalf("ReadYRPXPackets: %v", err)
	}
	if hdr.ID != ReplayIDYRPX || len(got) != len(pkts) {
		t.Fatalf("unexpected round-trip header/packets: id=0x%x len=%d", hdr.ID, len(got))
	}
	tr := ExtractDuelTrace(got)
	if tr.winner != 0 || len(tr.chokeEvents) != 1 || tr.chokeEvents[0].code != 45536531 {
		t.Fatalf("unexpected round-trip trace: %+v", tr)
	}
}

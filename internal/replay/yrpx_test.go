package replay

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
	"edopbot/internal/state"
)

func buildTestYRPX(packets []Packet) []byte {
	var body bytes.Buffer
	// EDOPro ParseNames() + ParseParams() preamble
	_ = binary.Write(&body, binary.LittleEndian, uint32(1))
	n0 := encodeUTF16Name40("Player0")
	body.Write(n0[:])
	_ = binary.Write(&body, binary.LittleEndian, uint32(1))
	n1 := encodeUTF16Name40("Player1")
	body.Write(n1[:])
	_ = binary.Write(&body, binary.LittleEndian, uint64(protocol.DuelModeMR5))
	for _, p := range packets {
		body.WriteByte(p.Message)
		_ = binary.Write(&body, binary.LittleEndian, uint32(len(p.Body)))
		body.Write(p.Body)
	}
	// 72-byte uncompressed EDOPro ExtendedReplayHeader
	const flags = ReplayFlagLua64 | ReplayFlagNewReplay | ReplayFlag64BitDuelFlag | ReplayFlagExtendedHeader
	hdr := make([]byte, extendedHeaderSize)
	binary.LittleEndian.PutUint32(hdr[0:4], ReplayIDYRPX)
	binary.LittleEndian.PutUint32(hdr[4:8], 0x1360)
	binary.LittleEndian.PutUint32(hdr[8:12], flags) // uncompressed EDOPro .yrpX
	binary.LittleEndian.PutUint32(hdr[16:20], uint32(body.Len()))
	binary.LittleEndian.PutUint64(hdr[32:40], 1)
	return append(hdr, body.Bytes()...)
}

func makeChainingBody(code uint32, controller uint8) []byte {
	b := make([]byte, 20)
	binary.LittleEndian.PutUint32(b[0:4], code)
	b[4] = controller
	b[14] = controller
	return b
}

func makeSummonBody(code uint32, controller uint8) []byte {
	b := make([]byte, 14)
	binary.LittleEndian.PutUint32(b[0:4], code)
	b[4] = controller
	return b
}

func TestMineDirectoryYRPXAndScorerIntegration(t *testing.T) {
	tmp := t.TempDir()

	const (
		chokeCard uint32 = 45536531 // High-impact starter/choke point
		baitCard  uint32 = 72921536 // Low-impact bait
		ashCard   uint32 = 14558127 // Hand trap
	)

	// 4 duels where chokeCard resolves on Turn 1 and P0 wins.
	for i := 0; i < 4; i++ {
		raw := buildTestYRPX([]Packet{
			{Message: protocol.MsgNewTurn, Body: []byte{0}},
			{Message: protocol.MsgSummoning, Body: makeSummonBody(chokeCard, 0)},
			{Message: protocol.MsgChaining, Body: makeChainingBody(chokeCard, 0)},
			{Message: protocol.MsgChainEnd, Body: nil},
			{Message: protocol.MsgWin, Body: []byte{0, 1}},
		})
		if err := os.WriteFile(filepath.Join(tmp, "win_"+string(rune('a'+i))+".yrpX"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 4 duels where chokeCard is negated on Turn 1 and P1 (the disruptor) wins.
	for i := 0; i < 4; i++ {
		raw := buildTestYRPX([]Packet{
			{Message: protocol.MsgNewTurn, Body: []byte{0}},
			{Message: protocol.MsgChaining, Body: makeChainingBody(chokeCard, 0)},
			{Message: protocol.MsgChainNegated, Body: []byte{1}},
			{Message: protocol.MsgChainEnd, Body: nil},
			{Message: protocol.MsgWin, Body: []byte{1, 1}},
		})
		if err := os.WriteFile(filepath.Join(tmp, "neg_"+string(rune('a'+i))+".yrpX"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 1 classic input-only .yrp file (should be skipped cleanly without failing).
	yrp1 := make([]byte, 40)
	binary.LittleEndian.PutUint32(yrp1[0:4], ReplayIDYRP1)
	if err := os.WriteFile(filepath.Join(tmp, "legacy.yrp"), yrp1, 0o644); err != nil {
		t.Fatal(err)
	}

	priors, sum, err := MineDirectory(tmp, nil, 3)
	if err != nil {
		t.Fatalf("MineDirectory: %v", err)
	}
	if sum.FilesScanned != 9 || sum.YRPXMined != 8 || sum.SkippedInputOnly != 1 {
		t.Fatalf("unexpected MineSummary: %+v", sum)
	}

	cp, ok := priors.ChokePoints[chokeCard]
	if !ok {
		t.Fatalf("expected chokeCard %d in ChokePoints", chokeCard)
	}
	if cp.ResolvedWins != 4 || cp.ResolvedTot != 4 || cp.NegatedWins != 4 || cp.NegatedTotal != 4 {
		t.Fatalf("unexpected choke counts: %+v", cp)
	}
	if cp.ThreatBoost <= 0.5 {
		t.Fatalf("expected strong positive ThreatBoost for chokeCard, got %.3f", cp.ThreatBoost)
	}

	// Save and reload via search.LoadReplayPriors
	outPath := filepath.Join(tmp, "replay_priors.json")
	if err := SaveReplayPriors(outPath, priors); err != nil {
		t.Fatalf("SaveReplayPriors: %v", err)
	}
	reloaded, err := search.LoadReplayPriors(outPath)
	if err != nil {
		t.Fatalf("LoadReplayPriors: %v", err)
	}

	// Verify ScorePromptAction uses ReplayPriors to boost hand-trap response on mined choke point.
	lookupNoPriors := &search.CardLookup{
		Cards: map[uint32]*carddb.CardRecord{
			chokeCard: {ID: chokeCard, Type: protocol.TypeMonster | protocol.TypeEffect, Name: "Choke Starter"},
			baitCard:  {ID: baitCard, Type: protocol.TypeSpell, Name: "Bait Spell"},
			ashCard:   {ID: ashCard, Type: protocol.TypeMonster | protocol.TypeEffect, Name: "Ash Blossom", RoleMask: carddb.RoleHandTrap},
		},
	}
	lookupWithPriors := &search.CardLookup{
		Cards:        lookupNoPriors.Cards,
		ReplayPriors: reloaded,
	}

	st := state.NewBoardState()
	st.SelfPlayer = 1
	st.Turn = 1
	st.CurrentChain = []state.ChainLink{{Code: chokeCard, Controller: 0}}

	chainPrompt := &protocol.SelectChainPrompt{
		PlayerID: 1,
		Chains: []protocol.ChainItem{
			{Code: ashCard, Loc: protocol.LocInfo{Controller: 1, Location: uint8(protocol.LocationHand)}},
		},
	}
	resp := make([]byte, 4)
	binary.LittleEndian.PutUint32(resp, 0)

	baseScore := search.ScorePromptAction(chainPrompt, resp, st, lookupNoPriors)
	boostedScore := search.ScorePromptAction(chainPrompt, resp, st, lookupWithPriors)
	if boostedScore <= baseScore {
		t.Fatalf("expected ReplayPriors to boost hand-trap score on mined chokeCard: base=%.2f boosted=%.2f", baseScore, boostedScore)
	}
}


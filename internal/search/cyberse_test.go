package search

import (
	"bytes"
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestCyberseUsesOnlyLiveOffers(t *testing.T) {
	for _, me := range []uint8{0, 1} {
		st := testMainPhase(me)
		live := &LiveContext{SelfMainDeck: []uint32{mathCircular}, SelfExtraDeck: []uint32{finalSigma}}
		pr := &protocol.SelectIdleCmdPrompt{PlayerID: me, CanEP: true,
			SpSummonable: []protocol.IdleCard{{Code: linguriboh, Controller: me, Location: uint8(protocol.LocationExtra)}},
			Activatables: []protocol.ActivatableCard{{Code: aiConnect, Controller: me, Location: uint8(protocol.LocationHand)}, {Code: mathSigma, Controller: me, Location: uint8(protocol.LocationGrave)}},
		}
		activate := protocol.EncodeCmdResponse(5, 1)
		legal := [][]byte{protocol.EncodeCmdResponse(1, 0), activate, protocol.EncodeCmdResponse(7, 0)}
		if got := cybersePlay(pr, st, legal, live, nil); !bytes.Equal(got, activate) {
			t.Fatal("used Extra Monster Zone before Sigma")
		}
		if got := cybersePlay(pr, st, legal[:1], live, nil); got != nil {
			t.Fatal("bypassed a filtered offer")
		}
		st.LingeringDrawActive[1-me] = 1
		if got := cybersePlay(pr, st, legal, live, nil); got != nil {
			t.Fatal("forced an extension under a draw penalty")
		}
		st.LingeringDrawActive[1-me] = 0
		st.ActivatedThisTurn[mathSigma] = 1
		if got := cybersePlay(pr, st, legal, live, nil); got != nil {
			t.Fatal("preferred a spent effect")
		}
		delete(st.ActivatedThisTurn, mathSigma)
		if got := cybersePlay(pr, st, legal, &LiveContext{}, nil); got != nil {
			t.Fatal("applied deck-specific sequencing to an unrelated list")
		}
	}
}

func TestCyberseSetupTargets(t *testing.T) {
	st := testMainPhase(0)
	lookup := &CardLookup{Cards: map[uint32]*carddb.CardRecord{14146794: {Attribute: 0x20}, parallelExceed: {Attribute: 8}}}
	check := func(source, code, zone uint32, hint uint64, want bool) {
		t.Helper()
		st.PendingEffect = source
		item := protocol.SelectCardItem{Code: code, Loc: protocol.LocInfo{Location: uint8(zone)}}
		if v, ok := cyberseTarget(item, hint, st, 0, lookup); ok != want || ok && v <= 0 {
			t.Fatalf("source %d target %d: %v,%.1f", source, code, ok, v)
		}
		item.Loc.Controller = 1
		if _, ok := cyberseTarget(item, hint, st, 0, lookup); ok {
			t.Fatal("used a private opposing card")
		}
	}
	check(mathCircular, mathSigma, protocol.LocationDeck, protocol.HintMsgToGrave, true)
	check(mathCircular, mathSigma, protocol.LocationDeck, protocol.HintMsgAToHand, false)
	st.Players[0].MZone[6] = &state.CardInstance{Code: linguriboh, Position: protocol.PosFaceUpAttack}
	check(mathCircular, mathSigma, protocol.LocationDeck, protocol.HintMsgToGrave, false)
	check(terahertz, desavewurm, protocol.LocationExtra, protocol.HintMsgToGrave, true)
	check(aiConnect, 14146794, protocol.LocationHand, protocol.HintMsgConfirm, true)
	check(aiConnect, parallelExceed, protocol.LocationHand, protocol.HintMsgConfirm, false)
	check(whiteRabbit, tb11, protocol.LocationDeck, protocol.HintMsgSet, true)
	st.ActivatedThisTurn[tb11] = 1
	check(whiteRabbit, tb11, protocol.LocationDeck, protocol.HintMsgSet, false)
}

func TestCyberseKeepsLethalAndIgnoresHiddenCards(t *testing.T) {
	st := testMainPhase(1)
	st.Turn = 2
	st.Players[1].MZone[0] = &state.CardInstance{Code: transcode, Position: protocol.PosFaceUpAttack, Attack: 2300}
	st.Players[0].LP = 2300
	pr := &protocol.SelectIdleCmdPrompt{PlayerID: 1, CanBP: true, CanEP: true,
		Activatables: []protocol.ActivatableCard{{Code: mathCircular, Controller: 1, Location: uint8(protocol.LocationHand)}},
	}
	live := &LiveContext{SelfMainDeck: []uint32{mathCircular}, SelfExtraDeck: []uint32{finalSigma}}
	legal := [][]byte{protocol.EncodeCmdResponse(5, 0), protocol.EncodeCmdResponse(6, 0)}
	lookup := &CardLookup{}
	if got := cybersePlay(pr, st, legal, live, lookup); got != nil {
		t.Fatal("extended through an available winning attack")
	}
	st.Players[0].LP = 8000
	for _, code := range []uint32{0, mathCircular, whiteRabbit} {
		st.Players[0].Hand = []state.CardInstance{{Code: code}}
		st.Players[0].SZone[0] = &state.CardInstance{Code: code, Position: protocol.PosFaceDownDefense}
		if got := cybersePlay(pr, st, legal, live, lookup); !bytes.Equal(got, legal[0]) {
			t.Fatalf("Circular changed with a concealed card: %v", got)
		}
	}
}

func TestCybersePreservesBoard(t *testing.T) {
	st := testMainPhase(0)
	st.Players[0].MZone[5] = &state.CardInstance{Code: transcode, Position: protocol.PosFaceUpAttack}
	st.Players[0].MZone[1] = &state.CardInstance{Code: wicckid, Position: protocol.PosFaceUpAttack}
	st.ActivatedThisTurn[transcode] = 1
	for _, id := range []uint32{transcode, crystalHeart, codeInverted} {
		if !wasteCyberseLink(st, 0, protocol.IdleCard{Code: id, Location: uint8(protocol.LocationExtra)}) {
			t.Fatalf("spent a revived board on %d", id)
		}
	}
	if wasteCyberseLink(st, 0, protocol.IdleCard{Code: terahertz, Location: uint8(protocol.LocationExtra)}) {
		t.Fatal("blocked a finisher")
	}
	if !isMaliss(&carddb.CardRecord{Setcodes: [4]uint16{0x1bf}}) || isMaliss(&carddb.CardRecord{Setcodes: [4]uint16{0x1b9}}) {
		t.Fatal("incorrect Maliss set code")
	}
	ch := protocol.ChainItem{Code: heartsCrypter, Loc: protocol.LocInfo{Location: uint8(protocol.LocationMZone)}}
	if v, ok := responseTiming(st, 0, ch, nil); !ok || v >= 0 {
		t.Fatal("banished our own board without an opposing card")
	}
	ch.Loc.Location = uint8(protocol.LocationRemoved)
	if _, ok := responseTiming(st, 0, ch, nil); ok {
		t.Fatal("blocked Crypter's return")
	}
}

func TestAchichiKeepsOwnAttacker(t *testing.T) {
	st := testMainPhase(0)
	st.Turn = 3
	st.Phase = protocol.PhaseDamage
	pr := &protocol.SelectEffectYNPrompt{PlayerID: 0, Code: ignisterAchichi, Loc: protocol.LocInfo{Location: uint8(protocol.LocationGrave)}}
	if score := ScorePromptAction(pr, protocol.EncodeI32Response(1), st, &CardLookup{}); score >= 0 {
		t.Fatal("destroyed our own attacking monster")
	}
	ch := protocol.ChainItem{Code: ignisterAchichi, Loc: pr.Loc}
	if v, ok := responseTiming(st, 0, ch, nil); !ok || v >= 0 {
		t.Fatal("missed graveyard battle effect")
	}
	ch.Loc.Location = uint8(protocol.LocationMZone)
	if _, ok := responseTiming(st, 0, ch, nil); ok {
		t.Fatal("overrode the summon search")
	}
}

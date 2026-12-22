package botrunner

import (
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func TestIdleCycleDetectorIgnoresCancelledActionCounters(t *testing.T) {
	det := NewIdleCycleDetector()
	board := state.NewBoardState()
	board.Turn = 1
	idle := &protocol.SelectIdleCmdPrompt{CanEP: true, Activatables: []protocol.ActivatableCard{{Code: 123}}}
	response := protocol.EncodeCmdResponse(5, 0)
	for attempt := 1; attempt <= 3; attempt++ {
		got, forced := det.Check(board, idle, response)
		if forced != (attempt == 3) || forced && binary.LittleEndian.Uint32(got) != 7 {
			t.Fatalf("attempt %d: forced=%v response=%x", attempt, forced, got)
		}
		RecordDecision(board, idle, got, nil)
		board.SelfBoardBreakersUsed++
	}
	if board.SelfActionsThisTurn != 3 || board.SelfBoardBreakersUsed != 3 {
		t.Fatal("cycle guard modified live counters")
	}
	board.Players[0].LP -= 100
	if _, forced := det.Check(board, idle, response); forced {
		t.Fatal("a changed board must be allowed to progress")
	}
	battle := &protocol.SelectBattleCmdPrompt{Attackables: []protocol.AttackableCard{{Sequence: 4}}}
	RecordDecision(board, battle, protocol.EncodeCmdResponse(1, 0), nil)
	if board.ActiveAttackerSeq != 4 {
		t.Fatal("lost active attacker before target selection")
	}
}

func TestIdleCycleDetectorBreaksRepeatedAction(t *testing.T) {
	det := NewIdleCycleDetector()
	board := &state.BoardState{Turn: 1}
	idle := &protocol.SelectIdleCmdPrompt{
		Activatables: []protocol.ActivatableCard{{Code: 14558127}},
		CanBP:        true,
		CanEP:        true,
	}
	actResp := protocol.EncodeCmdResponse(5, 0)

	// First two identical (state, action) pairs pass through unchanged.
	if got, forced := det.Check(board, idle, actResp); forced || string(got) != string(actResp) {
		t.Fatalf("attempt 1: expected passthrough, got forced=%v resp=%x", forced, got)
	}
	if got, forced := det.Check(board, idle, actResp); forced || string(got) != string(actResp) {
		t.Fatalf("attempt 2: expected passthrough, got forced=%v resp=%x", forced, got)
	}

	// Third repeat forces Battle Phase (cmd 6) when CanBP is true.
	got, forced := det.Check(board, idle, actResp)
	if !forced {
		t.Fatalf("attempt 3: expected forced phase transition")
	}
	if cmd := binary.LittleEndian.Uint32(got) & 0xffff; cmd != 6 {
		t.Fatalf("attempt 3: expected Battle Phase (6), got cmd %d", cmd)
	}

	// When CanBP is false, falls back to End Phase (cmd 7).
	idleNoBP := &protocol.SelectIdleCmdPrompt{
		Activatables: []protocol.ActivatableCard{{Code: 14558127}},
		CanBP:        false,
		CanEP:        true,
	}
	got, forced = det.Check(board, idleNoBP, actResp)
	if !forced {
		t.Fatalf("attempt 4 (no BP): expected forced End Phase")
	}
	if cmd := binary.LittleEndian.Uint32(got) & 0xffff; cmd != 7 {
		t.Fatalf("attempt 4 (no BP): expected End Phase (7), got cmd %d", cmd)
	}

	// Advancing turn resets the seen map.
	board.Turn = 2
	if _, forced := det.Check(board, idle, actResp); forced {
		t.Fatalf("turn 2 attempt 1: expected reset after turn change")
	}

	// Explicit phase transitions (idle:6 / idle:7) never trigger cycle breaking.
	epResp := protocol.EncodeCmdResponse(7, 0)
	for i := 0; i < 5; i++ {
		if _, forced := det.Check(board, idle, epResp); forced {
			t.Fatalf("explicit End Phase should never be overridden (iter %d)", i)
		}
	}
}

func TestRunnerLifecycleAndLogRingBuffer(t *testing.T) {
	// Nil runner guards.
	var nilRunner *Runner
	if st := nilRunner.Status(); st.Running || len(st.Logs) != 0 {
		t.Fatalf("unexpected nil Runner status: %+v", st)
	}
	nilRunner.Stop()
	if err := nilRunner.Start(context.Background(), RunConfig{}); err == nil {
		t.Fatalf("expected error starting nil runner")
	}

	r := NewRunner()

	// Rejects under-sized main deck before launching goroutine.
	if err := r.Start(context.Background(), RunConfig{
		Client: protocol.ClientConfig{MainDeck: make([]uint32, 39)},
	}); err == nil {
		t.Fatalf("expected error for 39-card MainDeck")
	}

	// Ring buffer wraps cleanly past defaultLogCapacity keeping newest entries in order.
	total := defaultLogCapacity + 25
	for i := 0; i < total; i++ {
		r.appendLog(fmt.Sprintf("entry-%03d", i))
	}
	logs := r.Status().Logs
	if len(logs) != defaultLogCapacity {
		t.Fatalf("expected %d buffered logs, got %d", defaultLogCapacity, len(logs))
	}
	if !strings.HasSuffix(logs[0], "entry-025") {
		t.Errorf("expected oldest retained log to be entry-025, got %q", logs[0])
	}
	if !strings.HasSuffix(logs[len(logs)-1], fmt.Sprintf("entry-%03d", total-1)) {
		t.Errorf("expected newest log to be entry-%03d, got %q", total-1, logs[len(logs)-1])
	}

	// Start with an already-canceled context exits promptly and cleanly on Stop().
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	deck := make([]uint32, 40)
	for i := range deck {
		deck[i] = 14558127
	}
	if err := r.Start(ctx, RunConfig{
		Client: protocol.ClientConfig{
			Host:     "127.0.0.1",
			Port:     1,
			Name:     "TestBot",
			Mode:     "join",
			MainDeck: deck,
		},
	}); err != nil {
		t.Fatalf("Start with canceled context failed: %v", err)
	}
	r.Stop()
	if st := r.Status(); st.Running || st.Connected {
		t.Fatalf("expected stopped runner after Stop(), got running=%v connected=%v", st.Running, st.Connected)
	}
}

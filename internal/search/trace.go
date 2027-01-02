package search

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// DecisionTraceEntry captures one AI decision for post-game inspection ("mind-reading" replay trace).
type DecisionTraceEntry struct {
	Step            int             `json:"step"`
	TimestampMS     int64           `json:"ts_ms"`
	Turn            int             `json:"turn"`
	Phase           uint16          `json:"phase"`
	Player          uint8           `json:"player"`
	SelfLP          int32           `json:"self_lp"`
	OppLP           int32           `json:"opp_lp"`
	PromptType      uint8           `json:"prompt_type"`
	PromptName      string          `json:"prompt_name"`
	SelectHint      uint64          `json:"select_hint,omitempty"`
	ChosenKey       string          `json:"chosen_key"`
	BoardEval       float64         `json:"board_eval"`
	Score           float64         `json:"score"`
	Simulations     int             `json:"simulations"`
	MaxDepth        int             `json:"max_depth,omitempty"`
	ElapsedMS       float64         `json:"elapsed_ms"`
	TopCandidates   []CandidateEval `json:"top_candidates,omitempty"`
	InferredOppArch string          `json:"inferred_opp_arch,omitempty"`
	Belief          *BeliefSnapshot `json:"belief,omitempty"`
	CycleGuardBroke bool            `json:"cycle_guard_broke,omitempty"`
}

// TraceWriter writes DecisionTraceEntry records as newline-delimited JSON (JSONL).
type TraceWriter struct {
	mu   sync.Mutex
	file *os.File
	buf  *bufio.Writer
	enc  *json.Encoder
}

// NewTraceWriter creates a JSONL decision trace file at path, creating parent directories if needed.
func NewTraceWriter(path string) (*TraceWriter, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	bw := bufio.NewWriterSize(f, 16*1024)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	return &TraceWriter{
		file: f,
		buf:  bw,
		enc:  enc,
	}, nil
}

// Record appends one DecisionTraceEntry line to the JSONL file.
func (w *TraceWriter) Record(entry DecisionTraceEntry) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	return w.enc.Encode(entry)
}

// Close flushes and closes the underlying trace file.
func (w *TraceWriter) Close() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err1 := w.buf.Flush()
	err2 := w.file.Close()
	w.file = nil
	if err1 != nil {
		return err1
	}
	return err2
}

// PromptTypeName returns a human-readable name for an ocgcore prompt message opcode.
func PromptTypeName(msgType uint8) string {
	switch msgType {
	case protocol.MsgSelectBattleCmd:
		return "SelectBattleCmd"
	case protocol.MsgSelectIdleCmd:
		return "SelectIdleCmd"
	case protocol.MsgSelectEffectYN:
		return "SelectEffectYN"
	case protocol.MsgSelectYesNo:
		return "SelectYesNo"
	case protocol.MsgSelectOption:
		return "SelectOption"
	case protocol.MsgSelectCard:
		return "SelectCard"
	case protocol.MsgSelectChain:
		return "SelectChain"
	case protocol.MsgSelectPlace:
		return "SelectPlace"
	case protocol.MsgSelectPosition:
		return "SelectPosition"
	case protocol.MsgSelectTribute:
		return "SelectTribute"
	case protocol.MsgSortChain:
		return "SortChain"
	case protocol.MsgSelectCounter:
		return "SelectCounter"
	case protocol.MsgSelectSum:
		return "SelectSum"
	case protocol.MsgSelectDisfield:
		return "SelectDisfield"
	case protocol.MsgSortCard:
		return "SortCard"
	case protocol.MsgSelectUnselectCard:
		return "SelectUnselectCard"
	default:
		return "Prompt"
	}
}

// BuildDecisionTraceEntry constructs a DecisionTraceEntry from a completed ChooseAction call.
// If SearchResult.Candidates is empty (non-MCTS heuristic prompt), it ranks up to the top 5
// legal actions with ScorePromptAction so every decision explains its alternatives.
func BuildDecisionTraceEntry(step int, board *state.BoardState, prompt protocol.Prompt, res SearchResult, chosenResp []byte, lookup *CardLookup, oppArch string, cycleBroke bool, trackers ...*BeliefTracker) DecisionTraceEntry {
	prompt = publicSelection(prompt, board)
	var belief *BeliefTracker
	if len(trackers) != 0 {
		belief = trackers[0]
	}
	entry := DecisionTraceEntry{
		Step:            step,
		TimestampMS:     time.Now().UnixMilli(),
		Score:           res.Score,
		Simulations:     res.Simulations,
		MaxDepth:        res.MaxDepth,
		ElapsedMS:       float64(res.Elapsed.Microseconds()) / 1000.0,
		InferredOppArch: oppArch,
		Belief:          belief.Snapshot(lookup),
		CycleGuardBroke: cycleBroke,
	}
	if prompt != nil {
		entry.PromptType = prompt.MsgType()
		entry.PromptName = PromptTypeName(prompt.MsgType())
		entry.Player = prompt.Player() & 0x1
		entry.ChosenKey = CanonicalActionKey(prompt, chosenResp)
	}
	if board != nil {
		selfP := entry.Player & 0x1
		oppP := 1 - selfP
		entry.Turn = board.Turn
		entry.Phase = board.Phase
		entry.SelfLP = board.Players[selfP].LP
		entry.OppLP = board.Players[oppP].LP
		entry.SelectHint = board.LastSelectHint[selfP]
		entry.BoardEval = ScoreBoard(board, selfP, lookup)
	}
	if len(res.Candidates) > 0 {
		n := len(res.Candidates)
		if n > 5 {
			n = 5
		}
		entry.TopCandidates = append([]CandidateEval(nil), res.Candidates[:n]...)
		return entry
	}
	if prompt != nil {
		if legal, err := LegalResponsesForSearch(prompt, board, lookup); err == nil && len(legal) > 0 {
			type scored struct {
				key   string
				score float64
			}
			cands := make([]scored, 0, len(legal))
			chosenScore := 0.0
			for _, lr := range legal {
				sc := scorePromptAction(prompt, lr, board, lookup, belief)
				isChosen := bytes.Equal(lr, chosenResp)
				if isChosen {
					chosenScore = sc
				}
				cands = append(cands, scored{
					key:   CanonicalActionKey(prompt, lr),
					score: sc,
				})
			}
			sort.SliceStable(cands, func(i, j int) bool {
				return cands[i].score > cands[j].score
			})
			// Mirror the search's semantic deduplication. Matching deck copies
			// share a key; separate field slots still have distinct keys.
			seen := make(map[string]bool)
			out := make([]CandidateEval, 0, 5)
			for i := range cands {
				if seen[cands[i].key] {
					continue
				}
				seen[cands[i].key] = true
				out = append(out, CandidateEval{
					Key:       cands[i].key,
					MeanScore: cands[i].score,
					EVDelta:   cands[i].score - chosenScore,
					Chosen:    cands[i].key == entry.ChosenKey,
				})
				if len(out) == 5 {
					break
				}
			}
			entry.TopCandidates = out
		}
	}
	return entry
}

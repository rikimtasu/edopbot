package main

import (
	"bufio"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sync"

	"edopbot/internal/search"
	"edopbot/internal/state"
)

// ptieSnapshot holds one player-visible state recorded during a duel before the duel ends.
type ptieSnapshot struct {
	Player      uint8
	Turn        int
	Archetype   string
	Features    [search.NumGBDTFeatures]float32
	LinearScore float64
	OracleScore float64 // omniscient board score at snapshot time
}

// ptieExportRow is one JSONL training record written by -export-dataset for scripts/train_gbdt.py.
type ptieExportRow struct {
	Archetype   string    `json:"archetype"`
	GameID      string    `json:"game_id"`
	Turn        int       `json:"turn"`
	Player      uint8     `json:"player"`
	Outcome     float64   `json:"outcome"`
	OracleT2    float64   `json:"oracle_t2"`
	PTIETarget  float64   `json:"ptie_target"`
	LinearScore float64   `json:"linear_score"`
	Features    []float32 `json:"features"`
}

// ptieDatasetWriter safely appends PTIE-labeled rows from one or more arena matches to JSONL.
type ptieDatasetWriter struct {
	mu   sync.Mutex
	file *os.File
	buf  *bufio.Writer
	rows int
}

func newPTIEDatasetWriter(path string) (*ptieDatasetWriter, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	return &ptieDatasetWriter{
		file: f,
		buf:  bufio.NewWriterSize(f, 64*1024),
	}, nil
}

func (w *ptieDatasetWriter) Close() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf != nil {
		_ = w.buf.Flush()
	}
	if w.file != nil {
		return w.file.Close()
	}
	return nil
}

func (w *ptieDatasetWriter) Rows() int {
	if w == nil {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.rows
}

// buildOmniscientBoard combines Player 0's self view and Player 1's self view into one omniscient
// state strictly for offline PTIE oracle labeling (never used at runtime inference).
func buildOmniscientBoard(b0, b1 *state.BoardState) *state.BoardState {
	if b0 == nil || b1 == nil {
		return b0
	}
	omni := b0.Clone()
	omni.Players[1] = b1.Clone().Players[1]
	return omni
}

// FlushDuel pairs each recorded snapshot with its true duel outcome z in {0, 0.5, 1} and the
// 2-turn-ahead omniscient board advantage V_oracle(s_{t+2}), writing variance-reduced PTIE targets:
//
//	y = 0.7 * z_outcome + 0.3 * sigmoid(V_oracle(s_{t+2}) / 12.0)
func (w *ptieDatasetWriter) FlushDuel(gameID string, winner int, snaps []ptieSnapshot) {
	if w == nil || len(snaps) == 0 {
		return
	}
	// Index latest omniscient oracle score per (player, turn) to look up s_{t+2}.
	type ptKey struct {
		p    uint8
		turn int
	}
	oracleByTurn := make(map[ptKey]float64, len(snaps))
	maxTurn := 0
	for _, s := range snaps {
		oracleByTurn[ptKey{p: s.Player, turn: s.Turn}] = s.OracleScore
		if s.Turn > maxTurn {
			maxTurn = s.Turn
		}
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range snaps {
		z := 0.5
		if winner == 0 || winner == 1 {
			if int(s.Player) == winner {
				z = 1.0
			} else {
				z = 0.0
			}
		}
		// Find omniscient oracle score at t+2 (or nearest later turn up to end of duel).
		oracleT2 := s.OracleScore
		foundFuture := false
		for dt := 2; dt <= 4 && s.Turn+dt <= maxTurn; dt++ {
			if v, ok := oracleByTurn[ptKey{p: s.Player, turn: s.Turn + dt}]; ok {
				oracleT2 = v
				foundFuture = true
				break
			}
		}
		if !foundFuture {
			// Near end of game: use terminal outcome direction as oracle target.
			if z > 0.5 {
				oracleT2 = 24.0
			} else if z < 0.5 {
				oracleT2 = -24.0
			}
		}
		sigOracle := 1.0 / (1.0 + math.Exp(-oracleT2/12.0))
		yPTIE := 0.7*z + 0.3*sigOracle

		feats := make([]float32, search.NumGBDTFeatures)
		copy(feats, s.Features[:])
		row := ptieExportRow{
			Archetype:   s.Archetype,
			GameID:      gameID,
			Turn:        s.Turn,
			Player:      s.Player,
			Outcome:     z,
			OracleT2:    oracleT2,
			PTIETarget:  yPTIE,
			LinearScore: s.LinearScore,
			Features:    feats,
		}
		if raw, err := json.Marshal(row); err == nil {
			_, _ = w.buf.Write(raw)
			_ = w.buf.WriteByte('\n')
			w.rows++
		}
	}
	_ = w.buf.Flush()
}

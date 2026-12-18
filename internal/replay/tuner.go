package replay

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"edopbot/internal/protocol"
	"edopbot/internal/search"
	"edopbot/internal/state"
)

// EvalTuneSummary reports replay extraction metrics for Texel evaluation weight tuning.
type EvalTuneSummary struct {
	FilesScanned int
	ReplaysUsed  int
	Samples      int
	Skipped      int
}

// ExtractEvalSamplesFromPackets replays a single .yrpX packet stream through state.BoardState
// and extracts balanced non-terminal (BoardFeatures, Outcome) samples from both perspectives.
func ExtractEvalSamplesFromPackets(packets []Packet, lookup *search.CardLookup, maxPerGame int) []search.EvalSample {
	if len(packets) == 0 {
		return nil
	}
	if maxPerGame <= 0 {
		maxPerGame = 16
	}

	// 1. Find the duel winner from MsgWin.
	winner := -1
	for i := len(packets) - 1; i >= 0; i-- {
		p := packets[i]
		if p.Message == protocol.MsgWin && len(p.Body) >= 1 && (p.Body[0] == 0 || p.Body[0] == 1) {
			winner = int(p.Body[0])
			break
		}
	}
	if winner != 0 && winner != 1 {
		return nil
	}

	// 2. Step BoardState through the replay and capture snapshots at Main1/Battle/End phase boundaries.
	bs := state.NewBoardState()
	type snapshot struct {
		feats0 [search.NumEvalFeatures]float64
		bias0  float64
		feats1 [search.NumEvalFeatures]float64
		bias1  float64
	}
	var snaps []snapshot

	for _, pkt := range packets {
		raw := protocol.RawMsg{Type: pkt.Message, Body: pkt.Body}
		bs.ApplyMsg(raw)
		if bs.Winner >= 0 {
			break
		}
		if pkt.Message == protocol.MsgNewPhase && bs.Turn >= 1 {
			if bs.Phase == protocol.PhaseMain1 || bs.Phase == protocol.PhaseBattleStart || bs.Phase == protocol.PhaseEnd {
				f0, b0, term0 := search.ExtractBoardFeatures(bs, 0, lookup)
				f1, b1, term1 := search.ExtractBoardFeatures(bs, 1, lookup)
				if !term0 && !term1 {
					snaps = append(snaps, snapshot{feats0: f0, bias0: b0, feats1: f1, bias1: b1})
				}
			}
		}
	}
	if len(snaps) == 0 {
		return nil
	}

	// Subsample evenly if a long duel generated more than maxPerGame/2 snapshots.
	maxSnaps := maxPerGame / 2
	if maxSnaps < 1 {
		maxSnaps = 1
	}
	var chosen []snapshot
	if len(snaps) <= maxSnaps {
		chosen = snaps
	} else if maxSnaps == 1 {
		chosen = []snapshot{snaps[len(snaps)/2]}
	} else {
		chosen = make([]snapshot, 0, maxSnaps)
		for i := 0; i < maxSnaps; i++ {
			idx := i * (len(snaps) - 1) / (maxSnaps - 1)
			chosen = append(chosen, snaps[idx])
		}
	}

	out0 := 0.0
	out1 := 1.0
	if winner == 0 {
		out0 = 1.0
		out1 = 0.0
	}

	out := make([]search.EvalSample, 0, len(chosen)*2)
	for _, s := range chosen {
		out = append(out,
			search.EvalSample{Features: s.feats0, FixedBias: s.bias0, Outcome: out0},
			search.EvalSample{Features: s.feats1, FixedBias: s.bias1, Outcome: out1},
		)
	}
	return out
}

// ExtractEvalSamplesFromDir walks dir recursively for .yrpX files and collects Texel tuning samples.
func ExtractEvalSamplesFromDir(dir string, lookup *search.CardLookup, maxPerGame int) ([]search.EvalSample, EvalTuneSummary, error) {
	var (
		samples []search.EvalSample
		sum     EvalTuneSummary
	)
	info, err := os.Stat(dir)
	if err != nil {
		return nil, sum, fmt.Errorf("stat %s: %w", dir, err)
	}
	walkFile := func(path string) {
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".yrpx" {
			return
		}
		sum.FilesScanned++
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			sum.Skipped++
			return
		}
		pkts, _, perr := ReadYRPXPackets(raw)
		if perr != nil {
			sum.Skipped++
			return
		}
		got := ExtractEvalSamplesFromPackets(pkts, lookup, maxPerGame)
		if len(got) == 0 {
			sum.Skipped++
			return
		}
		sum.ReplaysUsed++
		samples = append(samples, got...)
	}

	if !info.IsDir() {
		walkFile(dir)
	} else {
		walkErr := filepath.WalkDir(dir, func(path string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return werr
			}
			if d.IsDir() {
				return nil
			}
			walkFile(path)
			return nil
		})
		if walkErr != nil {
			return nil, sum, fmt.Errorf("walk %s: %w", dir, walkErr)
		}
	}
	sum.Samples = len(samples)
	return samples, sum, nil
}

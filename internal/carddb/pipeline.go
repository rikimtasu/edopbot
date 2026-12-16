package carddb

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
)

// BuildIndex loads cards.cdb, scans scriptsDir, parses & classifies all cards in parallel,
// builds synergy edges, and returns the completed records + edges.
func BuildIndex(cdbPath, scriptsDir string, numWorkers int) ([]CardRecord, []SynergyEdge, error) {
	cards, err := LoadCardsCDB(cdbPath)
	if err != nil {
		return nil, nil, err
	}
	scriptIdx, err := ScanScripts(scriptsDir)
	if err != nil {
		return nil, nil, err
	}
	consts, err := LoadLuaConstants(scriptIdx)
	if err != nil {
		return nil, nil, fmt.Errorf("carddb: load constants: %w", err)
	}

	if numWorkers <= 0 {
		numWorkers = runtime.NumCPU()
		if numWorkers < 1 {
			numWorkers = 1
		}
	}

	var next atomic.Int64
	var errMu sync.Mutex
	var firstErr error

	var wg sync.WaitGroup
	wg.Add(numWorkers)
	for w := 0; w < numWorkers; w++ {
		go func() {
			defer wg.Done()
			for {
				idx := int(next.Add(1) - 1)
				if idx >= len(cards) {
					return
				}
				rec := &cards[idx]
				if path, viaAlias, ok := scriptIdx.ResolveCardScript(rec.ID, rec.Alias); ok {
					raw, readErr := os.ReadFile(path)
					if readErr != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = fmt.Errorf("read %s: %w", path, readErr)
						}
						errMu.Unlock()
						return
					}
					rec.Analysis = ParseCardScript(string(raw), rec.ID, consts)
					rec.Analysis.ScriptPath = path
					rec.Analysis.ViaAlias = viaAlias
				}
				Classify(rec)
			}
		}()
	}
	wg.Wait()

	if firstErr != nil {
		return nil, nil, firstErr
	}

	edges := BuildSynergyEdges(cards)
	return cards, edges, nil
}

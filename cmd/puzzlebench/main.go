package main

import (
	"context"
	"encoding/csv"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
	"edopbot/internal/state"
)

type puzzleResult struct {
	Name      string
	Solved    bool
	Skipped   bool
	Steps     int
	ElapsedMs int64
	P0LP      int32
	P1LP      int32
	Note      string
}

func main() {
	puzzleDir := flag.String("dir", "./puzzles", "Directory containing EDOPro .lua puzzle files")
	cdbPath := flag.String("cdb", "./data/cards.cdb", "Path to cards.cdb")
	indexPath := flag.String("index", "./data/card_index.db", "Path to card_index.db")
	scriptsDir := flag.String("scripts", "./third_party/scripts", "Path to CardScripts directory")
	think := flag.Duration("think", 250*time.Millisecond, "Search think budget per decision (0 = tactical only)")
	maxSteps := flag.Int("max-steps", 120, "Maximum decisions per puzzle")
	puzzleTimeout := flag.Duration("timeout", 25*time.Second, "Per-puzzle timeout")
	limit := flag.Int("limit", 0, "Max puzzles to run (0 = all)")
	csvOut := flag.String("csv", "", "Optional path to write per-puzzle benchmark CSV")
	verbose := flag.Bool("verbose", false, "Print per-puzzle result lines")
	flag.Parse()

	lookup, err := search.LoadCardLookup(*indexPath)
	if err != nil {
		log.Fatalf("LoadCardLookup(%s): %v", *indexPath, err)
	}
	env, err := ocgcore.NewEnv(*cdbPath, *scriptsDir)
	if err != nil {
		log.Fatalf("ocgcore.NewEnv: %v", err)
	}
	defer env.Close()
	pool, err := ocgcore.NewWorkerPool(env, 1)
	if err != nil {
		log.Fatalf("ocgcore.NewWorkerPool: %v", err)
	}
	defer pool.Close()

	var files []string
	err = filepath.WalkDir(*puzzleDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && strings.HasSuffix(strings.ToLower(d.Name()), ".lua") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		log.Fatalf("scan puzzle dir %q: %v", *puzzleDir, err)
	}
	sort.Strings(files)
	if *limit > 0 && len(files) > *limit {
		files = files[:*limit]
	}
	if len(files) == 0 {
		log.Fatalf("no .lua puzzles found in %q", *puzzleDir)
	}

	searchPool := pool
	if *think <= 0 {
		searchPool = nil
	}
	engine := search.NewEngine(searchPool, lookup, search.Config{
		ThinkBudget: *think,
	})

	var results []puzzleResult
	solvedCount := 0
	skippedCount := 0
	attemptedCount := 0
	totalStart := time.Now()

	for _, f := range files {
		puz, perr := ParseLuaPuzzleFile(f)
		if perr != nil {
			results = append(results, puzzleResult{Name: filepath.Base(f), Skipped: true, Note: perr.Error()})
			skippedCount++
			continue
		}
		if puz.Skipped {
			results = append(results, puzzleResult{Name: puz.Name, Skipped: true, Note: puz.SkipReason})
			skippedCount++
			continue
		}
		attemptedCount++
		res := runSinglePuzzle(pool, engine, lookup, puz, *maxSteps, *puzzleTimeout)
		results = append(results, res)
		if res.Solved {
			solvedCount++
		}
		if *verbose {
			status := "FAIL"
			if res.Solved {
				status = "PASS"
			}
			fmt.Printf("[%s] %-36s steps=%3d  %5dms  LP=%d:%d  %s\n",
				status, res.Name, res.Steps, res.ElapsedMs, res.P0LP, res.P1LP, res.Note)
		}
	}

	pct := 0.0
	if attemptedCount > 0 {
		pct = float64(solvedCount) * 100.0 / float64(attemptedCount)
	}
	fmt.Printf("\n=== EDOPBot Puzzle Benchmark Summary ===\n")
	fmt.Printf("  Solved   : %d / %d (%.1f%%)\n", solvedCount, attemptedCount, pct)
	fmt.Printf("  Skipped  : %d\n", skippedCount)
	fmt.Printf("  Think    : %s\n", *think)
	fmt.Printf("  Elapsed  : %s\n", time.Since(totalStart).Round(time.Millisecond))

	if strings.TrimSpace(*csvOut) != "" {
		if err := writePuzzleCSV(*csvOut, results); err != nil {
			log.Fatalf("write CSV %q: %v", *csvOut, err)
		}
		fmt.Printf("  CSV      : %s\n", *csvOut)
	}
}

func runSinglePuzzle(
	pool *ocgcore.WorkerPool,
	engine *search.Engine,
	lookup *search.CardLookup,
	puz *ParsedPuzzle,
	maxSteps int,
	timeout time.Duration,
) puzzleResult {
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	out := puzzleResult{
		Name: puz.Name,
		P0LP: int32(puz.StateCfg.LP[0]),
		P1LP: int32(puz.StateCfg.LP[1]),
	}

	err := pool.Submit(ctx, func(sctx context.Context, env *ocgcore.Env) error {
		duel, derr := env.NewDuelFromState(puz.StateCfg)
		if derr != nil {
			out.Note = derr.Error()
			return nil
		}
		defer duel.Close()

		st := state.NewBoardState()
		dialect := duel.ProtocolDialect()
		var decl []protocol.DeclarableCard
		if lookup != nil {
			decl = lookup.Declarable
		}

		for step := 0; step < maxSteps; step++ {
			if sctx.Err() != nil {
				out.Note = "timeout"
				return nil
			}
			sr, serr := duel.Step()
			if serr != nil {
				out.Note = serr.Error()
				return nil
			}
			_ = st.ApplyBatchWithDialect(sr.Messages, dialect)
			out.P0LP = st.Players[0].LP
			out.P1LP = st.Players[1].LP

			if sr.Status == ocgcore.StatusEnd {
				out.Solved = sr.Winner == 0
				if !out.Solved {
					out.Note = fmt.Sprintf("ended winner=%d reason=%d", sr.Winner, sr.WinReason)
				}
				return nil
			}
			if st.Turn > puz.TurnLimit {
				out.Note = "exceeded 1-turn lethal limit"
				return nil
			}
			if sr.Status != ocgcore.StatusAwaiting {
				out.Note = fmt.Sprintf("status=%d", sr.Status)
				return nil
			}

			frames, ferr := protocol.SplitCoreBatch(sr.Messages)
			if ferr != nil {
				out.Note = ferr.Error()
				return nil
			}
			var prompt protocol.Prompt
			for i := len(frames) - 1; i >= 0; i-- {
				if protocol.IsPromptMsgType(frames[i].Type) {
					pr, perr := protocol.ParsePrompt(frames[i])
					if perr == nil {
						prompt = pr
						break
					}
				}
			}
			if prompt == nil {
				continue
			}
			_ = st.SyncFromDuel(duel)

			var resp []byte
			if prompt.Player()&0x1 == 1 {
				// Opponent in Canon puzzles passes optional windows or picks first legal response.
				switch prompt.(type) {
				case *protocol.SelectChainPrompt:
					resp = protocol.EncodeI32Response(-1)
				case *protocol.SelectYesNoPrompt, *protocol.SelectEffectYNPrompt:
					resp = protocol.EncodeI32Response(0)
				default:
					legal, lerr := protocol.LegalResponses(prompt, decl)
					if lerr == nil && len(legal) > 0 {
						resp = legal[0]
					} else {
						resp = protocol.EncodeI32Response(0)
					}
				}
			} else {
				res, cerr := engine.ChooseAction(sctx, st, prompt, nil, nil, &search.LiveContext{})
				if cerr != nil {
					out.Note = cerr.Error()
					return nil
				}
				resp = res.Response
				out.Steps++
			}
			if rerr := duel.Respond(resp); rerr != nil {
				out.Note = rerr.Error()
				return nil
			}
		}
		out.Note = "max-steps reached"
		return nil
	})
	if err != nil && out.Note == "" {
		out.Note = err.Error()
	}
	out.ElapsedMs = time.Since(start).Milliseconds()
	return out
}

func writePuzzleCSV(path string, results []puzzleResult) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	_ = w.Write([]string{"puzzle", "solved", "skipped", "steps", "elapsed_ms", "p0_lp", "p1_lp", "note"})
	for _, r := range results {
		_ = w.Write([]string{
			r.Name,
			strconv.FormatBool(r.Solved),
			strconv.FormatBool(r.Skipped),
			strconv.Itoa(r.Steps),
			strconv.FormatInt(r.ElapsedMs, 10),
			strconv.FormatInt(int64(r.P0LP), 10),
			strconv.FormatInt(int64(r.P1LP), 10),
			r.Note,
		})
	}
	return w.Error()
}

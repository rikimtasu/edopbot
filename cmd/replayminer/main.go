package main

import (
	"flag"
	"fmt"
	"log"

	"edopbot/internal/replay"
	"edopbot/internal/search"
)

func main() {
	dir := flag.String("dir", "./replay", "Directory containing EDOPro .yrpX replay files (walked recursively)")
	outPath := flag.String("out", "./data/replay_priors.json", "Output path for compiled offline replay_priors.json")
	minSamples := flag.Int("min-samples", 3, "Minimum replay occurrences required to emit a prior entry")
	merge := flag.Bool("merge", false, "Merge newly mined replays into existing -out replay_priors.json if present")
	indexDB := flag.String("index-db", "./data/card_index.db", "Optional card_index.db path for printing human-readable card names")
	topN := flag.Int("top", 10, "Number of top mined choke points and openers to display")
	tuneEval := flag.Bool("tune-eval", false, "Run offline Texel-style board evaluation weight tuning from .yrpX replays")
	evalOut := flag.String("eval-out", "./data/eval_weights.json", "Output path for tuned eval_weights.json when -tune-eval is set")
	tuneEpochs := flag.Int("tune-epochs", 400, "Gradient-descent epochs for -tune-eval")
	tuneL2 := flag.Float64("tune-l2", 0.02, "L2 anchor regularization toward baseline weights for -tune-eval")
	flag.Parse()

	var base *search.ReplayPriors
	if *merge {
		base = search.LoadReplayPriorsIfExists(*outPath)
	}

	priors, sum, err := replay.MineDirectory(*dir, base, *minSamples)
	if err != nil {
		log.Fatalf("MineDirectory(%s): %v", *dir, err)
	}
	if err := replay.SaveReplayPriors(*outPath, priors); err != nil {
		log.Fatalf("SaveReplayPriors(%s): %v", *outPath, err)
	}

	fmt.Printf("Mined %s -> %s\n", *dir, *outPath)
	fmt.Printf("  Files scanned     : %d\n", sum.FilesScanned)
	fmt.Printf("  .yrpX mined       : %d (total in table: %d)\n", sum.YRPXMined, priors.ReplaysCount)
	if sum.SkippedInputOnly > 0 {
		fmt.Printf("  Skipped .yrp/.yrp2: %d (input-only format)\n", sum.SkippedInputOnly)
	}
	if sum.SkippedErrors > 0 {
		fmt.Printf("  Skipped unreadable: %d\n", sum.SkippedErrors)
	}
	fmt.Printf("  Choke points      : %d\n", sum.ChokePoints)
	fmt.Printf("  Opening priors    : %d\n", sum.Openers)

	lookup, _ := search.LoadCardLookup(*indexDB)
	cardName := func(code uint32) string {
		if lookup != nil {
			if cd := lookup.Get(code); cd != nil && cd.Name != "" {
				return fmt.Sprintf("%s (%d)", cd.Name, code)
			}
		}
		return fmt.Sprintf("%d", code)
	}

	if *topN > 0 {
		if cps := replay.TopChokePoints(priors, *topN); len(cps) > 0 {
			fmt.Println("\nTop Hand-Trap Choke Points:")
			for _, cp := range cps {
				fmt.Printf("  %+.3f  %-42s  neg=%d/%d  res=%d/%d\n",
					cp.ThreatBoost, cardName(cp.Code), cp.NegatedWins, cp.NegatedTotal, cp.ResolvedWins, cp.ResolvedTot)
			}
		}
		if ops := replay.TopOpeners(priors, *topN); len(ops) > 0 {
			fmt.Println("\nTop Turn-1/2 Opening Actions:")
			for _, op := range ops {
				fmt.Printf("  %+.3f  %-42s  win=%d/%d  first2=%d\n",
					op.PriorBonus, cardName(op.Code), op.Turn1Wins, op.Turn1Total, op.FirstPlays)
			}
		}
	}

	if *tuneEval {
		samples, tsum, terr := replay.ExtractEvalSamplesFromDir(*dir, lookup, 16)
		if terr != nil {
			log.Fatalf("ExtractEvalSamplesFromDir(%s): %v", *dir, terr)
		}
		if len(samples) == 0 {
			fmt.Printf("\nEval Tuning: no usable .yrpX winner samples found in %s\n", *dir)
		} else {
			tuned := search.TuneEvalWeights(samples, tsum.ReplaysUsed, search.TuneConfig{
				Epochs:   *tuneEpochs,
				L2Anchor: *tuneL2,
			})
			if serr := search.SaveEvalWeights(*evalOut, tuned); serr != nil {
				log.Fatalf("SaveEvalWeights(%s): %v", *evalOut, serr)
			}
			def := search.DefaultEvalWeights()
			fmt.Printf("\nTexel Eval Tuning -> %s\n", *evalOut)
			fmt.Printf("  Replays / Samples : %d / %d\n", tsum.ReplaysUsed, len(samples))
			fmt.Printf("  Optimal K         : %.3f\n", tuned.OptimalK)
			fmt.Printf("  Brier Loss        : %.6f -> %.6f\n", tuned.BeforeLoss, tuned.AfterLoss)
			fmt.Println("  Weight Ratios (tuned / baseline):")
			for i := 0; i < search.NumEvalFeatures; i++ {
				if def.Weights[i] == 0 {
					continue
				}
				ratio := tuned.Weights[i] / def.Weights[i]
				if ratio < 0.97 || ratio > 1.03 {
					fmt.Printf("    %-26s %.4f -> %.4f (%.2fx)\n",
						search.EvalFeatureNames[i], def.Weights[i], tuned.Weights[i], ratio)
				}
			}
		}
	}
}

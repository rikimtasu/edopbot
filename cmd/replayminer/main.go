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
}

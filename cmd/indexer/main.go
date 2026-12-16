package main

import (
	"flag"
	"fmt"
	"os"
	"runtime"
	"time"

	"edopbot/internal/carddb"
)

func main() {
	cdbPath := flag.String("cdb", "./data/cards.cdb", "path to EDOPro cards.cdb")
	scriptsDir := flag.String("scripts", "./third_party/scripts", "path to CardScripts directory")
	outPath := flag.String("out", "./data/card_index.db", "output path for card_index.db")
	workers := flag.Int("workers", runtime.NumCPU(), "number of parallel indexer workers")
	flag.Parse()

	start := time.Now()
	cards, edges, err := carddb.BuildIndex(*cdbPath, *scriptsDir, *workers)
	if err != nil {
		fmt.Fprintf(os.Stderr, "indexer failed: %v\n", err)
		os.Exit(1)
	}

	if err := carddb.WriteIndexDB(*outPath, cards, edges); err != nil {
		fmt.Fprintf(os.Stderr, "write index failed: %v\n", err)
		os.Exit(1)
	}

	effectCount := 0
	for i := range cards {
		effectCount += len(cards[i].Analysis.Effects)
	}
	fmt.Printf("Indexed %d cards, %d effects, %d synergy edges -> %s in %s\n",
		len(cards), effectCount, len(edges), *outPath, time.Since(start).Round(time.Millisecond))
}

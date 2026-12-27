package search

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// ComboLine represents a verified offline Main Phase 1 combo sequence discovered by deep
// beam search on ocgcore from sampled opening hands.
type ComboLine struct {
	RequiredCards []uint32 `json:"required_cards,omitempty"` // Sorted starter passcodes required in opening hand
	Actions       []string `json:"actions"`                  // Canonical Main Phase idle action keys in order
	EndboardScore float64  `json:"endboard_score"`           // Best evaluated endboard score achieved
	Hits          int      `json:"hits"`                     // Number of sampled hands that verified this line
}

// ComboBook stores pre-computed Turn-1/Main Phase 1 combo lines for fast, 100% offline
// opening-book guidance during live duels (falling back seamlessly to ISMCTS if interrupted).
type ComboBook struct {
	Version     int         `json:"version"`
	GeneratedAt string      `json:"generated_at,omitempty"`
	DeckName    string      `json:"deck_name,omitempty"`
	HandsSample int         `json:"hands_sampled,omitempty"`
	Lines       []ComboLine `json:"lines"`
}

// ComboCompileOptions configures offline combo-book compilation for a deck.
type ComboCompileOptions struct {
	DeckName     string
	Hands        int
	BeamWidth    int
	BranchFactor int
	MaxDepth     int
	MaxLines     int
	Seed         int64
}

// LoadComboBook reads a combo_book.json file from disk.
func LoadComboBook(path string) (*ComboBook, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cb ComboBook
	if err := json.Unmarshal(raw, &cb); err != nil {
		return nil, fmt.Errorf("parse combo_book %q: %w", path, err)
	}
	if cb.Version <= 0 {
		cb.Version = 1
	}
	return &cb, nil
}

// LoadComboBookIfExists loads combo_book.json if present and valid; returns nil otherwise.
func LoadComboBookIfExists(path string) *ComboBook {
	if path == "" {
		return nil
	}
	cb, err := LoadComboBook(path)
	if err != nil || len(cb.Lines) == 0 {
		return nil
	}
	return cb
}

// SaveComboBook writes ComboBook to disk as formatted JSON.
func SaveComboBook(path string, cb *ComboBook) error {
	if cb == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cb, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// MergeComboBook merges lines from src into dst, deduplicating identical action sequences,
// preserving the highest EndboardScore, summing Hits, and capping at maxLines (0 = unlimited).
func MergeComboBook(dst, src *ComboBook, maxLines int) *ComboBook {
	if dst == nil {
		return src
	}
	if src == nil {
		return dst
	}
	bySig := make(map[string]ComboLine, len(dst.Lines)+len(src.Lines))
	addLine := func(l ComboLine) {
		if len(l.Actions) == 0 {
			return
		}
		sig := strings.Join(l.Actions, ">")
		if existing, ok := bySig[sig]; ok {
			if l.EndboardScore > existing.EndboardScore {
				existing.EndboardScore = l.EndboardScore
			}
			existing.Hits += l.Hits
			bySig[sig] = existing
		} else {
			bySig[sig] = l
		}
	}
	for _, l := range dst.Lines {
		addLine(l)
	}
	for _, l := range src.Lines {
		addLine(l)
	}
	merged := make([]ComboLine, 0, len(bySig))
	for _, l := range bySig {
		merged = append(merged, l)
	}
	sort.Slice(merged, func(i, j int) bool {
		if merged[i].EndboardScore != merged[j].EndboardScore {
			return merged[i].EndboardScore > merged[j].EndboardScore
		}
		return merged[i].Hits > merged[j].Hits
	})
	if maxLines > 0 && len(merged) > maxLines {
		merged = merged[:maxLines]
	}
	name := dst.DeckName
	if src.DeckName != "" && !strings.Contains(name, src.DeckName) {
		if name == "" {
			name = src.DeckName
		} else {
			name = name + ", " + src.DeckName
		}
	}
	return &ComboBook{
		Version:     1,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		DeckName:    name,
		HandsSample: dst.HandsSample + src.HandsSample,
		Lines:       merged,
	}
}

// LookupActionBonus returns a bounded prior bonus (+1.5 .. +4.5) when candidateKey continues
// a verified Turn-1/Main Phase 1 combo line matching the current hand/board and prefixKeys.
func (cb *ComboBook) LookupActionBonus(
	st *state.BoardState,
	me uint8,
	turn int,
	prefixKeys []string,
	candidateKey string,
) float64 {
	if cb == nil || len(cb.Lines) == 0 || candidateKey == "" || turn > 2 {
		return 0
	}
	if st != nil && len(st.CurrentChain) > 0 {
		return 0
	}
	avail := collectAvailableCodes(st, me&0x1)
	stepIdx := len(prefixKeys)

	var bestBonus float64
	for i := range cb.Lines {
		line := &cb.Lines[i]
		if stepIdx >= len(line.Actions) {
			continue
		}
		if line.Actions[stepIdx] != candidateKey {
			continue
		}
		if !prefixMatches(line.Actions, prefixKeys) {
			continue
		}
		// On step 0, require every starter passcode to be present in our hand/field.
		// Legacy 5-card-hand entries automatically narrow down to the hand cards actually
		// played in line.Actions so real hands match minimal 1-3 card starter subsets.
		if stepIdx == 0 && !hasAllCodes(avail, effectiveStarterCodes(line)) {
			continue
		}
		// Scale bonus smoothly from EndboardScore and verification hits into [1.5, 4.5].
		scoreTerm := math.Max(0, math.Min(2.4, line.EndboardScore/25.0))
		hitTerm := math.Min(0.6, float64(line.Hits)*0.15)
		bonus := 1.5 + scoreTerm + hitTerm
		if turn == 2 {
			bonus *= 0.70
		}
		if bonus > bestBonus {
			bestBonus = bonus
		}
	}
	return bestBonus
}

func collectAvailableCodes(st *state.BoardState, me uint8) map[uint32]int {
	avail := make(map[uint32]int, 16)
	if st == nil {
		return avail
	}
	p := &st.Players[me&0x1]
	for _, c := range p.Hand {
		if c.Code != 0 {
			avail[c.Code]++
		}
	}
	for _, m := range p.MZone {
		if m != nil && m.Code != 0 {
			avail[m.Code]++
		}
	}
	for _, s := range p.SZone {
		if s != nil && s.Code != 0 {
			avail[s.Code]++
		}
	}
	return avail
}

func hasAllCodes(avail map[uint32]int, req []uint32) bool {
	if len(req) == 0 {
		return true
	}
	need := make(map[uint32]int, len(req))
	for _, c := range req {
		if c != 0 {
			need[c]++
		}
	}
	for code, cnt := range need {
		if avail[code] < cnt {
			return false
		}
	}
	return true
}

// extractIdlePlayedHandCodes parses canonical "idle:<cmd>:<code>:<loc>:<seq>:<desc>" action keys
// and returns the distinct passcodes played/activated/summoned/set directly from Hand (loc == 2).
func extractIdlePlayedHandCodes(actions []string) map[uint32]int {
	if len(actions) == 0 {
		return nil
	}
	out := make(map[uint32]int, 4)
	for _, act := range actions {
		if !strings.HasPrefix(act, "idle:") {
			continue
		}
		parts := strings.Split(act, ":")
		if len(parts) < 4 {
			continue
		}
		code64, err1 := strconv.ParseUint(parts[2], 10, 32)
		loc64, err2 := strconv.ParseUint(parts[3], 10, 32)
		if err1 != nil || err2 != nil || code64 == 0 {
			continue
		}
		if uint32(loc64) == protocol.LocationHand {
			if out[uint32(code64)] == 0 {
				out[uint32(code64)] = 1
			}
		}
	}
	return out
}

// minimalRequiredCardsForLine narrows an opening hand down to only the starter/extender cards
// actually played from hand during actions, avoiding over-specifying unrelated bricks/handtraps.
func minimalRequiredCardsForLine(openingHand []uint32, actions []string) []uint32 {
	if len(openingHand) == 0 {
		return nil
	}
	played := extractIdlePlayedHandCodes(actions)
	if len(played) == 0 {
		out := append([]uint32(nil), openingHand...)
		sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
		return out
	}
	handCounts := make(map[uint32]int, len(openingHand))
	for _, c := range openingHand {
		handCounts[c]++
	}
	var out []uint32
	for code, need := range played {
		have := handCounts[code]
		if have == 0 {
			continue
		}
		take := need
		if have < take {
			take = have
		}
		for i := 0; i < take; i++ {
			out = append(out, code)
		}
	}
	if len(out) == 0 {
		out = append(out, openingHand...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// effectiveStarterCodes returns the starter passcodes required to match line on step 0.
// For legacy 4-5 card full-hand entries, narrows to the played hand cards inside RequiredCards.
func effectiveStarterCodes(line *ComboLine) []uint32 {
	if line == nil || len(line.RequiredCards) == 0 {
		return nil
	}
	if len(line.RequiredCards) <= 3 {
		return line.RequiredCards
	}
	return minimalRequiredCardsForLine(line.RequiredCards, line.Actions)
}

func prefixMatches(actions, prefix []string) bool {
	if len(prefix) > len(actions) {
		return false
	}
	for i := range prefix {
		if actions[i] != prefix[i] {
			return false
		}
	}
	return true
}

// CompileComboBook runs an offline deep beam search over sampled Turn-1 opening hands of a deck
// on ocgcore and extracts the highest-scoring verified Main Phase 1 combo lines.
func CompileComboBook(
	ctx context.Context,
	env *ocgcore.Env,
	deckMain, deckExtra []uint32,
	lookup *CardLookup,
	opts ComboCompileOptions,
) (*ComboBook, error) {
	if env == nil {
		return nil, fmt.Errorf("compile combo book: nil ocgcore env")
	}
	if len(deckMain) < 5 {
		return nil, fmt.Errorf("compile combo book: deck must have at least 5 main deck cards")
	}
	if opts.Hands <= 0 {
		opts.Hands = 24
	}
	if opts.BeamWidth <= 0 {
		opts.BeamWidth = 6
	}
	if opts.BranchFactor <= 0 {
		opts.BranchFactor = 4
	}
	if opts.MaxDepth <= 0 {
		opts.MaxDepth = 8
	}
	if opts.MaxLines <= 0 {
		opts.MaxLines = 64
	}
	if opts.Seed == 0 {
		opts.Seed = 20261223
	}

	rng := rand.New(rand.NewSource(opts.Seed))
	oppDummy := make([]uint32, 40)
	for i := range oppDummy {
		oppDummy[i] = deckMain[i%len(deckMain)]
	}

	type lineAgg struct {
		required map[uint32]int
		actions  []string
		best     float64
		hits     int
	}
	merged := make(map[string]*lineAgg, 64)

	for h := 0; h < opts.Hands; h++ {
		if ctx.Err() != nil {
			break
		}
		shuffled := append([]uint32(nil), deckMain...)
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		openingHand := append([]uint32(nil), shuffled[:5]...)

		bestSeq, bestScore := searchDeepOpeningLine(ctx, env, shuffled, deckExtra, oppDummy, lookup, opts.BeamWidth, opts.BranchFactor, opts.MaxDepth, uint64(opts.Seed)+uint64(h)*9973)
		if len(bestSeq) < 2 || bestScore <= 0 {
			continue
		}
		sig := strings.Join(bestSeq, ">")
		agg, exists := merged[sig]
		if !exists {
			minimal := minimalRequiredCardsForLine(openingHand, bestSeq)
			reqMap := make(map[uint32]int, len(minimal))
			for _, c := range minimal {
				reqMap[c]++
			}
			merged[sig] = &lineAgg{
				required: reqMap,
				actions:  bestSeq,
				best:     bestScore,
				hits:     1,
			}
		} else {
			// Intersect required starter cards across hands that achieved the same line,
			// isolating the true minimal starter combination.
			handCounts := make(map[uint32]int, 5)
			for _, c := range minimalRequiredCardsForLine(openingHand, bestSeq) {
				handCounts[c]++
			}
			for code, cnt := range agg.required {
				if hc := handCounts[code]; hc < cnt {
					if hc == 0 {
						delete(agg.required, code)
					} else {
						agg.required[code] = hc
					}
				}
			}
			if bestScore > agg.best {
				agg.best = bestScore
			}
			agg.hits++
		}
	}

	lines := make([]ComboLine, 0, len(merged))
	for _, agg := range merged {
		var req []uint32
		for code, cnt := range agg.required {
			for k := 0; k < cnt; k++ {
				req = append(req, code)
			}
		}
		sort.Slice(req, func(i, j int) bool { return req[i] < req[j] })
		lines = append(lines, ComboLine{
			RequiredCards: req,
			Actions:       agg.actions,
			EndboardScore: math.Round(agg.best*100) / 100,
			Hits:          agg.hits,
		})
	}
	sort.Slice(lines, func(i, j int) bool {
		if lines[i].EndboardScore != lines[j].EndboardScore {
			return lines[i].EndboardScore > lines[j].EndboardScore
		}
		return lines[i].Hits > lines[j].Hits
	})
	if len(lines) > opts.MaxLines {
		lines = lines[:opts.MaxLines]
	}

	return &ComboBook{
		Version:     1,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		DeckName:    opts.DeckName,
		HandsSample: opts.Hands,
		Lines:       lines,
	}, nil
}

func searchDeepOpeningLine(
	ctx context.Context,
	env *ocgcore.Env,
	mainDeck, extraDeck, oppDeck []uint32,
	lookup *CardLookup,
	beamWidth, branchFactor, maxDepth int,
	seed uint64,
) ([]string, float64) {
	cfg := ocgcore.DuelConfig{
		Seed:      [4]uint64{seed, seed ^ 0x9e3779b97f4a7c15, seed + 17, seed * 31},
		Flags:     protocol.DuelModeMR5,
		LP:        [2]uint32{8000, 8000},
		StartHand: [2]uint32{5, 5},
		DrawCount: [2]uint32{1, 1},
		MainDeck:  [2][]uint32{mainDeck, oppDeck},
		ExtraDeck: [2][]uint32{extraDeck, nil},
	}

	evalPrefix := func(idleKeys []string) (score float64, nextKeys []string, ok bool) {
		if ctx.Err() != nil {
			return 0, nil, false
		}
		duel, err := env.NewDuel(cfg)
		if err != nil {
			return 0, nil, false
		}
		defer duel.Close()

		st := state.NewBoardState()
		dialect := duel.ProtocolDialect()
		stepIdx := 0

		for guard := 0; guard < 120; guard++ {
			res, err := duel.Step()
			if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
				return 0, nil, false
			}
			_ = st.ApplyBatchWithDialect(res.Messages, dialect)
			if res.Status == ocgcore.StatusEnd || st.Turn > 1 {
				return ScoreBoard(st, 0, lookup), nil, true
			}
			prompt, hasPrompt := extractLastPromptWithDialect(res.Messages, dialect)
			if !hasPrompt || prompt == nil {
				continue
			}
			if prompt.Player()&0x1 == 1 {
				// Opponent passes all prompts during Turn-1 solitaire combo compilation.
				resp := passOrDefaultResponse(prompt, st, lookup)
				if err := duel.Respond(resp); err != nil {
					return 0, nil, false
				}
				continue
			}
			idle, isIdle := prompt.(*protocol.SelectIdleCmdPrompt)
			if isIdle && st.Phase == protocol.PhaseMain1 {
				resps, err := LegalResponsesForSearch(idle, st, lookup)
				if err != nil || len(resps) == 0 {
					return ScoreBoard(st, 0, lookup), nil, true
				}
				if stepIdx < len(idleKeys) {
					want := idleKeys[stepIdx]
					var chosen []byte
					for _, r := range resps {
						if canonicalActionKey(idle, r) == want {
							chosen = r
							break
						}
					}
					if chosen == nil {
						return 0, nil, false
					}
					stepIdx++
					if err := duel.Respond(chosen); err != nil {
						return 0, nil, false
					}
					continue
				}
				// Reached frontier: rank non-phase-transition idle candidates.
				type cand struct {
					key   string
					score float64
				}
				var cands []cand
				seen := make(map[string]bool, len(resps))
				for _, r := range resps {
					if isIdlePhaseTransition(r) {
						continue
					}
					k := canonicalActionKey(idle, r)
					if seen[k] {
						continue
					}
					seen[k] = true
					cands = append(cands, cand{key: k, score: ScorePromptAction(idle, r, st, lookup)})
				}
				sort.Slice(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
				limit := branchFactor
				if limit > len(cands) {
					limit = len(cands)
				}
				out := make([]string, limit)
				for i := 0; i < limit; i++ {
					out[i] = cands[i].key
				}
				return ScoreBoard(st, 0, lookup), out, true
			}
			// Non-idle prompt (SelectCard, SelectPlace, SelectChain, etc.): pick best tactical choice.
			resps, err := LegalResponsesForSearch(prompt, st, lookup)
			if err != nil || len(resps) == 0 {
				return 0, nil, false
			}
			bestR := resps[0]
			bestS := ScorePromptAction(prompt, bestR, st, lookup)
			for _, r := range resps[1:] {
				if s := ScorePromptAction(prompt, r, st, lookup); s > bestS {
					bestS = s
					bestR = r
				}
			}
			if err := duel.Respond(bestR); err != nil {
				return 0, nil, false
			}
		}
		return ScoreBoard(st, 0, lookup), nil, true
	}

	type node struct {
		keys  []string
		score float64
		next  []string
	}
	baseScore, rootNext, ok := evalPrefix(nil)
	if !ok || len(rootNext) == 0 {
		return nil, baseScore
	}
	frontier := []node{{keys: nil, score: baseScore, next: rootNext}}
	var bestKeys []string
	bestScore := baseScore

	for depth := 0; depth < maxDepth && len(frontier) > 0 && ctx.Err() == nil; depth++ {
		var nextFrontier []node
		for _, fn := range frontier {
			for _, k := range fn.next {
				seq := make([]string, len(fn.keys)+1)
				copy(seq, fn.keys)
				seq[len(fn.keys)] = k
				sc, nx, ok := evalPrefix(seq)
				if !ok {
					continue
				}
				if sc > bestScore {
					bestScore = sc
					bestKeys = seq
				}
				if len(nx) > 0 {
					nextFrontier = append(nextFrontier, node{keys: seq, score: sc, next: nx})
				}
			}
		}
		sort.Slice(nextFrontier, func(i, j int) bool { return nextFrontier[i].score > nextFrontier[j].score })
		if len(nextFrontier) > beamWidth {
			nextFrontier = nextFrontier[:beamWidth]
		}
		frontier = nextFrontier
	}
	return bestKeys, bestScore
}

func passOrDefaultResponse(p protocol.Prompt, st *state.BoardState, lookup *CardLookup) []byte {
	switch p.(type) {
	case *protocol.SelectChainPrompt:
		return protocol.EncodeI32Response(-1)
	case *protocol.SelectYesNoPrompt, *protocol.SelectEffectYNPrompt:
		return protocol.EncodeI32Response(0)
	}
	resps, err := LegalResponsesForSearch(p, st, lookup)
	if err == nil && len(resps) > 0 {
		return resps[0]
	}
	return protocol.EncodeI32Response(0)
}

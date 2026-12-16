package search

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"sync"
	"time"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// Config controls the time-budgeted parallel ISMCTS / heuristic search engine.
type Config struct {
	ThinkBudget     time.Duration
	MaxRolloutDepth int
	ExplorationC    float64
	MaxCandidates   int
	Seed            uint64
}

// SearchResult reports the selected response and search telemetry.
type SearchResult struct {
	Response    []byte
	Score       float64
	Simulations int
	Elapsed     time.Duration
}

// Engine executes time-budgeted parallel ISMCTS over an ocgcore.WorkerPool.
type Engine struct {
	pool   *ocgcore.WorkerPool
	lookup *CardLookup
	cfg    Config
}

func NewEngine(pool *ocgcore.WorkerPool, lookup *CardLookup, cfg Config) *Engine {
	if cfg.ThinkBudget <= 0 {
		cfg.ThinkBudget = 300 * time.Millisecond
	}
	if cfg.MaxRolloutDepth <= 0 {
		cfg.MaxRolloutDepth = 16
	}
	if cfg.ExplorationC <= 0 {
		cfg.ExplorationC = 1.414
	}
	if cfg.MaxCandidates <= 0 {
		cfg.MaxCandidates = 12
	}
	if cfg.Seed == 0 {
		cfg.Seed = 0x517cc1b727220a95
	}
	return &Engine{pool: pool, lookup: lookup, cfg: cfg}
}

type scoredAction struct {
	resp  []byte
	prior float64
}

type armStat struct {
	visits int
	sumVal float64
}

// ChooseAction picks the highest-value legal response for prompt within ThinkBudget.
// When replayCfg != nil and pool != nil, runs root-parallelized UCB1 ISMCTS via deterministic Duel.Replay.
// When replayCfg == nil (live remote EDOPro TCP session), selects via tactical priors over legal responses.
func (e *Engine) ChooseAction(
	ctx context.Context,
	st *state.BoardState,
	prompt protocol.Prompt,
	replayCfg *ocgcore.DuelConfig,
	actionLog [][]byte,
) (SearchResult, error) {
	start := time.Now()
	var decl []protocol.DeclarableCard
	if e.lookup != nil {
		decl = e.lookup.Declarable
	}
	resps, err := protocol.LegalResponses(prompt, decl)
	if err != nil {
		return SearchResult{}, err
	}
	if len(resps) == 1 {
		return SearchResult{
			Response: resps[0],
			Elapsed:  time.Since(start),
		}, nil
	}

	// Score all legal actions with tactical heuristic priors.
	cands := make([]scoredAction, len(resps))
	for i, r := range resps {
		cands[i] = scoredAction{
			resp:  r,
			prior: ScorePromptAction(prompt, r, st, e.lookup),
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		return cands[i].prior > cands[j].prior
	})

	// If no local replay simulation is available or budget is tiny, return best heuristic action immediately.
	if e.pool == nil || replayCfg == nil || e.cfg.ThinkBudget < 5*time.Millisecond {
		return SearchResult{
			Response: cands[0].resp,
			Score:    cands[0].prior,
			Elapsed:  time.Since(start),
		}, nil
	}

	// Keep top MaxCandidates actions for root ISMCTS expansion.
	if len(cands) > e.cfg.MaxCandidates {
		cands = cands[:e.cfg.MaxCandidates]
	}

	// Convert priors into normalized softmax probabilities for PUCT exploration.
	priors := softmaxPriors(cands)

	searchCtx, cancel := context.WithTimeout(ctx, e.cfg.ThinkBudget)
	defer cancel()

	var (
		mu       sync.Mutex
		stats    = make([]armStat, len(cands))
		totalSim int
	)

	perspective := prompt.Player() & 0x1
	baseLogLen := len(actionLog)
	workers := 4
	if e.cfg.ThinkBudget >= 150*time.Millisecond {
		workers = 8
	}

	_ = e.pool.RunParallel(searchCtx, workers, func(wCtx context.Context, env *ocgcore.Env, workerIdx int) error {
		rng := rand.New(rand.NewSource(int64(e.cfg.Seed) + int64(workerIdx+1)*7919 + time.Now().UnixNano()))
		localLog := make([][]byte, baseLogLen+1)
		copy(localLog, actionLog)

		for simIdx := 0; wCtx.Err() == nil; simIdx++ {
			// Select candidate arm via PUCT
			mu.Lock()
			armIdx := selectArmPUCT(stats, priors, totalSim, e.cfg.ExplorationC)
			mu.Unlock()

			// Determinize hidden deck order for opponent (and unseen self deck) while preserving prefix replay if possible.
			// Note: Replay requires the exact seed + decks that produced actionLog up to baseLogLen.
			cfgCopy := *replayCfg
			// Perturb future RNG subtly via rollout policy; exact prefix uses replayCfg so actionLog replays cleanly.
			localLog[baseLogLen] = cands[armIdx].resp

			val, ok := e.runRollout(wCtx, env, cfgCopy, localLog, perspective, rng)
			if !ok {
				continue
			}

			mu.Lock()
			stats[armIdx].visits++
			stats[armIdx].sumVal += val
			totalSim++
			mu.Unlock()
		}
		return nil
	})

	// Pick best arm by combined normalized MCTS mean + small prior tie-breaker.
	bestIdx := 0
	bestScore := math.Inf(-1)
	if totalSim == 0 {
		return SearchResult{
			Response: cands[0].resp,
			Score:    cands[0].prior,
			Elapsed:  time.Since(start),
		}, nil
	}
	for i := range cands {
		if stats[i].visits == 0 {
			continue
		}
		mean := stats[i].sumVal / float64(stats[i].visits)
		combined := mean + 0.05*cands[i].prior
		if combined > bestScore {
			bestScore = combined
			bestIdx = i
		}
	}

	return SearchResult{
		Response:    cands[bestIdx].resp,
		Score:       bestScore,
		Simulations: totalSim,
		Elapsed:     time.Since(start),
	}, nil
}

func (e *Engine) runRollout(
	ctx context.Context,
	env *ocgcore.Env,
	cfg ocgcore.DuelConfig,
	prefixLog [][]byte,
	perspective uint8,
	rng *rand.Rand,
) (float64, bool) {
	duel, err := env.NewDuel(cfg)
	if err != nil {
		return 0, false
	}
	defer duel.Close()

	res, err := duel.Replay(prefixLog)
	if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
		return 0, false
	}

	simState := state.NewBoardState()
	_ = simState.ApplyBatch(res.Messages)

	var decl []protocol.DeclarableCard
	if e.lookup != nil {
		decl = e.lookup.Declarable
	}

	for depth := 0; depth < e.cfg.MaxRolloutDepth; depth++ {
		if ctx.Err() != nil {
			break
		}
		if res.Status == ocgcore.StatusEnd {
			simState.Winner = int8(res.Winner)
			simState.WinReason = res.WinReason
			return ScoreBoard(simState, perspective, e.lookup), true
		}
		if res.Status != ocgcore.StatusAwaiting {
			return 0, false
		}

		frames, err := protocol.SplitCoreBatch(res.Messages)
		if err != nil {
			return 0, false
		}
		var promptFrame *protocol.RawMsg
		for i := len(frames) - 1; i >= 0; i-- {
			if protocol.IsPromptMsgType(frames[i].Type) {
				promptFrame = &frames[i]
				break
			}
		}
		if promptFrame == nil {
			return 0, false
		}
		pr, err := protocol.ParsePrompt(*promptFrame)
		if err != nil {
			return 0, false
		}
		resps, err := protocol.LegalResponses(pr, decl)
		if err != nil || len(resps) == 0 {
			return 0, false
		}

		// Epsilon-greedy tactical rollout policy (85% greedy heuristic, 15% random exploration)
		var choice []byte
		if len(resps) == 1 || rng.Float64() < 0.15 {
			choice = resps[rng.Intn(len(resps))]
		} else {
			best := math.Inf(-1)
			for _, r := range resps {
				sc := ScorePromptAction(pr, r, simState, e.lookup)
				if sc > best {
					best = sc
					choice = r
				}
			}
		}

		if err := duel.Respond(choice); err != nil {
			return 0, false
		}
		res, err = duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry {
			return 0, false
		}
		_ = simState.ApplyBatch(res.Messages)
	}

	if res.Status == ocgcore.StatusEnd {
		simState.Winner = int8(res.Winner)
		simState.WinReason = res.WinReason
	} else {
		_ = simState.SyncFromDuel(duel)
	}
	return ScoreBoard(simState, perspective, e.lookup), true
}

func softmaxPriors(cands []scoredAction) []float64 {
	priors := make([]float64, len(cands))
	if len(cands) == 0 {
		return priors
	}
	maxP := cands[0].prior
	for _, c := range cands[1:] {
		if c.prior > maxP {
			maxP = c.prior
		}
	}
	sum := 0.0
	for i, c := range cands {
		v := math.Exp((c.prior - maxP) / 3.0)
		priors[i] = v
		sum += v
	}
	if sum == 0 {
		u := 1.0 / float64(len(cands))
		for i := range priors {
			priors[i] = u
		}
		return priors
	}
	for i := range priors {
		priors[i] /= sum
	}
	return priors
}

func selectArmPUCT(stats []armStat, priors []float64, total int, c float64) int {
	// Visit every candidate at least once first.
	for i := range stats {
		if stats[i].visits == 0 {
			return i
		}
	}
	sqrtN := math.Sqrt(float64(total + 1))
	bestIdx := 0
	bestU := math.Inf(-1)
	for i := range stats {
		q := stats[i].sumVal / float64(stats[i].visits)
		// Scale Q smoothly into [-1, 1] via tanh so exploration term stays balanced across board scores
		qNorm := math.Tanh(q / 25.0)
		u := qNorm + c*priors[i]*sqrtN/float64(1+stats[i].visits)
		if u > bestU {
			bestU = u
			bestIdx = i
		}
	}
	return bestIdx
}

// String summary helper for logging.
func (r SearchResult) String() string {
	return fmt.Sprintf("sims=%d score=%.2f elapsed=%s", r.Simulations, r.Score, r.Elapsed.Round(time.Millisecond))
}

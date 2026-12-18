package search

import (
	"math"
	"math/rand"
)

// SelfPlayEvalFunc evaluates a candidate (Config, EvalWeights) pair via headless self-play
// and returns a fitness score in [0, 1] (typically match win rate).
type SelfPlayEvalFunc func(cfg Config, w *EvalWeights) float64

// SPSAConfig controls Simultaneous Perturbation Stochastic Approximation tuning.
type SPSAConfig struct {
	Iterations int
	A          float64 // Step size numerator (default 0.15)
	C          float64 // Perturbation magnitude (default 0.08)
	Alpha      float64 // Step decay exponent (default 0.602)
	Gamma      float64 // Perturbation decay exponent (default 0.101)
	StabilityA float64 // Stability constant A (default 2.0)
	TuneEval   bool    // Also perturb EvalWeights alongside search hyperparameters
	Seed       int64
}

// SPSAResult reports the best configuration and weights discovered by SPSA.
type SPSAResult struct {
	BestConfig  Config
	BestWeights *EvalWeights
	BestScore   float64
	History     []float64
}

// OptimizeSPSA tunes search.Config hyperparameters (and optionally EvalWeights) directly
// against noisy self-play win-rate evaluations using SPSA.
func OptimizeSPSA(baseCfg Config, baseW *EvalWeights, spsaCfg SPSAConfig, evalFn SelfPlayEvalFunc) SPSAResult {
	if spsaCfg.Iterations <= 0 {
		spsaCfg.Iterations = 12
	}
	if spsaCfg.A <= 0 {
		spsaCfg.A = 0.15
	}
	if spsaCfg.C <= 0 {
		spsaCfg.C = 0.08
	}
	if spsaCfg.Alpha <= 0 {
		spsaCfg.Alpha = 0.602
	}
	if spsaCfg.Gamma <= 0 {
		spsaCfg.Gamma = 0.101
	}
	if spsaCfg.StabilityA <= 0 {
		spsaCfg.StabilityA = 2.0
	}
	if baseW == nil {
		baseW = DefaultEvalWeights()
	}

	rng := rand.New(rand.NewSource(spsaCfg.Seed))

	// Parameter vector: [ExplorationC, PWConstant, PWExponent, SmoothUCTGamma] + optional EvalWeights scales.
	const numSearchParams = 4
	dim := numSearchParams
	if spsaCfg.TuneEval {
		dim += NumEvalFeatures
	}

	theta := make([]float64, dim)
	lo := make([]float64, dim)
	hi := make([]float64, dim)

	expC := baseCfg.ExplorationC
	if expC <= 0 {
		expC = 1.414
	}
	pwC := baseCfg.PWConstant
	if pwC <= 0 {
		pwC = 2.5
	}
	pwE := baseCfg.PWExponent
	if pwE <= 0 {
		pwE = 0.5
	}
	smoothG := baseCfg.SmoothUCTGamma
	if smoothG <= 0 {
		smoothG = defaultSmoothUCTGamma
	}

	theta[0], lo[0], hi[0] = expC, 0.5, 3.0
	theta[1], lo[1], hi[1] = pwC, 1.0, 5.0
	theta[2], lo[2], hi[2] = pwE, 0.25, 0.85
	theta[3], lo[3], hi[3] = smoothG, 0.0, 0.40
	for i := numSearchParams; i < dim; i++ {
		theta[i] = 1.0 // multiplicative scale on baseW.Weights[i-numSearchParams]
		lo[i] = 0.35
		hi[i] = 2.25
	}

	materialize := func(vec []float64) (Config, *EvalWeights) {
		cfg := baseCfg
		cfg.ExplorationC = vec[0]
		cfg.PWConstant = vec[1]
		cfg.PWExponent = vec[2]
		cfg.SmoothUCTGamma = vec[3]
		wCopy := *baseW
		if spsaCfg.TuneEval {
			for j := 0; j < NumEvalFeatures; j++ {
				wCopy.Weights[j] = baseW.Weights[j] * vec[numSearchParams+j]
			}
		}
		return cfg, &wCopy
	}

	clampVec := func(vec []float64) {
		for i := range vec {
			if vec[i] < lo[i] {
				vec[i] = lo[i]
			} else if vec[i] > hi[i] {
				vec[i] = hi[i]
			}
		}
	}

	bestCfg, bestW := materialize(theta)
	bestScore := evalFn(bestCfg, bestW)
	history := make([]float64, 0, spsaCfg.Iterations+1)
	history = append(history, bestScore)

	delta := make([]float64, dim)
	plus := make([]float64, dim)
	minus := make([]float64, dim)

	for k := 1; k <= spsaCfg.Iterations; k++ {
		ak := spsaCfg.A / math.Pow(float64(k)+spsaCfg.StabilityA, spsaCfg.Alpha)
		ck := spsaCfg.C / math.Pow(float64(k), spsaCfg.Gamma)

		for i := 0; i < dim; i++ {
			if rng.Intn(2) == 0 {
				delta[i] = -1.0
			} else {
				delta[i] = 1.0
			}
			span := hi[i] - lo[i]
			plus[i] = theta[i] + ck*span*delta[i]
			minus[i] = theta[i] - ck*span*delta[i]
		}
		clampVec(plus)
		clampVec(minus)

		cfgP, wP := materialize(plus)
		cfgM, wM := materialize(minus)
		yPlus := evalFn(cfgP, wP)
		yMinus := evalFn(cfgM, wM)

		if yPlus > bestScore {
			bestScore = yPlus
			bestCfg, bestW = cfgP, wP
		}
		if yMinus > bestScore {
			bestScore = yMinus
			bestCfg, bestW = cfgM, wM
		}

		diff := yPlus - yMinus
		for i := 0; i < dim; i++ {
			span := hi[i] - lo[i]
			if ck*span <= 1e-9 {
				continue
			}
			grad := diff / (2.0 * ck * delta[i])
			theta[i] += ak * span * grad
		}
		clampVec(theta)
		history = append(history, bestScore)
	}

	return SPSAResult{
		BestConfig:  bestCfg,
		BestWeights: bestW,
		BestScore:   bestScore,
		History:     history,
	}
}

// NTBEAConfig controls the N-Tuple Bandit Evolutionary Algorithm over discrete search parameter grids.
type NTBEAConfig struct {
	Iterations   int
	Neighbors    int     // Candidate mutations evaluated per iteration against the UCB bandit model (default 24)
	ExplorationK float64 // UCB exploration constant k (default 1.0)
	Seed         int64
}

// NTBEAResult reports the best discrete hyperparameter tuple discovered by NTBEA.
type NTBEAResult struct {
	BestConfig Config
	BestScore  float64
	Evaluated  int
}

type ntbeaStat struct {
	visits int
	sum    float64
}

// OptimizeNTBEA searches over discrete ISMCTS/RHEA hyperparameter combinations using
// 1-tuple and 2-tuple UCB bandit models, requiring far fewer match evaluations than grid search.
func OptimizeNTBEA(baseCfg Config, baseW *EvalWeights, cfg NTBEAConfig, evalFn SelfPlayEvalFunc) NTBEAResult {
	if cfg.Iterations <= 0 {
		cfg.Iterations = 16
	}
	if cfg.Neighbors <= 0 {
		cfg.Neighbors = 24
	}
	if cfg.ExplorationK <= 0 {
		cfg.ExplorationK = 1.0
	}
	if baseW == nil {
		baseW = DefaultEvalWeights()
	}

	rng := rand.New(rand.NewSource(cfg.Seed))

	// Discrete search space dimensions:
	// 0: ExplorationC, 1: PWConstant, 2: PWExponent, 3: BeamWidth, 4: SmoothUCTGamma, 5: RHEAGenerations
	gridExpC := []float64{0.8, 1.15, 1.414, 1.85, 2.3}
	gridPWC := []float64{1.8, 2.5, 3.2, 4.0}
	gridPWE := []float64{0.35, 0.50, 0.65}
	gridBeam := []int{2, 3, 4}
	gridSmooth := []float64{0.0, 0.10, 0.15, 0.25}
	gridRHEA := []int{-1, 4, 6, 8}
	dims := [6]int{len(gridExpC), len(gridPWC), len(gridPWE), len(gridBeam), len(gridSmooth), len(gridRHEA)}

	toConfig := func(idx [6]int) Config {
		c := baseCfg
		c.ExplorationC = gridExpC[idx[0]]
		c.PWConstant = gridPWC[idx[1]]
		c.PWExponent = gridPWE[idx[2]]
		c.BeamWidth = gridBeam[idx[3]]
		c.SmoothUCTGamma = gridSmooth[idx[4]]
		c.RHEAGenerations = gridRHEA[idx[5]]
		return c
	}

	type tuple1Key struct{ d, v int }
	type tuple2Key struct{ d1, v1, d2, v2 int }
	t1 := make(map[tuple1Key]ntbeaStat, 32)
	t2 := make(map[tuple2Key]ntbeaStat, 128)
	totalEval := 0

	record := func(idx [6]int, score float64) {
		totalEval++
		for d := 0; d < 6; d++ {
			k1 := tuple1Key{d, idx[d]}
			s1 := t1[k1]
			s1.visits++
			s1.sum += score
			t1[k1] = s1
			for d2 := d + 1; d2 < 6; d2++ {
				k2 := tuple2Key{d, idx[d], d2, idx[d2]}
				s2 := t2[k2]
				s2.visits++
				s2.sum += score
				t2[k2] = s2
			}
		}
	}

	ucbModel := func(idx [6]int) float64 {
		sumU := 0.0
		count := 0.0
		logN := math.Log(float64(totalEval + 1))
		for d := 0; d < 6; d++ {
			s1 := t1[tuple1Key{d, idx[d]}]
			if s1.visits == 0 {
				sumU += 1.0 + cfg.ExplorationK
			} else {
				sumU += (s1.sum / float64(s1.visits)) + cfg.ExplorationK*math.Sqrt(logN/float64(s1.visits))
			}
			count++
			for d2 := d + 1; d2 < 6; d2++ {
				s2 := t2[tuple2Key{d, idx[d], d2, idx[d2]}]
				if s2.visits == 0 {
					sumU += 1.0 + cfg.ExplorationK
				} else {
					sumU += (s2.sum / float64(s2.visits)) + cfg.ExplorationK*math.Sqrt(logN/float64(s2.visits))
				}
				count++
			}
		}
		return sumU / count
	}

	// Start from default center point.
	cur := [6]int{2, 1, 1, 1, 2, 2}
	bestIdx := cur
	bestScore := evalFn(toConfig(cur), baseW)
	record(cur, bestScore)

	for iter := 1; iter < cfg.Iterations; iter++ {
		var bestCand [6]int
		bestModelU := math.Inf(-1)
		for n := 0; n < cfg.Neighbors; n++ {
			cand := cur
			// Mutate 1 or 2 dimensions.
			muts := 1
			if rng.Float64() < 0.35 {
				muts = 2
			}
			for m := 0; m < muts; m++ {
				d := rng.Intn(6)
				cand[d] = rng.Intn(dims[d])
			}
			u := ucbModel(cand) + rng.Float64()*1e-4
			if u > bestModelU {
				bestModelU = u
				bestCand = cand
			}
		}
		score := evalFn(toConfig(bestCand), baseW)
		record(bestCand, score)
		if score > bestScore {
			bestScore = score
			bestIdx = bestCand
			cur = bestCand
		}
	}

	return NTBEAResult{
		BestConfig: toConfig(bestIdx),
		BestScore:  bestScore,
		Evaluated:  totalEval,
	}
}

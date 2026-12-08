package subconscious

import (
	"math"
	"math/rand/v2"
	"testing"

	"gonum.org/v1/gonum/optimize"
	"gonum.org/v1/gonum/stat"
)

func TestCensoredArmMeanVarianceMatchesIndependentEstimatorSpread(t *testing.T) {
	const n, replicates = 256, 1000
	rng := rand.New(rand.NewPCG(81, 24))
	estimates := make([]float64, replicates)
	reportedVariance := 0.0
	for rep := range replicates {
		values, censored := make([]float64, n), make([]bool, n)
		complete, sum, sumSquares := 0.0, 0.0, 0.0
		for i := range n {
			value := rng.NormFloat64()
			if value >= 0 {
				censored[i] = true
			} else {
				values[i] = value
				complete++
				sum += value
				sumSquares += value * value
			}
		}
		_, variance, ok := censoredNormalVariance(values, censored)
		if !ok {
			t.Fatalf("replicate %d: censored arm variance unavailable", rep)
		}
		reportedVariance += variance
		// The reference is the spread of independent likelihood fits, not likelihood curvature.
		fit, err := optimize.Minimize(optimize.Problem{Func: func(x []float64) float64 {
			mu, sigma := x[0], math.Exp(x[1])
			return complete*x[1] + (sumSquares-2*mu*sum+complete*mu*mu)/(2*sigma*sigma) -
				(n-complete)*math.Log(0.5*math.Erfc(-mu/(sigma*math.Sqrt2)))
		}}, []float64{0, 0}, &optimize.Settings{
			FuncEvaluations: 1000,
			MajorIterations: 500,
			Converger:       &optimize.FunctionConverge{Absolute: 1e-10, Relative: 1e-10, Iterations: 20},
		}, &optimize.NelderMead{})
		if err != nil {
			t.Fatalf("replicate %d: independent fit: %v", rep, err)
		}
		if fit.Status.Early() || math.IsNaN(fit.F) || math.IsInf(fit.F, 0) {
			t.Fatalf("replicate %d: independent fit did not converge: %s, likelihood %v", rep, fit.Status, fit.F)
		}
		estimates[rep] = fit.X[0] + math.Exp(2*fit.X[1])*n/(2*(n-1))
		if math.IsNaN(estimates[rep]) || math.IsInf(estimates[rep], 0) {
			t.Fatalf("replicate %d: independent log-dollar mean is %v", rep, estimates[rep])
		}
	}
	reportedVariance /= replicates
	empiricalVariance := stat.Variance(estimates, nil)
	ratio := reportedVariance / empiricalVariance
	if !(empiricalVariance > 0) || math.IsNaN(ratio) || math.Abs(ratio-1) > 0.20 {
		t.Fatalf("censored arm-mean variance %g, independent estimator spread %g (ratio %.3f); want within 20%%, without counting censored rows as full observations", reportedVariance, empiricalVariance, ratio)
	}
}

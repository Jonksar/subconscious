package subconscious

// The Bayesian bootstrap (Rubin 1981, "The Bayesian Bootstrap", Ann. Statist.
// 9(1)): the posterior of a population mean under a Dirichlet(1, ..., 1) model
// on the observed values. Each draw weights the values by independent standard
// exponentials, which normalised are Dirichlet(1, ..., 1).

import "math/rand/v2"

type bayesianBootstrap struct{ rng *rand.Rand }

// means returns n posterior draws of the mean of m values. value(j, i) is value
// i in draw j, so values may themselves carry posterior uncertainty (multiple
// imputation inside the bootstrap, Rubin 1987); draw j uses one fresh weight
// vector.
func (b bayesianBootstrap) means(n, m int, value func(j, i int) float64) []float64 {
	out := make([]float64, n)
	for j := range out {
		total, weighted := 0.0, 0.0
		for i := range m {
			w := b.rng.ExpFloat64()
			total += w
			weighted += w * value(j, i)
		}
		out[j] = weighted / total
	}
	return out
}

func (b bayesianBootstrap) predictive(groups [][]float64) []float64 {
	out := make([]float64, len(groups[0]))
	for j := range out {
		out[j] = groups[b.rng.IntN(len(groups))][j]
	}
	return out
}

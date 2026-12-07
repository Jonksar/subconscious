package subconscious

// The Bayesian bootstrap (Rubin 1981, "The Bayesian Bootstrap", Ann. Statist.
// 9(1)): the posterior of a population mean under a Dirichlet(1, ..., 1) model
// on the observed values. Each draw weights the values by independent standard
// exponentials, which normalised are Dirichlet(1, ..., 1).

import "math/rand/v2"

type bayesianBootstrap struct{ rng *rand.Rand }

// means returns n posterior draws of the mean of values.
func (b bayesianBootstrap) means(values []float64, n int) []float64 {
	out := make([]float64, n)
	for j := range out {
		total, weighted := 0.0, 0.0
		for _, v := range values {
			w := b.rng.ExpFloat64()
			total += w
			weighted += w * v
		}
		out[j] = weighted / total
	}
	return out
}

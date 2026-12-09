package subconscious

// Building blocks of the log densities in multilevel.go and logistic.go: a named
// layout of the unconstrained parameter vector, prior terms with their
// gradients, and numerically stable link functions.

import "math"

type paramLayout struct {
	names []string
	off   map[string]int
	size  map[string]int
	dim   int
}

func (l *paramLayout) add(name string, n int) int {
	if l.off == nil {
		l.off, l.size = map[string]int{}, map[string]int{}
	}
	off := l.dim
	l.names = append(l.names, name)
	l.off[name], l.size[name] = off, n
	l.dim += n
	return off
}

// normalPrior adds a N(mean, sd) log density on q[o] and its gradient.
func normalPrior(q, g []float64, o int, mean, sd float64) float64 {
	d := q[o] - mean
	g[o] -= d / (sd * sd)
	return -0.5 * d * d / (sd * sd)
}

// zPrior adds standard normal log densities on q[o:o+n], the non-centred
// parameterisation's raw terms (Papaspiliopoulos, Roberts and Sköld 2007).
func zPrior(q, g []float64, o, n int) float64 {
	lp := 0.0
	for i := o; i < o+n; i++ {
		lp -= 0.5 * q[i] * q[i]
		g[i] -= q[i]
	}
	return lp
}

// halfNormalLogSD is a half-normal(scale) prior on sd = exp(q[o]), Jacobian included.
func halfNormalLogSD(q, g []float64, o int, scale float64) float64 {
	sd := math.Exp(q[o])
	r := sd * sd / (scale * scale)
	g[o] += 1 - r
	return -0.5*r + q[o]
}

func sigmoid(x float64) float64 {
	if x >= 0 {
		return 1 / (1 + math.Exp(-x))
	}
	e := math.Exp(x)
	return e / (1 + e)
}

func log1pExp(x float64) float64 {
	if x > 35 {
		return x
	}
	return math.Log1p(math.Exp(x))
}

// logPhiAndHazard returns log Φ(x) and φ(x)/Φ(x) for the standard normal.
func logPhiAndHazard(x float64) (float64, float64) {
	if x > -30 {
		p := 0.5 * math.Erfc(-x/math.Sqrt2)
		return math.Log(p), math.Exp(-0.5*x*x) / math.Sqrt(2*math.Pi) / p
	}
	// Asymptotic series for the far lower tail.
	x2 := x * x
	series := 1 - 1/x2 + 3/(x2*x2) - 15/(x2*x2*x2)
	logP := -0.5*x2 - math.Log(-x) - 0.5*math.Log(2*math.Pi) + math.Log(series)
	return logP, -x / series
}

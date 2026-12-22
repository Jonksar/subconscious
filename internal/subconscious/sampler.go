package subconscious

// Hamiltonian Monte Carlo: the No-U-Turn sampler (Hoffman and Gelman 2014, "The
// No-U-Turn Sampler", JMLR 15) with multinomial trajectory sampling (Betancourt
// 2017), dual-averaging step size and a diagonal mass matrix adapted in Stan's
// expanding windows, following Stan's base_nuts. Gradients come from the target;
// nothing here differentiates numerically. Every chain owns its random stream,
// derived from the fit seed and the chain number, so the same target, seed and
// settings give byte-identical draws on one platform. runTarget turns draws into
// named quantities and gates them on divergences, R-hat and effective sample
// size (Vehtari et al. 2021).

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"

	"gonum.org/v1/gonum/stat/distuv"
)

const (
	maxRhat = 1.01
	minESS  = 400 // bulk and tail effective sample size every reported quantity needs
)

// logDensity is an unnormalised log posterior over an unconstrained vector.
// logp writes the gradient into grad and returns the log density.
type logDensity interface {
	dim() int
	logp(q, grad []float64) float64
}

type samplerOptions struct {
	chains, warmup, draws int
	targetAccept          float64
	maxDepth              int
	seed                  uint64
	stream                uint64  // separates the samplers of one fit
	fixedStep             float64 // > 0: use this step size and adapt nothing (tests)
}

type chainResult struct {
	draws       [][]float64 // draws × dim, after warm-up
	divergences int         // after warm-up
	meanAccept  float64     // mean acceptance statistic after warm-up
	stepSize    float64
}

// sampleChains runs the chains in parallel. newTarget gives each chain its own
// target, so targets may keep scratch buffers. init fills a starting point.
func sampleChains(newTarget func() logDensity, init func(rng *rand.Rand, q []float64), opt samplerOptions) ([]chainResult, error) {
	results := make([]chainResult, opt.chains)
	errs := make([]error, opt.chains)
	var wait sync.WaitGroup
	for c := range opt.chains {
		wait.Add(1)
		go func() {
			defer wait.Done()
			rng := rand.New(rand.NewPCG(opt.seed, opt.stream*1_000_003+uint64(c)+1))
			ch := newChain(newTarget(), rng, opt)
			init(rng, ch.z.q)
			results[c], errs[c] = ch.run()
		}()
	}
	wait.Wait()
	return results, errors.Join(errs...)
}

// phase is one point in phase space.
type phase struct {
	q, p, g []float64
	lp      float64
}

func newPhase(d int) phase {
	return phase{q: make([]float64, d), p: make([]float64, d), g: make([]float64, d)}
}

func (s *phase) set(o *phase) {
	copy(s.q, o.q)
	copy(s.p, o.p)
	copy(s.g, o.g)
	s.lp = o.lp
}

// level holds the temporaries of one tree depth, so building a tree allocates nothing.
type level struct {
	proposal                                   phase
	pInitEnd, pSharpInitEnd, rhoInit           []float64
	pFinalBeg, pSharpFinalBeg, rhoFinal, rhoXt []float64
}

type chain struct {
	target logDensity
	rng    *rand.Rand
	opt    samplerOptions
	d      int
	invM   []float64
	eps    float64

	z, fwd, bck, sample, propose phase
	levels                       []level
	divergent                    bool
	leaps                        int
	metro                        float64
}

func newChain(target logDensity, rng *rand.Rand, opt samplerOptions) *chain {
	d := target.dim()
	vec := func() []float64 { return make([]float64, d) }
	c := &chain{target: target, rng: rng, opt: opt, d: d, invM: vec(), eps: 1,
		z: newPhase(d), fwd: newPhase(d), bck: newPhase(d), sample: newPhase(d), propose: newPhase(d)}
	for i := range c.invM {
		c.invM[i] = 1
	}
	for range opt.maxDepth + 1 {
		c.levels = append(c.levels, level{proposal: newPhase(d),
			pInitEnd: vec(), pSharpInitEnd: vec(), rhoInit: vec(),
			pFinalBeg: vec(), pSharpFinalBeg: vec(), rhoFinal: vec(), rhoXt: vec()})
	}
	return c
}

func (c *chain) hamiltonian(s *phase) float64 {
	k := 0.0
	for i, p := range s.p {
		k += c.invM[i] * p * p
	}
	h := -s.lp + 0.5*k
	// A +Inf log density is an overflow at extreme parameters, not an infinitely
	// likely point: reject it like NaN, or the chain moves there and stays.
	if math.IsNaN(h) || math.IsInf(h, -1) {
		return math.Inf(1)
	}
	return h
}

func (c *chain) sharp(dst, p []float64) {
	for i := range p {
		dst[i] = c.invM[i] * p[i]
	}
}

func (c *chain) drawMomentum(s *phase) {
	for i := range s.p {
		s.p[i] = c.rng.NormFloat64() / math.Sqrt(c.invM[i])
	}
}

func (c *chain) leapfrog(s *phase, eps float64) {
	for i := range s.p {
		s.p[i] += 0.5 * eps * s.g[i]
	}
	for i := range s.q {
		s.q[i] += eps * c.invM[i] * s.p[i]
	}
	s.lp = c.target.logp(s.q, s.g)
	for i := range s.p {
		s.p[i] += 0.5 * eps * s.g[i]
	}
}

func dot(a, b []float64) float64 {
	s := 0.0
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

func noUTurn(pSharpMinus, pSharpPlus, rho []float64) bool {
	return dot(pSharpPlus, rho) > 0 && dot(pSharpMinus, rho) > 0
}

func logSumExp(a, b float64) float64 {
	if math.IsInf(a, -1) {
		return b
	}
	if math.IsInf(b, -1) {
		return a
	}
	m := math.Max(a, b)
	return m + math.Log(math.Exp(a-m)+math.Exp(b-m))
}

// buildTree follows Stan's base_nuts::build_tree. c.z is the edge being extended.
func (c *chain) buildTree(depth int, proposal *phase, pSharpBeg, pSharpEnd, rho, pBeg, pEnd []float64,
	h0, sign float64, logSumW *float64) bool {
	if depth == 0 {
		c.leapfrog(&c.z, sign*c.eps)
		c.leaps++
		h := c.hamiltonian(&c.z)
		if h-h0 > 1000 {
			c.divergent = true
		}
		*logSumW = logSumExp(*logSumW, h0-h)
		if h0-h > 0 {
			c.metro++
		} else {
			c.metro += math.Exp(h0 - h)
		}
		proposal.set(&c.z)
		c.sharp(pSharpBeg, c.z.p)
		copy(pSharpEnd, pSharpBeg)
		for i, p := range c.z.p {
			rho[i] += p
		}
		copy(pBeg, c.z.p)
		copy(pEnd, c.z.p)
		return !c.divergent
	}
	l := &c.levels[depth]
	clear(l.rhoInit)
	logInit := math.Inf(-1)
	if !c.buildTree(depth-1, proposal, pSharpBeg, l.pSharpInitEnd, l.rhoInit, pBeg, l.pInitEnd, h0, sign, &logInit) {
		return false
	}
	l.proposal.set(&c.z)
	clear(l.rhoFinal)
	logFinal := math.Inf(-1)
	if !c.buildTree(depth-1, &l.proposal, l.pSharpFinalBeg, pSharpEnd, l.rhoFinal, l.pFinalBeg, pEnd, h0, sign, &logFinal) {
		return false
	}
	logSub := logSumExp(logInit, logFinal)
	*logSumW = logSumExp(*logSumW, logSub)
	if logFinal > logSub || c.rng.Float64() < math.Exp(logFinal-logSub) {
		proposal.set(&l.proposal)
	}
	for i := range rho {
		l.rhoXt[i] = l.rhoInit[i] + l.rhoFinal[i]
		rho[i] += l.rhoXt[i]
	}
	keep := noUTurn(pSharpBeg, pSharpEnd, l.rhoXt)
	for i := range rho {
		l.rhoXt[i] = l.rhoInit[i] + l.pFinalBeg[i]
	}
	keep = keep && noUTurn(pSharpBeg, l.pSharpFinalBeg, l.rhoXt)
	for i := range rho {
		l.rhoXt[i] = l.rhoFinal[i] + l.pInitEnd[i]
	}
	return keep && noUTurn(l.pSharpInitEnd, pSharpEnd, l.rhoXt)
}

// transition is one NUTS step from c.sample (q, g and lp set). It returns the
// mean acceptance probability over the trajectory.
func (c *chain) transition() float64 {
	c.z.set(&c.sample)
	c.drawMomentum(&c.z)
	c.fwd.set(&c.z)
	c.bck.set(&c.z)
	d := c.d
	top := &c.levels[c.opt.maxDepth] // spare buffers for the top-level bookkeeping
	pFwdFwd, pSharpFwdFwd := slices.Clone(c.z.p), make([]float64, d)
	c.sharp(pSharpFwdFwd, c.z.p)
	pFwdBck, pSharpFwdBck := slices.Clone(c.z.p), slices.Clone(pSharpFwdFwd)
	pBckFwd, pSharpBckFwd := slices.Clone(c.z.p), slices.Clone(pSharpFwdFwd)
	pBckBck, pSharpBckBck := slices.Clone(c.z.p), slices.Clone(pSharpFwdFwd)
	rho := slices.Clone(c.z.p)
	rhoFwd, rhoBck := top.rhoInit, top.rhoFinal
	logSumW := 0.0
	h0 := c.hamiltonian(&c.z)
	c.leaps, c.metro, c.divergent = 0, 0, false
	for depth := 0; depth < c.opt.maxDepth; depth++ {
		clear(rhoFwd)
		clear(rhoBck)
		logSub := math.Inf(-1)
		var valid bool
		if c.rng.Float64() > 0.5 {
			c.z.set(&c.fwd)
			copy(rhoBck, rho)
			copy(pBckFwd, pFwdBck)
			copy(pSharpBckFwd, pSharpFwdBck)
			valid = c.buildTree(depth, &c.propose, pSharpFwdBck, pSharpFwdFwd, rhoFwd, pFwdBck, pFwdFwd, h0, 1, &logSub)
			c.fwd.set(&c.z)
		} else {
			c.z.set(&c.bck)
			copy(rhoFwd, rho)
			copy(pFwdBck, pBckFwd)
			copy(pSharpFwdBck, pSharpBckFwd)
			valid = c.buildTree(depth, &c.propose, pSharpBckFwd, pSharpBckBck, rhoBck, pBckFwd, pBckBck, h0, -1, &logSub)
			c.bck.set(&c.z)
		}
		if !valid {
			break
		}
		if logSub > logSumW || c.rng.Float64() < math.Exp(logSub-logSumW) {
			c.sample.set(&c.propose)
		}
		logSumW = logSumExp(logSumW, logSub)
		for i := range rho {
			rho[i] = rhoBck[i] + rhoFwd[i]
		}
		keep := noUTurn(pSharpBckBck, pSharpFwdFwd, rho)
		xt := top.rhoXt
		for i := range xt {
			xt[i] = rhoBck[i] + pFwdBck[i]
		}
		keep = keep && noUTurn(pSharpBckBck, pSharpFwdBck, xt)
		for i := range xt {
			xt[i] = rhoFwd[i] + pBckFwd[i]
		}
		if !keep || !noUTurn(pSharpBckFwd, pSharpFwdFwd, xt) {
			break
		}
	}
	return c.metro / float64(c.leaps)
}

// initStepSize is Stan's heuristic: double or halve until one leapfrog step
// crosses an acceptance probability of 0.8.
func (c *chain) initStepSize() error {
	if c.opt.fixedStep > 0 {
		c.eps = c.opt.fixedStep
		return nil
	}
	c.z.set(&c.sample)
	c.drawMomentum(&c.z)
	h0 := c.hamiltonian(&c.z)
	c.leapfrog(&c.z, c.eps)
	direction := 1.0
	if !(h0-c.hamiltonian(&c.z) > math.Log(0.8)) {
		direction = -1
	}
	for {
		c.z.set(&c.sample)
		c.drawMomentum(&c.z)
		h0 = c.hamiltonian(&c.z)
		c.leapfrog(&c.z, c.eps)
		delta := h0 - c.hamiltonian(&c.z)
		if direction == 1 && !(delta > math.Log(0.8)) || direction == -1 && !(delta < math.Log(0.8)) {
			return nil
		}
		if direction == 1 {
			c.eps *= 2
		} else {
			c.eps /= 2
		}
		if !(c.eps <= 1e7 && c.eps >= 1e-12) { // NaN fails too
			return errors.New("model: no usable step size")
		}
	}
}

// dualAverage tunes the step size towards the target acceptance (Hoffman and Gelman, as in Stan).
type dualAverage struct {
	mu, sBar, xBar float64
	n              int
}

func (a *dualAverage) restart(eps float64) { *a = dualAverage{mu: math.Log(10 * eps)} }

func (a *dualAverage) learn(accept, target float64) float64 {
	a.n++
	eta := 1 / (float64(a.n) + 10)
	a.sBar = (1-eta)*a.sBar + eta*(target-math.Min(1, accept))
	x := a.mu - a.sBar*math.Sqrt(float64(a.n))/0.05
	w := math.Pow(float64(a.n), -0.75)
	a.xBar = (1-w)*a.xBar + w*x
	return math.Exp(x)
}

// windows is Stan's expanding schedule for estimating the diagonal metric.
type windows struct {
	warmup, initBuf, termBuf, size, next, counter int
}

func newWindows(warmup int) windows {
	w := windows{warmup: warmup, initBuf: 75, termBuf: 50, size: 25}
	if w.initBuf+w.termBuf+w.size > warmup {
		w.initBuf = int(0.15 * float64(warmup))
		w.termBuf = int(0.1 * float64(warmup))
		w.size = warmup - w.initBuf - w.termBuf
	}
	w.next = w.initBuf + w.size - 1
	return w
}

func (w *windows) inWindow() bool {
	return w.counter >= w.initBuf && w.counter < w.warmup-w.termBuf && w.counter != w.warmup
}

func (w *windows) endOfWindow() bool { return w.counter == w.next && w.counter != w.warmup }

func (w *windows) advance() {
	if w.next == w.warmup-w.termBuf-1 {
		return
	}
	w.size *= 2
	w.next = w.counter + w.size
	if w.next != w.warmup-w.termBuf-1 && w.next+2*w.size >= w.warmup-w.termBuf {
		w.next = w.warmup - w.termBuf - 1
	}
}

func (c *chain) run() (chainResult, error) {
	copy(c.sample.q, c.z.q) // init wrote the starting point into z.q
	c.sample.lp = c.target.logp(c.sample.q, c.sample.g)
	if math.IsInf(c.sample.lp, 0) || math.IsNaN(c.sample.lp) {
		return chainResult{}, errors.New("model: starting point has no density")
	}
	if err := c.initStepSize(); err != nil {
		return chainResult{}, err
	}
	var da dualAverage
	da.restart(c.eps)
	win := newWindows(c.opt.warmup)
	mean, m2 := make([]float64, c.d), make([]float64, c.d)
	n := 0
	adapt := c.opt.fixedStep <= 0 && c.opt.warmup >= 20
	res := chainResult{draws: make([][]float64, 0, c.opt.draws)}
	for it := range c.opt.warmup + c.opt.draws {
		accept := c.transition()
		if it < c.opt.warmup {
			if !adapt {
				continue
			}
			c.eps = da.learn(accept, c.opt.targetAccept)
			if win.inWindow() {
				n++
				for i, q := range c.sample.q {
					delta := q - mean[i]
					mean[i] += delta / float64(n)
					m2[i] += delta * (q - mean[i])
				}
			}
			if win.endOfWindow() {
				win.advance()
				fn := float64(n)
				for i := range c.invM {
					c.invM[i] = (fn/(fn+5))*m2[i]/(fn-1) + 1e-3*(5/(fn+5))
				}
				clear(mean)
				clear(m2)
				n = 0
				if err := c.initStepSize(); err != nil {
					return chainResult{}, err
				}
				da.restart(c.eps)
			}
			win.counter++
			if it == c.opt.warmup-1 {
				c.eps = math.Exp(da.xBar)
			}
			continue
		}
		if c.divergent {
			res.divergences++
		}
		res.meanAccept += accept / float64(c.opt.draws)
		res.draws = append(res.draws, slices.Clone(c.sample.q))
	}
	res.stepSize = c.eps
	return res, nil
}

// Convergence diagnostics of Vehtari, Gelman, Simpson, Carpenter and Bürkner
// (2021), "Rank-normalization, folding, and localization: an improved R-hat for
// assessing convergence of MCMC", Bayesian Analysis 16(2), with the definitions
// of Stan and the R package posterior: chains are split in half (an odd middle
// draw dropped), bulk quantities are rank-normalised, and the effective sample
// size truncates the autocorrelation sum by Geyer's initial monotone sequence.

// splitChains halves every chain; a chain of odd length loses its middle draw.
func splitChains(chains [][]float64) [][]float64 {
	half := len(chains[0]) / 2
	var parts [][]float64
	for _, ch := range chains {
		parts = append(parts, ch[:half], ch[len(ch)-half:])
	}
	return parts
}

// rankNormalize replaces every value by the normal score of its average rank
// among all values, (r − 3/8)/(S + 1/4) (Blom). It returns nil when every value
// is equal.
func rankNormalize(parts [][]float64) [][]float64 {
	var all []float64
	for _, p := range parts {
		all = append(all, p...)
	}
	sorted := slices.Clone(all)
	slices.Sort(sorted)
	if sorted[0] == sorted[len(sorted)-1] {
		return nil
	}
	rank := func(v float64) float64 {
		lo, _ := slices.BinarySearch(sorted, v)
		hi := lo
		for hi < len(sorted) && sorted[hi] == v {
			hi++
		}
		return float64(lo+hi+1) / 2
	}
	s := float64(len(all))
	z := make([][]float64, len(parts))
	for j, part := range parts {
		z[j] = make([]float64, len(part))
		for i, v := range part {
			z[j][i] = distuv.UnitNormal.Quantile((rank(v) - 3.0/8) / (s + 0.25))
		}
	}
	return z
}

// splitRhat is the rank-normalised split R-hat over chains of equal length: the
// larger of the bulk R-hat and the folded R-hat, the latter computed on the
// absolute deviations from the median so that chains with equal centres but
// different spreads are caught. A quantity constant across every draw gives 1.
func splitRhat(chains [][]float64) float64 {
	if len(chains[0])/2 < 2 {
		return math.Inf(1)
	}
	parts := splitChains(chains)
	z := rankNormalize(parts)
	if z == nil {
		return 1
	}
	var all []float64
	for _, p := range parts {
		all = append(all, p...)
	}
	slices.Sort(all)
	median := quantile7(all, 0.5)
	folded := make([][]float64, len(parts))
	for j, p := range parts {
		folded[j] = make([]float64, len(p))
		for i, v := range p {
			folded[j][i] = math.Abs(v - median)
		}
	}
	r := classicRhat(z)
	if f := rankNormalize(folded); f != nil {
		r = math.Max(r, classicRhat(f))
	}
	return r
}

// bulkESS is the effective sample size of the rank-normalised split chains. A
// quantity constant across every draw keeps every draw.
func bulkESS(chains [][]float64) float64 {
	if len(chains[0])/2 < 4 {
		return 0
	}
	z := rankNormalize(splitChains(chains))
	if z == nil {
		return float64(len(chains) * len(chains[0]))
	}
	return essBasic(z)
}

// tailESS is the smaller effective sample size of the indicators of the draws at
// or below the 5% and the 95% quantile, over split chains. NaN when an indicator
// is constant, which only heavy ties can cause.
func tailESS(chains [][]float64) float64 {
	if len(chains[0])/2 < 4 {
		return 0
	}
	var all []float64
	for _, ch := range chains {
		all = append(all, ch...)
	}
	sorted := slices.Clone(all)
	slices.Sort(sorted)
	if sorted[0] == sorted[len(sorted)-1] {
		return float64(len(all))
	}
	out := math.Inf(1)
	for _, p := range []float64{0.05, 0.95} {
		cut := quantile7(sorted, p)
		ind := make([][]float64, len(chains))
		for c, ch := range chains {
			ind[c] = make([]float64, len(ch))
			for i, v := range ch {
				if v <= cut {
					ind[c][i] = 1
				}
			}
		}
		out = math.Min(out, essBasic(splitChains(ind)))
	}
	return out
}

// quantile7 is R's default (type 7) quantile of sorted values.
func quantile7(sorted []float64, p float64) float64 {
	h := p * float64(len(sorted)-1)
	lo := math.Floor(h)
	i := int(lo)
	if i+1 >= len(sorted) {
		return sorted[len(sorted)-1]
	}
	return sorted[i] + (h-lo)*(sorted[i+1]-sorted[i])
}

// essBasic is the effective sample size of chains of equal length: the
// multi-chain autocorrelation estimate of Vehtari et al. (2021, eq. 10) with
// the biased autocovariance (Geyer 1992), summed in pairs until a pair is
// negative and made monotone (Geyer's initial monotone sequence), with
// posterior's floor of 1/log10(S) on the integrated time. NaN when there is no
// variance.
func essBasic(chains [][]float64) float64 {
	m, n := len(chains), len(chains[0])
	nf := float64(n)
	means := make([]float64, m)
	for c, ch := range chains {
		for _, v := range ch {
			means[c] += v
		}
		means[c] /= nf
	}
	// acov is the chain-averaged biased autocovariance at a lag.
	acov := func(lag int) float64 {
		s := 0.0
		for c, ch := range chains {
			mu := means[c]
			for i := 0; i+lag < n; i++ {
				s += (ch[i] - mu) * (ch[i+lag] - mu)
			}
		}
		return s / nf / float64(m)
	}
	meanVar := acov(0) * nf / (nf - 1)
	varPlus := meanVar * (nf - 1) / nf
	if m > 1 {
		grand := 0.0
		for _, mu := range means {
			grand += mu
		}
		grand /= float64(m)
		between := 0.0
		for _, mu := range means {
			between += (mu - grand) * (mu - grand)
		}
		varPlus += between / float64(m-1)
	}
	if !(varPlus > 0) {
		return math.NaN()
	}
	rho := make([]float64, n)
	corr := func(lag int) float64 { return 1 - (meanVar-acov(lag))/varPlus }
	rho[0] = 1
	even, odd := 1.0, corr(1)
	rho[1] = odd
	t := 0
	for t < n-5 && !math.IsNaN(even+odd) && even+odd > 0 {
		t += 2
		even, odd = corr(t), corr(t+1)
		if even+odd >= 0 {
			rho[t], rho[t+1] = even, odd
		}
	}
	maxT := t
	if even > 0 {
		rho[maxT] = even
	}
	for t = 0; t <= maxT-4; {
		t += 2
		if rho[t]+rho[t+1] > rho[t-2]+rho[t-1] {
			rho[t] = (rho[t-2] + rho[t-1]) / 2
			rho[t+1] = rho[t]
		}
	}
	total := float64(m * n)
	tau := -1 + rho[maxT]
	for _, r := range rho[:maxT] {
		tau += 2 * r
	}
	tau = math.Max(tau, 1/math.Log10(total))
	return total / tau
}

func classicRhat(chains [][]float64) float64 {
	m, n := float64(len(chains)), float64(len(chains[0]))
	means := make([]float64, len(chains))
	grand, within := 0.0, 0.0
	for j, ch := range chains {
		for _, v := range ch {
			means[j] += v
		}
		means[j] /= n
		grand += means[j] / m
		v := 0.0
		for _, x := range ch {
			v += (x - means[j]) * (x - means[j])
		}
		within += v / (n - 1) / m
	}
	between := 0.0
	for _, mu := range means {
		between += (mu - grand) * (mu - grand)
	}
	between *= n / (m - 1)
	if within == 0 {
		if between > 0 {
			return math.Inf(1)
		}
		return 1
	}
	return math.Sqrt(((n-1)/n*within + between/n) / within)
}

// drawSet holds named posterior draws, chains concatenated in order, and the
// diagnostics the gate saw.
type drawSet struct {
	Draws       map[string][]float64
	Divergences int
	MaxRhat     float64
	MinBulkESS  float64 // over every quantity the sampler produced
	MinTailESS  float64
}

// runTarget samples a target and turns each draw into named quantities. A
// divergence after warm-up, or for any quantity an R-hat above maxRhat or a bulk
// or tail effective sample size below minESS, fails.
func runTarget(newTarget func() logDensity, quantities func(logDensity, []float64) map[string]float64,
	so samplerOptions, ds *drawSet) error {
	res, err := sampleChains(newTarget, func(rng *rand.Rand, q []float64) {
		for i := range q {
			q[i] = 2*rng.Float64() - 1 // Stan's default: uniform(-2, 2) on the unconstrained scale, narrowed
		}
	}, so)
	if err != nil {
		return err
	}
	return collectDraws(res, newTarget(), quantities, ds)
}

func collectDraws(res []chainResult, target logDensity, quantities func(logDensity, []float64) map[string]float64, ds *drawSet) error {
	perChain := map[string][][]float64{}
	for c, ch := range res {
		ds.Divergences += ch.divergences
		for _, q := range ch.draws {
			for name, v := range quantities(target, q) {
				if perChain[name] == nil {
					perChain[name] = make([][]float64, len(res))
				}
				perChain[name][c] = append(perChain[name][c], v)
			}
		}
	}
	if ds.Divergences > 0 {
		return fmt.Errorf("model: %d divergent transitions after warm-up", ds.Divergences)
	}
	check := func(name string, chains [][]float64) error {
		for _, ch := range chains {
			if len(ch) != len(chains[0]) {
				return fmt.Errorf("model: %s is not defined in every draw", name)
			}
			for _, v := range ch {
				if math.IsNaN(v) || math.IsInf(v, 0) {
					return fmt.Errorf("model: %s is not finite", name)
				}
			}
		}
		rhat, bulk, tail := splitRhat(chains), bulkESS(chains), tailESS(chains)
		ds.MaxRhat = math.Max(ds.MaxRhat, rhat)
		if ds.MinBulkESS == 0 || bulk < ds.MinBulkESS {
			ds.MinBulkESS = bulk
		}
		if ds.MinTailESS == 0 || tail < ds.MinTailESS {
			ds.MinTailESS = tail
		}
		var bad []string
		if !(rhat <= maxRhat) {
			bad = append(bad, fmt.Sprintf("R-hat %.4f exceeds %.2f", rhat, maxRhat))
		}
		if !(bulk >= minESS) {
			bad = append(bad, fmt.Sprintf("bulk-ESS %.0f below %d", bulk, minESS))
		}
		if !(tail >= minESS) {
			bad = append(bad, fmt.Sprintf("tail-ESS %.0f below %d", tail, minESS))
		}
		if len(bad) > 0 {
			return fmt.Errorf("model: %s: %s", name, strings.Join(bad, ", "))
		}
		return nil
	}
	for _, name := range sortedKeys(perChain) {
		chains := perChain[name]
		if err := check(name, chains); err != nil {
			return err
		}
		for _, ch := range chains {
			ds.Draws[name] = append(ds.Draws[name], ch...)
		}
	}
	for i := range target.dim() {
		chains := make([][]float64, len(res))
		for c, ch := range res {
			for _, q := range ch.draws {
				chains[c] = append(chains[c], q[i])
			}
		}
		if err := check(fmt.Sprintf("parameter[%d]", i), chains); err != nil {
			return err
		}
	}
	return nil
}

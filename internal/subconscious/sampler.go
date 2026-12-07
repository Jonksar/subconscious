package subconscious

// Hamiltonian Monte Carlo for the model in model.go: the No-U-Turn sampler with
// multinomial trajectory sampling, dual-averaging step size and a diagonal mass
// matrix adapted in Stan's expanding windows. Gradients come from the target;
// nothing here differentiates numerically. Every chain owns its random stream,
// derived from the fit seed and the chain number, so the same target, seed and
// settings give byte-identical draws on one platform.

import (
	"errors"
	"math"
	"math/rand/v2"
	"slices"
	"sync"

	"gonum.org/v1/gonum/stat/distuv"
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
	if math.IsNaN(h) {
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
		if c.eps > 1e7 || c.eps < 1e-12 {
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

// splitRhat is the rank-normalised split R-hat of Vehtari et al. (2021) over
// chains of equal length. A quantity constant across every draw gives 1.
func splitRhat(chains [][]float64) float64 {
	half := len(chains[0]) / 2
	if half < 2 {
		return math.Inf(1)
	}
	var parts [][]float64
	var all []float64
	for _, ch := range chains {
		parts = append(parts, ch[:half], ch[len(ch)-half:])
		all = append(all, ch[:half]...)
		all = append(all, ch[len(ch)-half:]...)
	}
	sorted := slices.Clone(all)
	slices.Sort(sorted)
	if sorted[0] == sorted[len(sorted)-1] {
		return 1
	}
	// Average ranks of ties, then normal scores.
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
	return classicRhat(z)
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
		return 1
	}
	return math.Sqrt(((n-1)/n*within + between/n) / within)
}

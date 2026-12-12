package subconscious

// Multilevel (hierarchical) log-normal regression with partial pooling and
// right-censoring, for a two-arm comparison of positive, right-skewed values
// (Gelman and Hill 2007, ch. 11-13; Gelman et al. 2013, "Bayesian Data
// Analysis", 3rd ed., ch. 5 and 15). Censored rows enter through the survival
// function, the Tobit likelihood on the log scale (Tobin 1958; Klein and
// Moeschberger 2003, "Survival Analysis", ch. 3). The output is posterior draws
// of each arm contrast in means, E[untreated] − E[treated], so a positive
// contrast means treatment lowers the value.
//
// log(Value) of a row is normal with
//
//	location = intercept + block effect + child baseline + unit term
//	         + cell term + x·beta − (treated ? effect[child, block] : 0)
//	scale    = sigma · exp(treated ? lambda[child] : 0)
//
// Child baselines are drawn around their parent's, parents around zero. A
// child's effect in a block is drawn around its long-run effect, long-run
// effects around their parent's, parents around the population effect theta.
// The scale effect lambda lets treatment change the tail as well as the
// location, so an effect confined to the upper tail still moves the arm means.
// Rows of the overall comparison (no child) have their own intercept, scale,
// per-block effect and scale effect. All rows of one unit share its unit term;
// units of one stratum and block share a cell term. A censored row contributes
// the probability that its value exceeds the observed bound; a missing one
// contributes nothing. The unit term is integrated out exactly over a unit's
// uncensored rows; a unit with censored rows keeps it, centred on its
// conditional posterior given the uncensored ones (see multilevelTarget.logp).
//
// A Student-t tail on the log scale would give every arm an infinite mean on
// the natural scale, so a difference of arm means would not exist; the
// likelihood is therefore log-normal with the per-child scale effect above.
// Arm means are exact: E[Value] = exp(location + (scale² + unitSD² + cellSD²)/2).
//
// Baselines and block effects have fixed-scale normal priors: they are informed
// by every row, and a learned sd over a handful of blocks or parents only adds a
// funnel the sampler diverges in. Every other scale is learned, sampled on the
// log scale with a half-normal prior; group terms are non-centred (value = sd·z,
// z ~ N(0, 1)).

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"gonum.org/v1/gonum/stat"
)

// multilevelPriors holds every prior scale. "hn(s)" is a half-normal with scale
// s on a standard deviation; "N(0, s)" a normal. Values are on the log scale and
// effects are log ratios, so 0.3 means about ±30%. Covariates are expected to be
// standardised.
type multilevelPriors struct {
	Intercept     float64 // N(0, s) on the child and overall log intercepts
	Scale         float64 // N(0, s) on the log of the child and overall sds
	Block         float64 // N(0, s) on each block effect
	Parent        float64 // N(0, s) on each parent baseline
	Child         float64 // N(parent baseline, s) on each child baseline
	Effect        float64 // N(0, s) on the population log effect theta
	EffectParent  float64 // hn(s) on the sd of parent effects around theta
	EffectChild   float64 // hn(s) on the sd of child long-run effects around their parent
	EffectBlock   float64 // hn(s) on the sd of a child's block effects around its long-run effect
	ScaleEffect   float64 // hn(s) on the sd of child scale effects; N(0, s) on the overall one
	OverallEffect float64 // N(0, s) on the overall long-run log effect
	OverallBlock  float64 // hn(s) on the sd of the overall block effects
	Unit          float64 // hn(s) on the sd of unit terms
	Cell          float64 // hn(s) on the sd of cell terms
	Beta          float64 // N(0, s) on each covariate coefficient
}

// multilevelTruth is the model's parameters in natural form, indexed by
// Children and Blocks. Fitted draws and simulated truths share it, so the arm
// contrasts have one definition.
type multilevelTruth struct {
	Children            []string
	Blocks              []int
	Alpha, AlphaOverall float64
	Sigma, SigmaOverall float64
	Block               []float64 // per block
	Base                []float64 // per child
	Effect              []float64 // per child and block: Effect[c*len(Blocks)+b]
	Lambda              []float64 // per child
	LambdaOverall       float64
	OverallEffect       []float64 // per block
	UnitSD, CellSD      float64
	Beta                []float64
}

type multilevelTarget struct {
	d                                                                        *design
	pr                                                                       multilevelPriors
	lay                                                                      paramLayout
	ignoreCensoring                                                          bool
	oAlpha, oAlphaOv, oLSig, oLSigOv, oZB, oZPa, oZCh                        int
	oTheta, oLsdEPa, oZEPa, oLsdECh, oZECh, oLsdEB, oZEB, oLsdL, oZL, oLamOv int
	oEta, oLsdOB, oZOB, oLsdU, oZU, oLsdW, oZW, oBeta                        int

	blockEff, parentBase, base, effParent, effChild, eff, lam, ovEff, w          []float64
	gBlockEff, gParentBase, gBase, gEffParent, gEffChild, gEff, gLam, gOvEff, gW []float64

	// The likelihood loop reads packed rows. level indexes alpha+base[c]
	// (children) or alphaOverall (slot C); shift indexes eff (C·B), ovEff (B) or
	// a zero slot; scale indexes sigma, sigmaOverall, sigmaOverall·e^lambdaOverall,
	// then sigma·e^lambda[c].
	packed                []packedRow
	src                   []int // design row of each packed row
	groups                []unitGroup
	xs                    []float64 // covariates of packed rows, k per row
	resid                 []float64 // scratch: residuals of rows in integrated units
	level, shift, scale   []float64
	gLevel, gShift, gLogS []float64
	completeCount         []int // uncensored packed rows per scale slot
}

type packedRow struct {
	logY                           float64
	censored                       bool
	level, shift, scale, block, wp int32
}

// unitGroup is the packed rows [start, end) of one unit. When none of them is
// censored the unit term is integrated out exactly (explicit < 0): with it, a
// unit of one row forms a funnel with the residual sd. Otherwise explicit
// indexes the unit's non-centred term.
type unitGroup struct{ start, end, explicit int32 }

// pack builds the packed rows grouped by unit and returns the number of units
// that keep an explicit term.
func (t *multilevelTarget) pack() int {
	d, B, C := t.d, len(t.d.blocks), len(t.d.children)
	byUnit := make([][]int, len(d.units))
	for i := range d.rows {
		row := &d.rows[i]
		if row.missing || row.unsupported || t.ignoreCensoring && row.censored {
			continue
		}
		byUnit[row.unit] = append(byUnit[row.unit], i)
	}
	explicit := 0
	for _, rows := range byUnit {
		if len(rows) == 0 {
			continue
		}
		g := unitGroup{start: int32(len(t.packed)), explicit: -1}
		for _, i := range rows {
			row := &d.rows[i]
			pr := packedRow{logY: row.logY, censored: row.censored, block: int32(row.block),
				wp: int32(row.cell), shift: int32(C*B + B)}
			switch {
			case row.overall && row.treated:
				pr.level, pr.shift, pr.scale = int32(C), int32(C*B+row.block), 2
			case row.overall:
				pr.level, pr.scale = int32(C), 1
			case row.treated:
				pr.level, pr.shift, pr.scale = int32(row.child), int32(row.child*B+row.block), int32(3+row.child)
			default:
				pr.level, pr.scale = int32(row.child), 0
			}
			if pr.censored && g.explicit < 0 {
				g.explicit = int32(explicit)
				explicit++
			}
			t.packed = append(t.packed, pr)
			t.src = append(t.src, i)
			t.xs = append(t.xs, row.x...)
		}
		g.end = int32(len(t.packed))
		t.groups = append(t.groups, g)
	}
	t.resid = make([]float64, len(t.packed))
	vecs := func(n int) ([]float64, []float64) { return make([]float64, n), make([]float64, n) }
	t.level, t.gLevel = vecs(C + 1)
	t.shift, t.gShift = vecs(C*B + B + 1)
	t.scale, t.gLogS = vecs(3 + C)
	t.completeCount = make([]int, 3+C)
	for _, pr := range t.packed {
		if !pr.censored {
			t.completeCount[pr.scale]++
		}
	}
	return explicit
}

// newMultilevelTarget builds the log posterior; ignoreCensoring drops censored
// rows instead of modelling them (tests).
func newMultilevelTarget(d *design, pr multilevelPriors, ignoreCensoring bool) *multilevelTarget {
	t := &multilevelTarget{d: d, pr: pr, ignoreCensoring: ignoreCensoring}
	B, Pa, C, U, W := len(d.blocks), len(d.parents), len(d.children), t.pack(), len(d.cells)
	l := &t.lay
	t.oAlpha, t.oAlphaOv = l.add("alpha", 1), l.add("alphaOverall", 1)
	t.oLSig, t.oLSigOv = l.add("logSigma", 1), l.add("logSigmaOverall", 1)
	t.oZB, t.oZPa, t.oZCh = l.add("zBlock", B), l.add("zParent", Pa), l.add("zChild", C)
	t.oTheta = l.add("theta", 1)
	t.oLsdEPa, t.oZEPa = l.add("logSdEffectParent", 1), l.add("zEffectParent", Pa)
	t.oLsdECh, t.oZECh = l.add("logSdEffectChild", 1), l.add("zEffectChild", C)
	t.oLsdEB, t.oZEB = l.add("logSdEffectBlock", 1), l.add("zEffectBlock", C*B)
	t.oLsdL, t.oZL = l.add("logSdScaleEffect", 1), l.add("zScaleEffect", C)
	t.oLamOv = l.add("lambdaOverall", 1)
	t.oEta, t.oLsdOB, t.oZOB = l.add("eta", 1), l.add("logSdOverallBlock", 1), l.add("zOverallBlock", B)
	t.oLsdU, t.oZU = l.add("logSdUnit", 1), l.add("zUnit", U)
	t.oLsdW, t.oZW = l.add("logSdCell", 1), l.add("zCell", W)
	t.oBeta = l.add("beta", d.k)
	vecs := func(n int) ([]float64, []float64) { return make([]float64, n), make([]float64, n) }
	t.blockEff, t.gBlockEff = vecs(B)
	t.parentBase, t.gParentBase = vecs(Pa)
	t.base, t.gBase = vecs(C)
	t.effParent, t.gEffParent = vecs(Pa)
	t.effChild, t.gEffChild = vecs(C)
	t.eff, t.gEff = vecs(C * B)
	t.lam, t.gLam = vecs(C)
	t.ovEff, t.gOvEff = vecs(B)

	t.w, t.gW = vecs(W)
	return t
}

func (t *multilevelTarget) dim() int { return t.lay.dim }

func (t *multilevelTarget) forward(q []float64) {
	d, B := t.d, len(t.d.blocks)
	sd := func(o int) float64 { return math.Exp(q[o]) }
	sdB, sdPa, sdCh := t.pr.Block, t.pr.Parent, t.pr.Child
	for b := range t.blockEff {
		t.blockEff[b] = sdB * q[t.oZB+b]
	}
	for p := range t.parentBase {
		t.parentBase[p] = sdPa * q[t.oZPa+p]
	}
	for c := range t.base {
		t.base[c] = t.parentBase[d.childParent[c]] + sdCh*q[t.oZCh+c]
	}
	sdEPa, sdECh, sdEB := sd(t.oLsdEPa), sd(t.oLsdECh), sd(t.oLsdEB)
	for p := range t.effParent {
		t.effParent[p] = q[t.oTheta] + sdEPa*q[t.oZEPa+p]
	}
	for c := range t.effChild {
		t.effChild[c] = t.effParent[d.childParent[c]] + sdECh*q[t.oZECh+c]
		for b := range B {
			t.eff[c*B+b] = t.effChild[c] + sdEB*q[t.oZEB+c*B+b]
		}
	}
	sdL := sd(t.oLsdL)
	for c := range t.lam {
		t.lam[c] = sdL * q[t.oZL+c]
	}
	sdOB := sd(t.oLsdOB)
	for b := range t.ovEff {
		t.ovEff[b] = q[t.oEta] + sdOB*q[t.oZOB+b]
	}
	sdW := sd(t.oLsdW)
	for j := range t.w {
		t.w[j] = sdW * q[t.oZW+j]
	}
}

func (t *multilevelTarget) logp(q, grad []float64) float64 {
	d, B := t.d, len(t.d.blocks)
	t.forward(q)
	clear(grad)
	for _, g := range [][]float64{t.gBlockEff, t.gParentBase, t.gBase, t.gEffParent, t.gEffChild, t.gEff, t.gLam, t.gOvEff, t.gW} {
		clear(g)
	}
	C, k := len(d.children), d.k
	for c := range C {
		t.level[c] = q[t.oAlpha] + t.base[c]
	}
	t.level[C] = q[t.oAlphaOv]
	copy(t.shift, t.eff)
	copy(t.shift[C*B:], t.ovEff)
	logS := [3]float64{q[t.oLSig], q[t.oLSigOv], q[t.oLSigOv] + q[t.oLamOv]}
	for i, ls := range logS {
		t.scale[i] = math.Exp(ls)
	}
	for c := range C {
		t.scale[3+c] = math.Exp(q[t.oLSig] + t.lam[c])
	}
	clear(t.gLevel)
	clear(t.gShift)
	clear(t.gLogS)
	beta := q[t.oBeta : t.oBeta+k]
	gBeta := grad[t.oBeta : t.oBeta+k]
	location := func(i int) float64 {
		row := &t.packed[i]
		loc := t.level[row.level] + t.blockEff[row.block] + t.w[row.wp] - t.shift[row.shift]
		for j, xv := range t.xs[i*k : i*k+k] {
			loc += xv * beta[j]
		}
		return loc
	}
	accumulate := func(i int, gl, gs float64) {
		row := &t.packed[i]
		t.gLevel[row.level] += gl
		t.gBlockEff[row.block] += gl
		t.gW[row.wp] += gl
		t.gShift[row.shift] -= gl
		t.gLogS[row.scale] += gs
		for j, xv := range t.xs[i*k : i*k+k] {
			gBeta[j] += gl * xv
		}
	}
	sdU := math.Exp(q[t.oLsdU])
	tau2 := sdU * sdU
	lp := 0.0 // -log s of uncensored rows is added per scale slot below
	for _, g := range t.groups {
		// The uncensored rows' residuals r are jointly normal with covariance
		// diag(s²) + tau²·11ᵀ, the unit term integrated out; given them the
		// term is N(m, v). A unit with censored rows keeps the term as
		// u = m + √v·z, z ~ N(0, 1): an exact change of variables that leaves
		// z's scale free of the residual sd.
		var a, b, qq float64
		for i := int(g.start); i < int(g.end); i++ {
			row := &t.packed[i]
			if row.censored {
				continue
			}
			s := t.scale[row.scale]
			r := row.logY - location(i)
			t.resid[i] = r
			w := 1 / (s * s)
			a += w
			b += r * w
			qq += r * r * w
		}
		den := 1 + tau2*a
		m, v := tau2*b/den, tau2/den
		lp -= 0.5*math.Log(den) + 0.5*(qq-tau2*b*b/den)
		grad[t.oLsdU] += tau2 * (b*b/(den*den) - a/den)
		var gu, z, sv float64
		if g.explicit >= 0 {
			z, sv = q[t.oZU+int(g.explicit)], math.Sqrt(v)
			u := m + sv*z
			for i := int(g.start); i < int(g.end); i++ {
				row := &t.packed[i]
				if !row.censored {
					continue
				}
				s := t.scale[row.scale]
				zz := (row.logY - location(i) - u) / s
				lphi, ratio := logPhiAndHazard(-zz)
				lp += lphi
				gl := ratio / s
				gu += gl
				accumulate(i, gl, ratio*zz)
			}
			grad[t.oZU+int(g.explicit)] += gu * sv
			grad[t.oLsdU] += gu * (2*m + z*sv) / den
		}
		for i := int(g.start); i < int(g.end); i++ {
			row := &t.packed[i]
			if row.censored {
				continue
			}
			s := t.scale[row.scale]
			w := 1 / (s * s)
			r := t.resid[i]
			e := r - m
			gl := e*w - gu*v*w
			gs := w*(e*e+tau2/den) - 1 + gu*v*w*(2*(m-r)+z*sv)
			accumulate(i, gl, gs)
		}
	}
	lp -= t.completeLogScale()
	for c := range C {
		grad[t.oAlpha] += t.gLevel[c]
		t.gBase[c] += t.gLevel[c]
	}
	grad[t.oAlphaOv] += t.gLevel[C]
	copy(t.gEff, t.gShift[:C*B])
	copy(t.gOvEff, t.gShift[C*B:C*B+B])
	grad[t.oLSig] += t.gLogS[0]
	grad[t.oLSigOv] += t.gLogS[1] + t.gLogS[2]
	grad[t.oLamOv] += t.gLogS[2]
	for c := range C {
		grad[t.oLSig] += t.gLogS[3+c]
		t.gLam[c] += t.gLogS[3+c]
	}
	t.backward(q, grad)
	return lp + t.prior(q, grad)
}

// completeLogScale is Σ log s over uncensored rows, counted by scale slot.
func (t *multilevelTarget) completeLogScale() float64 {
	s := 0.0
	for i, n := range t.completeCount {
		if n > 0 {
			s += float64(n) * math.Log(t.scale[i])
		}
	}
	return s
}

// backward carries the gradients of the derived terms to the free parameters.
func (t *multilevelTarget) backward(q, grad []float64) {
	d, B := t.d, len(t.d.blocks)
	leaf := func(oLsd, oZ int, gv, v []float64) { // v = sd·z
		sd := math.Exp(q[oLsd])
		for i := range gv {
			grad[oZ+i] += sd * gv[i]
			grad[oLsd] += gv[i] * v[i]
		}
	}
	for b, g := range t.gBlockEff {
		grad[t.oZB+b] += t.pr.Block * g
	}
	for c, g := range t.gBase {
		grad[t.oZCh+c] += t.pr.Child * g
		t.gParentBase[d.childParent[c]] += g
	}
	for p, g := range t.gParentBase {
		grad[t.oZPa+p] += t.pr.Parent * g
	}
	sdEB := math.Exp(q[t.oLsdEB])
	for c := range t.gEffChild {
		for b := range B {
			g := t.gEff[c*B+b]
			grad[t.oZEB+c*B+b] += sdEB * g
			grad[t.oLsdEB] += g * sdEB * q[t.oZEB+c*B+b]
			t.gEffChild[c] += g
		}
	}
	sdECh := math.Exp(q[t.oLsdECh])
	for c, g := range t.gEffChild {
		grad[t.oZECh+c] += sdECh * g
		grad[t.oLsdECh] += g * sdECh * q[t.oZECh+c]
		t.gEffParent[d.childParent[c]] += g
	}
	sdEPa := math.Exp(q[t.oLsdEPa])
	for p, g := range t.gEffParent {
		grad[t.oZEPa+p] += sdEPa * g
		grad[t.oLsdEPa] += g * sdEPa * q[t.oZEPa+p]
		grad[t.oTheta] += g
	}
	leaf(t.oLsdL, t.oZL, t.gLam, t.lam)
	sdOB := math.Exp(q[t.oLsdOB])
	for b, g := range t.gOvEff {
		grad[t.oZOB+b] += sdOB * g
		grad[t.oLsdOB] += g * sdOB * q[t.oZOB+b]
		grad[t.oEta] += g
	}

	leaf(t.oLsdW, t.oZW, t.gW, t.w)
}

func (t *multilevelTarget) prior(q, g []float64) float64 {
	pr, l := t.pr, &t.lay
	lp := normalPrior(q, g, t.oAlpha, 0, pr.Intercept) + normalPrior(q, g, t.oAlphaOv, 0, pr.Intercept)
	// A residual sd near zero would let one-row units' terms absorb all the
	// noise, a funnel; the log-normal prior keeps it away from zero.
	lp += normalPrior(q, g, t.oLSig, 0, pr.Scale) + normalPrior(q, g, t.oLSigOv, 0, pr.Scale)
	for _, h := range []struct {
		o     int
		scale float64
	}{{t.oLsdEPa, pr.EffectParent},
		{t.oLsdECh, pr.EffectChild}, {t.oLsdEB, pr.EffectBlock}, {t.oLsdL, pr.ScaleEffect},
		{t.oLsdOB, pr.OverallBlock}, {t.oLsdU, pr.Unit}, {t.oLsdW, pr.Cell}} {
		lp += halfNormalLogSD(q, g, h.o, h.scale)
	}
	lp += normalPrior(q, g, t.oTheta, 0, pr.Effect) + normalPrior(q, g, t.oEta, 0, pr.OverallEffect)
	lp += normalPrior(q, g, t.oLamOv, 0, pr.ScaleEffect)
	for _, name := range []string{"zBlock", "zParent", "zChild", "zEffectParent", "zEffectChild", "zEffectBlock",
		"zScaleEffect", "zOverallBlock", "zUnit", "zCell"} {
		lp += zPrior(q, g, l.off[name], l.size[name])
	}
	for k := range t.d.k {
		lp += normalPrior(q, g, t.oBeta+k, 0, pr.Beta)
	}
	return lp
}

func (t *multilevelTarget) truth(q []float64) multilevelTruth {
	t.forward(q)
	return multilevelTruth{
		Children: t.d.children, Blocks: t.d.blocks,
		Alpha: q[t.oAlpha], AlphaOverall: q[t.oAlphaOv],
		Sigma: math.Exp(q[t.oLSig]), SigmaOverall: math.Exp(q[t.oLSigOv]),
		Block: slices.Clone(t.blockEff), Base: slices.Clone(t.base), Effect: slices.Clone(t.eff),
		Lambda: slices.Clone(t.lam), LambdaOverall: q[t.oLamOv], OverallEffect: slices.Clone(t.ovEff),
		UnitSD: math.Exp(q[t.oLsdU]), CellSD: math.Exp(q[t.oLsdW]),
		Beta: slices.Clone(q[t.oBeta : t.oBeta+t.d.k]),
	}
}

// armMeanContrasts gives E[untreated] − E[treated] for every child of d with
// rows, and for the overall comparison under key "", for a new unit in d's
// selected block: arm means of the fitted log-normal averaged over the rows'
// covariates, with the unit and cell terms integrated out.
func armMeanContrasts(d *design, t multilevelTruth) map[string]float64 {
	out := map[string]float64{}
	for name, m := range armMeans(d, t) {
		out[name] = m[0] - m[1]
	}
	return out
}

// armMeans gives the untreated and treated arm means, in that order, of every
// child of d with rows and of the overall comparison under key "", defined as
// in armMeanContrasts.
func armMeans(d *design, t multilevelTruth) map[string][2]float64 {
	cur := slices.Index(t.Blocks, d.blocks[d.current()])
	if cur < 0 {
		return nil
	}
	B := len(t.Blocks)
	v := 0.5 * (t.UnitSD*t.UnitSD + t.CellSD*t.CellSD)
	out := map[string][2]float64{}
	for c, name := range d.children {
		tc := slices.Index(t.Children, name)
		if tc < 0 || len(d.byChild[c]) == 0 || d.unsupported[name] != "" {
			continue
		}
		s, sd := t.Sigma, t.Sigma*math.Exp(t.Lambda[tc])
		level := t.Alpha + t.Block[cur] + t.Base[tc] + v
		x := meanExpCovariates(d, d.predictionRows(d.byChild[c]), t.Beta)
		out[name] = [2]float64{math.Exp(level+s*s/2) * x, math.Exp(level-t.Effect[tc*B+cur]+sd*sd/2) * x}
	}
	if len(d.overall) > 0 && d.unsupported[""] == "" {
		s, sd := t.SigmaOverall, t.SigmaOverall*math.Exp(t.LambdaOverall)
		level := t.AlphaOverall + t.Block[cur] + v
		x := meanExpCovariates(d, d.predictionRows(d.overall), t.Beta)
		out[""] = [2]float64{math.Exp(level+s*s/2) * x, math.Exp(level-t.OverallEffect[cur]+sd*sd/2) * x}
	}
	return out
}

// completion gives, for every censored row this draw models, its design row and
// the completion factor E[Value | Value > bound, θ, u, w] / bound: the expected
// full value over the observed bound given this draw's parameters, its unit term
// u and its cell term w. For log(Value) ~ N(μ, s²) truncated below at log c,
//
//	E[Value | Value > c] = exp(μ + s²/2) · Φ((μ + s² − log c)/s) / Φ((μ − log c)/s).
//
// A quantity that accrues in proportion to Value over the same truncated span
// grows by the same factor had the span run to completion.
func (t *multilevelTarget) completion(q []float64) ([]int, []float64) {
	scratch := make([]float64, t.dim())
	t.logp(q, scratch) // sets level, shift, scale, w and the residuals of uncensored rows
	k := t.d.k
	beta := q[t.oBeta : t.oBeta+k]
	location := func(i int) float64 {
		row := &t.packed[i]
		loc := t.level[row.level] + t.blockEff[row.block] + t.w[row.wp] - t.shift[row.shift]
		for j, xv := range t.xs[i*k : i*k+k] {
			loc += xv * beta[j]
		}
		return loc
	}
	sdU := math.Exp(q[t.oLsdU])
	tau2 := sdU * sdU
	var rows []int
	var factors []float64
	for _, g := range t.groups {
		if g.explicit < 0 {
			continue
		}
		// The unit term as logp builds it: u = m + √v·z given the uncensored rows.
		var a, b float64
		for i := int(g.start); i < int(g.end); i++ {
			if row := &t.packed[i]; !row.censored {
				s := t.scale[row.scale]
				w := 1 / (s * s)
				a += w
				b += t.resid[i] * w
			}
		}
		den := 1 + tau2*a
		u := tau2*b/den + math.Sqrt(tau2/den)*q[t.oZU+int(g.explicit)]
		for i := int(g.start); i < int(g.end); i++ {
			row := &t.packed[i]
			if !row.censored {
				continue
			}
			s := t.scale[row.scale]
			mu := location(i) + u
			upper, _ := logPhiAndHazard((mu + s*s - row.logY) / s)
			lower, _ := logPhiAndHazard((mu - row.logY) / s)
			rows = append(rows, t.src[i])
			factors = append(factors, math.Exp(mu+s*s/2-row.logY+upper-lower))
		}
	}
	return rows, factors
}

// varianceTerms is the posterior mean of the model's scale terms and of each
// stratum-block cell term, over every draw.
type varianceTerms struct {
	Sigma, SigmaOverall, UnitSD, CellSD float64
	Cells                               []string  // stratum-block cells: stratum, "\x00", block
	Cell                                []float64 // posterior mean of each cell term, in Cells order
	Draws                               int
}

// stratumBlock splits a cell name into its stratum and block.
func (v varianceTerms) stratumBlock(i int) (string, int) {
	stratum, blockText, _ := strings.Cut(v.Cells[i], "\x00")
	block, _ := strconv.Atoi(blockText)
	return stratum, block
}

func (t *multilevelTarget) quantities(q []float64, key func(child string) string, original []int) map[string]float64 {
	truth := t.truth(q)
	named := map[string]float64{
		"variance/sigma": truth.Sigma, "variance/sigmaOverall": truth.SigmaOverall,
		"variance/unitSD": truth.UnitSD, "variance/cellSD": truth.CellSD,
	}
	for name, m := range armMeans(t.d, truth) {
		named[key(name)] = m[0] - m[1]
		named["treated/"+name] = m[1]
	}
	for i, w := range t.w {
		named["variance/cell/"+strconv.Itoa(i)] = w
	}
	rows, factors := t.completion(q)
	for j, r := range rows {
		if original != nil {
			r = original[r]
		}
		named["completion/"+strconv.Itoa(r)] = factors[j]
	}
	return named
}

// multilevelOutput is what a fit returns beside the contrast draws: per
// censored design row, the completion factor of every draw in the order of the
// draws, the treated arm mean of each child (and of the overall comparison
// under "") in every draw, and the posterior means of the variance terms. The
// treated means are sampled quantities, so the fit gate covers them.
type multilevelOutput struct {
	Completion map[int][]float64
	Treated    map[string][]float64
	Variance   varianceTerms
	// Reason says why nothing was fitted, when the caller skipped the fit.
	Reason string
}

// fitMultilevel samples the model and adds draws of each arm contrast to ds,
// named key(child), key("") for the overall comparison.
func fitMultilevel(d *design, pr multilevelPriors, ignoreCensoring bool, so samplerOptions,
	key func(child string) string, ds *drawSet) (multilevelOutput, error) {
	out := multilevelOutput{Completion: map[int][]float64{}, Treated: map[string][]float64{}}
	supported, original, err := d.supportedCosts()
	if err != nil || supported == nil {
		return out, err
	}
	d = supported
	observed := false
	for _, row := range d.rows {
		observed = observed || !row.missing && !(ignoreCensoring && row.censored)
	}
	if !observed {
		return out, nil
	}
	quantities := func(t logDensity, q []float64) map[string]float64 {
		return t.(*multilevelTarget).quantities(q, key, original)
	}
	sampled := drawSet{Draws: map[string][]float64{}}
	err = runTarget(func() logDensity { return newMultilevelTarget(d, pr, ignoreCensoring) }, quantities, so, &sampled)
	if err != nil {
		return out, err
	}
	take := func(name string) []float64 {
		draws := sampled.Draws[name]
		delete(sampled.Draws, name)
		return draws
	}
	out.Variance = varianceTerms{Draws: len(sampled.Draws["variance/sigma"]), Cells: d.cells, Cell: make([]float64, len(d.cells)),
		Sigma: stat.Mean(take("variance/sigma"), nil), SigmaOverall: stat.Mean(take("variance/sigmaOverall"), nil),
		UnitSD: stat.Mean(take("variance/unitSD"), nil), CellSD: stat.Mean(take("variance/cellSD"), nil)}
	for i := range out.Variance.Cell {
		out.Variance.Cell[i] = stat.Mean(take("variance/cell/"+strconv.Itoa(i)), nil)
	}
	for r, row := range d.rows {
		if row.missing || !row.censored || ignoreCensoring {
			continue
		}
		if original != nil {
			r = original[r]
		}
		out.Completion[r] = take("completion/" + strconv.Itoa(r))
	}
	for name := range sampled.Draws {
		if child, ok := strings.CutPrefix(name, "treated/"); ok {
			out.Treated[child] = take(name)
		}
	}
	for name, draws := range sampled.Draws {
		ds.Draws[name] = append(ds.Draws[name], draws...)
	}
	ds.Divergences += sampled.Divergences
	ds.MaxRhat = math.Max(ds.MaxRhat, sampled.MaxRhat)
	if ds.MinBulkESS == 0 || sampled.MinBulkESS < ds.MinBulkESS {
		ds.MinBulkESS = sampled.MinBulkESS
	}
	if ds.MinTailESS == 0 || sampled.MinTailESS < ds.MinTailESS {
		ds.MinTailESS = sampled.MinTailESS
	}
	return out, nil
}

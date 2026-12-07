package subconscious

// Hierarchical (multilevel) logistic regression for binomial outcomes of a
// two-arm comparison (Gelman and Hill 2007, ch. 14; Gelman et al. 2008, "A
// weakly informative default prior distribution for logistic and other
// regression models", Ann. Appl. Stat. 2(4)). Its output is posterior draws of
// the change in success probability that treatment causes.
//
// successes ~ Binomial(trials, logistic(eta)) with eta = intercept + block
// effect + child baseline (nested in parent) + unit term + x·beta + (treated ?
// phi[child, block] : 0); rows of the overall comparison use their own intercept
// and effect psi[block]. Block effects vary around long-run effects; child
// long-run effects are nested in parents around phi0. phi0 and long-run psi
// have normal priors centred on a caller-chosen value: zero for a neutral
// prior, or a harm for a sceptical one (Spiegelhalter, Freedman and Parmar
// 1994, "Bayesian approaches to randomized trials", JRSS A 157(3)). Rows with
// zero trials are missing and contribute nothing.

import (
	"math"
	"slices"

	"gonum.org/v1/gonum/integrate/quad"
)

type logisticPriors struct {
	Intercept    float64 // N(0, s) on the logit intercepts
	Block        float64 // N(0, s) on each block effect
	Parent       float64 // N(0, s) on each parent baseline
	Child        float64 // N(parent baseline, s) on each child baseline
	Unit         float64 // hn(s) on the sd of unit terms
	Effect       float64 // N(centre, s) on phi0 and psi
	EffectParent float64 // hn(s) on the sd of parent effects around phi0
	EffectChild  float64 // hn(s) on the sd of child effects around their parent
	EffectBlock  float64 // hn(s) on the sd of child block effects around their long-run effect
	OverallBlock float64 // hn(s) on the sd of overall block effects around their long-run effect
	Beta         float64 // N(0, s) on each covariate coefficient
}

type logisticTruth struct {
	Children                    []string
	Blocks                      []int
	Intercept, InterceptOverall float64
	Block                       []float64
	Base                        []float64 // per child
	Effect                      []float64 // per child and block, logit
	OverallEffect               []float64
	UnitSD                      float64
	Beta                        []float64
}

type logisticTarget struct {
	d                                                               *design
	pr                                                              logisticPriors
	centre                                                          float64
	lay                                                             paramLayout
	oA, oAOv, oZB, oZPa, oZCh, oLsdU, oZU                           int
	oPhi0, oLsdPPa, oZPPa, oLsdPCh, oZPCh, oPsi, oBeta              int
	oLsdPB, oZPB, oLsdOB, oZOB                                      int
	blk, parentBase, base, phiParent, phiChild, phi, psi, v         []float64
	gBlk, gParentBase, gBase, gPhiParent, gPhiChild, gPhi, gPsi, gV []float64
}

func newLogisticTarget(d *design, pr logisticPriors, centre float64) *logisticTarget {
	B, Pa, C, U := len(d.blocks), len(d.parents), len(d.children), len(d.units)
	t := &logisticTarget{d: d, pr: pr, centre: centre}
	l := &t.lay
	t.oA, t.oAOv = l.add("a", 1), l.add("aOverall", 1)
	t.oZB, t.oZPa, t.oZCh = l.add("zBlock", B), l.add("zParent", Pa), l.add("zChild", C)
	t.oLsdU, t.oZU = l.add("logSdUnit", 1), l.add("zUnit", U)
	t.oPhi0 = l.add("phi0", 1)
	t.oLsdPPa, t.oZPPa = l.add("logSdEffectParent", 1), l.add("zEffectParent", Pa)
	t.oLsdPCh, t.oZPCh = l.add("logSdEffectChild", 1), l.add("zEffectChild", C)
	t.oLsdPB, t.oZPB = l.add("logSdEffectBlock", 1), l.add("zEffectBlock", C*B)
	t.oPsi = l.add("psi", 1)
	t.oLsdOB, t.oZOB = l.add("logSdOverallBlock", 1), l.add("zOverallBlock", B)
	t.oBeta = l.add("beta", d.k)
	vecs := func(n int) ([]float64, []float64) { return make([]float64, n), make([]float64, n) }
	t.blk, t.gBlk = vecs(B)
	t.parentBase, t.gParentBase = vecs(Pa)
	t.base, t.gBase = vecs(C)
	t.phiParent, t.gPhiParent = vecs(Pa)
	t.phiChild, t.gPhiChild = vecs(C)
	t.phi, t.gPhi = vecs(C * B)
	t.psi, t.gPsi = vecs(B)
	t.v, t.gV = vecs(U)
	return t
}

func (t *logisticTarget) dim() int { return t.lay.dim }

func (t *logisticTarget) forward(q []float64) {
	d := t.d
	sd := func(o int) float64 { return math.Exp(q[o]) }
	sdB, sdPa, sdCh, sdU := t.pr.Block, t.pr.Parent, t.pr.Child, sd(t.oLsdU)
	for b := range t.blk {
		t.blk[b] = sdB * q[t.oZB+b]
	}
	for p := range t.parentBase {
		t.parentBase[p] = sdPa * q[t.oZPa+p]
	}
	for c := range t.base {
		t.base[c] = t.parentBase[d.childParent[c]] + sdCh*q[t.oZCh+c]
	}
	for u := range t.v {
		t.v[u] = sdU * q[t.oZU+u]
	}
	sdPPa, sdPCh := sd(t.oLsdPPa), sd(t.oLsdPCh)
	for p := range t.phiParent {
		t.phiParent[p] = q[t.oPhi0] + sdPPa*q[t.oZPPa+p]
	}
	B, sdPB, sdOB := len(d.blocks), sd(t.oLsdPB), sd(t.oLsdOB)
	for c := range t.phiChild {
		t.phiChild[c] = t.phiParent[d.childParent[c]] + sdPCh*q[t.oZPCh+c]
		for b := range B {
			t.phi[c*B+b] = t.phiChild[c] + sdPB*q[t.oZPB+c*B+b]
		}
	}
	for b := range t.psi {
		t.psi[b] = q[t.oPsi] + sdOB*q[t.oZOB+b]
	}
}

func (t *logisticTarget) logp(q, grad []float64) float64 {
	d, B := t.d, len(t.d.blocks)
	t.forward(q)
	clear(grad)
	for _, g := range [][]float64{t.gBlk, t.gParentBase, t.gBase, t.gPhiParent, t.gPhiChild, t.gPhi, t.gPsi, t.gV} {
		clear(g)
	}
	beta := q[t.oBeta : t.oBeta+d.k]
	lp := 0.0
	for i := range d.rows {
		row := &d.rows[i]
		if row.trials == 0 {
			continue
		}
		eta := t.blk[row.block] + t.v[row.unit]
		for k, x := range row.x {
			eta += x * beta[k]
		}
		if row.overall {
			eta += q[t.oAOv]
			if row.treated {
				eta += t.psi[row.block]
			}
		} else {
			eta += q[t.oA] + t.base[row.child]
			if row.treated {
				eta += t.phi[row.child*B+row.block]
			}
		}
		k, n := float64(row.successes), float64(row.trials)
		lp += k*eta - n*log1pExp(eta)
		ge := k - n*sigmoid(eta)
		t.gBlk[row.block] += ge
		t.gV[row.unit] += ge
		for j, x := range row.x {
			grad[t.oBeta+j] += ge * x
		}
		if row.overall {
			grad[t.oAOv] += ge
			if row.treated {
				t.gPsi[row.block] += ge
			}
		} else {
			grad[t.oA] += ge
			t.gBase[row.child] += ge
			if row.treated {
				t.gPhi[row.child*B+row.block] += ge
			}
		}
	}
	for b, g := range t.gBlk {
		grad[t.oZB+b] += t.pr.Block * g
	}
	for c, g := range t.gBase {
		grad[t.oZCh+c] += t.pr.Child * g
		t.gParentBase[d.childParent[c]] += g
	}
	for p, g := range t.gParentBase {
		grad[t.oZPa+p] += t.pr.Parent * g
	}
	sdU := math.Exp(q[t.oLsdU])
	for u, g := range t.gV {
		grad[t.oZU+u] += sdU * g
		grad[t.oLsdU] += g * t.v[u]
	}
	sdPCh := math.Exp(q[t.oLsdPCh])
	sdPB, sdOB := math.Exp(q[t.oLsdPB]), math.Exp(q[t.oLsdOB])
	for c := range t.gPhiChild {
		for b := range B {
			idx := c*B + b
			g := t.gPhi[idx]
			grad[t.oZPB+idx] += sdPB * g
			grad[t.oLsdPB] += g * sdPB * q[t.oZPB+idx]
			t.gPhiChild[c] += g
		}
	}
	for b, g := range t.gPsi {
		grad[t.oPsi] += g
		grad[t.oZOB+b] += sdOB * g
		grad[t.oLsdOB] += g * sdOB * q[t.oZOB+b]
	}
	for c, g := range t.gPhiChild {
		grad[t.oZPCh+c] += sdPCh * g
		grad[t.oLsdPCh] += g * sdPCh * q[t.oZPCh+c]
		t.gPhiParent[d.childParent[c]] += g
	}
	sdPPa := math.Exp(q[t.oLsdPPa])
	for p, g := range t.gPhiParent {
		grad[t.oZPPa+p] += sdPPa * g
		grad[t.oLsdPPa] += g * sdPPa * q[t.oZPPa+p]
		grad[t.oPhi0] += g
	}
	return lp + t.prior(q, grad)
}

func (t *logisticTarget) prior(q, g []float64) float64 {
	pr, l := t.pr, &t.lay
	lp := normalPrior(q, g, t.oA, 0, pr.Intercept) + normalPrior(q, g, t.oAOv, 0, pr.Intercept)
	lp += halfNormalLogSD(q, g, t.oLsdU, pr.Unit)
	lp += halfNormalLogSD(q, g, t.oLsdPPa, pr.EffectParent) + halfNormalLogSD(q, g, t.oLsdPCh, pr.EffectChild)
	lp += halfNormalLogSD(q, g, t.oLsdPB, pr.EffectBlock) + halfNormalLogSD(q, g, t.oLsdOB, pr.OverallBlock)
	lp += normalPrior(q, g, t.oPhi0, t.centre, pr.Effect) + normalPrior(q, g, t.oPsi, t.centre, pr.Effect)
	for _, name := range []string{"zBlock", "zParent", "zChild", "zUnit", "zEffectParent", "zEffectChild", "zEffectBlock", "zOverallBlock"} {
		lp += zPrior(q, g, l.off[name], l.size[name])
	}
	for k := range t.d.k {
		lp += normalPrior(q, g, t.oBeta+k, 0, pr.Beta)
	}
	return lp
}

func (t *logisticTarget) truth(q []float64) logisticTruth {
	t.forward(q)
	return logisticTruth{
		Children: t.d.children, Blocks: t.d.blocks,
		Intercept: q[t.oA], InterceptOverall: q[t.oAOv],
		Block: slices.Clone(t.blk), Base: slices.Clone(t.base), Effect: slices.Clone(t.phi),
		OverallEffect: slices.Clone(t.psi), UnitSD: math.Exp(q[t.oLsdU]),
		Beta: slices.Clone(q[t.oBeta : t.oBeta+t.d.k]),
	}
}

// probabilityContrasts gives, per child and for the overall comparison under
// key "", P(success | treated) − P(success | untreated), averaged over the
// rows' covariates at the selected block, integrating over new units.
func probabilityContrasts(d *design, t logisticTruth) map[string]float64 {
	cur := slices.Index(t.Blocks, d.blocks[d.current()])
	if cur < 0 {
		return nil
	}
	avg := func(rows []int, level, effect float64) float64 {
		s := 0.0
		for _, i := range rows {
			eta := level
			for k, x := range d.rows[i].x {
				eta += x * t.Beta[k]
			}
			for j, z := range acceptanceQuadrature.nodes {
				u := math.Sqrt2 * t.UnitSD * z
				s += acceptanceQuadrature.weights[j] * (sigmoid(eta+u+effect) - sigmoid(eta+u)) / math.SqrtPi
			}
		}
		return s / float64(len(rows))
	}
	out := map[string]float64{}
	for c, name := range d.children {
		tc := slices.Index(t.Children, name)
		if tc < 0 || len(d.byChild[c]) == 0 {
			continue
		}
		out[name] = avg(d.predictionRows(d.byChild[c]), t.Intercept+t.Block[cur]+t.Base[tc], t.Effect[tc*len(t.Blocks)+cur])
	}
	if len(d.overall) > 0 {
		out[""] = avg(d.predictionRows(d.overall), t.InterceptOverall+t.Block[cur], t.OverallEffect[cur])
	}
	return out
}

var acceptanceQuadrature = func() struct{ nodes, weights []float64 } {
	q := struct{ nodes, weights []float64 }{make([]float64, 32), make([]float64, 32)}
	quad.Hermite{}.FixedLocations(q.nodes, q.weights, math.Inf(-1), math.Inf(1))
	return q
}()

// fitLogistic samples the model with the effect priors centred on centre and
// adds draws of each probability contrast to ds, named key(child), key("") for
// the overall comparison.
func fitLogistic(d *design, pr logisticPriors, centre float64, so samplerOptions,
	key func(child string) string, ds *drawSet) error {
	if !slices.ContainsFunc(d.rows, func(row designRow) bool { return row.trials > 0 }) {
		return nil
	}
	quantities := func(t logDensity, q []float64) map[string]float64 {
		out := map[string]float64{}
		for name, a := range probabilityContrasts(d, t.(*logisticTarget).truth(q)) {
			out[key(name)] = a
		}
		return out
	}
	return runTarget(func() logDensity { return newLogisticTarget(d, pr, centre) }, quantities, so, ds)
}

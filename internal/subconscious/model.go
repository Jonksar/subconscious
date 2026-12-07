package subconscious

// The stage-1 model of docs/design/goal.md ("Inference", "Missing Data", "Rule
// Effect", "Utility", "System", "Outcome"). One Bayesian hierarchical model of
// settled cluster outcomes, fitted by sampler.go, gives posterior draws of each
// rule's saving G_r, its utility U_r = G_r − C_r, the system's assignment effect
// N and the acceptance effects under a neutral and a sceptical prior.
//
// Cost. log(USD) of an outcome is normal with
//
//	location = intercept + period effect + rule baseline + cluster term
//	         + workspace-period term + features·beta − (delivered ? effect[rule, period] : 0)
//	scale    = sigma · exp(delivered ? lambda[rule] : 0)
//
// Rule baselines are drawn around their sub-mind's, sub-minds around zero. A
// rule's effect in a period is drawn around its long-run effect, long-run effects
// around their sub-mind's, sub-minds around the population effect theta. The
// scale effect lambda lets delivery change the tail as well as the location, so
// an effect confined to the expensive tail still moves the arm means. System
// outcomes (no rule) have their own intercept, scale, per-period assignment
// effect and scale effect; holdout is their withheld arm. All outcomes of one
// cluster share its cluster term; clusters of one workspace and period share a
// workspace-period term. A censored outcome contributes the probability that its
// cost exceeds the observed value; a missing one contributes nothing. The
// cluster term is integrated out exactly over a cluster's complete outcomes;
// a cluster with censored outcomes keeps it, centred on its conditional
// posterior given the complete ones (see costTarget.logp). No reported quantity
// needs the terms themselves.
//
// The design asks for a skew-t on log cost. Any Student-t tail on the log scale
// gives every arm an infinite mean in dollars, so G_r, a difference of arm means,
// would not exist. This is the brief's documented fallback: a log-normal with
// censoring, plus the per-rule scale effect above. Arm means are exact:
// E[USD] = exp(location + (scale² + clusterSD² + workspaceSD²)/2).
//
// Acceptance. accepted ~ Binomial(tasks, logistic(eta)) with eta = intercept +
// period + rule baseline (nested in sub-mind) + cluster term + features·beta +
// (delivered ? phi[rule] : 0); system rows use psi for non-holdout. Rule effects
// are nested in sub-minds around phi0. phi0 and psi are centred on zero under
// the neutral prior and on a harm equal to the acceptance margin under the
// sceptical prior. Rows with tasks = 0 are missing and contribute nothing.
//
// Baselines and period effects have fixed-scale normal priors: they are well
// informed by every outcome, and a learned sd over a handful of periods or
// sub-minds only adds a funnel the sampler diverges in. Every other scale is
// learned, sampled on the log scale with a half-normal prior; group terms are
// non-centred (value = sd·z, z ~ N(0, 1)).

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"

	"gonum.org/v1/gonum/stat"
)

const (
	armDelivered   = "delivered"
	armWithheld    = "withheld"
	statusComplete = "complete"
	statusCensored = "censored" // USD is a lower bound
	statusMissing  = "missing"
	maxRhat        = 1.01
	minESS         = 400 // bulk and tail effective sample size every reported quantity needs
)

// clusterOutcome is one settled outcome: a rule's outcome in one eligible
// cluster, or the system outcome of a cluster (empty Agent, Stimulus and Arm).
type clusterOutcome struct {
	Cluster, Workspace string
	Period             int
	Holdout            bool
	Agent, Stimulus    string  // empty for system outcomes
	Arm                string  // "delivered", "withheld"; empty for system outcomes
	Status             string  // "complete", "censored", "missing"
	USD                float64 // main-agent cost in the window
	Operating, Spend   apiCost // a rule's operating cost; a system outcome's sub-mind spend
	Accepted, Tasks    int     // acceptance outcome; Tasks 0 = missing
	Features           []float64
}

func (o clusterOutcome) system() bool { return o.Agent == "" }

func (o clusterOutcome) rule() string { return o.Agent + "/" + o.Stimulus }

// modelPriors holds every prior scale. "hn(s)" is a half-normal with scale s on
// a standard deviation; "N(0, s)" a normal. Log costs are in log dollars and
// effects are log ratios, so 0.3 means about ±30%. Features are expected to be
// standardised.
type modelPriors struct {
	Intercept       float64 // N(0, s) on the rule and system log-cost intercepts. Default 3
	Scale           float64 // N(0, s) on the log of the rule and system log-cost sds, so they stay away from zero. Default 0.75
	Period          float64 // N(0, s) on each period effect. Default 0.5
	Mind            float64 // N(0, s) on each sub-mind baseline. Default 0.5
	Rule            float64 // N(sub-mind baseline, s) on each rule baseline. Default 0.5
	Effect          float64 // N(0, s) on the population log effect theta. Default 0.3
	EffectMind      float64 // hn(s) on the sd of sub-mind effects around theta. Default 0.2
	EffectRule      float64 // hn(s) on the sd of rule long-run effects around their sub-mind. Default 0.2
	EffectPeriod    float64 // hn(s) on the sd of a rule's period effects around its long-run effect. Default 0.1
	ScaleEffect     float64 // hn(s) on the sd of rule scale effects; N(0, s) on the system's. Default 0.2
	SystemEffect    float64 // N(0, s) on the system's long-run log effect. Default 0.3
	SystemPeriod    float64 // hn(s) on the sd of the system's period effects. Default 0.1
	Cluster         float64 // hn(s) on the sd of cluster terms. Default 0.5
	WorkspacePeriod float64 // hn(s) on the sd of workspace-period terms. Default 0.5
	Beta            float64 // N(0, s) on each feature coefficient, both models. Default 1

	AcceptIntercept  float64 // N(0, s) on the logit intercepts. Default 2
	AcceptPeriod     float64 // N(0, s) on each period effect. Default 0.5
	AcceptMind       float64 // N(0, s) on each sub-mind baseline. Default 0.5
	AcceptRule       float64 // N(sub-mind baseline, s) on each rule baseline. Default 0.5
	AcceptCluster    float64 // hn(s). Default 0.5
	AcceptEffect     float64 // N(centre, s) on phi0 and psi. Default 0.5
	AcceptEffectMind float64 // hn(s). Default 0.2
	AcceptEffectRule float64 // hn(s). Default 0.2
	AcceptMargin     float64 // the acceptance margin in probability. Default 0.05
	AcceptReference  float64 // acceptance rate converting the margin to a logit harm. Default 0.8
}

func defaultModelPriors() modelPriors {
	return modelPriors{
		Intercept: 3, Scale: 0.75, Period: 0.5, Mind: 0.5, Rule: 0.5,
		Effect: 0.3, EffectMind: 0.2, EffectRule: 0.2, EffectPeriod: 0.1,
		ScaleEffect: 0.2, SystemEffect: 0.3, SystemPeriod: 0.1,
		Cluster: 0.5, WorkspacePeriod: 0.5, Beta: 1,
		AcceptIntercept: 2, AcceptPeriod: 0.5, AcceptMind: 0.5, AcceptRule: 0.5, AcceptCluster: 0.5,
		AcceptEffect: 0.5, AcceptEffectMind: 0.2, AcceptEffectRule: 0.2,
		AcceptMargin: 0.05, AcceptReference: 0.8,
	}
}

// scepticalCentre is the logit harm equal to the acceptance margin at the reference rate.
func (p modelPriors) scepticalCentre() float64 {
	return -p.AcceptMargin / (p.AcceptReference * (1 - p.AcceptReference))
}

type modelOptions struct {
	Priors          modelPriors
	Holdout         float64 // holdout share h in N
	Seed            uint64
	Chains          int
	Warmup, Draws   int // per chain
	TargetAccept    float64
	MaxDepth        int
	SkipAcceptance  bool // fit the cost model only (tests)
	NeutralOnly     bool // skip the sceptical acceptance fit (tests)
	IgnoreCensoring bool // drop censored rows instead of modelling them (tests)
}

func defaultModelOptions() modelOptions {
	return modelOptions{Priors: defaultModelPriors(), Holdout: 0.10, Seed: 1,
		Chains: 4, Warmup: 500, Draws: 500, TargetAccept: 0.95, MaxDepth: 10}
}

// ---- design: the rows indexed for the targets ----

type modelRow struct {
	sys, treated bool
	rule, mind   int // -1 for system rows
	period       int // index into modelDesign.periods
	cluster, wp  int
	status       string
	logY         float64
	accepted     int
	tasks        int
	x            []float64
	operating    apiCost
	spend        apiCost
}

type modelDesign struct {
	rules    []string
	ruleMind []int
	minds    []string
	periods  []int
	clusters []string
	wps      []string
	k        int
	rows     []modelRow
	byRule   [][]int // row indexes per rule
	system   []int   // system row indexes
}

func (d *modelDesign) current() int { return len(d.periods) - 1 }

func newModelDesign(rows []clusterOutcome) (*modelDesign, error) {
	if len(rows) == 0 {
		return nil, errors.New("model: no outcomes")
	}
	d := &modelDesign{k: len(rows[0].Features)}
	index := func(names []string) map[string]int {
		m := map[string]int{}
		for i, n := range names {
			m[n] = i
		}
		return m
	}
	ruleMind, periodSet, clusterSet, wpSet := map[string]string{}, map[int]bool{}, map[string]bool{}, map[string]bool{}
	for i, o := range rows {
		if len(o.Features) != d.k {
			return nil, fmt.Errorf("model: row %d has %d features, want %d", i, len(o.Features), d.k)
		}
		if err := validOutcome(o); err != nil {
			return nil, fmt.Errorf("model: row %d: %w", i, err)
		}
		if !o.system() {
			ruleMind[o.rule()] = o.Agent
		}
		periodSet[o.Period] = true
		clusterSet[o.Cluster] = true
		wpSet[wpKey(o)] = true
	}
	d.rules = sortedKeys(ruleMind)
	minds := map[string]bool{}
	for _, m := range ruleMind {
		minds[m] = true
	}
	d.minds = sortedKeys(minds)
	for p := range periodSet {
		d.periods = append(d.periods, p)
	}
	slices.Sort(d.periods)
	d.clusters = sortedKeys(clusterSet)
	d.wps = sortedKeys(wpSet)
	ri, mi, ci, wi := index(d.rules), index(d.minds), index(d.clusters), index(d.wps)
	pi := map[int]int{}
	for i, p := range d.periods {
		pi[p] = i
	}
	for _, r := range d.rules {
		d.ruleMind = append(d.ruleMind, mi[ruleMind[r]])
	}
	d.byRule = make([][]int, len(d.rules))
	for _, o := range rows {
		r := modelRow{sys: o.system(), rule: -1, mind: -1, period: pi[o.Period], cluster: ci[o.Cluster],
			wp: wi[wpKey(o)], status: o.Status, accepted: o.Accepted, tasks: o.Tasks, x: o.Features,
			operating: o.Operating, spend: o.Spend}
		if r.status != statusMissing {
			r.logY = math.Log(o.USD)
		}
		if r.sys {
			r.treated = !o.Holdout
			d.system = append(d.system, len(d.rows))
		} else {
			r.rule = ri[o.rule()]
			r.mind = d.ruleMind[r.rule]
			r.treated = o.Arm == armDelivered
			d.byRule[r.rule] = append(d.byRule[r.rule], len(d.rows))
		}
		d.rows = append(d.rows, r)
	}
	return d, nil
}

func validOutcome(o clusterOutcome) error {
	switch o.Status {
	case statusComplete:
		if !(o.USD > 0) || math.IsInf(o.USD, 0) {
			return fmt.Errorf("complete outcome needs a positive cost, got %v", o.USD)
		}
	case statusCensored:
		if !(o.USD > 0) || math.IsInf(o.USD, 0) {
			return fmt.Errorf("censored outcome needs a positive lower bound, got %v", o.USD)
		}
	case statusMissing:
	default:
		return fmt.Errorf("unknown status %q", o.Status)
	}
	if o.Tasks < 0 || o.Accepted < 0 || o.Accepted > o.Tasks {
		return fmt.Errorf("accepted %d of %d tasks", o.Accepted, o.Tasks)
	}
	if o.system() {
		if o.Arm != "" || o.Stimulus != "" {
			return errors.New("system outcome with an arm or stimulus")
		}
		return nil
	}
	if o.Holdout {
		return errors.New("rule outcome in a holdout cluster")
	}
	if o.Arm != armDelivered && o.Arm != armWithheld {
		return fmt.Errorf("unknown arm %q", o.Arm)
	}
	return nil
}

func wpKey(o clusterOutcome) string { return fmt.Sprintf("%s\x00%d", o.Workspace, o.Period) }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// hashOutcomes is the SHA-256 of every field of every row, in order.
func hashOutcomes(rows []clusterOutcome) string {
	h := sha256.New()
	str := func(s string) {
		_ = binary.Write(h, binary.LittleEndian, uint64(len(s)))
		h.Write([]byte(s))
	}
	num := func(v float64) { _ = binary.Write(h, binary.LittleEndian, math.Float64bits(v)) }
	cost := func(c apiCost) {
		num(c.usd)
		if c.known {
			h.Write([]byte{1})
		} else {
			h.Write([]byte{0})
		}
	}
	for _, o := range rows {
		str(o.Cluster)
		str(o.Workspace)
		_ = binary.Write(h, binary.LittleEndian, int64(o.Period))
		if o.Holdout {
			h.Write([]byte{1})
		} else {
			h.Write([]byte{0})
		}
		str(o.Agent)
		str(o.Stimulus)
		str(o.Arm)
		str(o.Status)
		num(o.USD)
		cost(o.Operating)
		cost(o.Spend)
		_ = binary.Write(h, binary.LittleEndian, [2]int64{int64(o.Accepted), int64(o.Tasks)})
		_ = binary.Write(h, binary.LittleEndian, uint64(len(o.Features)))
		for _, x := range o.Features {
			num(x)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ---- parameter layout ----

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

// prior helpers add a log density term and its gradient.

func normalPrior(q, g []float64, o int, mean, sd float64) float64 {
	d := q[o] - mean
	g[o] -= d / (sd * sd)
	return -0.5 * d * d / (sd * sd)
}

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

// ---- cost model ----

// costTruth is the cost model's parameters in natural form, indexed by Rules
// and Periods. Fitted draws and simulator truths share it, so G_r and N have one
// definition.
type costTruth struct {
	Rules           []string
	Periods         []int
	Alpha, AlphaSys float64
	Sigma, SigmaSys float64
	Period          []float64 // per period
	Base            []float64 // per rule
	Effect          []float64 // per rule and period: Effect[r*len(Periods)+p]
	Lambda          []float64 // per rule
	LambdaSys       float64
	SysEffect       []float64 // per period
	ClusterSD, WPSD float64
	Beta            []float64
}

type costTarget struct {
	d                                                                     *modelDesign
	pr                                                                    modelPriors
	lay                                                                   paramLayout
	ignoreCensoring                                                       bool
	oAlpha, oAlphaSys, oLSig, oLSigSys, oZP, oZM, oZR                     int
	oTheta, oLsdEM, oZEM, oLsdER, oZER, oLsdEP, oZEP, oLsdL, oZL, oLamSys int
	oEta, oLsdSP, oZSP, oLsdC, oZC, oLsdW, oZW, oBeta                     int

	tau, mindBase, base, effMind, effRule, eff, lam, sysEff, w          []float64
	gTau, gMindBase, gBase, gEffMind, gEffRule, gEff, gLam, gSysEff, gW []float64

	// The likelihood loop reads packed rows. level indexes alpha+base[r]
	// (rules) or alphaSys (slot R); shift indexes eff (R·P), sysEff (P) or a
	// zero slot; scale indexes sigma, sigmaSys, sigmaSys·e^lambdaSys, then
	// sigma·e^lambda[r].
	packed                []packedRow
	groups                []clusterGroup
	xs                    []float64 // features of packed rows, k per row
	resid                 []float64 // scratch: residuals of rows in integrated clusters
	level, shift, scale   []float64
	gLevel, gShift, gLogS []float64
	completeCount         []int // complete packed rows per scale slot
}

type packedRow struct {
	logY                            float64
	censored                        bool
	level, shift, scale, period, wp int32
}

// clusterGroup is the packed rows [start, end) of one cluster. When all of them
// are complete the cluster term is integrated out exactly (explicit < 0): with
// it, a cluster of one outcome forms a funnel with the residual sd. Otherwise
// explicit indexes the cluster's non-centred term.
type clusterGroup struct{ start, end, explicit int32 }

// pack builds the packed rows grouped by cluster and returns the number of
// clusters that keep an explicit term.
func (t *costTarget) pack() int {
	d, P, R := t.d, len(t.d.periods), len(t.d.rules)
	byCluster := make([][]int, len(d.clusters))
	for i := range d.rows {
		row := &d.rows[i]
		if row.status == statusMissing || t.ignoreCensoring && row.status == statusCensored {
			continue
		}
		byCluster[row.cluster] = append(byCluster[row.cluster], i)
	}
	explicit := 0
	for _, rows := range byCluster {
		if len(rows) == 0 {
			continue
		}
		g := clusterGroup{start: int32(len(t.packed)), explicit: -1}
		for _, i := range rows {
			row := &d.rows[i]
			pr := packedRow{logY: row.logY, censored: row.status == statusCensored, period: int32(row.period),
				wp: int32(row.wp), shift: int32(R*P + P)}
			switch {
			case row.sys && row.treated:
				pr.level, pr.shift, pr.scale = int32(R), int32(R*P+row.period), 2
			case row.sys:
				pr.level, pr.scale = int32(R), 1
			case row.treated:
				pr.level, pr.shift, pr.scale = int32(row.rule), int32(row.rule*P+row.period), int32(3+row.rule)
			default:
				pr.level, pr.scale = int32(row.rule), 0
			}
			if pr.censored && g.explicit < 0 {
				g.explicit = int32(explicit)
				explicit++
			}
			t.packed = append(t.packed, pr)
			t.xs = append(t.xs, row.x...)
		}
		g.end = int32(len(t.packed))
		t.groups = append(t.groups, g)
	}
	t.resid = make([]float64, len(t.packed))
	vecs := func(n int) ([]float64, []float64) { return make([]float64, n), make([]float64, n) }
	t.level, t.gLevel = vecs(R + 1)
	t.shift, t.gShift = vecs(R*P + P + 1)
	t.scale, t.gLogS = vecs(3 + R)
	t.completeCount = make([]int, 3+R)
	for _, pr := range t.packed {
		if !pr.censored {
			t.completeCount[pr.scale]++
		}
	}
	return explicit
}

func newCostTarget(d *modelDesign, pr modelPriors, ignoreCensoring bool) *costTarget {
	t := &costTarget{d: d, pr: pr, ignoreCensoring: ignoreCensoring}
	P, M, R, C, W := len(d.periods), len(d.minds), len(d.rules), t.pack(), len(d.wps)
	l := &t.lay
	t.oAlpha, t.oAlphaSys = l.add("alpha", 1), l.add("alphaSys", 1)
	t.oLSig, t.oLSigSys = l.add("logSigma", 1), l.add("logSigmaSys", 1)
	t.oZP, t.oZM, t.oZR = l.add("zPeriod", P), l.add("zMind", M), l.add("zRule", R)
	t.oTheta = l.add("theta", 1)
	t.oLsdEM, t.oZEM = l.add("logSdEffectMind", 1), l.add("zEffectMind", M)
	t.oLsdER, t.oZER = l.add("logSdEffectRule", 1), l.add("zEffectRule", R)
	t.oLsdEP, t.oZEP = l.add("logSdEffectPeriod", 1), l.add("zEffectPeriod", R*P)
	t.oLsdL, t.oZL = l.add("logSdScaleEffect", 1), l.add("zScaleEffect", R)
	t.oLamSys = l.add("lambdaSys", 1)
	t.oEta, t.oLsdSP, t.oZSP = l.add("eta", 1), l.add("logSdSysPeriod", 1), l.add("zSysPeriod", P)
	t.oLsdC, t.oZC = l.add("logSdCluster", 1), l.add("zCluster", C)
	t.oLsdW, t.oZW = l.add("logSdWorkspacePeriod", 1), l.add("zWorkspacePeriod", W)
	t.oBeta = l.add("beta", d.k)
	vecs := func(n int) ([]float64, []float64) { return make([]float64, n), make([]float64, n) }
	t.tau, t.gTau = vecs(P)
	t.mindBase, t.gMindBase = vecs(M)
	t.base, t.gBase = vecs(R)
	t.effMind, t.gEffMind = vecs(M)
	t.effRule, t.gEffRule = vecs(R)
	t.eff, t.gEff = vecs(R * P)
	t.lam, t.gLam = vecs(R)
	t.sysEff, t.gSysEff = vecs(P)

	t.w, t.gW = vecs(W)
	return t
}

func (t *costTarget) dim() int { return t.lay.dim }

func (t *costTarget) forward(q []float64) {
	d, P := t.d, len(t.d.periods)
	sd := func(o int) float64 { return math.Exp(q[o]) }
	sdP, sdM, sdR := t.pr.Period, t.pr.Mind, t.pr.Rule
	for p := range t.tau {
		t.tau[p] = sdP * q[t.oZP+p]
	}
	for m := range t.mindBase {
		t.mindBase[m] = sdM * q[t.oZM+m]
	}
	for r := range t.base {
		t.base[r] = t.mindBase[d.ruleMind[r]] + sdR*q[t.oZR+r]
	}
	sdEM, sdER, sdEP := sd(t.oLsdEM), sd(t.oLsdER), sd(t.oLsdEP)
	for m := range t.effMind {
		t.effMind[m] = q[t.oTheta] + sdEM*q[t.oZEM+m]
	}
	for r := range t.effRule {
		t.effRule[r] = t.effMind[d.ruleMind[r]] + sdER*q[t.oZER+r]
		for p := range P {
			t.eff[r*P+p] = t.effRule[r] + sdEP*q[t.oZEP+r*P+p]
		}
	}
	sdL := sd(t.oLsdL)
	for r := range t.lam {
		t.lam[r] = sdL * q[t.oZL+r]
	}
	sdSP := sd(t.oLsdSP)
	for p := range t.sysEff {
		t.sysEff[p] = q[t.oEta] + sdSP*q[t.oZSP+p]
	}
	sdW := sd(t.oLsdW)
	for j := range t.w {
		t.w[j] = sdW * q[t.oZW+j]
	}
}

func (t *costTarget) logp(q, grad []float64) float64 {
	d, P := t.d, len(t.d.periods)
	t.forward(q)
	clear(grad)
	for _, g := range [][]float64{t.gTau, t.gMindBase, t.gBase, t.gEffMind, t.gEffRule, t.gEff, t.gLam, t.gSysEff, t.gW} {
		clear(g)
	}
	R, k := len(d.rules), d.k
	for r := range R {
		t.level[r] = q[t.oAlpha] + t.base[r]
	}
	t.level[R] = q[t.oAlphaSys]
	copy(t.shift, t.eff)
	copy(t.shift[R*P:], t.sysEff)
	logS := [3]float64{q[t.oLSig], q[t.oLSigSys], q[t.oLSigSys] + q[t.oLamSys]}
	for i, ls := range logS {
		t.scale[i] = math.Exp(ls)
	}
	for r := range R {
		t.scale[3+r] = math.Exp(q[t.oLSig] + t.lam[r])
	}
	clear(t.gLevel)
	clear(t.gShift)
	clear(t.gLogS)
	beta := q[t.oBeta : t.oBeta+k]
	gBeta := grad[t.oBeta : t.oBeta+k]
	location := func(i int) float64 {
		row := &t.packed[i]
		loc := t.level[row.level] + t.tau[row.period] + t.w[row.wp] - t.shift[row.shift]
		for j, xv := range t.xs[i*k : i*k+k] {
			loc += xv * beta[j]
		}
		return loc
	}
	accumulate := func(i int, gl, gs float64) {
		row := &t.packed[i]
		t.gLevel[row.level] += gl
		t.gTau[row.period] += gl
		t.gW[row.wp] += gl
		t.gShift[row.shift] -= gl
		t.gLogS[row.scale] += gs
		for j, xv := range t.xs[i*k : i*k+k] {
			gBeta[j] += gl * xv
		}
	}
	sdC := math.Exp(q[t.oLsdC])
	tau2 := sdC * sdC
	lp := 0.0 // -log s of complete rows is added per scale slot below
	for _, g := range t.groups {
		// The complete rows' residuals r are jointly normal with covariance
		// diag(s²) + tau²·11ᵀ, the cluster term integrated out; given them the
		// term is N(m, v). A cluster with censored rows keeps the term as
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
		grad[t.oLsdC] += tau2 * (b*b/(den*den) - a/den)
		var gu, z, sv float64
		if g.explicit >= 0 {
			z, sv = q[t.oZC+int(g.explicit)], math.Sqrt(v)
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
			grad[t.oZC+int(g.explicit)] += gu * sv
			grad[t.oLsdC] += gu * (2*m + z*sv) / den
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
	for r := range R {
		grad[t.oAlpha] += t.gLevel[r]
		t.gBase[r] += t.gLevel[r]
	}
	grad[t.oAlphaSys] += t.gLevel[R]
	copy(t.gEff, t.gShift[:R*P])
	copy(t.gSysEff, t.gShift[R*P:R*P+P])
	grad[t.oLSig] += t.gLogS[0]
	grad[t.oLSigSys] += t.gLogS[1] + t.gLogS[2]
	grad[t.oLamSys] += t.gLogS[2]
	for r := range R {
		grad[t.oLSig] += t.gLogS[3+r]
		t.gLam[r] += t.gLogS[3+r]
	}
	t.backward(q, grad)
	return lp + t.prior(q, grad)
}

// completeLogScale is Σ log s over complete rows, counted by scale slot.
func (t *costTarget) completeLogScale() float64 {
	s := 0.0
	for i, n := range t.completeCount {
		if n > 0 {
			s += float64(n) * math.Log(t.scale[i])
		}
	}
	return s
}

// backward carries the gradients of the derived terms to the free parameters.
func (t *costTarget) backward(q, grad []float64) {
	d, P := t.d, len(t.d.periods)
	leaf := func(oLsd, oZ int, gv, v []float64) { // v = sd·z
		sd := math.Exp(q[oLsd])
		for i := range gv {
			grad[oZ+i] += sd * gv[i]
			grad[oLsd] += gv[i] * v[i]
		}
	}
	for p, g := range t.gTau {
		grad[t.oZP+p] += t.pr.Period * g
	}
	for r, g := range t.gBase {
		grad[t.oZR+r] += t.pr.Rule * g
		t.gMindBase[d.ruleMind[r]] += g
	}
	for m, g := range t.gMindBase {
		grad[t.oZM+m] += t.pr.Mind * g
	}
	sdEP := math.Exp(q[t.oLsdEP])
	for r := range t.gEffRule {
		for p := range P {
			g := t.gEff[r*P+p]
			grad[t.oZEP+r*P+p] += sdEP * g
			grad[t.oLsdEP] += g * sdEP * q[t.oZEP+r*P+p]
			t.gEffRule[r] += g
		}
	}
	sdER := math.Exp(q[t.oLsdER])
	for r, g := range t.gEffRule {
		grad[t.oZER+r] += sdER * g
		grad[t.oLsdER] += g * sdER * q[t.oZER+r]
		t.gEffMind[d.ruleMind[r]] += g
	}
	sdEM := math.Exp(q[t.oLsdEM])
	for m, g := range t.gEffMind {
		grad[t.oZEM+m] += sdEM * g
		grad[t.oLsdEM] += g * sdEM * q[t.oZEM+m]
		grad[t.oTheta] += g
	}
	leaf(t.oLsdL, t.oZL, t.gLam, t.lam)
	sdSP := math.Exp(q[t.oLsdSP])
	for p, g := range t.gSysEff {
		grad[t.oZSP+p] += sdSP * g
		grad[t.oLsdSP] += g * sdSP * q[t.oZSP+p]
		grad[t.oEta] += g
	}

	leaf(t.oLsdW, t.oZW, t.gW, t.w)
}

func (t *costTarget) prior(q, g []float64) float64 {
	pr, l := t.pr, &t.lay
	lp := normalPrior(q, g, t.oAlpha, 0, pr.Intercept) + normalPrior(q, g, t.oAlphaSys, 0, pr.Intercept)
	// A residual sd near zero would let one-outcome clusters' terms absorb all
	// the noise, a funnel; the log-normal prior keeps it away from zero.
	lp += normalPrior(q, g, t.oLSig, 0, pr.Scale) + normalPrior(q, g, t.oLSigSys, 0, pr.Scale)
	for _, h := range []struct {
		o     int
		scale float64
	}{{t.oLsdEM, pr.EffectMind},
		{t.oLsdER, pr.EffectRule}, {t.oLsdEP, pr.EffectPeriod}, {t.oLsdL, pr.ScaleEffect},
		{t.oLsdSP, pr.SystemPeriod}, {t.oLsdC, pr.Cluster}, {t.oLsdW, pr.WorkspacePeriod}} {
		lp += halfNormalLogSD(q, g, h.o, h.scale)
	}
	lp += normalPrior(q, g, t.oTheta, 0, pr.Effect) + normalPrior(q, g, t.oEta, 0, pr.SystemEffect)
	lp += normalPrior(q, g, t.oLamSys, 0, pr.ScaleEffect)
	for _, name := range []string{"zPeriod", "zMind", "zRule", "zEffectMind", "zEffectRule", "zEffectPeriod",
		"zScaleEffect", "zSysPeriod", "zCluster", "zWorkspacePeriod"} {
		lp += zPrior(q, g, l.off[name], l.size[name])
	}
	for k := range t.d.k {
		lp += normalPrior(q, g, t.oBeta+k, 0, pr.Beta)
	}
	return lp
}

func (t *costTarget) truth(q []float64) costTruth {
	t.forward(q)
	return costTruth{
		Rules: t.d.rules, Periods: t.d.periods,
		Alpha: q[t.oAlpha], AlphaSys: q[t.oAlphaSys],
		Sigma: math.Exp(q[t.oLSig]), SigmaSys: math.Exp(q[t.oLSigSys]),
		Period: slices.Clone(t.tau), Base: slices.Clone(t.base), Effect: slices.Clone(t.eff),
		Lambda: slices.Clone(t.lam), LambdaSys: q[t.oLamSys], SysEffect: slices.Clone(t.sysEff),
		ClusterSD: math.Exp(q[t.oLsdC]), WPSD: math.Exp(q[t.oLsdW]),
		Beta: slices.Clone(q[t.oBeta : t.oBeta+t.d.k]),
	}
}

// meanExpFeatures is the average of exp(x·beta) over the given rows.
func meanExpFeatures(d *modelDesign, rows []int, beta []float64) float64 {
	s := 0.0
	for _, i := range rows {
		xb := 0.0
		for k, x := range d.rows[i].x {
			xb += x * beta[k]
		}
		s += math.Exp(xb)
	}
	return s / float64(len(rows))
}

// costGains gives G_r for every rule of d with rows, and the gross system
// saving Ȳ_holdout − Ȳ_non-holdout under key "", for an eligible cluster in d's
// current period: arm means of the fitted log-normal averaged over the outcomes'
// features, with the cluster and workspace-period terms integrated out.
func costGains(d *modelDesign, t costTruth) map[string]float64 {
	cur := slices.Index(t.Periods, d.periods[d.current()])
	if cur < 0 {
		return nil
	}
	P := len(t.Periods)
	v := 0.5 * (t.ClusterSD*t.ClusterSD + t.WPSD*t.WPSD)
	out := map[string]float64{}
	for r, name := range d.rules {
		tr := slices.Index(t.Rules, name)
		if tr < 0 || len(d.byRule[r]) == 0 {
			continue
		}
		s, sd := t.Sigma, t.Sigma*math.Exp(t.Lambda[tr])
		level := t.Alpha + t.Period[cur] + t.Base[tr] + v
		w := math.Exp(level + s*s/2)
		dl := math.Exp(level - t.Effect[tr*P+cur] + sd*sd/2)
		out[name] = (w - dl) * meanExpFeatures(d, d.byRule[r], t.Beta)
	}
	if len(d.system) > 0 {
		s, sd := t.SigmaSys, t.SigmaSys*math.Exp(t.LambdaSys)
		level := t.AlphaSys + t.Period[cur] + v
		w := math.Exp(level + s*s/2)
		dl := math.Exp(level - t.SysEffect[cur] + sd*sd/2)
		out[""] = (w - dl) * meanExpFeatures(d, d.system, t.Beta)
	}
	return out
}

// ---- acceptance model ----

type acceptTruth struct {
	Rules                   []string
	Periods                 []int
	Intercept, InterceptSys float64
	Period                  []float64
	Base                    []float64 // per rule
	Effect                  []float64 // per rule, logit
	SysEffect               float64
	ClusterSD               float64
	Beta                    []float64
}

type acceptTarget struct {
	d                                              *modelDesign
	pr                                             modelPriors
	centre                                         float64
	lay                                            paramLayout
	oA, oASys, oZP, oZM, oZR, oLsdC, oZC           int
	oPhi0, oLsdPM, oZPM, oLsdPR, oZPR, oPsi, oBeta int
	per, mindBase, base, phiMind, phi, v           []float64
	gPer, gMindBase, gBase, gPhiMind, gPhi, gV     []float64
}

func newAcceptTarget(d *modelDesign, pr modelPriors, centre float64) *acceptTarget {
	P, M, R, C := len(d.periods), len(d.minds), len(d.rules), len(d.clusters)
	t := &acceptTarget{d: d, pr: pr, centre: centre}
	l := &t.lay
	t.oA, t.oASys = l.add("a", 1), l.add("aSys", 1)
	t.oZP, t.oZM, t.oZR = l.add("zPeriod", P), l.add("zMind", M), l.add("zRule", R)
	t.oLsdC, t.oZC = l.add("logSdCluster", 1), l.add("zCluster", C)
	t.oPhi0 = l.add("phi0", 1)
	t.oLsdPM, t.oZPM = l.add("logSdEffectMind", 1), l.add("zEffectMind", M)
	t.oLsdPR, t.oZPR = l.add("logSdEffectRule", 1), l.add("zEffectRule", R)
	t.oPsi = l.add("psi", 1)
	t.oBeta = l.add("beta", d.k)
	vecs := func(n int) ([]float64, []float64) { return make([]float64, n), make([]float64, n) }
	t.per, t.gPer = vecs(P)
	t.mindBase, t.gMindBase = vecs(M)
	t.base, t.gBase = vecs(R)
	t.phiMind, t.gPhiMind = vecs(M)
	t.phi, t.gPhi = vecs(R)
	t.v, t.gV = vecs(C)
	return t
}

func (t *acceptTarget) dim() int { return t.lay.dim }

func (t *acceptTarget) forward(q []float64) {
	d := t.d
	sd := func(o int) float64 { return math.Exp(q[o]) }
	sdP, sdM, sdR, sdC := t.pr.AcceptPeriod, t.pr.AcceptMind, t.pr.AcceptRule, sd(t.oLsdC)
	for p := range t.per {
		t.per[p] = sdP * q[t.oZP+p]
	}
	for m := range t.mindBase {
		t.mindBase[m] = sdM * q[t.oZM+m]
	}
	for r := range t.base {
		t.base[r] = t.mindBase[d.ruleMind[r]] + sdR*q[t.oZR+r]
	}
	for c := range t.v {
		t.v[c] = sdC * q[t.oZC+c]
	}
	sdPM, sdPR := sd(t.oLsdPM), sd(t.oLsdPR)
	for m := range t.phiMind {
		t.phiMind[m] = q[t.oPhi0] + sdPM*q[t.oZPM+m]
	}
	for r := range t.phi {
		t.phi[r] = t.phiMind[d.ruleMind[r]] + sdPR*q[t.oZPR+r]
	}
}

func (t *acceptTarget) logp(q, grad []float64) float64 {
	d := t.d
	t.forward(q)
	clear(grad)
	for _, g := range [][]float64{t.gPer, t.gMindBase, t.gBase, t.gPhiMind, t.gPhi, t.gV} {
		clear(g)
	}
	beta := q[t.oBeta : t.oBeta+d.k]
	lp := 0.0
	for i := range d.rows {
		row := &d.rows[i]
		if row.tasks == 0 {
			continue
		}
		eta := t.per[row.period] + t.v[row.cluster]
		for k, x := range row.x {
			eta += x * beta[k]
		}
		if row.sys {
			eta += q[t.oASys]
			if row.treated {
				eta += q[t.oPsi]
			}
		} else {
			eta += q[t.oA] + t.base[row.rule]
			if row.treated {
				eta += t.phi[row.rule]
			}
		}
		k, n := float64(row.accepted), float64(row.tasks)
		lp += k*eta - n*log1pExp(eta)
		ge := k - n*sigmoid(eta)
		t.gPer[row.period] += ge
		t.gV[row.cluster] += ge
		for j, x := range row.x {
			grad[t.oBeta+j] += ge * x
		}
		if row.sys {
			grad[t.oASys] += ge
			if row.treated {
				grad[t.oPsi] += ge
			}
		} else {
			grad[t.oA] += ge
			t.gBase[row.rule] += ge
			if row.treated {
				t.gPhi[row.rule] += ge
			}
		}
	}
	for p, g := range t.gPer {
		grad[t.oZP+p] += t.pr.AcceptPeriod * g
	}
	for r, g := range t.gBase {
		grad[t.oZR+r] += t.pr.AcceptRule * g
		t.gMindBase[d.ruleMind[r]] += g
	}
	for m, g := range t.gMindBase {
		grad[t.oZM+m] += t.pr.AcceptMind * g
	}
	sdC := math.Exp(q[t.oLsdC])
	for c, g := range t.gV {
		grad[t.oZC+c] += sdC * g
		grad[t.oLsdC] += g * t.v[c]
	}
	sdPR := math.Exp(q[t.oLsdPR])
	for r, g := range t.gPhi {
		grad[t.oZPR+r] += sdPR * g
		grad[t.oLsdPR] += g * sdPR * q[t.oZPR+r]
		t.gPhiMind[d.ruleMind[r]] += g
	}
	sdPM := math.Exp(q[t.oLsdPM])
	for m, g := range t.gPhiMind {
		grad[t.oZPM+m] += sdPM * g
		grad[t.oLsdPM] += g * sdPM * q[t.oZPM+m]
		grad[t.oPhi0] += g
	}
	return lp + t.prior(q, grad)
}

func (t *acceptTarget) prior(q, g []float64) float64 {
	pr, l := t.pr, &t.lay
	lp := normalPrior(q, g, t.oA, 0, pr.AcceptIntercept) + normalPrior(q, g, t.oASys, 0, pr.AcceptIntercept)
	lp += halfNormalLogSD(q, g, t.oLsdC, pr.AcceptCluster)
	lp += halfNormalLogSD(q, g, t.oLsdPM, pr.AcceptEffectMind) + halfNormalLogSD(q, g, t.oLsdPR, pr.AcceptEffectRule)
	lp += normalPrior(q, g, t.oPhi0, t.centre, pr.AcceptEffect) + normalPrior(q, g, t.oPsi, t.centre, pr.AcceptEffect)
	for _, name := range []string{"zPeriod", "zMind", "zRule", "zCluster", "zEffectMind", "zEffectRule"} {
		lp += zPrior(q, g, l.off[name], l.size[name])
	}
	for k := range t.d.k {
		lp += normalPrior(q, g, t.oBeta+k, 0, pr.Beta)
	}
	return lp
}

func (t *acceptTarget) truth(q []float64) acceptTruth {
	t.forward(q)
	return acceptTruth{
		Rules: t.d.rules, Periods: t.d.periods,
		Intercept: q[t.oA], InterceptSys: q[t.oASys],
		Period: slices.Clone(t.per), Base: slices.Clone(t.base), Effect: slices.Clone(t.phi),
		SysEffect: q[t.oPsi], ClusterSD: math.Exp(q[t.oLsdC]),
		Beta: slices.Clone(q[t.oBeta : t.oBeta+t.d.k]),
	}
}

// acceptEffects gives, per rule and for the system under key "", the change in
// acceptance probability that delivery causes, averaged over the outcomes'
// features at the current period for a typical cluster (cluster term zero).
func acceptEffects(d *modelDesign, t acceptTruth) map[string]float64 {
	cur := slices.Index(t.Periods, d.periods[d.current()])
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
			s += sigmoid(eta+effect) - sigmoid(eta)
		}
		return s / float64(len(rows))
	}
	out := map[string]float64{}
	for r, name := range d.rules {
		tr := slices.Index(t.Rules, name)
		if tr < 0 || len(d.byRule[r]) == 0 {
			continue
		}
		out[name] = avg(d.byRule[r], t.Intercept+t.Period[cur]+t.Base[tr], t.Effect[tr])
	}
	if len(d.system) > 0 {
		out[""] = avg(d.system, t.InterceptSys+t.Period[cur], t.SysEffect)
	}
	return out
}

// ---- numerics ----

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

// ---- fit ----

type modelFit struct {
	Seed        uint64
	InputHash   string
	Draws       map[string][]float64 // named posterior draws, chains concatenated in order
	Unknown     map[string]string    // reported quantities that are unknown, with the reason
	Divergences int
	MaxRhat     float64
	MinBulkESS  float64 // over every reported quantity the sampler produced
	MinTailESS  float64
}

// summary gives the posterior mean and 90% interval of a reported quantity.
func (f *modelFit) summary(name string) (mean, lo, hi float64, known bool) {
	if f == nil || len(f.Draws[name]) == 0 {
		return 0, 0, 0, false
	}
	draws := f.Draws[name]
	sorted := slices.Clone(draws)
	slices.Sort(sorted)
	return stat.Mean(sorted, nil), stat.Quantile(interval90, stat.Empirical, sorted, nil),
		stat.Quantile(1-interval90, stat.Empirical, sorted, nil), true
}

// probability gives the posterior probability that a quantity exceeds threshold.
func (f *modelFit) probability(name string, threshold float64) (float64, bool) {
	if f == nil || len(f.Draws[name]) == 0 {
		return 0, false
	}
	draws := f.Draws[name]
	n := 0
	for _, v := range draws {
		if v > threshold {
			n++
		}
	}
	return float64(n) / float64(len(draws)), true
}

func (o modelOptions) sampler(stream uint64) samplerOptions {
	return samplerOptions{chains: o.Chains, warmup: o.Warmup, draws: o.Draws, targetAccept: o.TargetAccept,
		maxDepth: o.MaxDepth, seed: o.Seed, stream: stream}
}

// runTarget samples a target and turns each draw into named quantities. A
// divergence after warm-up, or for any quantity an R-hat above maxRhat or a bulk
// or tail effective sample size below minESS, fails.
func runTarget(newTarget func() logDensity, quantities func(logDensity, []float64) map[string]float64,
	o modelOptions, stream uint64, fit *modelFit) error {
	res, err := sampleChains(newTarget, func(rng *rand.Rand, q []float64) {
		for i := range q {
			q[i] = 2*rng.Float64() - 1 // Stan's default: uniform(-2, 2) on the unconstrained scale, narrowed
		}
	}, o.sampler(stream))
	if err != nil {
		return err
	}
	return collectDraws(res, newTarget(), quantities, fit)
}

func collectDraws(res []chainResult, target logDensity, quantities func(logDensity, []float64) map[string]float64, fit *modelFit) error {
	perChain := map[string][][]float64{}
	for c, ch := range res {
		fit.Divergences += ch.divergences
		for _, q := range ch.draws {
			for name, v := range quantities(target, q) {
				if perChain[name] == nil {
					perChain[name] = make([][]float64, len(res))
				}
				perChain[name][c] = append(perChain[name][c], v)
			}
		}
	}
	if fit.Divergences > 0 {
		return fmt.Errorf("model: %d divergent transitions after warm-up", fit.Divergences)
	}
	for _, name := range sortedKeys(perChain) {
		chains := perChain[name]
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
		fit.MaxRhat = math.Max(fit.MaxRhat, rhat)
		if fit.MinBulkESS == 0 || bulk < fit.MinBulkESS {
			fit.MinBulkESS = bulk
		}
		if fit.MinTailESS == 0 || tail < fit.MinTailESS {
			fit.MinTailESS = tail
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
		for _, ch := range chains {
			fit.Draws[name] = append(fit.Draws[name], ch...)
		}
	}
	return nil
}

// fitModel fits the cost model and the two acceptance models. Callers treat an
// error as an unknown estimate.
func fitModel(rows []clusterOutcome, o modelOptions) (*modelFit, error) {
	d, err := newModelDesign(rows)
	if err != nil {
		return nil, err
	}
	fit := &modelFit{Seed: o.Seed, InputHash: hashOutcomes(rows), Draws: map[string][]float64{}, Unknown: map[string]string{}}
	costQ := func(t logDensity, q []float64) map[string]float64 {
		out := map[string]float64{}
		for name, g := range costGains(d, t.(*costTarget).truth(q)) {
			if name == "" {
				out["N/gross"] = (1 - o.Holdout) * g
			} else {
				out["G/"+name] = g
			}
		}
		return out
	}
	newCost := func() logDensity { return newCostTarget(d, o.Priors, o.IgnoreCensoring) }
	if err := runTarget(newCost, costQ, o, 0, fit); err != nil {
		return nil, fmt.Errorf("cost %w", err)
	}
	if !o.SkipAcceptance {
		priors := []struct {
			label  string
			centre float64
		}{{"neutral", 0}, {"sceptical", o.Priors.scepticalCentre()}}
		if o.NeutralOnly {
			priors = priors[:1]
		}
		for i, p := range priors {
			accQ := func(t logDensity, q []float64) map[string]float64 {
				out := map[string]float64{}
				for name, a := range acceptEffects(d, t.(*acceptTarget).truth(q)) {
					if name == "" {
						name = "system"
					}
					out["A/"+name+"/"+p.label] = a
				}
				return out
			}
			newAcc := func() logDensity { return newAcceptTarget(d, o.Priors, p.centre) }
			if err := runTarget(newAcc, accQ, o, uint64(i+1), fit); err != nil {
				return nil, fmt.Errorf("%s acceptance %w", p.label, err)
			}
		}
	}
	addSpend(d, o, fit)
	return fit, nil
}

// addSpend adds C_r, U_r, S and N. Operating cost and system spend are observed
// per outcome; their uncertainty is a Bayesian bootstrap of the mean, one weight
// vector per posterior draw, seeded from the fit seed. An unknown cost makes the
// mean, and every quantity built on it, unknown.
func addSpend(d *modelDesign, o modelOptions, fit *modelFit) {
	rng := rand.New(rand.NewPCG(o.Seed, 0xc057))
	n := o.Chains * o.Draws
	boot := func(rows []int, cost func(modelRow) apiCost) ([]float64, bool) {
		values := make([]float64, len(rows))
		for i, r := range rows {
			c := cost(d.rows[r])
			if !c.known {
				return nil, false
			}
			values[i] = c.usd
		}
		out := make([]float64, n)
		for j := range out {
			total, weighted := 0.0, 0.0
			for _, v := range values {
				w := rng.ExpFloat64()
				total += w
				weighted += w * v
			}
			out[j] = weighted / total
		}
		return out, true
	}
	for r, name := range d.rules {
		if len(d.byRule[r]) == 0 {
			continue
		}
		c, ok := boot(d.byRule[r], func(row modelRow) apiCost { return row.operating })
		if !ok {
			fit.Unknown["C/"+name] = "an operating cost is unknown"
			fit.Unknown["U/"+name] = "an operating cost is unknown"
			continue
		}
		fit.Draws["C/"+name] = c
		if g, ok := fit.Draws["G/"+name]; ok {
			u := make([]float64, n)
			for j := range u {
				u[j] = g[j] - c[j]
			}
			fit.Draws["U/"+name] = u
		}
	}
	if len(d.system) == 0 {
		return
	}
	s, ok := boot(d.system, func(row modelRow) apiCost {
		if !row.treated {
			return apiCost{known: true} // holdouts count with zero spend
		}
		return row.spend
	})
	if !ok {
		fit.Unknown["S"] = "a system spend is unknown"
		fit.Unknown["N"] = "a system spend is unknown"
		return
	}
	fit.Draws["S"] = s
	if g, ok := fit.Draws["N/gross"]; ok {
		nDraws := make([]float64, n)
		for j := range nDraws {
			nDraws[j] = g[j] - s[j]
		}
		fit.Draws["N"] = nDraws
	}
}

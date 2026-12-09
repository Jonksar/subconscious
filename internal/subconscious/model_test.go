package subconscious

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gonum.org/v1/gonum/stat/distuv"
)

func slowModelTests() bool { return os.Getenv("SUBCONSCIOUS_SLOW_TESTS") == "1" }

// testRules is n rules spread over sub-minds "m0", "m1", ... three to a sub-mind.
func testRules(n int, rate float64) []simRule {
	rules := make([]simRule, n)
	for i := range rules {
		rules[i] = simRule{Agent: "m" + string(rune('a'+i/3)), Stimulus: "s" + string(rune('a'+i%26)) + string(rune('a'+i/26)), Rate: rate}
	}
	return rules
}

// fixedSim is a design with known parameters: every rule effect equal to
// effect (a log ratio), no scale effects, moderate noise.
func fixedSim(clusters, periods int, rules []simRule, effect float64) simParams {
	names := simParams{Rules: rules}.ruleNames()
	P, R := periods, len(rules)
	ct := multilevelTruth{Children: names, Blocks: simParams{Periods: P}.periodList(),
		Alpha: 0.5, AlphaOverall: 1.2, Sigma: 0.9, SigmaOverall: 0.9,
		Block: make([]float64, P), Base: make([]float64, R), Effect: make([]float64, R*P),
		Lambda: make([]float64, R), OverallEffect: make([]float64, P), UnitSD: 0.3, CellSD: 0.2,
		Beta: []float64{0.3, -0.2}}
	for i := range ct.Effect {
		ct.Effect[i] = effect
	}
	for p := range ct.OverallEffect {
		ct.OverallEffect[p] = effect
	}
	for r := range ct.Base {
		ct.Base[r] = 0.1 * float64(r%3-1)
	}
	at := logisticTruth{Children: names, Blocks: ct.Blocks, Intercept: 1.4, InterceptOverall: 1.4,
		Block: make([]float64, P), Base: make([]float64, R), Effect: make([]float64, R*P), OverallEffect: make([]float64, P),
		UnitSD: 0.3, Beta: []float64{0.2, 0}}
	return simParams{Clusters: clusters, Periods: P, Workspaces: 6, Rules: rules, Holdout: 0.1,
		Withhold: 0.3, Features: 2, Cost: ct, Accept: at, TailCut: 0.9, TailFactor: 1, TasksMean: 2}
}

// testChains is the chain count of fixed-fixture tests. Production runs eight
// chains, which keeps fits over arbitrary data inside the gate on every raw
// parameter (the full calibration run); these fixtures pass it with four, at
// half the test time.
const testChains = 4

// testModelOptions are the production chain lengths with testChains chains and
// a seed. The fit gate covers the model's scale terms and completion factors,
// which shorter chains (300 warm-up, 500 draws) left short of it in several
// fixtures.
func testModelOptions(seed uint64) modelOptions {
	o := defaultModelOptions()
	o.Chains, o.Seed = testChains, seed
	return o
}

func TestModelGradientsMatchFiniteDifferences(t *testing.T) {
	p := fixedSim(40, 3, testRules(5, 0.6), 0.2)
	p.Censor = [2]float64{0.2, 0.2}
	p.Missing = [2]float64{0.1, 0.1}
	rows := simulate(p, 7)
	d, err := newModelDesign(rows)
	if err != nil {
		t.Fatal(err)
	}
	var censored, missing int
	for _, r := range d.rows {
		censored += boolInt(r.censored)
		missing += boolInt(r.missing)
	}
	if censored == 0 || missing == 0 {
		t.Fatalf("fixture lacks censored (%d) or missing (%d) rows", censored, missing)
	}
	for _, ignore := range []bool{false, true} {
		cost := newMultilevelTarget(d, defaultModelPriors().cost(), ignore)
		if ignore == (cost.lay.size["zUnit"] > 0) {
			t.Fatalf("ignoreCensoring %v: %d explicit unit terms", ignore, cost.lay.size["zUnit"])
		}
		checkGradients(t, "cost", cost, &cost.lay)
	}
	accept := newLogisticTarget(d, defaultModelPriors().accept(), defaultModelPriors().scepticalCentre())
	checkGradients(t, "acceptance", accept, &accept.lay)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func checkGradients(t *testing.T, label string, target logDensity, lay *paramLayout) {
	t.Helper()
	rng := rand.New(rand.NewPCG(3, 4))
	n := target.dim()
	q := make([]float64, n)
	for i := range q {
		q[i] = 0.8 * (2*rng.Float64() - 1)
	}
	g := make([]float64, n)
	target.logp(q, g)
	scratch := make([]float64, n)
	for _, name := range lay.names {
		if lay.size[name] == 0 {
			continue
		}
		worst := 0.0
		for i := lay.off[name]; i < lay.off[name]+lay.size[name]; i++ {
			const h = 1e-5
			old := q[i]
			q[i] = old + h
			up := target.logp(q, scratch)
			q[i] = old - h
			down := target.logp(q, scratch)
			q[i] = old
			fd := (up - down) / (2 * h)
			worst = math.Max(worst, math.Abs(fd-g[i])/math.Max(1, math.Abs(fd)))
		}
		if worst > 1e-6 {
			t.Errorf("%s block %s: gradient differs from finite differences by %.2g", label, name, worst)
		}
	}
}

// correlatedNormal is a 2-d normal with sds 1 and 10 and correlation 0.9.
type correlatedNormal struct{}

func (correlatedNormal) dim() int { return 2 }

func (correlatedNormal) logp(q, g []float64) float64 {
	const rho = 0.9
	a, b := q[0], q[1]/10
	det := 1 - rho*rho
	g[0] = -(a - rho*b) / det
	g[1] = -(b - rho*a) / det / 10
	return -0.5 * (a*a - 2*rho*a*b + b*b) / det
}

func TestSamplerRecoversCorrelatedNormal(t *testing.T) {
	opt := samplerOptions{chains: 4, warmup: 500, draws: 1000, targetAccept: 0.8, maxDepth: 10, seed: 11}
	res, err := sampleChains(func() logDensity { return correlatedNormal{} },
		func(rng *rand.Rand, q []float64) { q[0], q[1] = rng.Float64(), rng.Float64() }, opt)
	if err != nil {
		t.Fatal(err)
	}
	var xs, ys [][]float64
	for _, ch := range res {
		if ch.divergences > 0 {
			t.Fatalf("%d divergences", ch.divergences)
		}
		var x, y []float64
		for _, q := range ch.draws {
			x, y = append(x, q[0]), append(y, q[1])
		}
		xs, ys = append(xs, x), append(ys, y)
	}
	all := func(cs [][]float64) []float64 { return slices.Concat(cs...) }
	mx, vx := meanVar(all(xs))
	my, vy := meanVar(all(ys))
	if math.Abs(mx) > 0.1 || math.Abs(my) > 1 || math.Abs(vx-1) > 0.15 || math.Abs(vy-100) > 15 {
		t.Fatalf("moments mean (%.3f, %.3f) var (%.3f, %.3f), want (0, 0) and (1, 100)", mx, my, vx, vy)
	}
	if r := splitRhat(xs); r > 1.01 {
		t.Fatalf("R-hat %.4f", r)
	}
}

func meanVar(x []float64) (float64, float64) {
	m := 0.0
	for _, v := range x {
		m += v
	}
	m /= float64(len(x))
	s := 0.0
	for _, v := range x {
		s += (v - m) * (v - m)
	}
	return m, s / float64(len(x)-1)
}

func TestSamplerFailsOnDivergencesAndRhat(t *testing.T) {
	q := func(_ logDensity, q []float64) map[string]float64 { return map[string]float64{"x": q[0]} }
	init := func(rng *rand.Rand, q []float64) { q[0], q[1] = rng.Float64(), rng.Float64() }
	opt := samplerOptions{chains: 4, warmup: 0, draws: 50, targetAccept: 0.8, maxDepth: 5, seed: 1, fixedStep: 30}
	res, err := sampleChains(func() logDensity { return correlatedNormal{} }, init, opt)
	if err != nil {
		t.Fatal(err)
	}
	fit := &drawSet{Draws: map[string][]float64{}}
	if err := collectDraws(res, correlatedNormal{}, q, fit); err == nil || !strings.Contains(err.Error(), "divergent") {
		t.Fatalf("got %v, want a divergence failure", err)
	}
	// Chains that never move from different starting points: R-hat fails.
	stuck := []chainResult{}
	for c := range 4 {
		ch := chainResult{}
		for range 50 {
			ch.draws = append(ch.draws, []float64{float64(c), 0})
		}
		stuck = append(stuck, ch)
	}
	fit = &drawSet{Draws: map[string][]float64{}}
	if err := collectDraws(stuck, correlatedNormal{}, q, fit); err == nil || !strings.Contains(err.Error(), "R-hat") {
		t.Fatalf("got %v, want an R-hat failure", err)
	}
}

func TestSamplerAcceptsIdenticalConstantChains(t *testing.T) {
	results := make([]chainResult, 4)
	for c := range results {
		for range 100 {
			results[c].draws = append(results[c].draws, []float64{2, 0})
		}
	}
	fit := &drawSet{Draws: map[string][]float64{}}
	quantities := func(_ logDensity, q []float64) map[string]float64 { return map[string]float64{"fixed": q[0]} }
	if err := collectDraws(results, correlatedNormal{}, quantities, fit); err != nil {
		t.Fatalf("identical constants: %v", err)
	}
	if fit.MaxRhat != 1 || len(fit.Draws["fixed"]) != 400 {
		t.Fatalf("constant quantity diagnostics: %+v", fit)
	}
}

// arChains draws m chains of n values of a stationary AR(1) process with
// coefficient rho and unit marginal variance.
func arChains(m, n int, rho float64, seed uint64) [][]float64 {
	rng := rand.New(rand.NewPCG(seed, 9))
	chains := make([][]float64, m)
	innov := math.Sqrt(1 - rho*rho)
	for c := range chains {
		x := rng.NormFloat64()
		for range n {
			x = rho*x + innov*rng.NormFloat64()
			chains[c] = append(chains[c], x)
		}
	}
	return chains
}

func TestEffectiveSampleSizeOfIndependentDraws(t *testing.T) {
	chains := arChains(4, 1000, 0, 1)
	n := 4000.0
	bulk, tail := bulkESS(chains), tailESS(chains)
	t.Logf("iid: bulk-ESS %.0f tail-ESS %.0f of %.0f", bulk, tail, n)
	if math.Abs(bulk/n-1) > 0.1 || math.Abs(tail/n-1) > 0.1 {
		t.Fatalf("bulk-ESS %.0f, tail-ESS %.0f, want %.0f within 10%%", bulk, tail, n)
	}
}

func TestEffectiveSampleSizeOfAutocorrelatedDraws(t *testing.T) {
	const rho = 0.9
	chains := arChains(4, 10000, rho, 2)
	want := 40000 * (1 - rho) / (1 + rho)
	bulk, tail := bulkESS(chains), tailESS(chains)
	t.Logf("AR(1) rho %.1f: bulk-ESS %.0f tail-ESS %.0f, theory %.0f", rho, bulk, tail, want)
	if math.Abs(bulk/want-1) > 0.25 {
		t.Fatalf("bulk-ESS %.0f, want %.0f within 25%%", bulk, want)
	}
	// The quantile indicators of an AR(1) mix faster than the values, never slower.
	if tail < 0.75*want {
		t.Fatalf("tail-ESS %.0f, want at least %.0f", tail, 0.75*want)
	}
}

func TestFitGateFailsOnLowEffectiveSampleSize(t *testing.T) {
	q := func(_ logDensity, q []float64) map[string]float64 { return map[string]float64{"x": q[0]} }
	asResults := func(chains [][]float64) []chainResult {
		var res []chainResult
		for _, ch := range chains {
			r := chainResult{}
			for _, v := range ch {
				r.draws = append(r.draws, []float64{v, 0})
			}
			res = append(res, r)
		}
		return res
	}
	// Well mixed: passes, and the minima are recorded.
	fit := &drawSet{Draws: map[string][]float64{}}
	if err := collectDraws(asResults(arChains(4, 500, 0, 3)), correlatedNormal{}, q, fit); err != nil {
		t.Fatalf("iid draws failed the gate: %v", err)
	}
	if fit.MinBulkESS < 400 || fit.MinTailESS < 400 {
		t.Fatalf("recorded bulk-ESS %.0f tail-ESS %.0f", fit.MinBulkESS, fit.MinTailESS)
	}
	// Sticky chains that agree with each other (R-hat passes) but carry few
	// independent draws.
	sticky := arChains(4, 500, 0.98, 4)
	fit = &drawSet{Draws: map[string][]float64{}}
	err := collectDraws(asResults(sticky), correlatedNormal{}, q, fit)
	t.Logf("sticky: R-hat %.4f bulk-ESS %.0f tail-ESS %.0f: %v", splitRhat(sticky), bulkESS(sticky), tailESS(sticky), err)
	if err == nil || !strings.Contains(err.Error(), "ESS") {
		t.Fatalf("got %v, want an ESS failure", err)
	}
	// One chain stuck at a single value among three that move.
	stuck := arChains(4, 500, 0, 5)
	for i := range stuck[0] {
		stuck[0][i] = 0.1
	}
	fit = &drawSet{Draws: map[string][]float64{}}
	if err := collectDraws(asResults(stuck), correlatedNormal{}, q, fit); err == nil {
		t.Fatal("a stuck chain passed the gate")
	}
}

func TestModelSameSeedSameDraws(t *testing.T) {
	t.Parallel()
	p := fixedSim(40, 2, testRules(2, 0.7), 0.1)
	p.Censor = [2]float64{0.1, 0.1}
	rows := simulate(p, 5)
	if !reflect.DeepEqual(rows, simulate(p, 5)) {
		t.Fatal("simulate is not deterministic")
	}
	o := testModelOptions(42)
	o.NeutralOnly = true // determinism of every sampler stream; one acceptance prior suffices
	a, err := fitModel(rows, o)
	if err != nil {
		t.Fatal(err)
	}
	b, err := fitModel(rows, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Draws) == 0 || !reflect.DeepEqual(a.Draws, b.Draws) {
		t.Fatal("same data and seed gave different draws")
	}
	if a.Seed != 42 || len(a.InputHash) != 64 || a.InputHash != hashOutcomes(rows) {
		t.Fatalf("seed %d hash %q not recorded", a.Seed, a.InputHash)
	}
	o.Seed = 43
	c, err := fitModel(rows, o)
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(a.Draws["G/"+p.ruleNames()[0]], c.Draws["G/"+p.ruleNames()[0]]) {
		t.Fatal("a different seed gave the same draws")
	}
}

func TestModelUnknownOperatingCostLeavesUtilityUnknown(t *testing.T) {
	p := fixedSim(60, 2, testRules(2, 0.8), 0.1)
	p.OperatingUSD, p.SpendUSD = 0.05, 0.1
	rows := simulate(p, 9)
	names := p.ruleNames()
	for i := range rows {
		if rows[i].rule() == names[0] && rows[i].Arm == armDelivered && rows[i].Period == p.Periods-1 {
			rows[i].Operating = apiCost{}
			break
		}
	}
	fit, err := fitModel(rows, testModelOptions(1))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, known := fit.summary("G/" + names[0]); !known {
		t.Fatal("G is unknown")
	}
	if _, _, _, known := fit.summary("U/" + names[0]); known || fit.Unknown["U/"+names[0]] == "" {
		t.Fatal("U is known despite an unknown operating cost")
	}
	if _, _, _, known := fit.summary("U/" + names[1]); !known {
		t.Fatal("U of a fully priced rule is unknown")
	}
	for name := range fit.Draws {
		if strings.HasPrefix(name, "completion/") || strings.HasPrefix(name, "variance/") {
			t.Errorf("internal diagnostic quantity leaked into reported draws: %s", name)
		}
	}
	for _, name := range []string{"N", "S", "A/system/neutral", "A/system/sceptical", "A/" + names[1] + "/sceptical"} {
		if _, _, _, known := fit.summary(name); !known {
			t.Fatalf("%s is unknown", name)
		}
	}
	if _, known := fit.probability("G/"+names[0], 0); !known {
		t.Fatal("probability unknown")
	}
}

func TestModelZeroEffectSmallEvidenceStaysCentred(t *testing.T) {
	p := fixedSim(30, 1, testRules(1, 1), 0)
	rows := simulate(p, 21)
	fit, err := fitModel(rows, testModelOptions(2))
	if err != nil {
		t.Fatal(err)
	}
	mean, lo, hi, _ := fit.summary("G/" + p.ruleNames()[0])
	if !(lo < 0 && 0 < hi) || math.Abs(mean) > 0.25*(hi-lo) {
		t.Fatalf("G mean %.4f interval [%.4f, %.4f], want centred on zero", mean, lo, hi)
	}
	prob, _ := fit.probability("G/"+p.ruleNames()[0], 0)
	if prob < 0.2 || prob > 0.8 {
		t.Fatalf("P(G > 0) = %.2f, want neither call", prob)
	}
}

// recoveryCheck fits one large data set and checks that the true G lies in the
// 90% interval and that the posterior is sure G > 0.
func recoveryCheck(t *testing.T, p simParams, seed uint64) {
	t.Helper()
	rows := simulate(p, seed)
	d, _ := newModelDesign(rows)
	o := testModelOptions(seed)
	o.SkipAcceptance = true
	fit, err := fitModel(rows, o)
	if err != nil {
		t.Fatal(err)
	}
	truth := p.trueGains(d)
	for _, name := range p.ruleNames() {
		g := truth[name]
		mean, lo, hi, _ := fit.summary("G/" + name)
		prob, _ := fit.probability("G/"+name, 0)
		t.Logf("%s true G %.4f posterior %.4f [%.4f, %.4f] P(G>0) %.3f", name, g, mean, lo, hi, prob)
		if g < lo || g > hi || prob < 0.95 {
			t.Errorf("%s: true G %.4f, posterior %.4f [%.4f, %.4f], P(G>0) %.3f", name, g, mean, lo, hi, prob)
		}
	}
}

func TestModelRecoversShiftEffect(t *testing.T) {
	t.Parallel()
	clusters := 400 // make test; the full size, 600, under SUBCONSCIOUS_SLOW_TESTS=1
	if slowModelTests() {
		clusters = 600
	}
	p := fixedSim(clusters, 2, testRules(2, 0.9), 0.3)
	recoveryCheck(t, p, 31)
}

// TestModelRecoversTopDecileEffect needs 1200 clusters to be sure of an
// effect confined to the top decile, so it runs only in the full run.
func TestModelRecoversTopDecileEffect(t *testing.T) {
	if !slowModelTests() {
		t.Skip("set SUBCONSCIOUS_SLOW_TESTS=1")
	}
	t.Parallel()
	p := fixedSim(1200, 2, testRules(2, 0.9), 0)
	p.TailOnly, p.TailCut, p.TailFactor = true, 0.9, 0.3
	recoveryCheck(t, p, 32)
}

func TestModelCensoringIsModelledNotDropped(t *testing.T) {
	t.Parallel()
	p := fixedSim(1000, 2, testRules(1, 1), 0.2) // 600 is too few to show the dropped bias
	p.Censor = [2]float64{0.4, 0.05}             // the withheld arm is cut short far more often
	rows := simulate(p, 41)
	d, _ := newModelDesign(rows)
	truth := p.trueGains(d)[p.ruleNames()[0]]
	o := testModelOptions(41)
	o.SkipAcceptance = true
	modelled, err := fitModel(rows, o)
	if err != nil {
		t.Fatal(err)
	}
	o.IgnoreCensoring = true
	dropped, err := fitModel(rows, o)
	if err != nil {
		t.Fatal(err)
	}
	name := "G/" + p.ruleNames()[0]
	m, mlo, mhi, _ := modelled.summary(name)
	dm, dlo, dhi, _ := dropped.summary(name)
	t.Logf("true G %.4f; modelled %.4f [%.4f, %.4f]; dropped %.4f [%.4f, %.4f]", truth, m, mlo, mhi, dm, dlo, dhi)
	if truth < mlo || truth > mhi {
		t.Errorf("modelling censored rows: true G %.4f outside [%.4f, %.4f]", truth, mlo, mhi)
	}
	// Dropping removes the withheld arm's long windows, so G is biased down.
	if !(dhi < truth) {
		t.Errorf("dropping censored rows: interval [%.4f, %.4f] does not lie below the true G %.4f", dlo, dhi, truth)
	}
}

// Calibration of every reported quantity, each by the validation that fits how
// it is estimated.
//
//   - Simulation-based calibration (Talts et al. 2018): quantities with a prior
//     in the fitted model, whose truth is drawn from that prior. These are the
//     rule saving G, the modelled gross system saving N/gross, and the rule and
//     system acceptance effects under the neutral prior; the sceptical prior is
//     checked on data whose truth is drawn from the sceptical prior. The rank of
//     the truth among thinned posterior draws must be uniform.
//   - Frequentist coverage: the operating cost C and the system spend S come
//     from a Bayesian bootstrap of spend rates with no prior over them, so rank
//     uniformity is the wrong test. C, S, and hence U = G − C and
//     N = (1 − h)·gross − S, are checked by how often their 90% intervals cover
//     the true population mean, which must lie in 86-94% at full size. The same
//     coverage is required of G, N/gross and the acceptance effects.
//
// One rule per data set (rule rep mod 4) enters the rule families, so every
// family has one rank and one interval per accepted data set and the tests'
// independence holds.
type calibrationResult struct {
	ranks     map[string][]int
	covered   map[string]int
	intervals map[string]int
	fits      int
	failures  int
	attempts  int // cost-model fits plus the acceptance-only fits of the full run
	// insufficient counts, per ranked family, fits left with fewer than
	// calibrationDraws draws after thinning to the effective sample size.
	insufficient map[string]int
	elapsed      time.Duration
}

const calibrationDraws = 99

// The full run's acceptance-only data sets: their count and first replicate
// number, clear of the cost-model replicates.
const calibrationAcceptExtra, calibrationAcceptBase = 1000, 5000

var (
	calibrationRanked  = []string{"G", "N/gross", "A/rule/neutral", "A/system/neutral", "A/rule/sceptical", "A/system/sceptical"}
	calibrationCovered = []string{"G", "C", "U", "N/gross", "S", "N", "A/rule/neutral", "A/system/neutral", "A/rule/sceptical", "A/system/sceptical"}
)

func calibrationRun(t *testing.T, n, clusters int) calibrationResult {
	t.Helper()
	pr := defaultModelPriors()
	rules := testRules(4, 0.5)
	res := calibrationResult{ranks: map[string][]int{}, covered: map[string]int{}, intervals: map[string]int{}, insufficient: map[string]int{}}
	start := time.Now()
	type repResult struct {
		err          error
		ranks        map[string]int
		covered      map[string]bool
		intervals    map[string]bool
		insufficient []string // ranked families with fewer than calibrationDraws draws after thinning
	}
	results := make([]repResult, n)
	one := func(rep int) repResult {
		rng := rand.New(rand.NewPCG(uint64(rep), 77))
		ct, at := drawPriorTruth(pr, rules, 2, 1, 0, rng)
		p := simParams{Clusters: clusters, Periods: 2, Workspaces: 4, Rules: rules, Holdout: 0.3, Withhold: 0.4,
			Features: 1, Cost: ct, Accept: at, TasksMean: 2, OperatingShare: .1, SpendShare: .15,
			Censor: [2]float64{0.15, 0.05}, Missing: [2]float64{0.05, 0.1}}
		rows := simulate(p, uint64(rep)+1000)
		d, err := newModelDesign(rows)
		if err != nil {
			return repResult{err: err}
		}
		// Production chains in both sizes: shorter chains reject fits whose
		// scale terms mix slowly, and a rejection that depends on the truth
		// would bias the calibration of the fits kept.
		o := defaultModelOptions()
		o.Seed = uint64(rep) + 1
		o.Holdout = p.Holdout
		o.NeutralOnly = true
		fit, err := fitModel(rows, o)
		if err != nil {
			return repResult{err: err}
		}
		out := repResult{ranks: map[string]int{}, covered: map[string]bool{}, intervals: map[string]bool{}}
		record := func(family, key string, truth float64, draws *drawSet) error {
			all := draws.Draws[key]
			if len(all) < calibrationDraws || math.IsNaN(truth) || math.IsInf(truth, 0) {
				return fmt.Errorf("%s has %d draws or nonfinite truth %g", key, len(all), truth)
			}
			if slices.Contains(calibrationRanked, family) {
				thinned, ok := sbcThin(all, o.Chains, calibrationDraws)
				if !ok {
					out.insufficient = append(out.insufficient, family)
				} else {
					out.ranks[family] = sbcRank(truth, thinned)
				}
			}
			lo, hi := centralInterval(all, .9)
			out.intervals[family], out.covered[family] = true, lo <= truth && truth <= hi
			return nil
		}
		// The treated arm's population mean cost at the selected period, over
		// the period's covariates, with unit and cell terms integrated out.
		treatedMean := func(child string) float64 {
			return armMeans(d, ct)[child][1]
		}
		gains := p.trueGains(d)
		name := p.ruleNames()[rep%len(rules)]
		gross := (1 - p.Holdout) * gains[""]
		cost := p.OperatingShare * treatedMean(name)
		spend := (1 - p.Holdout) * p.SpendShare * treatedMean("")
		for _, q := range []struct {
			family, key string
			truth       float64
		}{
			{"G", "G/" + name, gains[name]}, {"C", "C/" + name, cost}, {"U", "U/" + name, gains[name] - cost},
			{"N/gross", "N/gross", gross}, {"S", "S", spend}, {"N", "N", gross - spend},
		} {
			if err := record(q.family, q.key, q.truth, &fit.drawSet); err != nil {
				return repResult{err: err}
			}
		}
		for _, prior := range []struct {
			name   string
			centre float64
		}{{"neutral", 0}, {"sceptical", pr.scepticalCentre()}} {
			acceptDesign, acceptTruth, draws := d, at, &fit.drawSet
			if prior.name == "sceptical" {
				_, acceptTruth = drawPriorTruth(pr, rules, 2, 1, prior.centre, rng)
				acceptParams := p
				acceptParams.Accept = acceptTruth
				acceptDesign, err = newModelDesign(simulate(acceptParams, uint64(rep)+2000))
				if err != nil {
					return repResult{err: err}
				}
				draws = &drawSet{Draws: map[string][]float64{}}
				key := func(child string) string {
					if child == "" {
						child = "system"
					}
					return "A/" + child + "/sceptical"
				}
				if err := fitLogistic(acceptDesign, pr.accept(), prior.centre, o.sampler(2), key, draws); err != nil {
					return repResult{err: err}
				}
			}
			truth := referenceAcceptance(acceptDesign, acceptTruth)
			if err := record("A/rule/"+prior.name, "A/"+name+"/"+prior.name, truth[name], draws); err != nil {
				return repResult{err: err}
			}
			if err := record("A/system/"+prior.name, "A/system/"+prior.name, truth[""], draws); err != nil {
				return repResult{err: err}
			}
		}
		return out
	}
	sem := make(chan struct{}, 3)
	var wait sync.WaitGroup
	for rep := range n {
		wait.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wait.Done() }()
			results[rep] = one(rep)
			if results[rep].err != nil {
				t.Logf("rep %d: %v", rep, results[rep].err)
			}
		}()
	}
	wait.Wait()
	for _, r := range results {
		if r.err != nil {
			res.failures++
			continue
		}
		res.fits++
		for _, q := range r.insufficient {
			res.insufficient[q]++
		}
		for q, rank := range r.ranks {
			res.ranks[q] = append(res.ranks[q], rank)
		}
		for q := range r.intervals {
			res.intervals[q]++
			if r.covered[q] {
				res.covered[q]++
			}
		}
	}
	res.attempts = n
	if slowModelTests() {
		// The acceptance fit is cheap next to the cost fit, so the full run
		// ranks neutral acceptance on calibrationAcceptExtra further data sets,
		// fitted alone exactly as fitModel fits them (stream 1).
		type extra struct {
			err          error
			ranks        map[string]int
			covered      map[string]bool
			insufficient []string
		}
		more := make([]extra, calibrationAcceptExtra)
		for i := range more {
			wait.Add(1)
			sem <- struct{}{}
			go func() {
				defer func() { <-sem; wait.Done() }()
				rep := calibrationAcceptBase + i
				rng := rand.New(rand.NewPCG(uint64(rep), 77))
				ct, at := drawPriorTruth(pr, rules, 2, 1, 0, rng)
				p := simParams{Clusters: clusters, Periods: 2, Workspaces: 4, Rules: rules, Holdout: 0.3, Withhold: 0.4,
					Features: 1, Cost: ct, Accept: at, TasksMean: 2, OperatingShare: .1, SpendShare: .15,
					Censor: [2]float64{0.15, 0.05}, Missing: [2]float64{0.05, 0.1}}
				d, err := newModelDesign(simulate(p, uint64(rep)+1000))
				if err != nil {
					more[i].err = err
					return
				}
				o := defaultModelOptions()
				o.Seed = uint64(rep) + 1
				draws := &drawSet{Draws: map[string][]float64{}}
				key := func(child string) string {
					if child == "" {
						child = "system"
					}
					return "A/" + child + "/neutral"
				}
				if err := fitLogistic(d, pr.accept(), 0, o.sampler(1), key, draws); err != nil {
					t.Logf("acceptance rep %d: %v", rep, err)
					more[i].err = err
					return
				}
				truth := referenceAcceptance(d, at)
				name := p.ruleNames()[rep%len(rules)]
				more[i].ranks, more[i].covered = map[string]int{}, map[string]bool{}
				for family, q := range map[string]struct {
					key   string
					truth float64
				}{"A/rule/neutral": {"A/" + name + "/neutral", truth[name]}, "A/system/neutral": {"A/system/neutral", truth[""]}} {
					all := draws.Draws[q.key]
					if thinned, ok := sbcThin(all, o.Chains, calibrationDraws); ok {
						more[i].ranks[family] = sbcRank(q.truth, thinned)
					} else {
						more[i].insufficient = append(more[i].insufficient, family)
					}
					lo, hi := centralInterval(all, .9)
					more[i].covered[family] = lo <= q.truth && q.truth <= hi
				}
			}()
		}
		wait.Wait()
		res.attempts += len(more)
		for _, r := range more {
			if r.err != nil {
				res.failures++
				continue
			}
			res.fits++
			for _, q := range r.insufficient {
				res.insufficient[q]++
			}
			for q, rank := range r.ranks {
				res.ranks[q] = append(res.ranks[q], rank)
			}
			for q, covered := range r.covered {
				res.intervals[q]++
				if covered {
					res.covered[q]++
				}
			}
		}
	}
	res.elapsed = time.Since(start)
	return res
}

// chiSquareUniformP is the p-value of a chi-square test that ranks in
// 0..calibrationDraws are uniform over 10 bins.
func chiSquareUniformP(ranks []int) float64 {
	const bins = 10
	counts := make([]float64, bins)
	for _, r := range ranks {
		counts[r*bins/(calibrationDraws+1)]++
	}
	want := float64(len(ranks)) / bins
	chi := 0.0
	for _, c := range counts {
		chi += (c - want) * (c - want) / want
	}
	return distuv.ChiSquared{K: bins - 1}.Survival(chi)
}

// Full run, SUBCONSCIOUS_SLOW_TESTS=1, 2026-12-08: 500 data sets of 120
// clusters plus 1,000 acceptance-only data sets, eight production chains with
// every raw parameter gated, 7398.3 s. 1499 fits, 1 rejected (0.07%), 0 fits
// too short after ESS thinning. Rank uniformity p: G .4832, N/gross .7686,
// A rule/system neutral .4764/.6735 (1499 ranks), A rule/system sceptical
// .5147/.9409. 90% coverage: G 91.2%, C 90.0%, U 90.4%, N/gross 89.2%,
// S 90.2%, N 88.8%, A rule/system neutral 90.4%/90.4%, sceptical 89.8%/91.4%.
// Every rank, coverage and rejection limit passes.
//
// With four chains the same 500 data sets rejected 19 fits (3.8%), over the
// limit. With eight chains and neutral acceptance ranked on those 500 alone,
// the rule rank test gave p .0011; on the 1,000 further data sets alone it
// gave .72, and on the 500 it ranged from .014 to .49 with the stretch of the
// chains ranked, so the test ranks all 1,500.
func TestModelSimulationBasedCalibration(t *testing.T) {
	t.Parallel()
	// make test runs a reduced size, 40 data sets of 60 clusters, against the
	// two-sided 99% binomial band of 90% coverage for its interval count; the
	// full run (SUBCONSCIOUS_SLOW_TESTS=1) is 500 data sets of 120 clusters
	// against 86-94%.
	n, clusters := 40, 60
	if v := os.Getenv("SBC_N"); v != "" {
		n, _ = strconv.Atoi(v)
	}
	if slowModelTests() {
		n, clusters = 500, 120
	}
	res := calibrationRun(t, n, clusters)
	t.Logf("%d fits, %d failures, %.1fs", res.fits, res.failures, res.elapsed.Seconds())
	if res.failures*50 >= res.attempts {
		t.Errorf("%d of %d fits failed, limit under 2%%", res.failures, res.attempts)
	}
	for _, q := range calibrationRanked {
		if len(res.ranks[q]) == 0 {
			t.Errorf("%s has no calibrated ranks", q)
			continue
		}
		if k := res.insufficient[q]; k*50 >= res.attempts {
			t.Errorf("%s: %d fits too short after thinning to the effective sample size", q, k)
		}
		p := chiSquareUniformP(res.ranks[q])
		var bins [10]int
		mean := 0.0
		for _, rank := range res.ranks[q] {
			bins[rank*len(bins)/(calibrationDraws+1)]++
			mean += float64(rank)
		}
		mean /= float64(len(res.ranks[q]))
		t.Logf("%s rank uniformity p = %.4g over %d ranks (%d fits too short after thinning); mean %.2f; bins %v",
			q, p, len(res.ranks[q]), res.insufficient[q], mean, bins)
		if p < 0.01 {
			t.Errorf("%s ranks are not uniform: chi-square p = %.4f", q, p)
		}
	}
	for _, q := range calibrationCovered {
		total := res.intervals[q]
		if total == 0 {
			t.Errorf("%s has no coverage intervals", q)
			continue
		}
		coverage := float64(res.covered[q]) / float64(total)
		lo, hi := 0.86, 0.94
		if !slowModelTests() {
			// A reduced run: the two-sided 99% binomial band of 90% coverage.
			sd := math.Sqrt(0.9 * 0.1 / float64(total))
			lo, hi = 0.9-2.58*sd, 0.9+2.58*sd
		}
		t.Logf("%s 90%% interval coverage %.1f%% over %d intervals, band [%.3f, %.3f]", q, 100*coverage, total, lo, hi)
		if coverage < lo || coverage > hi {
			t.Errorf("%s 90%% interval coverage %.3f outside [%.3f, %.3f]", q, coverage, lo, hi)
		}
	}
}

func TestModelDeploymentSizeFitTime(t *testing.T) {
	if !slowModelTests() {
		t.Skip("set SUBCONSCIOUS_SLOW_TESTS=1")
	}
	rules := testRules(38, 0.2)
	p := fixedSim(500, 2, rules, 0.1)
	p.Censor, p.Missing = [2]float64{0.05, 0.05}, [2]float64{0.03, 0.03}
	p.OperatingUSD, p.SpendUSD = 0.02, 0.2
	rows := simulate(p, 99)
	start := time.Now()
	fit, err := fitModel(rows, defaultModelOptions())
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("fit after %s: %v", elapsed, err)
	}
	t.Logf("%d rows, %d clusters, %d rules: fit in %s, max R-hat %.4f, min bulk-ESS %.0f, min tail-ESS %.0f",
		len(rows), p.Clusters, len(rules), elapsed, fit.MaxRhat, fit.MinBulkESS, fit.MinTailESS)
	var widths []float64
	for _, name := range p.ruleNames() {
		_, lo, hi, _ := fit.summary("G/" + name)
		widths = append(widths, (hi-lo)/2)
	}
	slices.Sort(widths)
	_, nlo, nhi, _ := fit.summary("N")
	// A G or N is distinguishable from zero at 95% one-sided when it exceeds about the 90% half-width.
	t.Logf("smallest distinguishable G_r ≈ %.4f USD (median rule %.4f), N ≈ %.4f USD; mean cluster cost %.3f USD",
		widths[0], widths[len(widths)/2], (nhi-nlo)/2, meanUSD(rows))
	// 5m56s with eight chains on 8 fast and 2 slow cores, 2026-12-08 (about 5
	// minutes with four). The fit runs in the detached worker, never in a hook.
	if elapsed > 8*time.Minute {
		t.Errorf("fit took %s, want under 8 minutes", elapsed)
	}
}

func meanUSD(rows []clusterOutcome) float64 {
	s, n := 0.0, 0
	for _, r := range rows {
		if r.system() && r.Status == statusComplete {
			s += r.USD
			n++
		}
	}
	return s / float64(n)
}

func drawsDigest(draws []float64) string {
	h := sha256.New()
	for _, v := range draws {
		_ = binary.Write(h, binary.LittleEndian, math.Float64bits(v))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// TestRegroupedModelGivesPinnedDraws pins the cost draws of the model as it
// stood before the domain-neutral split (commit 7d2a067).
func TestRegroupedModelGivesPinnedDraws(t *testing.T) {
	t.Parallel()
	p := fixedSim(80, 2, testRules(4, 0.7), 0.15)
	p.Censor = [2]float64{0.15, 0.05}
	p.Missing = [2]float64{0.05, 0.05}
	p.OperatingUSD, p.SpendUSD = 0.03, 0.2
	p.UncensoredSpend = true // the data as 7d2a067 simulated it
	rows := simulate(p, 17)
	o := testModelOptions(5)
	o.Chains, o.Warmup, o.Draws = defaultModelOptions().Chains, 400, 600
	o.IgnoreSpendCensoring = true // as 7d2a067 modelled spend
	fit, err := fitModel(rows, o)
	if err != nil {
		t.Fatal(err)
	}
	// Re-pinned on 2026-12-08: the simulator's censoring points no longer
	// depend on the parameters, which changes the fixture rows, and production
	// sampling moved to a target acceptance of 0.99. At the old 0.95 this
	// fixture fails the gate on the cell sd, which the gate now covers.
	// The pins are of the first four chains: the fit runs the production
	// eight, which the gate on every raw parameter needs here, and a chain's
	// draws do not depend on how many chains run beside it.
	want := map[string]string{
		"G/ma/saa": "e965c3e2d2c269f4", "G/ma/sba": "cf835db15adeaeb2",
		"G/ma/sca": "a55e88813b8c925a", "G/mb/sda": "7caaf4e54083eb06",
		"N/gross": "6a7b11bdad13d7a8",
	}
	got := map[string]string{}
	for name, draws := range fit.Draws {
		if strings.HasPrefix(name, "G/") || name == "N/gross" {
			got[name] = drawsDigest(draws[:4*o.Draws])
		}
	}
	if !reflect.DeepEqual(got, want) {
		for _, name := range sortedKeys(want) {
			if got[name] != want[name] {
				t.Errorf("%s: digest %q, want %q", name, got[name], want[name])
			}
		}
		t.Fatalf("draws differ from the pinned model (%d quantities, want %d)", len(got), len(want))
	}
}

// TestModelCensorsSpendWithItsOutcome: when the delivered arm is cut short far
// more often than the withheld arm, taking a truncated window's spend as
// complete understates C_r and S and so overstates U_r and N; completing it with
// the cost model's remaining fraction recovers them.
func TestModelCensorsSpendWithItsOutcome(t *testing.T) {
	t.Parallel()
	clusters := 600 // make test; the full size, 1000, under SUBCONSCIOUS_SLOW_TESTS=1
	if slowModelTests() {
		clusters = 1000
	}
	p := fixedSim(clusters, 2, testRules(1, 1), 0.2)
	p.Censor = [2]float64{0.05, 0.4}
	p.OperatingShare, p.SpendShare = 0.3, 0.25
	rows := simulate(p, 51)
	d, _ := newModelDesign(rows)
	// The truth is this sample's full spend: the same draws, never truncated.
	full := p
	full.UncensoredSpend = true
	sampleMean := func(spend func(clusterOutcome) float64, keep func(clusterOutcome) bool) float64 {
		s, n := 0.0, 0
		for _, r := range simulate(full, 51) {
			if r.Period == d.blocks[d.current()] && keep(r) {
				s += spend(r)
				n++
			}
		}
		return s / float64(n)
	}
	trueC := sampleMean(func(r clusterOutcome) float64 { return r.Operating.usd }, func(r clusterOutcome) bool { return !r.system() && r.Arm == armDelivered })
	trueS := sampleMean(func(r clusterOutcome) float64 { return r.Spend.usd }, clusterOutcome.system)
	o := testModelOptions(51)
	// A large data set: shorter chains pass the gate with the production chain count.
	o.Chains, o.Warmup, o.Draws = defaultModelOptions().Chains, 500, 500
	o.SkipAcceptance = true
	fit, err := fitModel(rows, o)
	if err != nil {
		t.Fatal(err)
	}
	// The same posterior, spend taken as observed.
	ignored := &modelFit{drawSet: drawSet{Draws: map[string][]float64{}}, Unknown: map[string]string{},
		completion: fit.completion, treated: fit.treated}
	for _, k := range []string{"G/" + p.ruleNames()[0], "N/gross"} {
		ignored.Draws[k] = fit.Draws[k]
	}
	oi := o
	oi.IgnoreSpendCensoring = true
	addSpend(rows, d, oi, ignored)
	for _, k := range []string{"C/" + p.ruleNames()[0], "S", "U/" + p.ruleNames()[0], "N"} {
		if len(ignored.Draws[k]) == 0 {
			t.Fatalf("taken as observed, %s is unknown: %q", k, ignored.Unknown[k])
		}
	}

	name := p.ruleNames()[0]
	gains := p.trueGains(d)
	truth := map[string]float64{
		"C/" + name: trueC,
		"U/" + name: gains[name] - trueC,
		"S":         trueS,
		"N":         (1-o.Holdout)*gains[""] - trueS,
	}
	for _, q := range []string{"C/" + name, "S"} {
		m, lo, hi, _ := fit.summary(q)
		im, ilo, ihi, _ := ignored.summary(q)
		t.Logf("%s true %.4f; modelled %.4f [%.4f, %.4f]; taken as observed %.4f [%.4f, %.4f]", q, truth[q], m, lo, hi, im, ilo, ihi)
		if truth[q] < lo || truth[q] > hi {
			t.Errorf("%s: true %.4f outside the modelled interval [%.4f, %.4f]", q, truth[q], lo, hi)
		}
		if !(ihi < truth[q]) {
			t.Errorf("%s: taken as observed, interval [%.4f, %.4f] does not lie below the true %.4f", q, ilo, ihi, truth[q])
		}
	}
	for _, q := range []string{"U/" + name, "N"} {
		m, lo, hi, _ := fit.summary(q)
		im, _, _, _ := ignored.summary(q)
		t.Logf("%s true %.4f; modelled %.4f [%.4f, %.4f]; taken as observed %.4f", q, truth[q], m, lo, hi, im)
		if truth[q] < lo || truth[q] > hi {
			t.Errorf("%s: true %.4f outside the modelled interval [%.4f, %.4f]", q, truth[q], lo, hi)
		}
		// Same cost posterior, so the whole gap is the spend bias.
		if gap := im - m; gap < 0.05 {
			t.Errorf("%s: ignoring spend censoring moved the mean by only %.4f", q, gap)
		}
	}
}

func referenceAcceptance(d *design, truth logisticTruth) map[string]float64 {
	current := slices.Index(truth.Blocks, d.blocks[d.current()])
	mean := func(rows []int, level, effect float64) float64 {
		value := 0.0
		for _, i := range rows {
			eta := level
			for k, x := range d.rows[i].x {
				eta += x * truth.Beta[k]
			}
			const bins = 2048
			for j := 0; j <= bins; j++ {
				z := -9 + 18*float64(j)/bins
				weight := 2.0
				if j == 0 || j == bins {
					weight = 1
				} else if j%2 != 0 {
					weight = 4
				}
				base := eta + truth.UnitSD*z
				value += weight * (1/(1+math.Exp(-base-effect)) - 1/(1+math.Exp(-base))) * math.Exp(-z*z/2) / math.Sqrt(2*math.Pi) * 18 / (3 * bins)
			}
		}
		return value / float64(len(rows))
	}
	out := map[string]float64{}
	for child, name := range d.children {
		i := slices.Index(truth.Children, name)
		out[name] = mean(d.predictionRows(d.byChild[child]), truth.Intercept+truth.Block[current]+truth.Base[i], truth.Effect[i*len(truth.Blocks)+current])
	}
	if len(d.overall) > 0 {
		out[""] = mean(d.predictionRows(d.overall), truth.InterceptOverall+truth.Block[current], truth.OverallEffect[current])
	}
	return out
}

func TestModelContrastsMatchWorkedReferences(t *testing.T) {
	var rows []clusterOutcome
	for arm := range 2 {
		base := clusterOutcome{Cluster: fmt.Sprintf("c%d", arm), Workspace: "w", Status: statusComplete, USD: 1}
		child := base
		child.Agent, child.Stimulus, child.Arm = "m", "s", armWithheld
		if arm == 1 {
			child.Arm = armDelivered
		}
		base.Holdout = arm == 0
		rows = append(rows, child, base)
	}
	d, err := newModelDesign(rows)
	if err != nil {
		t.Fatal(err)
	}
	accept := logisticTruth{Children: []string{"m/s"}, Blocks: []int{0}, Block: []float64{0}, Base: []float64{0},
		Intercept: 3, InterceptOverall: 3, Effect: []float64{-0.75}, OverallEffect: []float64{-0.75}, UnitSD: 0.5}
	for name, got := range probabilityContrasts(d, accept) {
		if math.Abs(got-(-0.051355)) > 1e-6 {
			t.Errorf("acceptance %q = %.9f, want -0.051355", name, got)
		}
		if want := referenceAcceptance(d, accept)[name]; math.Abs(got-want) > 1e-10 {
			t.Errorf("acceptance %q = %.12f, independent integral %.12f", name, got, want)
		}
	}
	accept.UnitSD = 0
	for name, got := range probabilityContrasts(d, accept) {
		if math.Abs(got-(-0.047924)) > 1e-6 {
			t.Errorf("zero-unit acceptance %q = %.9f, want -0.047924", name, got)
		}
	}
	cost := multilevelTruth{Children: []string{"m/s"}, Blocks: []int{0}, Block: []float64{0}, Base: []float64{0},
		Alpha: math.Log(100), AlphaOverall: math.Log(200), Sigma: 1, SigmaOverall: 0.5,
		Effect: []float64{math.Log(2)}, OverallEffect: []float64{math.Log(4)}, Lambda: []float64{math.Log(2)}, LambdaOverall: math.Log(3), UnitSD: 0.3, CellSD: 0.4}
	want := map[string]float64{"m/s": 100*math.Exp(0.625) - 50*math.Exp(2.125), "": 200*math.Exp(0.25) - 50*math.Exp(1.25)}
	for name, got := range armMeanContrasts(d, cost) {
		if math.Abs(got-want[name]) > 1e-9 {
			t.Errorf("dollar contrast %q = %.9f, want %.9f", name, got, want[name])
		}
	}
	p := simParams{Cost: cost, Periods: 1}
	for name, got := range p.trueGains(d) {
		if math.Abs(got-want[name]) > 1e-9 {
			t.Errorf("simulation oracle %q = %.9f, want %.9f", name, got, want[name])
		}
	}
}

func TestModelZeroCostComparisonDoesNotPoisonPositiveSiblings(t *testing.T) {
	t.Parallel()
	for _, system := range []bool{false, true} {
		t.Run(fmt.Sprintf("system %v", system), func(t *testing.T) {
			p := fixedSim(180, 1, testRules(2, 1), 0.1)
			p.OperatingShare, p.SpendShare = 0.05, 0.1
			rows := simulate(p, 31)
			bad := p.ruleNames()[0]
			zero, censoredZero, supportedCensored := false, false, false
			var reference []clusterOutcome
			for i := range rows {
				unsupported := rows[i].system() == system && (system || rows[i].rule() == bad)
				if unsupported {
					if !zero {
						rows[i].USD, zero = 0, true
					} else if !censoredZero {
						rows[i].USD, rows[i].Status, censoredZero = 0, statusCensored, true
					}
					continue
				}
				if !supportedCensored && !rows[i].system() {
					rows[i].USD, rows[i].Status, supportedCensored = rows[i].USD/2, statusCensored, true
				}
				reference = append(reference, rows[i])
			}
			o := testModelOptions(7)
			o.SkipAcceptance = true
			fit, err := fitModel(rows, o)
			if err != nil {
				t.Fatal(err)
			}
			want, err := fitModel(reference, o)
			if err != nil {
				t.Fatal(err)
			}
			unknown := []string{"G/" + bad, "C/" + bad, "U/" + bad}
			if system {
				unknown = []string{"N/gross", "N"}
			}
			for _, key := range unknown {
				if _, _, _, known := fit.summary(key); known || fit.Unknown[key] != zeroCostReason {
					t.Errorf("unsupported %s was published or lost its reason: %q", key, fit.Unknown[key])
				}
			}
			for _, key := range []string{"G/" + p.ruleNames()[1], "C/" + p.ruleNames()[1], "U/" + p.ruleNames()[1]} {
				if len(fit.Draws[key]) == 0 || !reflect.DeepEqual(fit.Draws[key], want.Draws[key]) {
					t.Errorf("positive sibling %s differs from the independent supported-only fit", key)
				}
			}
			if !system {
				for _, key := range []string{"N/gross", "S", "N"} {
					if len(fit.Draws[key]) == 0 || !reflect.DeepEqual(fit.Draws[key], want.Draws[key]) {
						t.Errorf("positive system %s differs from the supported-only fit", key)
					}
				}
			}
			for i, row := range rows {
				if row.USD > 0 && row.Status == statusCensored {
					if len(fit.completion[i]) != o.Chains*o.Draws {
						t.Fatal("supported completion lost its original row index")
					}
				}
			}
		})
	}
}

func TestModelAllZeroCostsKeepAcceptanceUsable(t *testing.T) {
	t.Parallel()
	var rows []clusterOutcome
	for cluster := range 120 {
		treated := cluster%2 == 0
		system := clusterOutcome{Cluster: fmt.Sprintf("zero%d", cluster), Workspace: fmt.Sprintf("w%d", cluster%5), Holdout: !treated,
			Status: statusComplete, Tasks: 10, Accepted: 7, Spend: apiCost{known: true}}
		if treated {
			system.Accepted = 8
		}
		child := system
		child.Holdout, child.Agent, child.Stimulus, child.Arm = false, "m", "s", armWithheld
		child.Operating = apiCost{known: true}
		if treated {
			child.Arm = armDelivered
		}
		if cluster == 0 {
			system.Status, child.Status = statusCensored, statusCensored
		}
		rows = append(rows, system, child)
	}
	o := testModelOptions(3)
	o.Priors.AcceptCluster = 0.1
	fit, err := fitModel(rows, o)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"N/gross", "N", "G/m/s", "C/m/s", "U/m/s"} {
		if _, _, _, known := fit.summary(key); known || fit.Unknown[key] != zeroCostReason {
			t.Errorf("all-zero cost quantity %s: %q", key, fit.Unknown[key])
		}
	}
	for _, key := range []string{"A/system/neutral", "A/system/sceptical", "A/m/s/neutral", "A/m/s/sceptical"} {
		mean, _, _, known := fit.summary(key)
		if !known || mean < 0.04 || mean > 0.15 {
			t.Errorf("acceptance %s = %.3f known %v; observed arm difference is 0.1", key, mean, known)
		}
	}
	if fit.Variance.Draws != 0 || len(fit.completion) != 0 {
		t.Fatal("all-zero cost comparisons produced cost diagnostics")
	}
	for _, row := range rows {
		if row.USD != 0 || row.Tasks != 10 {
			t.Fatal("raw zero or acceptance trials changed")
		}
	}
}

func TestModelAllZeroCostsWithoutAcceptanceRemainUnknown(t *testing.T) {
	rows := []clusterOutcome{{Cluster: "z", Status: statusComplete, Spend: apiCost{known: true}}}
	o := testModelOptions(3)
	o.SkipAcceptance = true
	fit, err := fitModel(rows, o)
	if err != nil {
		t.Fatal(err)
	}
	if fit.Unknown["N/gross"] != zeroCostReason || len(fit.Draws["N/gross"]) != 0 || fit.Variance.Draws != 0 {
		t.Fatalf("no supported cost data produced an estimate: %+v", fit)
	}
}

// sbcThin follows Talts et al. (2018, §5.1) and the R SBC package: draws that
// are autocorrelated give a U-shaped rank histogram even from a correct
// posterior, so each chain is thinned to about the quantity's effective
// sample size (every k-th draw, k = ceil(N / bulk ESS) over all N draws), the
// chains are pooled round-robin, and the first L draws are kept, so every fit
// ranks the truth among the same number of near-independent draws. ok is
// false when fewer than L draws remain. draws holds chains concatenated in
// order, each of equal length.
func sbcThin(draws []float64, chains, L int) ([]float64, bool) {
	per := len(draws) / chains
	split := make([][]float64, chains)
	for c := range split {
		split[c] = draws[c*per : (c+1)*per]
	}
	ess := bulkESS(split)
	k := 1
	if ess > 0 && !math.IsNaN(ess) {
		k = max(1, int(math.Ceil(float64(len(draws))/ess)))
	} else {
		return nil, false
	}
	var out []float64
	for i := 0; i < per && len(out) < L; i += k {
		for c := range split {
			if len(out) < L {
				out = append(out, split[c][i])
			}
		}
	}
	return out, len(out) == L
}

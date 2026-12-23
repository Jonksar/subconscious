package subconscious

// The checks of docs/design/goal.md "Trusting the Estimate", with the guards of
// "Outcome" and "Missing Data". This file is the adapter: it knows rules,
// clusters, holdouts and the ledger, and maps them onto the domain-neutral
// modules guard.go, audit.go, sensitivity.go, power.go and calibrate.go.
//
// Every check reports pass, fail or not shown, the evidence numbers and the
// quantities it blocks. A check passes only on evidence: too little data is
// "not shown", never "pass". trusted() labels a quantity trusted only when
// every check that blocks it passed. Thresholds are the plan's starting values
// (docs/plans/goal-delivery.md "Starting values"); the few the plan leaves open
// are named in checkSettings.
//
// Scopes. A rule scope is that rule's outcomes, arms delivered (treated) and
// withheld. The system scope is every cluster's system outcome, arms
// non-holdout (treated) and holdout. Quantities: G/<rule>, U/<rule> for a rule;
// N/gross and N for the system. A check of "all learning decisions" blocks "*".

import (
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"gonum.org/v1/gonum/stat"
	"gonum.org/v1/gonum/stat/distuv"
)

type checkStatus string

const (
	checkPass     checkStatus = "pass"
	checkFail     checkStatus = "fail"
	checkNotShown checkStatus = "not shown"
)

const allDecisions = "*"

type checkResult struct {
	Name     string             `json:"name"`
	Scope    string             `json:"scope"` // "system" or agent/stimulus
	Status   checkStatus        `json:"status"`
	Reason   string             `json:"reason,omitempty"`
	Evidence map[string]float64 `json:"evidence"`
	Blocks   []string           `json:"blocks"`
	// Seed, InputsHash and Settings let a slow check be rerun (C3).
	Seed       uint64         `json:"seed,omitempty"`
	InputsHash string         `json:"inputs_hash,omitempty"`
	Settings   map[string]any `json:"settings,omitempty"`
}

type checkSettings struct {
	Seed              uint64
	GuardProb         float64 // guard probability, 0.95
	AcceptMargin      float64 // 5 percentage points
	LaterMargin       float64 // 10% fewer later tasks
	CohortMargin      float64 // share of mean cluster cost, 0.10
	SensitivityMargin float64 // share of mean cluster cost, 0.10
	MinPerArm         int     // minimum cohorts per arm, 30
	// MinSpendRows is the fewest treated outcomes that inform cost a
	// source period needs before C, U, S and N are shown: below it their
	// intervals under-cover in simulation (docs/plans/goal-delivery.md, S6).
	MinSpendRows      int
	MinClusters       int     // clusters before cluster size is judged, 30
	CensoredCap       float64 // 0.20
	MissingCap        float64 // 0.10
	UnmeasuredCap     float64 // 0.15 of main-agent spend
	TopClusterCap     float64 // no cluster above 0.05 of total cost
	EffectiveShare    float64 // effective sample at least 0.5 of the clusters
	MinWorkspaces     int     // 5
	MaxWorkspaceShare float64 // 0.5
	ResidualICC       float64 // 0.05
	WrongCallTarget   float64 // 0.05
	Interval          float64 // 0.90
	Keep, Retire      float64 // stage 2 thresholds, 0.90 and 0.95
	BalanceSplits     int     // 200
	// Not in the plan, chosen here: the audit level
	// (0.001: dozens of rules are tested at once),
	// replay size and posterior draws per bootstrap fit, and the power of the
	// power check (0.80 at a two-sided 5% level).
	AuditAlpha                float64
	Replicates, MinReplicates int
	Draws                     int
	PowerAlpha, Power         float64
	// Fit supplies the acceptance draws (A/<rule>/<prior>); nil leaves the
	// acceptance guard not shown.
	Fit   *modelFit
	Model modelOptions
	// UnmeasuredShare is the share of main-agent spend outside every measured
	// window (settle --reconcile); nil leaves that part not shown.
	UnmeasuredShare *float64
}

func defaultCheckSettings() checkSettings {
	return checkSettings{Seed: 1, Model: defaultModelOptions(), GuardProb: 0.95, AcceptMargin: 0.05, LaterMargin: 0.10, CohortMargin: 0.10,
		SensitivityMargin: 0.10, MinPerArm: 30, MinSpendRows: minSpendRows, MinClusters: 30, CensoredCap: 0.20, MissingCap: 0.10,
		UnmeasuredCap: 0.15, TopClusterCap: 0.05, EffectiveShare: 0.5, MinWorkspaces: 5, MaxWorkspaceShare: 0.5,
		ResidualICC: 0.05, WrongCallTarget: 0.05, Interval: 0.90, Keep: 0.90, Retire: 0.95, BalanceSplits: 200,
		AuditAlpha: 0.001, Replicates: 200, MinReplicates: 100,
		Draws: 400, PowerAlpha: 0.05, Power: 0.80}
}

// outcomeExtra holds the outcome_settled fields the model does not use.
type outcomeExtra struct {
	PreUSD       *float64 `json:"pre_usd"`
	Later        *float64 `json:"later_tasks"`
	CohortUSD    *float64 `json:"cohort_usd"`
	MissingTasks int      `json:"-"` // from the acceptance outcome
}

type assignRecord struct {
	cluster string
	child   string
	period  int
	treated bool     // non-holdout, or delivered
	p       *float64 // recorded probability of the untreated arm (holdout_p, withhold_p)
}

type checkData struct {
	outcomes  []clusterOutcome
	left      []clusterOutcome // unanswered, so not among outcomes
	extra     []outcomeExtra
	clusters  []assignRecord // cluster_started
	eligible  []assignRecord // rule_eligible
	s         checkSettings
	hash      string
	scopes    []checkScope
	clusterOf map[string][]int // outcome rows per cluster
}

type checkScope struct {
	name       string
	rows       []int
	system     bool
	quantities []string // blocked by guards
	keep       []string // blocked by acceptance and power (keep and retire calls)
}

// modelBlocks is what a failed or unshown balance or calibration check blocks.
// The system's check tests the model every number rests on, so it blocks every
// decision. A rule's check tests that rule's own comparison and blocks only
// that rule, so a rule with little data does not hold back the others.
func (sc checkScope) modelBlocks() []string {
	if sc.system {
		return []string{allDecisions}
	}
	return slices.Clone(sc.quantities)
}

func (o clusterOutcome) treated() bool {
	if o.system() {
		return !o.Holdout
	}
	return o.Arm == armDelivered
}

func newCheckData(outcomes []clusterOutcome, rows []settleRow, s checkSettings) *checkData {
	d := &checkData{outcomes: outcomes, s: s, hash: hashModelInputs(outcomes, s.Model.TargetPeriod), clusterOf: map[string][]int{}}
	_, d.left = splitOutcomes(rows)
	key := func(cluster, agent, stimulus string) string { return cluster + "\x00" + agent + "\x00" + stimulus }
	extras := map[string]outcomeExtra{}
	missingTasks := map[string]int{}
	for _, r := range rows {
		var raw struct {
			outcomeExtra
			Reason    string   `json:"reason"`
			HoldoutP  *float64 `json:"holdout_p"`
			WithholdP *float64 `json:"withhold_p"`
		}
		switch r.Event {
		case "outcome_settled":
			if r.Kind == "system_cost" || r.Kind == "rule_cost" {
				_ = json.Unmarshal(r.raw, &raw)
				if !taskCoverageKnown(raw.Reason) {
					raw.Later = nil
				}
				extras[key(r.Cluster, r.Agent, r.Stimulus)] = raw.outcomeExtra
			}
			if r.Kind == "system_acceptance" || r.Kind == "rule_acceptance" {
				missingTasks[key(r.Cluster, r.Agent, r.Stimulus)] = r.extra.MissingTasks
			}
		case "cluster_started":
			_ = json.Unmarshal(r.raw, &raw)
			if r.Learning != nil && !*r.Learning { // started with learning off: no holdout draw
				continue
			}
			holdout := r.Holdout != nil && *r.Holdout
			d.clusters = append(d.clusters, assignRecord{cluster: r.Cluster, period: r.Period, treated: !holdout, p: raw.HoldoutP})
		case "rule_eligible":
			_ = json.Unmarshal(r.raw, &raw)
			d.eligible = append(d.eligible, assignRecord{cluster: r.Cluster, child: r.Agent + "/" + r.Stimulus, period: r.Period, treated: !r.withheld(), p: raw.WithholdP})
		}
	}
	byRule := map[string][]int{}
	var system []int
	d.extra = make([]outcomeExtra, len(outcomes))
	for i, o := range outcomes {
		d.extra[i] = extras[key(o.Cluster, o.Agent, o.Stimulus)]
		d.extra[i].MissingTasks = missingTasks[key(o.Cluster, o.Agent, o.Stimulus)]
		d.clusterOf[o.Cluster] = append(d.clusterOf[o.Cluster], i)
		if o.system() {
			system = append(system, i)
		} else {
			byRule[o.rule()] = append(byRule[o.rule()], i)
		}
	}
	d.scopes = append(d.scopes, checkScope{name: "system", rows: system, system: true,
		quantities: []string{"N/gross", "N"}, keep: []string{"N"}})
	for _, name := range sortedKeys(byRule) {
		d.scopes = append(d.scopes, checkScope{name: name, rows: byRule[name],
			quantities: []string{"G/" + name, "U/" + name}, keep: []string{"U/" + name}})
	}
	return d
}

// runChecks runs every check over settled outcomes and the ledger rows that
// recorded their assignment.
func runChecks(outcomes []clusterOutcome, rows []settleRow, s checkSettings) []checkResult {
	d := newCheckData(outcomes, rows, s)
	out := []checkResult{d.assignmentAudit(), d.clusterSize(), d.workspaceDependence()}
	for _, sc := range d.scopes {
		if !sc.system {
			out = append(out, d.placebo(sc))
		}
		out = append(out, d.balance(sc), d.calibration(sc), d.shares(sc), d.armBalance(sc), d.laterWork(sc), d.cohortAgreement(sc),
			d.sensitivity(sc), d.acceptance(sc), d.power(sc), d.spendSupport(sc))
	}
	return out
}

// minSpendRows: see checkSettings.MinSpendRows.
const minSpendRows = 15

// spendSupport shows the spend quantities only when every source period of
// the spend rate has at least MinSpendRows treated outcomes that inform
// cost (estimate_spend.go): with fewer, the bootstrapped rate's interval, and
// with it those of C, U, S and N, cover the truth less often than nominal.
func (d *checkData) spendSupport(sc checkScope) checkResult {
	blocks := []string{"U/" + sc.name} // the report trusts C with U, and S with N
	if sc.system {
		blocks = []string{"N"}
	}
	target := d.s.Model.TargetPeriod
	if target == 0 {
		for _, row := range d.outcomes {
			target = max(target, row.Period)
		}
	}
	periods, _ := spendSupport(d.outcomes, sc.rows, target)
	fewest := -1
	for _, rows := range periods {
		n := 0
		for _, i := range rows {
			// The same rows the spend rate is taken over.
			if d.outcomes[i].treated() && d.informsCost(i) {
				n++
			}
		}
		if fewest < 0 || n < fewest {
			fewest = n
		}
	}
	ev := map[string]float64{"treated outcomes with an observed cost": float64(max(fewest, 0)), "minimum": float64(d.s.MinSpendRows)}
	if fewest < d.s.MinSpendRows {
		return result("spend support", sc.name, blocks, ev, []part{{verdictNotShown, fmt.Sprintf(
			"%d treated outcomes with an observed cost in a source period; spend intervals reach nominal coverage from %d", max(fewest, 0), d.s.MinSpendRows)}})
	}
	return result("spend support", sc.name, blocks, ev, []part{{s: verdictPassed}})
}

// trusted reports whether every check that blocks quantity passed, and the
// checks that block it otherwise. A quantity no check covers is not trusted.
func trusted(results []checkResult, quantity string) (bool, []string) {
	var blocked []string
	covered := false
	for _, r := range results {
		if !slices.Contains(r.Blocks, quantity) && !slices.Contains(r.Blocks, allDecisions) {
			continue
		}
		covered = true
		if r.Status != checkPass {
			blocked = append(blocked, fmt.Sprintf("%s (%s): %s", r.Name, r.Scope, r.Status))
		}
	}
	if !covered {
		return false, []string{"no check covers " + quantity}
	}
	return len(blocked) == 0, blocked
}

// ---- assembly helpers ----

type part struct {
	s   standing
	why string
}

func result(name, scope string, blocks []string, ev map[string]float64, parts []part) checkResult {
	r := checkResult{Name: name, Scope: scope, Status: checkNotShown, Evidence: ev, Blocks: blocks}
	var failed, unshown []string
	for _, p := range parts {
		switch p.s {
		case verdictFailed:
			failed = append(failed, p.why)
		case verdictNotShown:
			unshown = append(unshown, p.why)
		}
	}
	switch {
	case len(parts) == 0:
		r.Reason = "nothing to check"
	case len(failed) > 0:
		r.Status, r.Reason = checkFail, strings.Join(failed, "; ")
	case len(unshown) > 0:
		r.Reason = strings.Join(unshown, "; ")
	default:
		r.Status = checkPass
	}
	if r.Evidence == nil {
		r.Evidence = map[string]float64{}
	}
	return r
}

func (d *checkData) seed(name, scope string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(name + "\x00" + scope))
	return d.s.Seed ^ h.Sum64()
}

// arms splits a scope's rows into untreated (0) and treated (1).
func (d *checkData) arms(rows []int, keep func(int) bool) [2][]int {
	var a [2][]int
	for _, i := range rows {
		if keep == nil || keep(i) {
			a[boolInt01(d.outcomes[i].treated())] = append(a[boolInt01(d.outcomes[i].treated())], i)
		}
	}
	return a
}

func (d *checkData) evidenceRows(sc checkScope, recent int) []int {
	if len(d.outcomes) == 0 {
		return nil
	}
	target := d.s.Model.TargetPeriod
	if target == 0 {
		target = d.outcomes[0].Period
		for _, row := range d.outcomes {
			target = max(target, row.Period)
		}
	}
	periods, predict := spendSupport(d.outcomes, sc.rows, target)
	if predict && recent > 0 && len(periods) > recent {
		periods = periods[len(periods)-recent:]
	}
	if sc.system && recent > 0 && len(periods) > 1 {
		// Pooled over two holdout probabilities, the arms would hold different
		// shares of each period, and a change over time would look like an effect.
		last := d.holdoutIn(periods[len(periods)-1])
		periods = slices.DeleteFunc(periods, func(rows []int) bool { return d.holdoutIn(rows) != last })
	}
	var selected []int
	for _, rows := range periods {
		selected = append(selected, rows...)
	}
	return selected
}

// holdoutIn is the holdout probability of the period of these outcome rows, 0 when unrecorded.
func (d *checkData) holdoutIn(rows []int) float64 {
	for _, c := range d.clusters {
		if len(rows) > 0 && c.period == d.outcomes[rows[0]].Period && c.p != nil {
			return *c.p
		}
	}
	return 0
}

func (d *checkData) unsupportedCost(sc checkScope) bool {
	for _, i := range sc.rows {
		// A censored 0 is a lower bound that says nothing, not a zero cost.
		if d.outcomes[i].Status == statusComplete && d.outcomes[i].USD == 0 {
			return true
		}
	}
	return false
}

func (d *checkData) observed(i int) bool { return d.outcomes[i].Status != statusMissing }

// informsCost reports whether outcome i says anything about its cost. A
// censored 0 is a lower bound that holds for every cost, so it does not.
func (d *checkData) informsCost(i int) bool {
	return d.observed(i) && !(d.outcomes[i].Status == statusCensored && d.outcomes[i].USD == 0)
}

func (d *checkData) ratioDraws(rows []int, value, total func(int) float64, rate bool, seed uint64) ([]float64, float64) {
	byCluster := map[string][2]float64{}
	for _, i := range rows {
		key := d.outcomes[i].Cluster
		v := byCluster[key]
		byCluster[key] = [2]float64{v[0] + value(i), v[1] + total(i)}
	}
	var numerators, denominators []float64
	numerator, denominator := 0.0, 0.0
	for _, key := range sortedKeys(byCluster) {
		v := byCluster[key]
		numerators, denominators = append(numerators, v[0]), append(denominators, v[1])
		numerator, denominator = numerator+v[0], denominator+v[1]
	}
	if denominator <= 0 {
		return nil, math.NaN()
	}
	rng := rand.New(rand.NewPCG(seed, 1))
	draws := make([]float64, d.s.Draws)
	if rate {
		squared := 0.0
		for _, v := range denominators {
			squared += v * v
		}
		share, effective := numerator/denominator, denominator*denominator/squared
		posterior := distuv.Beta{Alpha: 1 + share*effective, Beta: 1 + (1-share)*effective, Src: rng}
		for j := range draws {
			draws[j] = posterior.Rand()
		}
		return draws, share
	}
	constant := true
	mean := numerator / denominator
	for j, v := range numerators {
		constant = constant && denominators[j] > 0 && v/denominators[j] == mean
	}
	if constant {
		for j := range draws {
			draws[j] = mean
		}
	} else {
		for j, weights := range bootWeights(rng, d.s.Draws, len(numerators)) {
			draws[j] = weighted(weights, numerators) / weighted(weights, denominators)
		}
	}
	return draws, numerator / denominator
}

func (d *checkData) balancePart(sc checkScope, label string, rows []int, value, total func(int) float64, margin float64, rate bool, ev map[string]float64) part {
	a := d.arms(rows, nil)
	if !enough(a, 5) {
		return part{verdictNotShown, label + ": need five outcomes per arm"}
	}
	var draws [2][]float64
	var mean [2]float64
	if math.IsNaN(margin) || math.IsInf(margin, 0) || margin < 0 {
		return part{verdictNotShown, label + ": margin undefined"}
	}
	for arm := range 2 {
		draws[arm], mean[arm] = d.ratioDraws(a[arm], value, total, rate, d.seed(label+strconv.Itoa(arm), sc.name))
		if len(draws[arm]) == 0 {
			return part{verdictNotShown, label + ": no observed denominator"}
		}
	}
	contrast := make([]float64, d.s.Draws)
	for j := range contrast {
		contrast[j] = draws[1][j] - draws[0][j]
	}
	ev[label+" difference"], ev[label+" margin"] = mean[1]-mean[0], margin
	ev[label+" equivalence probability"] = ropeShare(contrast, -margin, margin)
	verdict := equivalence(contrast, -margin, margin, d.s.GuardProb)
	if verdict == verdictFailed && max(shareBelow(contrast, -margin), 1-ropeShare(contrast, math.Inf(-1), margin)) < d.s.GuardProb {
		verdict = verdictNotShown
	}
	return part{verdict, label + ": practical equivalence " + string(verdict)}
}

func (d *checkData) meanCost(rows []int) float64 {
	s, n := 0.0, 0
	for _, i := range rows {
		if d.outcomes[i].Status == statusComplete {
			s += d.outcomes[i].USD
			n++
		}
	}
	if n == 0 {
		return math.NaN()
	}
	return s / float64(n)
}

func enough(a [2][]int, n int) bool { return len(a[0]) >= n && len(a[1]) >= n }

func (d *checkData) tooFew(a [2][]int) part {
	return part{verdictNotShown, fmt.Sprintf("%d and %d outcomes per arm, need %d", len(a[0]), len(a[1]), d.s.MinPerArm)}
}

// bootWeights is draws × n normalised Dirichlet(1, ..., 1) weights.
func bootWeights(rng *rand.Rand, draws, n int) [][]float64 {
	w := make([][]float64, draws)
	for j := range w {
		w[j] = make([]float64, n)
		total := 0.0
		for i := range w[j] {
			w[j][i] = rng.ExpFloat64()
			total += w[j][i]
		}
		for i := range w[j] {
			w[j][i] /= total
		}
	}
	return w
}

func weighted(w []float64, v []float64) float64 {
	s := 0.0
	for i, x := range v {
		s += w[i] * x
	}
	return s
}

// ---- assignment audit ----

func (d *checkData) assignmentAudit() checkResult {
	ev := map[string]float64{}
	var parts []part
	// test compares the realised untreated count with the recorded
	// probabilities. ok is false when the expected counts are too small.
	test := func(tag string, rs []assignRecord) (ok bool) {
		untreated, expected, same := 0.0, 0.0, true
		for _, r := range rs {
			expected += *r.p
			untreated += boolF64(!r.treated)
			same = same && *r.p == *rs[0].p
		}
		n := float64(len(rs))
		if n == 0 || expected < 5 || n-expected < 5 {
			return false
		}
		ev[tag+" share"], ev[tag+" expected share"] = untreated/n, expected/n
		var p float64
		if same {
			p = binomialTwoSided(int(untreated), len(rs), *rs[0].p)
		} else {
			_, p = chiSquareGoodness([]float64{untreated, n - untreated}, []float64{expected, n - expected})
		}
		ev[tag+" p"] = p
		if p < d.s.AuditAlpha {
			parts = append(parts, part{verdictFailed, fmt.Sprintf("%s: %.0f of %.0f against %.1f expected (p %.3g)", tag, untreated, n, expected, p)})
		} else {
			parts = append(parts, part{s: verdictPassed})
		}
		return true
	}
	audit := func(label string, recs []assignRecord, required bool) {
		periods := map[int][]assignRecord{}
		for _, r := range recs {
			periods[r.period] = append(periods[r.period], r)
		}
		keys := make([]int, 0, len(periods))
		for p := range periods {
			keys = append(keys, p)
		}
		slices.Sort(keys)
		thin := false
		var known []assignRecord
		for _, period := range keys {
			rs, tag := periods[period], fmt.Sprintf("period %d %s", period, label)
			if slices.ContainsFunc(rs, func(r assignRecord) bool { return r.p == nil }) {
				parts = append(parts, part{verdictNotShown, tag + ": probability not recorded"})
				continue
			}
			known = append(known, rs...)
			if !test(tag, rs) {
				thin = true
			}
		}
		if required && thin && !test("all periods "+label, known) {
			expected := 0.0
			for _, r := range known {
				expected += *r.p
			}
			parts = append(parts, part{verdictNotShown, fmt.Sprintf("%s: expected counts %.1f and %.1f over all periods, need 5", label, expected, float64(len(known))-expected)})
		}
	}
	audit("holdout", d.clusters, true)
	if len(d.eligible) > 0 {
		audit("withheld, all rules", d.eligible, true)
	}
	byChild := map[string][]assignRecord{}
	for _, row := range d.eligible {
		byChild[row.child] = append(byChild[row.child], row)
	}
	for _, child := range sortedKeys(byChild) {
		audit("withheld "+child, byChild[child], false)
	}
	return result("assignment audit", "system", []string{allDecisions}, ev, parts)
}

func boolF64(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// ---- cluster size ----

func (d *checkData) clusterSize() checkResult {
	var costs, weights []float64
	for _, i := range d.scopes[0].rows {
		if d.observed(i) {
			costs = append(costs, d.outcomes[i].USD)
		}
	}
	for _, rows := range d.clusterOf {
		weights = append(weights, float64(len(rows)))
	}
	ev := map[string]float64{"clusters": float64(len(d.clusterOf))}
	var parts []part
	if len(costs) < d.s.MinClusters {
		parts = append(parts, part{verdictNotShown, fmt.Sprintf("%d clusters with a cost, need %d", len(costs), d.s.MinClusters)})
	} else {
		ess := kishESS(weights)
		ev["effective clusters"] = ess
		if d.unsupportedCost(d.scopes[0]) {
			parts = append(parts, part{verdictNotShown, zeroCostReason})
		} else {
			top := topShare(costs, 1)
			if math.IsNaN(top) || math.IsInf(top, 0) {
				parts = append(parts, part{verdictNotShown, "cluster cost concentration is undefined"})
			} else {
				ev["top cluster share"] = top
				if top > d.s.TopClusterCap {
					parts = append(parts, part{verdictFailed, fmt.Sprintf("one cluster holds %.1f%% of cost, cap %.0f%%", 100*top, 100*d.s.TopClusterCap)})
				} else {
					parts = append(parts, part{s: verdictPassed})
				}
			}
		}
		if ess < d.s.EffectiveShare*float64(len(weights)) {
			parts = append(parts, part{verdictFailed, fmt.Sprintf("effective sample %.1f of %d clusters", ess, len(weights))})
		} else {
			parts = append(parts, part{s: verdictPassed})
		}
	}
	if d.s.UnmeasuredShare == nil {
		parts = append(parts, part{verdictNotShown, "unmeasured spend share not reconciled"})
	} else {
		u := *d.s.UnmeasuredShare
		ev["unmeasured spend share"] = u
		if u > d.s.UnmeasuredCap {
			parts = append(parts, part{verdictFailed, fmt.Sprintf("%.1f%% of spend unmeasured, cap %.0f%%", 100*u, 100*d.s.UnmeasuredCap)})
		} else {
			parts = append(parts, part{s: verdictPassed})
		}
	}
	return result("cluster size", "system", []string{allDecisions}, ev, parts)
}

// ---- workspace dependence ----

// workspaceDependence counts the workspaces carrying evidence and measures the
// correlation the model leaves out: it gives every workspace-period cell its
// own independent term, so cells of one workspace in different periods are
// assumed unrelated. From the fitted variance terms, the correlation between
// two clusters of one workspace in different periods is
//
//	ρ = ICC(cell terms by workspace) · cellSD² / (σ² + clusterSD² + cellSD²),
//
// the one-way ICC(1) of the posterior-mean cell terms grouped by workspace,
// scaled by the cell term's share of a system outcome's log-cost variance.
func (d *checkData) workspaceDependence() checkResult {
	perWorkspace := map[string]int{}
	for _, i := range d.scopes[0].rows {
		perWorkspace[d.outcomes[i].Workspace]++
	}
	total := len(d.scopes[0].rows)
	ev := map[string]float64{"workspaces": float64(len(perWorkspace))}
	var parts []part
	if total == 0 {
		return result("workspace dependence", "system", []string{allDecisions}, ev, nil)
	}
	largest := 0
	for _, n := range perWorkspace {
		largest = max(largest, n)
	}
	share := float64(largest) / float64(total)
	ev["largest workspace share"] = share
	// Assignment is randomised cluster by cluster inside a workspace, so the
	// effect in the workspaces observed is identified however few they are.
	// What few workspaces cannot support is a claim about other workspaces:
	// the estimate is then scoped to this deployment, and says so.
	scoped := len(perWorkspace) < d.s.MinWorkspaces || share > d.s.MaxWorkspaceShare
	ev["scoped to this deployment"] = boolF64(scoped)
	parts = append(parts, part{s: verdictPassed})
	residual := d.residualCorrelation(ev)
	if scoped && residual.s == verdictNotShown && residual.why == residualNeedsWorkspaces {
		residual = part{s: verdictPassed}
	}
	parts = append(parts, residual)
	r := result("workspace dependence", "system", []string{allDecisions}, ev, parts)
	if scoped && r.Status == checkPass {
		r.Reason = fmt.Sprintf("scoped to this deployment: %d workspace(s), the largest with %.0f%% of clusters; the estimate is the effect here, not in other workspaces",
			len(perWorkspace), 100*share)
	}
	return r
}

const residualNeedsWorkspaces = "residual correlation needs two workspaces with cells in two periods"

func (d *checkData) residualCorrelation(ev map[string]float64) part {
	if d.s.Fit == nil || d.s.Fit.Variance.Draws == 0 {
		return part{verdictNotShown, "residual correlation needs the model fit"}
	}
	if len(d.s.Fit.Draws["N/gross"]) == 0 {
		return part{verdictNotShown, "residual correlation needs a supported system cost fit"}
	}
	v := d.s.Fit.Variance
	groups, periods := map[string][]float64{}, map[int]bool{}
	for i, w := range v.Cell {
		ws, period := v.stratumBlock(i)
		groups[ws] = append(groups[ws], w)
		periods[period] = true
	}
	var grouped [][]float64
	multi := 0
	for _, ws := range sortedKeys(groups) {
		grouped = append(grouped, groups[ws])
		if len(groups[ws]) > 1 {
			multi++
		}
	}
	if len(periods) < 2 || multi < 2 {
		return part{verdictNotShown, residualNeedsWorkspaces}
	}
	icc := anovaICC(grouped, 0.90)
	if math.IsNaN(icc.ICC) {
		return part{verdictNotShown, "residual correlation undefined"}
	}
	share := v.CellSD * v.CellSD / (v.SigmaOverall*v.SigmaOverall + v.UnitSD*v.UnitSD + v.CellSD*v.CellSD)
	rho, lower, upper := share*max(icc.ICC, 0), share*max(icc.Lower, 0), share*max(icc.Upper, 0)
	ev["cell term correlation"], ev["cell term variance share"] = icc.ICC, share
	ev["residual correlation"], ev["residual correlation lower"], ev["residual correlation upper"] = rho, lower, upper
	switch {
	case lower > d.s.ResidualICC:
		return part{verdictFailed, fmt.Sprintf("residual correlation %.3f (90%% lower bound %.3f) above %.2f", rho, lower, d.s.ResidualICC)}
	case upper <= d.s.ResidualICC:
		return part{s: verdictPassed}
	}
	return part{verdictNotShown, fmt.Sprintf("residual correlation %.3f not shown below %.2f", rho, d.s.ResidualICC)}
}

// ---- placebo ----

func (d *checkData) placebo(sc checkScope) checkResult {
	sc.rows = d.evidenceRows(sc, 2)
	if d.unsupportedCost(sc) {
		return result("placebo", sc.name, sc.quantities, nil, []part{{verdictNotShown, zeroCostReason}})
	}
	a := d.arms(sc.rows, func(i int) bool { return d.extra[i].PreUSD != nil })
	ev := map[string]float64{"withheld": float64(len(a[0])), "delivered": float64(len(a[1]))}
	if !enough(a, d.s.MinPerArm) {
		return result("placebo", sc.name, sc.quantities, ev, []part{d.tooFew(a)})
	}
	rows := append(slices.Clone(a[0]), a[1]...)
	value := func(i int) float64 { return *d.extra[i].PreUSD }
	mean := 0.0
	for _, i := range rows {
		mean += value(i) / float64(len(rows))
	}
	return result("placebo", sc.name, sc.quantities, ev, []part{
		d.balancePart(sc, "spend before eligibility", rows, value, func(int) float64 { return 1 }, d.s.SensitivityMargin*mean, false, ev)})
}

// ---- censored and missing shares ----

func (d *checkData) shares(sc checkScope) checkResult {
	sc.rows = d.evidenceRows(sc, 2)
	n := len(sc.rows)
	ev := map[string]float64{"outcomes": float64(n)}
	if n < d.s.MinPerArm {
		return result("censored and missing shares", sc.name, sc.quantities, ev,
			[]part{{verdictNotShown, fmt.Sprintf("%d outcomes, need %d", n, d.s.MinPerArm)}})
	}
	var censored, missing float64
	for _, i := range sc.rows {
		o := d.outcomes[i]
		censored += boolF64(o.Status == statusCensored)
		missing += boolF64(o.Status == statusMissing)
	}
	cs, ms := censored/float64(n), missing/float64(n)
	acceptDraws, as := d.ratioDraws(sc.rows, func(i int) float64 { return float64(d.extra[i].MissingTasks) },
		func(i int) float64 { return float64(d.extra[i].MissingTasks + d.outcomes[i].Tasks) }, true, d.seed("acceptance missing cap", sc.name))
	acceptVerdict := verdictNotShown
	if len(acceptDraws) > 0 {
		negative := make([]float64, len(acceptDraws))
		for j, share := range acceptDraws {
			negative[j] = -share
		}
		acceptVerdict = nonInferior(negative, d.s.MissingCap, d.s.GuardProb)
	}
	ev["censored share"], ev["missing share"] = cs, ms
	if !math.IsNaN(as) {
		ev["acceptance missing share"] = as
	}
	cap := func(label string, share, limit float64) part {
		if share > limit {
			return part{verdictFailed, fmt.Sprintf("%s %.1f%% above %.0f%%", label, 100*share, 100*limit)}
		}
		return part{s: verdictPassed}
	}
	return result("censored and missing shares", sc.name, sc.quantities, ev, []part{
		cap("censored share", cs, d.s.CensoredCap), cap("missing share", ms, d.s.MissingCap),
		{acceptVerdict, "acceptance missing share " + string(acceptVerdict) + " below cap"}})
}

// ---- arm balance of truncation, missingness and unanswered outcomes ----

func (d *checkData) armBalance(sc checkScope) checkResult {
	sc.rows = d.evidenceRows(sc, 2)
	a := d.arms(sc.rows, nil)
	ev := map[string]float64{}
	unanswered := d.unansweredBalance(sc, ev)
	if !enough(a, d.s.MinPerArm) {
		return result("arm balance", sc.name, sc.quantities, ev, []part{d.tooFew(a)})
	}
	all := append(slices.Clone(a[0]), a[1]...)
	parts := []part{unanswered}
	one := func(int) float64 { return 1 }
	test := func(label string, rows []int, value, total func(int) float64, margin float64, rate bool) {
		parts = append(parts, d.balancePart(sc, label, rows, value, total, margin, rate, ev))
	}
	test("truncation rate", all, func(i int) float64 { return boolF64(d.outcomes[i].Status == statusCensored) }, one, d.s.AcceptMargin, true)
	test("missing share", all, func(i int) float64 { return boolF64(d.outcomes[i].Status == statusMissing) }, one, d.s.AcceptMargin, true)
	test("acceptance missing share", all, func(i int) float64 { return float64(d.extra[i].MissingTasks) },
		func(i int) float64 { return float64(d.extra[i].MissingTasks + d.outcomes[i].Tasks) }, d.s.AcceptMargin, true)
	sub := func(label string, keep func(int) bool, value func(int) float64, feature bool) {
		subset := d.arms(sc.rows, keep)
		rows := append(slices.Clone(subset[0]), subset[1]...)
		if len(rows) == 0 {
			return
		}
		values := make([]float64, len(rows))
		for j, i := range rows {
			values[j] = value(i)
		}
		scale := stat.Mean(values, nil)
		if feature {
			scale = 0
			if len(values) > 1 {
				scale = stat.StdDev(values, nil)
			}
		}
		test(label, rows, value, one, d.s.SensitivityMargin*scale, false)
	}
	if d.unsupportedCost(sc) {
		parts = append(parts, part{verdictNotShown, zeroCostReason})
	} else {
		sub("cost at truncation", func(i int) bool { return d.outcomes[i].Status == statusCensored },
			func(i int) float64 { return d.outcomes[i].USD }, false)
	}
	for k := range len(d.outcomes[sc.rows[0]].Features) {
		sub(fmt.Sprintf("feature %d among missing", k), func(i int) bool { return d.outcomes[i].Status == statusMissing },
			func(i int) float64 { return d.outcomes[i].Features[k] }, true)
	}
	return result("arm balance", sc.name, sc.quantities, ev, parts)
}

// unansweredBalance compares the share of outcomes left out as unanswered
// between the arms, over the periods sc's rows come from. The counts and spend
// run from the oldest of those periods through the target period, so they
// include periods in which nothing was answered.
func (d *checkData) unansweredBalance(sc checkScope, ev map[string]float64) part {
	if len(sc.rows) == 0 {
		return part{verdictNotShown, "unanswered share: no answered outcomes"}
	}
	periods := map[int]bool{}
	all := &checkData{s: d.s, hash: d.hash}
	oldest, target := d.outcomes[sc.rows[0]].Period, d.s.Model.TargetPeriod
	for _, i := range sc.rows {
		periods[d.outcomes[i].Period] = true
		oldest = min(oldest, d.outcomes[i].Period)
		all.outcomes = append(all.outcomes, d.outcomes[i])
	}
	kept := len(all.outcomes)
	for _, o := range d.left {
		if o.Period >= oldest && (target == 0 || o.Period <= target) && o.system() == sc.system && (sc.system || o.rule() == sc.name) {
			all.outcomes = append(all.outcomes, o)
		}
	}
	rows := make([]int, len(all.outcomes))
	for i := range rows {
		rows[i] = i
	}
	ended, unanswered := all.arms(rows, nil), all.arms(rows, func(i int) bool { return i >= kept })
	for arm, label := range []string{"untreated", "treated"} {
		ev["ended "+label], ev["unanswered "+label] = float64(len(ended[arm])), float64(len(unanswered[arm]))
	}
	// Leaving an outcome out leaves its sub-mind spend out of the estimates too.
	for _, o := range all.outcomes[kept:] {
		spend := sumCosts(o.Operating, o.Learning)
		if sc.system {
			spend = o.Spend
		}
		if spend.known {
			ev["unanswered spend"] += spend.usd
		} else {
			ev["unanswered with unknown spend"]++
		}
	}
	tested := slices.DeleteFunc(rows, func(i int) bool { return !periods[all.outcomes[i].Period] })
	return all.balancePart(sc, "unanswered share", tested, func(i int) float64 { return boolF64(i >= kept) },
		func(int) float64 { return 1 }, d.s.AcceptMargin, true, ev)
}

// ---- later work ----

// laterDraws gives posterior draws of the relative change in later tasks,
// (treated − untreated)/untreated mean, by the Bayesian bootstrap per arm.
func (d *checkData) laterDraws(sc checkScope) ([]float64, [2][]int) {
	sc.rows = d.evidenceRows(sc, 2)
	a := d.arms(sc.rows, func(i int) bool { return d.extra[i].Later != nil })
	if !enough(a, d.s.MinPerArm) {
		return nil, a
	}
	rng := rand.New(rand.NewPCG(d.seed("later work", sc.name), 1))
	var means [2][]float64
	base := 0.0
	for arm := range 2 {
		v := make([]float64, len(a[arm]))
		for k, i := range a[arm] {
			v[k] = *d.extra[i].Later
		}
		if arm == 0 {
			base = stat.Mean(v, nil)
		}
		for _, w := range bootWeights(rng, d.s.Draws, len(v)) {
			means[arm] = append(means[arm], weighted(w, v))
		}
	}
	out := make([]float64, d.s.Draws)
	for j := range out {
		out[j] = means[1][j] - means[0][j]
		if base > 0 {
			out[j] /= base
		}
	}
	return out, a
}

func (d *checkData) laterWork(sc checkScope) checkResult {
	draws, a := d.laterDraws(sc)
	ev := map[string]float64{}
	if draws == nil {
		return result("later work", sc.name, sc.quantities, ev, []part{d.tooFew(a)})
	}
	ev["relative change"] = stat.Mean(draws, nil)
	ev["P(not fewer by margin)"] = 1 - shareBelow(draws, -d.s.LaterMargin)
	s := nonInferior(draws, d.s.LaterMargin, d.s.GuardProb)
	why := map[standing]string{verdictFailed: fmt.Sprintf("delivery lowers later tasks by more than %.0f%%", 100*d.s.LaterMargin),
		verdictNotShown: fmt.Sprintf("not shown that later tasks fall by less than %.0f%%", 100*d.s.LaterMargin)}[s]
	return result("later work", sc.name, sc.quantities, ev, []part{{s, why}})
}

func shareBelow(draws []float64, x float64) float64 {
	n := 0
	for _, v := range draws {
		if v < x {
			n++
		}
	}
	return float64(n) / float64(len(draws))
}

// ---- cohort agreement ----

func (d *checkData) cohortAgreement(sc checkScope) checkResult {
	sc.rows = d.evidenceRows(sc, 2)
	if d.unsupportedCost(sc) {
		return result("cohort agreement", sc.name, sc.quantities, nil, []part{{verdictNotShown, zeroCostReason}})
	}
	a := d.arms(sc.rows, func(i int) bool {
		return d.outcomes[i].Status == statusComplete && d.extra[i].CohortUSD != nil
	})
	ev := map[string]float64{}
	if !enough(a, d.s.MinPerArm) {
		return result("cohort agreement", sc.name, sc.quantities, ev, []part{d.tooFew(a)})
	}
	rng := rand.New(rand.NewPCG(d.seed("cohort agreement", sc.name), 1))
	var whole, cohort [2][]float64
	for arm := range 2 {
		w, c := make([]float64, len(a[arm])), make([]float64, len(a[arm]))
		for k, i := range a[arm] {
			w[k], c[k] = d.outcomes[i].USD, *d.extra[i].CohortUSD
		}
		for _, wt := range bootWeights(rng, d.s.Draws, len(w)) {
			whole[arm] = append(whole[arm], weighted(wt, w))
			cohort[arm] = append(cohort[arm], weighted(wt, c))
		}
	}
	diff := make([]float64, d.s.Draws)
	agree := 0
	for j := range diff {
		gw, gc := whole[0][j]-whole[1][j], cohort[0][j]-cohort[1][j]
		diff[j] = gc - gw
		if (gw > 0) == (gc > 0) {
			agree++
		}
	}
	margin := d.s.CohortMargin * d.meanCost(sc.rows)
	pAgree := float64(agree) / float64(d.s.Draws)
	ev["P(same sign)"], ev["P(within margin)"], ev["margin usd"] = pAgree, ropeShare(diff, -margin, margin), margin
	eq := equivalence(diff, -margin, margin, d.s.GuardProb)
	switch {
	case eq == verdictPassed || pAgree >= d.s.GuardProb:
		return result("cohort agreement", sc.name, sc.quantities, ev, []part{{s: verdictPassed}})
	case eq == verdictFailed && pAgree <= 1-d.s.GuardProb:
		return result("cohort agreement", sc.name, sc.quantities, ev, []part{{verdictFailed, "the cohort's cost contrast disagrees with the whole cluster's"}})
	}
	return result("cohort agreement", sc.name, sc.quantities, ev, []part{{verdictNotShown, "agreement of cohort and cluster contrasts not shown"}})
}

// ---- sensitivity ----

func (d *checkData) sensitivity(sc checkScope) checkResult {
	if d.unsupportedCost(sc) {
		return result("sensitivity", sc.name, sc.quantities, nil, []part{{verdictNotShown, zeroCostReason}})
	}
	selected := d.evidenceRows(sc, 0)
	a := d.arms(d.evidenceRows(sc, 2), nil)
	ev := map[string]float64{}
	if !enough(a, d.s.MinPerArm) {
		return result("sensitivity", sc.name, sc.quantities, ev, []part{d.tooFew(a)})
	}
	key := "N"
	if !sc.system {
		key = "U/" + sc.name
	}
	if d.s.Fit == nil || len(d.s.Fit.Draws[key]) == 0 {
		return result("sensitivity", sc.name, sc.quantities, ev, []part{{verdictNotShown, "no reporting utility fit"}})
	}
	baseline := d.s.Fit.Draws[key]
	periods := map[int][]int{}
	for _, i := range selected {
		periods[d.outcomes[i].Period] = append(periods[d.outcomes[i].Period], i)
	}
	keys := make([]int, 0, len(periods))
	for period := range periods {
		keys = append(keys, period)
	}
	slices.Sort(keys)
	unit := 0.0
	data := *d
	data.s.Draws = len(baseline)
	var shifted [2][]float64
	for arm := range 2 {
		shifted[arm] = make([]float64, len(baseline))
	}
	for _, period := range keys {
		rows := periods[period]
		mean := d.meanCost(rows)
		if math.IsNaN(mean) {
			return result("sensitivity", sc.name, sc.quantities, ev, []part{{verdictNotShown, "a source period has no complete cost to set the shift scale"}})
		}
		unit = max(unit, mean)
		arms := d.arms(rows, nil)
		for arm := range 2 {
			if len(arms[arm]) == 0 {
				continue
			}
			draws, _ := data.ratioDraws(arms[arm], func(i int) float64 { return boolF64(d.outcomes[i].Status != statusComplete) },
				func(int) float64 { return 1 }, false, d.seed(fmt.Sprintf("sensitivity/%d/%d", period, arm), sc.name))
			for j, draw := range draws {
				shifted[arm][j] = max(shifted[arm][j], draw)
			}
		}
	}
	model := d.s.Model
	model.Seed = d.s.Fit.Seed
	if model.Chains*model.Draws != len(baseline) {
		return result("sensitivity", sc.name, sc.quantities, ev, []part{{verdictNotShown, "reporting fit and model settings differ"}})
	}
	design, err := newModelDesign(d.outcomes)
	if err != nil {
		return result("sensitivity", sc.name, sc.quantities, ev, []part{{verdictNotShown, err.Error()}})
	}
	if model.TargetPeriod != 0 {
		design.predict(model.TargetPeriod)
	}
	// Under a shift of dA·unit (withheld or held out) and dB·unit (delivered)
	// on each arm's incomplete outcomes, an arm's mean cost moves by its shift
	// times its incomplete share, so the gross contrast moves by
	// scale·unit·(dA·share_A − dB·share_B). The spend is re-evaluated at each
	// candidate shift (spendTerms): truncated rows' completion factors grow
	// with their shift, which moves the completed watching spend (their spend
	// rate is unchanged, as spend grows with cost), and the treated mean the
	// rate multiplies moves with the delivered shift.
	child, gross, _ := scopeQuantities(sc)
	grossDraws := d.s.Fit.Draws[gross]
	terms, why := comparisonSpend(d.outcomes, design, model, d.s.Fit, child, unit)
	if why != "" || len(grossDraws) != len(baseline) {
		if why == "" {
			why = "no reporting gross saving"
		}
		return result("sensitivity", sc.name, sc.quantities, ev, []part{{verdictNotShown, why}})
	}
	scale := 1.0
	if sc.system {
		scale = 1 - d.s.Model.Holdout
	}
	utilityAt := func(dA, dB float64, utility []float64) {
		for j := range utility {
			treatedShift := dB * unit * shifted[1][j]
			utility[j] = grossDraws[j] + scale*unit*(dA*shifted[0][j]-dB*shifted[1][j]) - terms.at(j, dA, dB, treatedShift)
		}
	}
	utility := make([]float64, len(baseline))
	utilityAt(0, 0, utility)
	for j, base := range baseline {
		if math.Abs(utility[j]-base) > 1e-9*max(1, math.Abs(base)) {
			return result("sensitivity", sc.name, sc.quantities, ev, []part{{verdictNotShown, "unshifted spend differs from the reporting fit"}})
		}
	}
	callAt := func(dA, dB float64) int {
		utilityAt(dA, dB, utility)
		return int(decide(utility, d.s.Keep, d.s.Retire))
	}
	made := callAt(0, 0)
	ev["call"], ev["reporting utility mean"] = float64(made), stat.Mean(baseline, nil)
	if call(made) == callNone {
		return result("sensitivity", sc.name, sc.quantities, ev, []part{{verdictNotShown, "no keep or retire call to test"}})
	}
	tp := tippingPoint(callAt, 1, 16, 8)
	ev["tipping shift"], ev["tipping withheld"], ev["tipping delivered"] = tp.Norm, tp.DeltaA, tp.DeltaB
	if tp.Found && tp.Norm <= d.s.SensitivityMargin {
		return result("sensitivity", sc.name, sc.quantities, ev, []part{{verdictFailed,
			fmt.Sprintf("a shift of %.3f mean cluster costs changes the call, margin %.2f", tp.Norm, d.s.SensitivityMargin)}})
	}
	return result("sensitivity", sc.name, sc.quantities, ev, []part{{s: verdictPassed}})
}

// ---- acceptance guard ----

func (d *checkData) acceptance(sc checkScope) checkResult {
	a := d.arms(d.evidenceRows(sc, 2), func(i int) bool { return d.outcomes[i].Tasks > 0 })
	ev := map[string]float64{"withheld cohorts": float64(len(a[0])), "delivered cohorts": float64(len(a[1]))}
	if !enough(a, d.s.MinPerArm) {
		return result("acceptance", sc.name, sc.keep, ev, []part{d.tooFew(a)})
	}
	label := sc.name
	var sceptical, neutral []float64
	if d.s.Fit != nil {
		sceptical, neutral = d.s.Fit.Draws["A/"+label+"/sceptical"], d.s.Fit.Draws["A/"+label+"/neutral"]
	}
	if len(sceptical) == 0 || len(neutral) == 0 {
		return result("acceptance", sc.name, sc.keep, ev, []part{{verdictNotShown, "no acceptance fit"}})
	}
	ev["P(no harm beyond margin | sceptical)"] = 1 - shareBelow(sceptical, -d.s.AcceptMargin)
	ev["P(harm beyond margin | neutral)"] = shareBelow(neutral, -d.s.AcceptMargin)
	missing := d.missingTaskShare(sc)
	ev["missing task share withheld"], ev["missing task share delivered"] = missing[0], missing[1]
	plain := scepticalGuard(sceptical, neutral, d.s.AcceptMargin, d.s.GuardProb)
	guard, worst := acceptanceSensitivity(sceptical, neutral, missing, d.s.AcceptMargin, d.s.GuardProb)
	ev["worst missing-task shift"] = worst
	switch {
	case guard == verdictFailed:
		return result("acceptance", sc.name, sc.keep, ev, []part{{verdictFailed, "shown harmful: delivery lowers acceptance by more than the margin"}})
	case guard == verdictPassed:
		return result("acceptance", sc.name, sc.keep, ev, []part{{s: verdictPassed}})
	case plain == verdictPassed:
		return result("acceptance", sc.name, sc.keep, ev, []part{{verdictNotShown, fmt.Sprintf(
			"a shift of the missing tasks' acceptance within the %.0f-point margin shows harm", 100*d.s.AcceptMargin)}})
	}
	return result("acceptance", sc.name, sc.keep, ev, []part{{verdictNotShown, "acceptance not yet shown"}})
}

// missingTaskShare is, per arm (withheld, delivered), the share of the scope's
// cohort tasks whose acceptance is missing.
func (d *checkData) missingTaskShare(sc checkScope) [2]float64 {
	var missing, all [2]float64
	for _, i := range d.evidenceRows(sc, 2) {
		arm := boolInt01(d.outcomes[i].treated())
		missing[arm] += float64(d.extra[i].MissingTasks)
		all[arm] += float64(d.extra[i].MissingTasks + d.outcomes[i].Tasks)
	}
	var share [2]float64
	for arm := range 2 {
		if all[arm] > 0 {
			share[arm] = missing[arm] / all[arm]
		}
	}
	return share
}

// acceptanceSensitivity is the delta adjustment of "Missing Data" for
// acceptance. The acceptance contrast (delivered − withheld rate) is fitted on
// tasks with a known outcome, which assumes a missing task is accepted at its
// arm's rate. Shifting the missing tasks' acceptance probability by δ in an arm
// moves that arm's rate by δ times its missing share. Each arm's δ ranges over
// [−margin, margin]; the guard is monotone in the contrast, so the worst case
// is the corner that lowers delivered and raises withheld. Harm shown without
// a shift fails; a pass stands only if that corner does not show harm, and is
// otherwise not shown. It returns the guard and the contrast shift at the
// corner.
func acceptanceSensitivity(sceptical, neutral []float64, missing [2]float64, margin, prob float64) (standing, float64) {
	worst := -margin*missing[1] - margin*missing[0]
	plain := scepticalGuard(sceptical, neutral, margin, prob)
	if plain != verdictPassed {
		return plain, worst
	}
	shift := func(draws []float64) []float64 {
		out := make([]float64, len(draws))
		for j, v := range draws {
			out[j] = v + worst
		}
		return out
	}
	if scepticalGuard(shift(sceptical), shift(neutral), margin, prob) == verdictFailed {
		return verdictNotShown, worst
	}
	return verdictPassed, worst
}

// ---- power ----

// power compares the minimum detectable change in mean cost with the
// sensitivity margin (a share of mean cluster cost), and the smallest
// later-work margin the guard can pass with its margin. Below the
// minimum cohorts per arm it is not shown: no call is made there anyway.
func (d *checkData) power(sc checkScope) checkResult {
	sc.rows = d.evidenceRows(sc, 2)
	if d.unsupportedCost(sc) {
		return result("power", sc.name, sc.keep, nil, []part{{verdictNotShown, zeroCostReason}})
	}
	// Censored rows with positive bounds enter as the cost model takes them:
	// a log cost at least the recorded bound (censoredNormalVariance). Dropping
	// them would remove the long windows from the tail and overstate power;
	// taking their bounds as exact would understate the spread.
	a := d.arms(sc.rows, d.informsCost)
	ev := map[string]float64{}
	if !enough(a, d.s.MinPerArm) {
		return result("power", sc.name, sc.keep, ev, []part{d.tooFew(a)})
	}
	if !enough(a, 2) {
		return result("power", sc.name, sc.keep, ev, []part{{verdictNotShown, "power needs two observed outcomes per arm to estimate scale"}})
	}
	meanVariance, censoredRows := 0.0, 0
	for _, rows := range a {
		logs, censored := make([]float64, len(rows)), make([]bool, len(rows))
		for j, i := range rows {
			logs[j], censored[j] = math.Log(d.outcomes[i].USD), d.outcomes[i].Status == statusCensored
			censoredRows += boolInt01(censored[j])
		}
		_, armMeanVariance, ok := censoredNormalVariance(logs, censored)
		if !ok {
			return result("power", sc.name, sc.keep, ev, []part{{verdictNotShown, "the arm's log-cost scale is not identified from its complete and censored outcomes"}})
		}
		meanVariance += armMeanVariance
	}
	ev["censored outcomes"] = float64(censoredRows)
	z := distuv.UnitNormal.Quantile
	relative := math.Expm1((z(1-d.s.PowerAlpha/2) + z(d.s.Power)) * math.Sqrt(meanVariance))
	if math.IsNaN(relative) || math.IsInf(relative, 0) {
		return result("power", sc.name, sc.keep, ev, []part{{verdictNotShown, "cost power could not be estimated"}})
	}
	ev["minimum detectable relative change"], ev["decision relative change"] = relative, d.s.SensitivityMargin
	parts := []part{{powered(relative, d.s.SensitivityMargin), fmt.Sprintf("detectable change %.1f%% of mean cost, need below %.0f%%", 100*relative, 100*d.s.SensitivityMargin)}}
	if draws, _ := d.laterDraws(sc); draws != nil {
		margin := smallestExcludable(stat.StdDev(draws, nil), d.s.GuardProb, d.s.Power, false)
		ev["smallest excludable later-work margin"] = margin
		parts = append(parts, part{powered(margin, d.s.LaterMargin), fmt.Sprintf("later-work guard can rule out only %.3f, margin %.2f", margin, d.s.LaterMargin)})
	}
	return result("power", sc.name, sc.keep, ev, parts)
}

// ---- balance (A/A) and calibration ----

func (d *checkData) rerunSettings(extra map[string]any) map[string]any {
	m := map[string]any{"fitter": "reporting hierarchical log-normal model", "model": d.s.Model}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func (d *checkData) balance(sc checkScope) checkResult {
	seed := d.seed("balance", sc.name)
	r := checkResult{Name: "balance", Scope: sc.name, Status: checkNotShown, Blocks: sc.modelBlocks(),
		Evidence: map[string]float64{}, Seed: seed, InputsHash: d.hash,
		Settings: d.rerunSettings(map[string]any{"splits": d.s.BalanceSplits, "interval": d.s.Interval, "min units": d.s.MinPerArm})}
	if d.unsupportedCost(sc) {
		r.Reason = zeroCostReason
		return r
	}
	child, gross, _ := scopeQuantities(sc)
	if d.s.Fit == nil || len(d.s.Fit.Draws[gross]) == 0 {
		r.Reason = "no reporting cost fit"
		return r
	}
	pool, _, excluded := d.replayPool(sc)
	r.Settings["assignment"] = "artificial unit halves within the source arm"
	res, err := aaBalance(pool, modelContrast(d.s.Model, child), d.s.BalanceSplits, d.s.MinPerArm, d.s.Interval, seed, child)
	r.Evidence = map[string]float64{"splits": float64(res.Splits), "mean centre": res.MeanCentre, "centre se": res.SECentre,
		"coverage": res.Coverage, "coverage p": res.CoverageP, "complete bundle clusters": float64(len(units(pool))), "excluded incomplete clusters": float64(excluded)}
	r.Status, r.Reason = checkStatus(res.Verdict), res.Reason
	if res.Verdict == verdictPassed {
		r.Status = checkPass
	} else if res.Verdict == verdictFailed {
		r.Status = checkFail
	}
	if err != nil {
		r.Status, r.Reason = checkNotShown, err.Error()
	}
	return r
}

func scopeQuantities(sc checkScope) (child, gross, utility string) {
	if sc.system {
		return "", "N/gross", "N"
	}
	return sc.name, "G/" + sc.name, "U/" + sc.name
}

func (d *checkData) replayPool(sc checkScope) ([]obsRow, map[string]clusterOutcome, int) {
	var pool []obsRow
	source := map[string]clusterOutcome{}
	excluded := 0
	for _, cluster := range sortedKeys(d.clusterOf) {
		idx := d.clusterOf[cluster]
		valid, system, target := true, false, true
		for _, i := range idx {
			o := d.outcomes[i]
			valid = valid && o.Status == statusComplete
			if o.system() {
				system = !o.Holdout
			} else if !sc.system && o.rule() == sc.name {
				target = o.Arm == armDelivered
			}
		}
		if !system || !target {
			continue
		}
		if !valid {
			excluded++
			continue
		}
		for _, i := range idx {
			o := d.outcomes[i]
			row := obsRow{Source: strconv.Itoa(i), Unit: o.Cluster, Stratum: o.Workspace, Block: o.Period, Value: o.USD, Covariates: o.Features}
			if !o.system() {
				row.Parent, row.Child = o.Agent, o.rule()
			}
			pool = append(pool, row)
			source[row.Source] = o
		}
	}
	return pool, source, excluded
}

func modelReplay(o modelOptions, source map[string]clusterOutcome, treated func(int) float64, child string) contrastFitter {
	return func(rows []obsRow, seed uint64) (comparisonDraws, error) {
		var outcomes []clusterOutcome
		period := rows[0].Block
		for _, row := range rows {
			if row.Child != "" && row.Missing {
				continue
			}
			outcome, ok := source[row.Source]
			if !ok {
				return comparisonDraws{}, errors.New("calibration: no source outcome")
			}
			outcome.Cluster, outcome.Workspace, outcome.Period = row.Unit, row.Stratum, row.Block
			outcome.USD = row.Value
			if row.Child == "" {
				outcome.Holdout = !row.Treated
			} else {
				outcome.Holdout, outcome.Arm = false, armWithheld
				if row.Treated {
					outcome.Arm = armDelivered
				} else {
					outcome.Operating = outcome.watching()
				}
			}
			outcomes = append(outcomes, outcome)
			period = max(period, row.Block)
		}
		o.Seed, o.TargetPeriod, o.Holdout, o.SkipAcceptance = seed, period+1, 1-treated(period+1), true
		fit, err := fitModel(outcomes, o)
		if err != nil {
			return comparisonDraws{}, nil
		}
		if child == "" {
			return comparisonDraws{Contrast: fit.Draws["N/gross"], Utility: fit.Draws["N"]}, nil
		}
		return comparisonDraws{Contrast: fit.Draws["G/"+child], Utility: fit.Draws["U/"+child]}, nil
	}
}

func replayTruth(source map[string]clusterOutcome, treated func(int) float64, child string) func([]obsRow, int, func(float64) float64) (float64, float64, bool) {
	return func(rows []obsRow, observedPeriod int, effect func(float64) float64) (float64, float64, bool) {
		contrast, spend, n := 0.0, 0.0, 0
		for _, row := range comparisonRows(rows, child) {
			if row.Block != observedPeriod+1 {
				continue
			}
			o, known := source[row.Source]
			if !known {
				return 0, 0, false
			}
			contrast += row.Value - effect(row.Value)
			if child == "" {
				cost := sumCosts(o.Spend)
				if !cost.known {
					return 0, 0, false
				}
				spend += cost.usd
			} else {
				if !o.watching().known || !o.Operating.known {
					return 0, 0, false
				}
				active := sumCosts(apiCost{known: true, usd: o.Operating.usd - o.watching().usd})
				if !active.known {
					return 0, 0, false
				}
				spend += o.watching().usd + active.usd
			}
			n++
		}
		if n == 0 {
			return 0, 0, false
		}
		contrast, spend = contrast/float64(n), spend/float64(n)
		if child == "" {
			contrast, spend = contrast*treated(observedPeriod+1), spend*treated(observedPeriod+1)
		}
		return contrast, contrast - spend, true
	}
}

func replayAssignment(probability map[string]float64) func([]obsRow, *rand.Rand) {
	return func(rows []obsRow, rng *rand.Rand) {
		eligible := map[string]bool{}
		for _, row := range rows {
			if row.Child == "" {
				eligible[row.Unit] = rng.Float64() >= probability[row.Source]
			}
		}
		delivered := map[string]bool{}
		for i := range rows {
			row := &rows[i]
			if row.Child == "" {
				row.Treated = eligible[row.Unit]
			} else if !eligible[row.Unit] {
				row.Treated, row.Missing = false, true
			} else {
				key := row.Unit + "\x00" + row.Child
				if _, ok := delivered[key]; !ok {
					delivered[key] = rng.Float64() >= probability[row.Source]
				}
				row.Treated = delivered[key]
			}
		}
	}
}

func (d *checkData) replayProbabilities(pool []obsRow, source map[string]clusterOutcome) (map[string]float64, map[int]float64, bool) {
	recorded := map[string]*float64{}
	holdout := map[int][2]float64{}
	for _, row := range d.clusters {
		recorded[row.cluster+"\x00"] = row.p
		if row.p != nil && !math.IsNaN(*row.p) && *row.p >= 0 && *row.p <= 1 {
			v := holdout[row.period]
			holdout[row.period] = [2]float64{v[0] + *row.p, v[1] + 1}
		}
	}
	for _, row := range d.eligible {
		recorded[row.cluster+"\x00"+row.child] = row.p
	}
	probability, shares := map[string]float64{}, map[int]float64{}
	for period, p := range holdout {
		shares[period] = p[0] / p[1]
	}
	for _, row := range pool {
		o := source[row.Source]
		p := recorded[o.Cluster+"\x00"+row.Child]
		if p == nil || math.IsNaN(*p) || *p < 0 || *p > 1 {
			return nil, nil, false
		}
		probability[row.Source] = *p
	}
	return probability, shares, true
}

func (d *checkData) calibration(sc checkScope) checkResult {
	seed := d.seed("calibration", sc.name)
	r := checkResult{Name: "calibration", Scope: sc.name, Status: checkNotShown, Blocks: sc.modelBlocks(),
		Evidence: map[string]float64{}, Seed: seed, InputsHash: d.hash,
		Settings: d.rerunSettings(map[string]any{"replicates": d.s.Replicates, "keep": d.s.Keep, "retire": d.s.Retire,
			"min units": d.s.MinPerArm, "minimum source periods": 2, "interval": d.s.Interval, "target": d.s.WrongCallTarget, "assignment": "recorded system holdout and per-rule withholding probabilities"})}
	pool, source, excluded := d.replayPool(sc)
	r.Evidence["complete replay outcomes"], r.Evidence["excluded incomplete clusters"] = float64(len(pool)), float64(excluded)
	r.Evidence["complete replay clusters"] = float64(len(units(pool)))
	if d.unsupportedCost(sc) {
		r.Reason = zeroCostReason
		return r
	}
	child, _, utility := scopeQuantities(sc)
	if d.s.Fit == nil || len(d.s.Fit.Draws[utility]) == 0 {
		r.Reason = "no reporting utility fit"
		if d.s.Fit != nil && d.s.Fit.Unknown[utility] != "" {
			r.Reason = d.s.Fit.Unknown[utility]
		}
		return r
	}
	if len(units(comparisonRows(pool, child))) < 2*d.s.MinPerArm {
		r.Reason = fmt.Sprintf("%d complete target clusters, need %d", len(units(comparisonRows(pool, child))), 2*d.s.MinPerArm)
		return r
	}
	probability, shares, known := d.replayProbabilities(pool, source)
	if !known {
		r.Reason = "a replay source has no recorded holdout or rule withholding probability"
		return r
	}
	for _, row := range pool {
		o := source[row.Source]
		if (child == "" && row.Child == "" && !o.Spend.known) || (row.Child == child && child != "" && (!o.Operating.known || !o.watching().known)) {
			r.Reason = "a target replay outcome's spend is unknown"
			return r
		}
	}
	r.Settings["assignment"] = "recorded system holdout and per-rule withholding probabilities"
	r.Settings["holdout probability by decision period"], r.Settings["untreated probability by source"] = shares, probability
	r.Settings["prediction period"] = "next period after each settled prefix"
	treated := func(period int) float64 { return 1 - shares[period] }
	s := ocSettings{Replicates: d.s.Replicates, Seed: seed, Keep: d.s.Keep, Retire: d.s.Retire, MinUnits: d.s.MinPerArm,
		Interval: d.s.Interval, MinBlocks: 2, Treated: treated, Child: child, Assign: replayAssignment(probability), Truth: replayTruth(source, treated, child)}
	var parts []part
	for _, inj := range []injection{{"no effect", 1, 0}, {"shift", 0.8, 0}, {"tail", 0.5, 0.9}} {
		oc, err := operatingCharacteristics(pool, modelReplay(d.s.Model, source, treated, child), inj, s)
		if err != nil {
			r.Reason = err.Error()
			return r
		}
		r.Evidence[inj.Name+" wrong keep"], r.Evidence[inj.Name+" wrong retire"] = oc.WrongKeep, oc.WrongRetire
		r.Evidence[inj.Name+" coverage"], r.Evidence[inj.Name+" fits"], r.Evidence[inj.Name+" failed fits"] = oc.Coverage, float64(oc.Fits), float64(oc.FailedFits)
		r.Evidence[inj.Name+" utility coverage"] = oc.UtilityCoverage
		r.Evidence[inj.Name+" skipped looks without predictive support"] = float64(oc.SkippedLooks)
		r.Evidence[inj.Name+" evaluated intervals"], r.Evidence[inj.Name+" attempted replicates"] = float64(oc.Intervals), float64(oc.Replicates)
		v := ocVerdict(oc, d.s.WrongCallTarget, d.s.Interval, d.s.MinReplicates)
		parts = append(parts, part{v, fmt.Sprintf("%s: wrong keep %.3f, wrong retire %.3f, coverage %.3f (utility %.3f) over %d complete-outcome replicates",
			inj.Name, oc.WrongKeep, oc.WrongRetire, oc.Coverage, oc.UtilityCoverage, oc.Replicates)})
	}
	out := result("calibration", sc.name, r.Blocks, r.Evidence, parts)
	out.Seed, out.InputsHash, out.Settings = r.Seed, r.InputsHash, r.Settings
	return out
}

// ---- printing ----

type checkReport struct {
	InputsHash string               `json:"inputs_hash"`
	Seed       uint64               `json:"seed"`
	Outcomes   int                  `json:"outcomes"`
	Checks     []checkResult        `json:"checks"`
	Trusted    map[string]trustLine `json:"quantities"`
}

type trustLine struct {
	Trusted   bool     `json:"trusted"`
	BlockedBy []string `json:"blocked_by,omitempty"`
}

func newCheckReport(outcomes []clusterOutcome, results []checkResult, s checkSettings) checkReport {
	rep := checkReport{InputsHash: hashModelInputs(outcomes, s.Model.TargetPeriod), Seed: s.Seed, Outcomes: len(outcomes), Checks: results,
		Trusted: map[string]trustLine{}}
	names := []string{"N/gross", "N"}
	seen := map[string]bool{}
	for _, o := range outcomes {
		if !o.system() && !seen[o.rule()] {
			seen[o.rule()] = true
			names = append(names, "G/"+o.rule(), "U/"+o.rule())
		}
	}
	for _, q := range names {
		ok, by := trusted(results, q)
		rep.Trusted[q] = trustLine{ok, by}
	}
	return rep
}

func printCheckTable(w io.Writer, rep checkReport) error {
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "CHECK\tSCOPE\tSTATUS\tREASON")
	for _, r := range rep.Checks {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.Name, r.Scope, r.Status, r.Reason)
	}
	fmt.Fprintln(tw, "\nQUANTITY\tTRUSTED\t\t")
	for _, q := range sortedKeys(rep.Trusted) {
		fmt.Fprintf(tw, "%s\t%v\t\t\n", q, rep.Trusted[q].Trusted)
	}
	return tw.Flush()
}

// ---- command line ----

// checksCLI is `subconscious estimate --checks [--replicates N] [--seed S]`:
// the checks over the settled outcomes in the ledger, as a table and JSON.
func (a app) checksCLI(args []string, out io.Writer) error {
	const use = "usage: subconscious estimate --checks [--replicates N] [--seed S]"
	if len(args) == 0 || args[0] != "--checks" || len(args)%2 != 1 {
		return errors.New(use)
	}
	s := defaultCheckSettings()
	for i := 1; i < len(args); i += 2 {
		n, err := strconv.ParseUint(args[i+1], 10, 64)
		if err != nil {
			return errors.New(use)
		}
		switch args[i] {
		case "--replicates":
			s.Replicates = int(n)
		case "--seed":
			s.Seed = n
		default:
			return errors.New(use)
		}
	}
	experiment, err := a.readExperiment()
	if err != nil {
		return err
	}
	rows, err := a.settleLedger()
	if err != nil {
		return err
	}
	outcomes := settledOutcomes(rows)
	var report reconcileReport
	var coverage stepCoverage
	book, reconcileErr := readPrices()
	if reconcileErr == nil {
		report, coverage, reconcileErr = a.contractSpend(settleInput{rows: rows, set: experiment.clusterSettings(),
			now: a.clock(), state: a.state, book: book}, readStepsWith)
	}
	s.UnmeasuredShare = unmeasuredShare(coverage, report, reconcileErr)
	s.Model.Seed = s.Seed
	s.Model.TargetPeriod, s.Model.Holdout = experiment.Period, experiment.Settings.HoldoutP
	if enoughToFit(outcomes, s.MinPerArm) {
		if fit, err := fitModel(outcomes, s.Model); err == nil {
			s.Fit = fit
		} else {
			fmt.Fprintf(out, "model fit failed, acceptance not shown: %v\n\n", err)
		}
	}
	rep := newCheckReport(outcomes, runChecks(outcomes, rows, s), s)
	if err := printCheckTable(out, rep); err != nil {
		return err
	}
	fmt.Fprintln(out)
	return printJSON(out, rep, "  ")
}

// enoughToFit reports whether some scope has min observed cost cohorts per arm.
func enoughToFit(outcomes []clusterOutcome, min int) bool {
	counts := map[string]*[2]int{}
	for _, o := range outcomes {
		if o.Status == statusMissing {
			continue
		}
		key := "system"
		if !o.system() {
			key = o.rule()
		}
		if counts[key] == nil {
			counts[key] = &[2]int{}
		}
		counts[key][boolInt01(o.treated())]++
	}
	for _, c := range counts {
		if c[0] >= min && c[1] >= min {
			return true
		}
	}
	return false
}

// modelContrast is a contrastFitter by the cost model (multilevel.go) on rows
// of the overall comparison: the posterior of the arm-mean contrast, as G and
// N are estimated. A fit that fails the sampler's gate gives no draws.
func modelContrast(o modelOptions, child string) contrastFitter {
	return func(rows []obsRow, seed uint64) (comparisonDraws, error) {
		d, err := newDesign(rows)
		if err != nil {
			return comparisonDraws{}, err
		}
		if reason := d.requireUncensored(); reason != "" || d.unsupported[child] != "" {
			return comparisonDraws{}, nil
		}
		if o.TargetPeriod != 0 {
			d.predict(o.TargetPeriod)
		}
		so := o.sampler(0)
		so.seed = seed
		ds := drawSet{Draws: map[string][]float64{}}
		if _, err := fitMultilevel(d, o.Priors.cost(), o.IgnoreCensoring, so, func(name string) string {
			if name == child {
				return "contrast"
			}
			return "sibling/" + name
		}, &ds); err != nil {
			return comparisonDraws{}, nil
		}
		return comparisonDraws{Contrast: ds.Draws["contrast"]}, nil
	}
}

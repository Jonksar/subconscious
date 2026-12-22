package subconscious

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gonum.org/v1/gonum/stat"
	"gonum.org/v1/gonum/stat/distuv"
)

// deployment is a simulated experiment written as ledger rows, with the
// faults the acceptance tests inject.
type deployment struct {
	sim               simParams
	seed              uint64
	holdoutP          float64 // recorded holdout probability
	withholdP         float64 // recorded withholding probability (sim.Withhold is the realised one)
	laterMean         float64 // later tasks ~ Poisson(laterMean)
	laterFactor       float64 // delivered arm's later tasks multiplied by this (fewer later work)
	preFactor         float64 // delivered arm's pre-eligibility spend multiplied by this
	dominant          bool    // one holdout cluster costs 80 times the mean
	oneWorkspace      bool
	unrecordedHoldout bool
	workspaceSD       float64 // a log-cost term per workspace, the same in every period
}

func quietSim(clusters int) simParams {
	p := fixedSim(clusters, 2, testRules(1, 1), 0)
	p.Cost.Sigma, p.Cost.SigmaOverall, p.Cost.UnitSD, p.Cost.CellSD = 0.25, 0.25, 0.1, 0.05
	p.Cost.Beta = []float64{0.05, -0.05}
	p.Censor, p.Missing = [2]float64{0.05, 0.05}, [2]float64{0.03, 0.03}
	p.OperatingUSD, p.SpendUSD = 0.03, 0.17 // mean cluster cost is about 3.4
	p.TasksMean = 3
	return p
}

func newDeployment(clusters int) deployment {
	return deployment{sim: quietSim(clusters), seed: 61, holdoutP: 0.1, withholdP: 0.3, laterMean: 8, laterFactor: 1, preFactor: 1}
}

func (dep deployment) rows(t *testing.T) ([]clusterOutcome, []settleRow) {
	t.Helper()
	outs := simulate(dep.sim, dep.seed)
	rng := rand.New(rand.NewPCG(dep.seed, 77))
	var lines []map[string]any
	maxCost := 0.0
	for _, o := range outs {
		if o.Status != statusMissing {
			maxCost = max(maxCost, o.USD)
		}
	}
	dominantDone := false
	for _, o := range outs {
		ws := o.Workspace
		if dep.oneWorkspace {
			ws = "w00"
		}
		usd := o.USD * math.Exp(dep.workspaceSD*workspaceZ(ws))
		cohortShare := 0.5 + 0.4*rng.Float64()
		if dep.dominant && !dominantDone && o.system() && o.Holdout && o.Status == statusComplete {
			usd, cohortShare, dominantDone = 80*3.4, 1, true
		}
		later := float64(distuv.Poisson{Lambda: dep.laterMean, Src: rng}.Rand())
		pre := 0.4 * math.Exp(0.3*rng.NormFloat64())
		if o.treated() && !o.system() {
			later = float64(distuv.Poisson{Lambda: dep.laterMean * dep.laterFactor, Src: rng}.Rand())
			pre *= dep.preFactor
		}
		base := map[string]any{"cluster": o.Cluster, "workspace": ws, "period": o.Period, "holdout": o.Holdout, "at": 1.0}
		with := func(extra map[string]any) map[string]any {
			m := map[string]any{}
			for k, v := range base {
				m[k] = v
			}
			for k, v := range extra {
				m[k] = v
			}
			return m
		}
		cost := map[string]any{"event": "outcome_settled", "status": o.Status, "later_tasks": later}
		if o.Status != statusMissing {
			cost["usd"], cost["cohort_usd"] = usd, cohortShare*usd
		}
		accept := map[string]any{"event": "outcome_settled", "status": o.Status, "accepted": o.Accepted,
			"tasks": max(o.Tasks, 1), "missing_tasks": boolInt(o.Tasks == 0) * max(o.Tasks, 1)}
		if o.system() {
			start := map[string]any{"event": "cluster_started"}
			if !dep.unrecordedHoldout {
				start["holdout_p"] = dep.holdoutP
			}
			lines = append(lines, with(start))
			cost["kind"], cost["spend_usd"] = "system_cost", o.Spend.usd
			accept["kind"] = "system_acceptance"
		} else {
			arm := o.Arm
			lines = append(lines, with(map[string]any{"event": "rule_eligible", "agent": o.Agent, "stimulus": o.Stimulus,
				"arm": arm == armWithheld, "withhold_p": dep.withholdP})) // rule_eligible records the arm as a bool
			cost["kind"], cost["agent"], cost["stimulus"], cost["arm"] = "rule_cost", o.Agent, o.Stimulus, arm
			cost["operating_usd"], cost["pre_usd"] = o.Operating.usd, pre
			accept["kind"], accept["agent"], accept["stimulus"] = "rule_acceptance", o.Agent, o.Stimulus
		}
		lines = append(lines, with(cost), with(accept))
	}
	var rows []settleRow
	for _, l := range lines {
		raw, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		row, ok := parseSettleRow(len(rows), raw)
		if !ok {
			t.Fatalf("unparsable row %s", raw)
		}
		rows = append(rows, row)
	}
	return settledOutcomes(rows), rows
}

func quickCheckSettings() checkSettings {
	s := defaultCheckSettings()
	s.Seed = 3
	s.Model.Chains = testChains
	s.Replicates, s.BalanceSplits = 0, 0
	share := 0.05
	s.UnmeasuredShare = &share
	return s
}

func statusOf(results []checkResult) map[string]checkStatus {
	m := map[string]checkStatus{}
	for _, r := range results {
		m[r.Name+" | "+r.Scope] = r.Status
	}
	return m
}

func failing(results []checkResult) []string {
	var out []string
	for _, r := range results {
		if r.Status == checkFail {
			out = append(out, r.Name+" | "+r.Scope+": "+r.Reason)
		}
	}
	return out
}

func logResults(t *testing.T, results []checkResult) {
	t.Helper()
	for _, r := range results {
		t.Logf("%-28s %-8s %-9s %s", r.Name, r.Scope, r.Status, r.Reason)
	}
}

// TestChecksNoEffectDeployment: a deployment with no effect gives no failed
// check; with enough clusters the directly observed checks pass, and with few
// clusters every model-based check is not shown and nothing is trusted.
func TestChecksNoEffectDeployment(t *testing.T) {
	outs, rows := newDeployment(2400).rows(t)
	results := runChecks(outs, rows, quickCheckSettings())
	if f := failing(results); len(f) > 0 {
		logResults(t, results)
		t.Fatalf("no-effect deployment failed: %v", f)
	}
	for _, r := range results {
		if r.Name == "calibration" || r.Name == "balance" {
			t.Logf("%s: %v (seed %d)", r.Name, r.Evidence, r.Seed)
		}
	}
	st := statusOf(results)
	// Workspace dependence counts pass; its residual correlation over six
	// workspaces and two periods is too noisy to show below 0.05, so the check
	// stays not shown, as it should.
	for _, name := range []string{"assignment audit | system", "cluster size | system", "placebo | ma/saa", "power | ma/saa", "power | system",
		"censored and missing shares | system"} {
		if st[name] != checkPass {
			logResults(t, results)
			t.Errorf("%s: %s, want pass", name, st[name])
		}
	}

	few, fewRows := newDeployment(40).rows(t)
	results = runChecks(few, fewRows, quickCheckSettings())
	if f := failing(results); len(f) > 0 {
		t.Fatalf("few clusters failed: %v", f)
	}
	for _, r := range results {
		switch r.Name {
		case "balance", "calibration", "later work", "cohort agreement", "sensitivity", "acceptance", "power":
			if r.Status != checkNotShown {
				t.Errorf("%s (%s) with 40 clusters: %s, want not shown", r.Name, r.Scope, r.Status)
			}
		}
	}
	for _, q := range []string{"N", "N/gross", "G/ma/saa", "U/ma/saa"} {
		if ok, by := trusted(results, q); ok || len(by) == 0 {
			t.Errorf("%s trusted with 40 clusters", q)
		}
	}
}

// TestChecksInjectedFaults: each fault fails its own check and no other check
// that passed or was not shown without it. One exception is allowed and
// required by the design: truncation in one arm only biases that arm's mean
// (censored costs sit at their lower bound), so a call made on it is fragile
// and sensitivity fails too. Arm balance and sensitivity are both parts of the
// design's one "Outcome and missing-data guards" check.
func TestChecksInjectedFaults(t *testing.T) {
	base := newDeployment(1200)
	baseOuts, baseRows := base.rows(t)
	s := quickCheckSettings()
	baseline := runChecks(baseOuts, baseRows, s)
	baseFail := map[string]bool{}
	for _, f := range failing(baseline) {
		baseFail[strings.SplitN(f, ":", 2)[0]] = true
	}
	faults := []struct {
		check string
		also  string // may trip as well
		apply func(*deployment)
	}{
		{"assignment audit", "", func(d *deployment) { d.sim.Withhold = 0.4 }},
		{"placebo", "", func(d *deployment) { d.preFactor = 1.3 }},
		{"cluster size", "", func(d *deployment) { d.dominant = true }},
		{"arm balance", "sensitivity", func(d *deployment) { d.sim.Censor = [2]float64{0, 0.12} }},
		{"later work", "", func(d *deployment) { d.laterFactor = 0.7 }},
	}
	for _, f := range faults {
		t.Run(f.check, func(t *testing.T) {
			dep := base
			f.apply(&dep)
			outs, rows := dep.rows(t)
			results := runChecks(outs, rows, s)
			tripped := map[string]bool{}
			for _, line := range failing(results) {
				key := strings.SplitN(line, ":", 2)[0]
				if !baseFail[key] {
					tripped[strings.SplitN(key, " | ", 2)[0]] = true
				}
			}
			delete(tripped, f.also)
			if !tripped[f.check] || len(tripped) != 1 {
				logResults(t, results)
				t.Errorf("tripped %v, want only %q", sortedKeys(tripped), f.check)
			}
		})
	}
}

// TestChecksAcceptanceHarm: delivery lowering acceptance by about 15 points
// makes the acceptance guard show harm from the model's neutral fit; the same
// deployment without harm does not fail it.
func TestChecksAcceptanceHarm(t *testing.T) {
	t.Parallel()
	run := func(effect float64) checkResult {
		dep := newDeployment(170)
		dep.sim.Withhold = 0.5
		for i := range dep.sim.Accept.Effect {
			dep.sim.Accept.Effect[i] = effect
		}
		outs, rows := dep.rows(t)
		o := testModelOptions(8)
		fit, err := fitModel(outs, o)
		if err != nil {
			t.Fatal(err)
		}
		s := quickCheckSettings()
		s.Fit = fit
		for _, r := range runChecks(outs, rows, s) {
			if r.Name == "acceptance" && r.Scope == "ma/saa" {
				return r
			}
		}
		t.Fatal("no acceptance result")
		return checkResult{}
	}
	harm := run(-0.9)
	if harm.Status != checkFail {
		t.Errorf("harmful delivery: %s (%v)", harm.Status, harm.Evidence)
	}
	none := run(0)
	if none.Status == checkFail {
		t.Errorf("no harm: %s (%v)", none.Status, none.Evidence)
	}
	t.Logf("harm %v; none %s %v", harm.Evidence, none.Status, none.Evidence)
}

// TestChecksSensitivityFragileCall: a keep call made while 30% of the
// delivered arm is missing flips once the missing outcomes cost about a fifth
// of a mean cluster more than assumed. Against a margin of half a mean cluster
// the call is fragile (fail); against the starting margin of 0.1 it stands.
func TestChecksSensitivityFragileCall(t *testing.T) {
	t.Parallel()
	dep := newDeployment(1200)
	dep.sim.Missing = [2]float64{0.03, 0.3}
	dep.sim.Cost.Effect = []float64{0.1, 0.1}
	outs, rows := dep.rows(t)
	o := testModelOptions(3) // shorter chains leave completion factors short of the gate
	o.SkipAcceptance = true
	fit, err := fitModel(outs, o)
	if err != nil {
		t.Fatal(err)
	}
	sensitivity := func(margin float64) checkResult {
		s := quickCheckSettings()
		s.SensitivityMargin, s.Model, s.Fit = margin, o, fit
		for _, r := range runChecks(outs, rows, s) {
			if r.Name == "sensitivity" && r.Scope == "ma/saa" {
				return r
			}
		}
		t.Fatal("no sensitivity result")
		return checkResult{}
	}
	if r := sensitivity(0.5); r.Status != checkFail || r.Evidence["call"] != float64(callKeep) {
		t.Errorf("margin 0.5: %s (%s) %v", r.Status, r.Reason, r.Evidence)
	}
	if r := sensitivity(0.1); r.Status != checkPass {
		t.Errorf("margin 0.1: %s (%s) %v", r.Status, r.Reason, r.Evidence)
	}
}

// TestChecksSameSeedSameResults: the checks are a function of their inputs and
// seed.
func TestChecksSameSeedSameResults(t *testing.T) {
	outs, rows := newDeployment(300).rows(t)
	s := quickCheckSettings()
	a, b := runChecks(outs, rows, s), runChecks(outs, rows, s)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("same seed, different results")
	}
	var buf bytes.Buffer
	if err := printCheckTable(&buf, newCheckReport(outs, a, s)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "calibration") {
		t.Errorf("table:\n%s", buf.String())
	}
	for _, r := range a {
		if r.Name == "calibration" || r.Name == "balance" {
			if r.Seed == 0 || r.InputsHash != hashOutcomes(outs) || r.Settings == nil {
				t.Errorf("%s does not record how to rerun it: %+v", r.Name, r)
			}
		}
	}
}

// TestTrustedNeedsEveryBlockingCheck: a quantity is trusted only when every
// check blocking it passed; a check of all decisions blocks everything.
func TestTrustedNeedsEveryBlockingCheck(t *testing.T) {
	results := []checkResult{
		{Name: "audit", Scope: "system", Status: checkPass, Blocks: []string{allDecisions}},
		{Name: "placebo", Scope: "a/b", Status: checkPass, Blocks: []string{"G/a/b", "U/a/b"}},
		{Name: "acceptance", Scope: "a/b", Status: checkNotShown, Blocks: []string{"U/a/b"}},
	}
	if ok, by := trusted(results, "G/a/b"); !ok || len(by) != 0 {
		t.Errorf("G: %v %v", ok, by)
	}
	if ok, by := trusted(results, "U/a/b"); ok || len(by) != 1 || !strings.HasPrefix(by[0], "acceptance") {
		t.Errorf("U: %v %v", ok, by)
	}
	results[0].Status = checkFail
	if ok, _ := trusted(results, "G/a/b"); ok {
		t.Error("a failed system check must block G")
	}
	if ok, by := trusted(nil, "N"); ok || len(by) != 1 {
		t.Errorf("uncovered: %v %v", ok, by)
	}
}

// TestChecksCLI prints the table and JSON from the state directory's ledger.
func TestChecksCLI(t *testing.T) {
	state := t.TempDir()
	t.Setenv("SUBCONSCIOUS_STATE", state)
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
	_, rows := newDeployment(60).rows(t)
	var ledger bytes.Buffer
	for _, r := range rows {
		ledger.Write(r.raw)
		ledger.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(state, "ledger.jsonl"), ledger.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := (app{state: state}).run([]string{"estimate", "--checks", "--replicates", "100"}, nil, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	text := out.String()
	if !strings.Contains(text, "workspace dependence") || !strings.Contains(text, `"checks"`) {
		t.Errorf("output:\n%s", text)
	}
	var rep checkReport
	if err := json.Unmarshal([]byte(text[strings.Index(text, "{"):]), &rep); err != nil {
		t.Fatalf("json: %v", err)
	}
	if rep.Outcomes == 0 || len(rep.Checks) == 0 || rep.Trusted["N"].Trusted {
		t.Errorf("report %+v", rep)
	}
	if code := (app{state: state}).run([]string{"estimate", "--bogus"}, nil, &out, &errOut); code == 0 {
		t.Error("bad arguments accepted")
	}
}

func TestChecksCLIRejectsUnreadableExperiment(t *testing.T) {
	state := t.TempDir()
	if err := os.WriteFile(filepath.Join(state, experimentFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := (app{state: state}).checksCLI([]string{"--checks"}, &out); err == nil {
		t.Fatal("checks accepted an unreadable experiment")
	}
	if out.Len() != 0 {
		t.Fatalf("checks printed results without experiment settings: %s", &out)
	}
}

// TestCalibrationWithTheModel replays the stage-2 call (keep 0.90, retire
// 0.95) on the simulated deployment with the cost model itself as the fitter,
// period by period with the recorded withholding probability, resampling
// whole workspaces, under no effect, a 20% shift and a halved top decile.
// Slow: SUBCONSCIOUS_SLOW_TESTS=1, replicates from SUBCONSCIOUS_CALIBRATION_REPLICATES
// (default 100). It fails at these chain settings, so make test-slow skips it
// (CONTRIBUTING.md); remove the skip in the Makefile once it passes.
func TestCalibrationWithTheModel(t *testing.T) {
	if !slowModelTests() {
		t.Skip("set SUBCONSCIOUS_SLOW_TESTS=1")
	}
	reps := 100
	if v := os.Getenv("SUBCONSCIOUS_CALIBRATION_REPLICATES"); v != "" {
		if _, err := fmt.Sscan(v, &reps); err != nil {
			t.Fatal(err)
		}
	}
	dep := newDeployment(1800)
	dep.sim = fixedSim(1800, 3, testRules(1, 1), 0)
	dep.sim.Cost.Sigma, dep.sim.Cost.SigmaOverall = 0.25, 0.25
	dep.sim.Cost.UnitSD, dep.sim.Cost.CellSD = 0.1, 0.05
	dep.sim.OperatingUSD, dep.sim.SpendUSD = 0.03, 0.17
	outs, rows := dep.rows(t)
	cs := quickCheckSettings()
	d := newCheckData(outs, rows, cs)
	o := defaultModelOptions()
	o.Chains, o.Warmup, o.Draws = 4, 300, 400
	treated := func(int) float64 { return 0.9 }
	// Each look fits the settled periods and predicts the next one, a period
	// absent from the fitted rows; the contrast and the utility (N for the
	// system, U for the rule) must both cover their replayed truths.
	for _, scope := range d.scopes {
		child, _, _ := scopeQuantities(scope)
		pool, source, _ := d.replayPool(scope)
		probability, _, known := d.replayProbabilities(pool, source)
		if !known {
			t.Fatal("fixture lacks assignment probabilities")
		}
		s := ocSettings{Replicates: reps, Seed: 2026, Keep: 0.90, Retire: 0.95, MinUnits: 30, MinBlocks: 2, Interval: 0.9,
			Treated: treated, Child: child, Truth: replayTruth(source, treated, child), Assign: replayAssignment(probability)}
		for _, inj := range []injection{{"no effect", 1, 0}, {"shift", 0.8, 0}, {"tail", 0.5, 0.9}} {
			start := time.Now()
			res, err := operatingCharacteristics(pool, modelReplay(o, source, treated, child), inj, s)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s %s (seed %d, %d replicates, %d fits, %d failed, %s): keeps %d retires %d, wrong keep %.3f, wrong retire %.3f, 90%% coverage contrast %.3f utility %.3f over %d, mean true utility %.4f",
				scope.name, inj.Name, s.Seed, res.Replicates, res.Fits, res.FailedFits, time.Since(start).Round(time.Second),
				res.Keeps, res.Retires, res.WrongKeep, res.WrongRetire, res.Coverage, res.UtilityCoverage, res.Intervals, res.MeanTruth)
			if res.Intervals == 0 || res.Fits == 0 {
				t.Errorf("%s: model replay evaluated no predictive intervals: %+v", scope.name, res)
			}
			if verdict := ocVerdict(res, 0.05, 0.9, 100); verdict != verdictPassed {
				t.Errorf("%s %s: %s (%+v)", scope.name, inj.Name, verdict, res)
			}
		}
	}
}

// TestAcceptanceSensitivity: a passing acceptance guard stands only if no
// per-arm shift of the missing tasks' acceptance probability within the
// acceptance margin moves it to failure. With no missing tasks the guard is
// the plain guard; with most tasks missing the worst shift shows harm, so the
// pass is withdrawn (not shown), and a harmful guard stays failed.
func TestAcceptanceSensitivity(t *testing.T) {
	rng := rand.New(rand.NewPCG(4, 4))
	draws := func(centre, sd float64) []float64 {
		out := make([]float64, 2000)
		for i := range out {
			out[i] = centre + sd*rng.NormFloat64()
		}
		return out
	}
	harmless := draws(0.02, 0.01)
	cases := []struct {
		name               string
		sceptical, neutral []float64
		missing            [2]float64
		want               standing
	}{
		{"no missing tasks", harmless, harmless, [2]float64{0, 0}, verdictPassed},
		{"few missing tasks", harmless, harmless, [2]float64{0.05, 0.05}, verdictPassed},
		{"most tasks missing", harmless, harmless, [2]float64{0.9, 0.9}, verdictNotShown},
		{"harmful", draws(-0.2, 0.01), draws(-0.2, 0.01), [2]float64{0, 0}, verdictFailed},
	}
	for _, c := range cases {
		got, worst := acceptanceSensitivity(c.sceptical, c.neutral, c.missing, 0.05, 0.95)
		if got != c.want {
			t.Errorf("%s: %v (worst shift %.3f), want %v", c.name, got, worst, c.want)
		}
	}
}

// TestChecksHoldoutAuditUsesRecordedProbability: the holdout share audit
// compares the realised holdout share with the holdout_p each cluster_started
// recorded: a wrong recorded probability fails it, none recorded leaves it
// not shown, and clusters started with learning off are not audited.
func TestChecksHoldoutAuditUsesRecordedProbability(t *testing.T) {
	audit := func(dep deployment, learningOff int) checkResult {
		outs, rows := dep.rows(t)
		for i := range learningOff {
			raw, _ := json.Marshal(map[string]any{"event": "cluster_started", "cluster": fmt.Sprintf("off%d", i),
				"period": 0, "holdout": false, "learning": false, "at": 1.0})
			row, _ := parseSettleRow(len(rows), raw)
			rows = append(rows, row)
		}
		for _, r := range runChecks(outs, rows, quickCheckSettings()) {
			if r.Name == "assignment audit" {
				return r
			}
		}
		t.Fatal("no assignment audit")
		return checkResult{}
	}
	dep := newDeployment(600)
	if r := audit(dep, 400); r.Status != checkPass {
		t.Errorf("recorded 0.1 with learning-off clusters: %s (%s) %v", r.Status, r.Reason, r.Evidence)
	}
	wrong := dep
	wrong.holdoutP = 0.3
	if r := audit(wrong, 0); r.Status != checkFail || !strings.Contains(r.Reason, "holdout") {
		t.Errorf("recorded 0.3, realised 0.1: %s (%s)", r.Status, r.Reason)
	}
	unrecorded := dep
	unrecorded.unrecordedHoldout = true
	if r := audit(unrecorded, 0); r.Status != checkNotShown || !strings.Contains(r.Reason, "not recorded") {
		t.Errorf("unrecorded: %s (%s)", r.Status, r.Reason)
	}
}

// workspaceZ is a fixed standard-normal-like score per workspace name.
func workspaceZ(ws string) float64 {
	h := fnv.New32a()
	h.Write([]byte(ws))
	return distuv.UnitNormal.Quantile((float64(h.Sum32()%9973) + 0.5) / 9973)
}

// TestChecksResidualCorrelationFromFit: the residual correlation comes from
// the fitted variance terms. A workspace term that persists across periods,
// which the model's independent workspace-period terms leave out, fails the
// check; without it the check does not fail. With no fit it is not shown.
func TestChecksResidualCorrelationFromFit(t *testing.T) {
	t.Parallel()
	run := func(sd float64) checkResult {
		dep := newDeployment(240)
		dep.sim.Workspaces, dep.workspaceSD = 8, sd
		outs, rows := dep.rows(t)
		o := testModelOptions(9)
		o.SkipAcceptance = true
		fit, err := fitModel(outs, o)
		if err != nil {
			t.Fatal(err)
		}
		if fit.Variance.Draws == 0 || len(fit.Variance.Cell) != len(fit.Variance.Cells) {
			t.Fatalf("no variance terms: %+v", fit.Variance)
		}
		s := quickCheckSettings()
		s.Fit = fit
		for _, r := range runChecks(outs, rows, s) {
			if r.Name == "workspace dependence" {
				return r
			}
		}
		t.Fatal("no workspace dependence result")
		return checkResult{}
	}
	if r := run(0.8); r.Status != checkFail || !strings.Contains(r.Reason, "residual correlation") {
		t.Errorf("persistent workspace term: %s (%s) %v", r.Status, r.Reason, r.Evidence)
	}
	if r := run(0); r.Status == checkFail {
		t.Errorf("no workspace term: %s (%s) %v", r.Status, r.Reason, r.Evidence)
	}
	outs, rows := newDeployment(240).rows(t)
	for _, r := range runChecks(outs, rows, quickCheckSettings()) {
		if r.Name == "workspace dependence" && !strings.Contains(r.Reason, "model fit") {
			t.Errorf("no fit: %s (%s)", r.Status, r.Reason)
		}
	}
}

func balanceFixture(t *testing.T, perArm int, missing func(arm, cluster int) int, alter func(arm, cluster int, row *clusterOutcome, extra map[string]any)) *checkData {
	t.Helper()
	var outcomes []clusterOutcome
	var rows []settleRow
	for arm := range 2 {
		for cluster := range perArm {
			o := clusterOutcome{Cluster: fmt.Sprintf("%d/%d", arm, cluster), Agent: "m", Stimulus: "s", Arm: armWithheld,
				Status: statusComplete, USD: 1, Tasks: 1, Features: []float64{1}}
			if arm == 1 {
				o.Arm = armDelivered
			}
			extra := map[string]any{"pre_usd": 1.0}
			if alter != nil {
				alter(arm, cluster, &o, extra)
			}
			outcomes = append(outcomes, o)
			for _, kind := range []string{"rule_cost", "rule_acceptance"} {
				raw := map[string]any{"event": "outcome_settled", "kind": kind, "cluster": o.Cluster, "agent": o.Agent, "stimulus": o.Stimulus}
				if kind == "rule_cost" {
					for key, value := range extra {
						raw[key] = value
					}
				} else if missing != nil {
					raw["missing_tasks"] = missing(arm, cluster)
				}
				data, _ := json.Marshal(raw)
				parsed, ok := parseSettleRow(len(rows), data)
				if !ok {
					t.Fatal("fixture did not parse")
				}
				rows = append(rows, parsed)
			}
		}
	}
	s := defaultCheckSettings()
	s.Draws = 2000
	return newCheckData(outcomes, rows, s)
}

func TestChecksPartialTaskMissingnessBlocksSavings(t *testing.T) {
	d := balanceFixture(t, 60, func(arm, cluster int) int { return arm * 9 }, nil)
	scope := d.scopes[1]
	shares, balance := d.shares(scope), d.armBalance(scope)
	if shares.Status != checkFail || math.Abs(shares.Evidence["acceptance missing share"]-9.0/11) > 1e-12 {
		t.Errorf("task-weighted cap: %+v", shares)
	}
	if balance.Status != checkFail || math.Abs(balance.Evidence["acceptance missing share difference"]-0.9) > 1e-12 {
		t.Errorf("task-weighted arm balance: %+v", balance)
	}
	if got := d.missingTaskShare(scope); got != [2]float64{0, 0.9} {
		t.Errorf("sensitivity shares %v, want [0 0.9]", got)
	}
	if ok, _ := trusted([]checkResult{shares, balance}, "G/m/s"); ok {
		t.Error("partly missing tasks left savings trusted")
	}
}

func TestChecksTaskMissingnessRetainsClusterUncertainty(t *testing.T) {
	d := balanceFixture(t, 30, func(arm, cluster int) int {
		if cluster == 0 {
			return 1000
		}
		return 0
	}, func(arm, cluster int, row *clusterOutcome, extra map[string]any) {
		row.Tasks = 1000
		if cluster == 0 {
			row.Tasks = 1
		}
	})
	d.s.MissingCap = 0.05
	got := d.shares(d.scopes[1])
	if got.Status != checkNotShown {
		t.Errorf("rare missing cluster with many tasks: %+v", got)
	}
}

func TestChecksBalanceNeedsPracticalEquivalence(t *testing.T) {
	t.Run("wide placebo", func(t *testing.T) {
		d := balanceFixture(t, 30, nil, func(arm, cluster int, row *clusterOutcome, extra map[string]any) {
			extra["pre_usd"] = float64(2*(cluster%2)) + 0.02*float64(arm)
		})
		if got := d.placebo(d.scopes[1]); got.Status != checkNotShown {
			t.Errorf("wide same-centred placebo: %+v", got)
		}
	})
	t.Run("precise placebo", func(t *testing.T) {
		d := balanceFixture(t, 60, nil, func(arm, cluster int, row *clusterOutcome, extra map[string]any) {
			extra["pre_usd"] = 1 + 0.01*float64(cluster%2)
		})
		if got := d.placebo(d.scopes[1]); got.Status != checkPass {
			t.Errorf("precise equivalent placebo: %+v", got)
		}
	})
	for _, size := range []int{30, 600} {
		t.Run(fmt.Sprintf("zero events %d", size), func(t *testing.T) {
			d := balanceFixture(t, size, nil, nil)
			got := d.armBalance(d.scopes[1])
			want := checkNotShown
			if size == 600 {
				want = checkPass
			}
			if got.Status != want {
				t.Errorf("zero-event rates: %+v, want %s", got, want)
			}
		})
	}
	t.Run("sparse truncation subset", func(t *testing.T) {
		d := balanceFixture(t, 600, nil, func(arm, cluster int, row *clusterOutcome, extra map[string]any) {
			if cluster == 0 {
				row.Status = statusCensored
			}
		})
		if got := d.armBalance(d.scopes[1]); got.Status != checkNotShown || !strings.Contains(got.Reason, "cost at truncation") {
			t.Errorf("sparse applicable subset: %+v", got)
		}
	})
	t.Run("equal constant features", func(t *testing.T) {
		d := balanceFixture(t, 600, nil, func(arm, cluster int, row *clusterOutcome, extra map[string]any) {
			if cluster%10 == 0 {
				row.Status = statusMissing
			}
		})
		if got := d.armBalance(d.scopes[1]); got.Evidence["feature 0 among missing equivalence probability"] != 1 {
			t.Errorf("equal deterministic features: %+v", got)
		}
	})
}

func TestChecksUnknownAcceptanceShareSerializes(t *testing.T) {
	d := balanceFixture(t, 30, nil, func(arm, cluster int, row *clusterOutcome, extra map[string]any) { row.Tasks = 0 })
	got := d.shares(d.scopes[1])
	if got.Status != checkNotShown {
		t.Errorf("no acceptance denominator: %+v", got)
	}
	if _, present := got.Evidence["acceptance missing share"]; present {
		t.Error("unknown share has numeric evidence")
	}
	if _, err := json.Marshal(got); err != nil {
		t.Fatalf("not-shown share cannot serialize: %v", err)
	}
}

func TestChecksInteriorTaskMissingnessHasFiniteEvidence(t *testing.T) {
	d := balanceFixture(t, 30, func(arm, cluster int) int { return 1 },
		func(arm, cluster int, row *clusterOutcome, extra map[string]any) { row.Tasks = 10 })
	got := d.shares(d.scopes[1])
	if got.Status != checkNotShown {
		t.Errorf("constant 1/11 task missingness: %+v", got)
	}
	if math.Abs(got.Evidence["acceptance missing share"]-1.0/11) > 1e-12 {
		t.Errorf("task missingness point share: %+v", got)
	}
	d.s.AcceptMargin = 0.01
	balance := d.armBalance(d.scopes[1])
	if balance.Evidence["acceptance missing share equivalence probability"] >= d.s.GuardProb {
		t.Errorf("constant interior ratio manufactured equivalence: %+v", balance)
	}
}

func TestChecksBalanceLeavesThinCostModelNotShown(t *testing.T) {
	for _, child := range []string{"", "m/s"} {
		t.Run("comparison/"+child, func(t *testing.T) {
			rows := logNormalRows(24, 6, 1, 0.9, 31)
			for i := range rows {
				rows[i].Child, rows[i].Parent = child, "m"
			}
			res, err := aaBalance(rows, modelContrast(testModelOptions(7), child), 2, 2, 0.9, 7, child)
			if err != nil {
				t.Fatal(err)
			}
			if res.Verdict != verdictNotShown || res.Reason != "a split failed the fit gate" {
				t.Fatalf("24 uncensored units gave %s (%s), want not shown at the fit gate", res.Verdict, res.Reason)
			}
		})
	}
}

func TestChecksModelReplayMatchesReportingFit(t *testing.T) {
	t.Parallel()
	rows := logNormalRows(240, 4, 3, 0.25, 17)
	source := map[string]clusterOutcome{}
	var prefix, population []obsRow
	var outcomes []clusterOutcome
	for i, row := range rows {
		row.Treated, row.Source = i%8 < 4, row.Unit+"/system"
		o := clusterOutcome{Cluster: row.Unit, Workspace: row.Stratum, Period: row.Block, USD: row.Value, Status: statusComplete,
			Holdout: false, Spend: apiCost{known: true, usd: 0.01 * float64(1+i%7)}}
		source[row.Source] = o
		population = append(population, row)
		if row.Treated {
			row.Value *= 0.2
		}
		if row.Block < 2 {
			observed := o
			observed.USD, observed.Holdout = row.Value, !row.Treated
			prefix, outcomes = append(prefix, row), append(outcomes, observed)
		}
		for child, name := range []string{"a", "b"} {
			candidate := row
			candidate.Parent, candidate.Child, candidate.Source = "m", "m/"+name, row.Unit+"/"+name
			candidate.Value, candidate.Treated = o.USD*float64(child+1)*math.Exp(0.1*math.Sin(float64(i*3+child))), (i+child)%3 != 0
			candidate.Missing = !row.Treated
			watching := apiCost{known: true, usd: 0.005}
			original := clusterOutcome{Cluster: row.Unit, Workspace: row.Stratum, Period: row.Block, Agent: "m", Stimulus: name, Arm: armDelivered,
				USD: candidate.Value, Status: statusComplete, Operating: apiCost{known: true, usd: 0.02 * float64(child+1)}, Watching: &watching}
			source[candidate.Source] = original
			potential := candidate
			potential.Missing = false
			population = append(population, potential)
			if candidate.Treated {
				candidate.Value *= 0.5
			}
			if row.Block < 2 {
				prefix = append(prefix, candidate)
				if row.Treated {
					observed := original
					observed.USD = candidate.Value
					if !candidate.Treated {
						observed.Arm, observed.Operating = armWithheld, watching
					}
					outcomes = append(outcomes, observed)
				}
			}
		}
	}
	o := testModelOptions(11)
	o.Chains, o.Warmup, o.Draws, o.Holdout, o.TargetPeriod, o.SkipAcceptance = defaultModelOptions().Chains, 600, 1000, 0.5, 2, true
	fit, err := fitModel(outcomes, o)
	if err != nil {
		t.Fatal(err)
	}
	got, err := modelReplay(o, source, func(int) float64 { return 0.5 }, "")(prefix, o.Seed)
	if err != nil {
		t.Fatal(err)
	}
	if len(fit.Draws["G/m/a"]) == 0 || len(fit.Draws["G/m/b"]) == 0 {
		t.Fatal("reference fit did not contain both rule hierarchies")
	}
	if len(fit.Draws["U/m/b"]) == 0 || len(fit.Draws["N"]) == 0 {
		t.Fatal("two historical periods did not produce predictive utility")
	}
	if decide(fit.Draws["N"], 0.9, 0.95) != callKeep {
		t.Fatal("strong saving produced no legitimate predictive keep")
	}
	if !reflect.DeepEqual(got.Contrast, fit.Draws["N/gross"]) || !reflect.DeepEqual(got.Utility, fit.Draws["N"]) {
		t.Fatal("replay differs from reporting gross or completed-spend utility draws")
	}
	cs := quickCheckSettings()
	cs.Model, cs.Fit = o, fit
	d := newCheckData(outcomes, nil, cs)
	if result := d.sensitivity(d.scopes[0]); result.Status != checkPass || result.Evidence["call"] != float64(callKeep) {
		t.Fatalf("complete source history did not support predictive sensitivity: %+v", result)
	}
	probability := map[string]float64{}
	for _, row := range population {
		probability[row.Source] = 0.5
	}
	treated := func(int) float64 { return 0.5 }
	res, err := operatingCharacteristics(population, modelReplay(o, source, treated, ""), injection{Name: "strong saving", Factor: 0.2},
		ocSettings{Replicates: 1, Seed: 11, Keep: 0.9, Retire: 0.95, MinUnits: 10, MinBlocks: 2, Interval: 0.9, Child: "",
			Treated: treated, Assign: replayAssignment(probability), Truth: replayTruth(source, treated, "")})
	if err != nil {
		t.Fatal(err)
	}
	if res.Intervals != 1 || res.Keeps != 1 || res.WrongKeeps != 0 || res.FailedFits != 0 || res.SkippedLooks == 0 {
		t.Fatalf("real predictive replay did not evaluate a valid decision after skipping thin support: %+v", res)
	}
	d.s.BalanceSplits, d.s.MinPerArm = 2, 10
	d.s.Model.Warmup, d.s.Model.Draws = 0, 8
	if result := d.balance(d.scopes[0]); result.Status != checkNotShown || !strings.Contains(result.Reason, "fit gate") {
		t.Fatalf("sampler refusal passed A/A: %+v", result)
	}
}

func TestChecksSensitivityIncludesCensoredSpendShift(t *testing.T) {
	d := balanceFixture(t, 30, nil, func(arm, cluster int, row *clusterOutcome, extra map[string]any) {
		row.Operating = apiCost{known: true}
		if arm == 1 {
			row.Status, row.Operating.usd = statusCensored, 0.2
		}
	})
	o := testModelOptions(17)
	o.Draws = 100
	n := o.Chains * o.Draws
	fit := &modelFit{Seed: o.Seed, drawSet: drawSet{Draws: map[string][]float64{"G/m/s": make([]float64, n)}},
		Unknown: map[string]string{}, completion: map[int][]float64{}}
	for j := range n {
		fit.Draws["G/m/s"][j] = 0.4
	}
	for i, row := range d.outcomes {
		if row.Status == statusCensored {
			fit.completion[i] = make([]float64, n)
			for j := range n {
				fit.completion[i][j] = 1.5 + 0.1*float64(j)/float64(n)
			}
		}
	}
	// Every delivered row costs 1 completed by the factor of its draw, so the
	// treated mean is that factor, the spend rate is 0.2 and C = 0.2·f.
	fit.treated = map[string][]float64{"m/s": make([]float64, n)}
	for j := range n {
		fit.treated["m/s"][j] = 1.5 + 0.1*float64(j)/float64(n)
	}
	design, err := newModelDesign(d.outcomes)
	if err != nil {
		t.Fatal(err)
	}
	addSpend(d.outcomes, design, o, fit)
	d.s.Model, d.s.Fit, d.s.SensitivityMargin = o, fit, 0.075
	got := d.sensitivity(d.scopes[1])
	if got.Status != checkFail || got.Evidence["call"] != float64(callKeep) {
		t.Fatalf("censored spending shift did not withdraw fragile keep: %+v", got)
	}
	// Withheld rows are complete and every delivered row is censored, so a
	// delivered shift dB moves G by −dB and C by 0.2·dB (the rate stays 0.2
	// and the treated mean grows by dB): U = 0.4 − 0.2·f − 1.2·dB. The keep
	// needs 360 of 400 draws positive, f_359 = 1.58975, so it flips at
	// dB = (0.4 − 0.2·1.58975)/1.2 = 0.068375.
	if math.Abs(got.Evidence["tipping shift"]-0.068375) > 1e-4 {
		t.Errorf("tipping point %.6f, independent paired-cost reference 0.068375", got.Evidence["tipping shift"])
	}
	if math.Abs(got.Evidence["reporting utility mean"]-stat.Mean(fit.Draws["U/m/s"], nil)) > 1e-12 {
		t.Error("sensitivity replaced reporting utility")
	}
}

func TestChecksReplayTruthUsesNextPeriodAndActualSpend(t *testing.T) {
	source := map[string]clusterOutcome{"a": {Spend: apiCost{known: true, usd: 1}}, "b": {Spend: apiCost{known: true, usd: 3}},
		"c": {Spend: apiCost{known: true, usd: 9}}}
	rows := []obsRow{{Source: "a", Unit: "a#0", Block: 0, Value: 10, Treated: true}, {Source: "b", Unit: "b#0", Block: 0, Value: 100},
		{Source: "c", Unit: "c#0", Block: 1, Value: 40, Treated: true}}
	truth := replayTruth(source, func(period int) float64 {
		if period == 1 {
			return 0.75
		}
		return 0.5
	}, "")
	gross, utility, known := truth(rows, 0, func(value float64) float64 { return value / 2 })
	if !known || gross != 15 || utility != 8.25 {
		t.Errorf("next-period truth gross %.3f utility %.3f known %v, want 15 and 8.25", gross, utility, known)
	}
	if _, _, known := truth(rows, 1, func(value float64) float64 { return value / 2 }); known {
		t.Error("invented truth beyond the known complete replay population")
	}
}

func TestCalibrationPoolPreservesCompleteClusterBundles(t *testing.T) {
	dep := newDeployment(240)
	dep.sim = fixedSim(240, 2, testRules(2, 1), 0)
	outcomes, ledger := dep.rows(t)
	d := newCheckData(outcomes, ledger, quickCheckSettings())
	pool, source, excluded := d.replayPool(d.scopes[0])
	if excluded != 0 {
		t.Fatalf("complete fixture excluded %d clusters", excluded)
	}
	bundles := map[string][]obsRow{}
	for _, row := range pool {
		bundles[row.Unit] = append(bundles[row.Unit], row)
		original := source[row.Source]
		if original.Cluster != row.Unit || original.Workspace != row.Stratum || original.Period != row.Block {
			t.Fatalf("source identity or shared grouping lost: %+v", row)
		}
		if row.Child != "" && (row.Parent != original.Agent || row.Child != original.rule()) {
			t.Fatalf("parent/child identity lost: %+v", row)
		}
	}
	for unit, rows := range bundles {
		if len(rows) != 3 {
			t.Fatalf("cluster %s has %d rows, want system and both coeligible rules", unit, len(rows))
		}
	}
	if len(bundles) == 0 {
		t.Fatal("no complete bundles")
	}
	targetPool, targetSource, _ := d.replayPool(d.scopes[1])
	sibling := false
	for _, row := range targetPool {
		if row.Child == d.scopes[1].name && targetSource[row.Source].Arm != armDelivered {
			t.Fatal("target active cost came from a withheld source")
		}
		sibling = sibling || row.Child == d.scopes[2].name
	}
	if !sibling {
		t.Fatal("target calibration discarded the sibling hierarchy")
	}
	unit := pool[0].Unit
	for _, i := range d.clusterOf[unit] {
		if !d.outcomes[i].system() {
			d.outcomes[i].Status = statusCensored
			break
		}
	}
	pool, _, excluded = d.replayPool(d.scopes[0])
	if excluded != 1 {
		t.Fatalf("incomplete bundle count %d, want 1", excluded)
	}
	for _, row := range pool {
		if row.Unit == unit {
			t.Fatal("retained part of an incomplete cluster bundle")
		}
	}
}

func TestCalibrationAssignmentsKeepRulesInsideNonHoldoutClusters(t *testing.T) {
	var rows []obsRow
	probability := map[string]float64{}
	for period := range 2 {
		for cluster := range 100 {
			unit := fmt.Sprintf("%d/%d", period, cluster)
			for _, child := range []string{"", "m/a", "m/b"} {
				rows = append(rows, obsRow{Source: unit + child, Unit: unit, Block: period, Child: child})
				probability[unit+child] = 0.5
				if child == "" {
					probability[unit] = float64(1 - period)
				}
			}
		}
	}
	assign := replayAssignment(probability)
	assign(rows, rand.New(rand.NewPCG(4, 4)))
	patterns := map[[2]bool]bool{}
	for i := 0; i < len(rows); i += 3 {
		system, first, second := rows[i], rows[i+1], rows[i+2]
		if system.Block == 0 {
			if system.Treated || !first.Missing || !second.Missing || first.Treated || second.Treated {
				t.Fatal("rule outcome survived a synthetic system holdout")
			}
		} else {
			if !system.Treated || first.Missing || second.Missing {
				t.Fatal("eligible bundle disappeared in a nonholdout cluster")
			}
			patterns[[2]bool{first.Treated, second.Treated}] = true
		}
	}
	if len(patterns) != 4 {
		t.Fatalf("coeligible rules shared a single arm draw: %v", patterns)
	}
}

func TestCalibrationRuleTruthUsesDeliveredActiveCost(t *testing.T) {
	watching := apiCost{known: true, usd: 1}
	source := map[string]clusterOutcome{"a": {Operating: apiCost{known: true, usd: 500}, Watching: &watching},
		"b": {Operating: apiCost{known: true, usd: 900}, Watching: &watching}, "next": {Operating: apiCost{known: true, usd: 5}, Watching: &watching}, "next2": {Operating: apiCost{known: true, usd: 9}, Watching: &watching}}
	rows := []obsRow{{Source: "a", Unit: "a#bootstrap", Child: "m/a", Block: 0, Value: 10, Treated: true},
		{Source: "b", Unit: "b#bootstrap", Child: "m/a", Block: 0, Value: 30},
		{Source: "next", Unit: "next#bootstrap", Child: "m/a", Block: 1, Value: 40, Treated: true},
		{Source: "next2", Unit: "next2#bootstrap", Child: "m/a", Block: 1, Value: 20}}
	truth := replayTruth(source, func(int) float64 { return 0.1 }, "m/a")
	gross, utility, known := truth(rows, 0, func(value float64) float64 { return value / 2 })
	if !known || gross != 15 || utility != 8 {
		t.Fatalf("rule truth gross %.3f utility %.3f known %v, want 15 and 8", gross, utility, known)
	}
}

func TestCalibrationUsesSourceEligibilityProbabilityAcrossRollover(t *testing.T) {
	dep := newDeployment(120)
	dep.sim = fixedSim(120, 1, testRules(2, 1), 0)
	outcomes, ledger := dep.rows(t)
	var cluster, child string
	for i, row := range ledger {
		if row.Event == "rule_eligible" {
			var raw map[string]any
			if err := json.Unmarshal(row.raw, &raw); err != nil {
				t.Fatal(err)
			}
			raw["period"], raw["withhold_p"] = 1, 0.8
			data, _ := json.Marshal(raw)
			ledger[i], _ = parseSettleRow(row.line, data)
			cluster, child = row.Cluster, row.Agent+"/"+row.Stimulus
			break
		}
	}
	d := newCheckData(outcomes, ledger, quickCheckSettings())
	pool, source, _ := d.replayPool(d.scopes[0])
	probability, _, known := d.replayProbabilities(pool, source)
	if !known {
		t.Fatal("complete source assignment records were rejected")
	}
	found := false
	for _, row := range pool {
		if row.Unit == cluster && row.Child == child {
			found = true
			if row.Block != 0 || probability[row.Source] != 0.8 {
				t.Fatalf("source probability replaced by outcome-period probability: %+v, p %.2f", row, probability[row.Source])
			}
		}
	}
	if !found {
		t.Fatal("rollover fixture was not replayed")
	}
	for i, row := range d.eligible {
		if row.cluster == cluster && row.child == child {
			d.eligible[i].p = nil
		}
	}
	if _, _, known := d.replayProbabilities(pool, source); known {
		t.Fatal("another cluster's probability filled a missing source assignment")
	}
}

func TestCalibrationReportsEveryScopeBeforeCertification(t *testing.T) {
	dep := newDeployment(120)
	dep.sim = fixedSim(120, 2, testRules(2, 1), 0)
	outcomes, ledger := dep.rows(t)
	results := runChecks(outcomes, ledger, quickCheckSettings())
	for _, name := range []string{"balance", "calibration"} {
		scopes := map[string]bool{}
		for _, result := range results {
			if result.Name == name {
				scopes[result.Scope] = true
				// The system scope holds every decision; a rule's scope holds
				// that rule's quantities and leaves the others to their own.
				want := []string{allDecisions}
				if result.Scope != "system" {
					want = []string{"G/" + result.Scope, "U/" + result.Scope}
				}
				if !slices.Equal(result.Blocks, want) || result.Status != checkNotShown {
					t.Fatalf("unvalidated scope certified decisions: %+v", result)
				}
			}
		}
		if len(scopes) != 3 || !scopes["system"] || !scopes["ma/saa"] || !scopes["ma/sba"] {
			t.Fatalf("%s omitted a hierarchy: %v", name, scopes)
		}
	}
}

type assignmentAuditGroup struct {
	child                   string
	period, total, withheld int
	recorded                bool
}

func assignmentAuditFixture(t *testing.T, groups []assignmentAuditGroup) *checkData {
	t.Helper()
	var rows []settleRow
	for _, group := range groups {
		for i := range group.total {
			raw := map[string]any{"event": "rule_eligible", "cluster": fmt.Sprintf("%s/%d/%d", group.child, group.period, i),
				"agent": "m", "stimulus": group.child, "period": group.period, "arm": i < group.withheld}
			if group.recorded {
				raw["withhold_p"] = 0.3
			}
			data, _ := json.Marshal(raw)
			row, ok := parseSettleRow(len(rows), data)
			if !ok {
				t.Fatal("assignment fixture did not parse")
			}
			rows = append(rows, row)
		}
	}
	return newCheckData(nil, rows, quickCheckSettings())
}

func TestAssignmentAuditDoesNotPoolOppositeRuleFailures(t *testing.T) {
	d := assignmentAuditFixture(t, []assignmentAuditGroup{
		{"a", 0, 900, 90, true}, {"b", 0, 900, 450, true},
	})
	got := d.assignmentAudit()
	if got.Status != checkFail || !strings.Contains(got.Reason, "m/a") || !strings.Contains(got.Reason, "m/b") {
		t.Fatalf("opposite rule assignment errors cancelled: %+v", got)
	}
	for _, child := range []string{"m/a", "m/b"} {
		if got.Evidence["period 0 withheld "+child+" p"] >= d.s.AuditAlpha {
			t.Errorf("%s failure was pooled away", child)
		}
	}
}

func TestAssignmentAuditRetainsThinMissingAndLaterGroups(t *testing.T) {
	d := assignmentAuditFixture(t, []assignmentAuditGroup{
		{"missing", 0, 20, 6, false}, {"missing", 1, 900, 90, true}, {"thin", 0, 4, 1, true}, {"ordinary", 0, 100, 30, true},
	})
	got := d.assignmentAudit()
	if got.Status != checkFail || !strings.Contains(got.Reason, "period 1 withheld m/missing") {
		t.Fatalf("missing probability hid a later-period failure: %+v", got)
	}
	d = assignmentAuditFixture(t, []assignmentAuditGroup{
		{"missing", 0, 20, 6, false}, {"thin", 0, 4, 1, true}, {"ordinary", 0, 100, 30, true},
	})
	got = d.assignmentAudit()
	if got.Status != checkNotShown || !strings.Contains(got.Reason, "m/missing") {
		t.Fatalf("unvalidated sibling groups passed: %+v", got)
	}
}

// A rule that rarely becomes eligible has too few draws to test alone. Its
// draws are audited with every other rule's, so it blocks nothing by itself.
func TestAssignmentAuditPoolsThinRules(t *testing.T) {
	d := assignmentAuditFixture(t, []assignmentAuditGroup{
		{"thin", 0, 4, 1, true}, {"rare", 0, 2, 0, true}, {"ordinary", 0, 100, 30, true},
	})
	got := d.assignmentAudit()
	if got.Status != checkPass || got.Evidence["period 0 withheld, all rules p"] < d.s.AuditAlpha {
		t.Fatalf("thin rules blocked a sound audit: %+v", got)
	}
	if _, tested := got.Evidence["period 0 withheld m/thin p"]; tested {
		t.Errorf("a rule with 4 draws was tested alone: %+v", got.Evidence)
	}
	d = assignmentAuditFixture(t, []assignmentAuditGroup{{"thin", 0, 8, 2, true}, {"thin", 1, 12, 4, true}})
	if got = d.assignmentAudit(); got.Status != checkPass || got.Evidence["all periods withheld, all rules p"] < d.s.AuditAlpha {
		t.Fatalf("thin periods were not pooled: %+v", got)
	}
	// Too few draws overall is not shown, never passed.
	d = assignmentAuditFixture(t, []assignmentAuditGroup{{"thin", 0, 6, 2, true}})
	if got = d.assignmentAudit(); got.Status != checkNotShown {
		t.Fatalf("six draws passed the audit: %+v", got)
	}
	// A pooled imbalance still fails.
	d = assignmentAuditFixture(t, []assignmentAuditGroup{{"a", 0, 4, 4, true}, {"b", 0, 4, 4, true}, {"c", 0, 40, 30, true}})
	if got = d.assignmentAudit(); got.Status != checkFail {
		t.Fatalf("pooled imbalance passed: %+v", got)
	}
}

func TestAssignmentAuditPoolsThinRequiredPeriods(t *testing.T) {
	for _, holdout := range []bool{false, true} {
		t.Run(fmt.Sprintf("holdout=%t", holdout), func(t *testing.T) {
			d := assignmentAuditFixture(t, []assignmentAuditGroup{
				{"ordinary", 1, 1000, 300, true}, {"ordinary", 2, 10, 10, true},
			})
			label := "withheld, all rules"
			if holdout {
				d.clusters, d.eligible = d.eligible, nil
				label = "holdout"
			}
			got := d.assignmentAudit()
			if got.Status != checkPass {
				t.Fatalf("thin current period blocked the pooled audit: %+v", got)
			}
			if p, pooled := got.Evidence["all periods "+label+" p"]; !pooled || p < d.s.AuditAlpha {
				t.Fatalf("required audit did not test all periods: %+v", got.Evidence)
			}
		})
	}
}

func TestZeroCostChecksStayUnknownAndSerialize(t *testing.T) {
	dep := newDeployment(120)
	outcomes, ledger := dep.rows(t)
	for i := range outcomes {
		outcomes[i].USD = 0
	}
	results := runChecks(outcomes, ledger, quickCheckSettings())
	for _, result := range results {
		switch result.Name {
		case "balance", "calibration", "placebo", "cohort agreement", "sensitivity", "power", "cluster size":
			if result.Status != checkNotShown {
				t.Errorf("unsupported cost check: %+v", result)
			}
		}
	}
	if _, err := json.Marshal(newCheckReport(outcomes, results, quickCheckSettings())); err != nil {
		t.Fatalf("zero-cost report does not serialize: %v", err)
	}
}

func TestClusterCostConcentrationSerializes(t *testing.T) {
	const clusters = 32
	s := quickCheckSettings()
	for _, tc := range []struct {
		name     string
		positive int
		status   checkStatus
		share    float64
	}{
		{"all censored at zero", 0, checkNotShown, 0},
		{"even costs with one censored zero", clusters - 1, checkPass, 1.0 / (clusters - 1)},
		{"one positive cost", 1, checkFail, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outcomes := make([]clusterOutcome, clusters)
			for i := range outcomes {
				outcomes[i] = clusterOutcome{Cluster: fmt.Sprint(i), Period: 1, Status: statusCensored}
				if i < tc.positive {
					outcomes[i].Status, outcomes[i].USD = statusComplete, 1
				}
			}
			report := newCheckReport(outcomes, runChecks(outcomes, nil, s), s)
			if _, err := json.Marshal(report); err != nil {
				t.Errorf("check report does not serialize: %v", err)
			}
			for _, result := range report.Checks {
				if result.Name != "cluster size" {
					continue
				}
				share, shown := result.Evidence["top cluster share"]
				if result.Status != tc.status || shown != (tc.positive > 0) || share != tc.share ||
					result.Evidence["clusters"] != clusters || result.Evidence["effective clusters"] != clusters {
					t.Fatalf("cluster size = %+v, want %s and share %v across %d clusters", result, tc.status, tc.share, clusters)
				}
				return
			}
			t.Fatal("cluster size check missing")
		})
	}
}

func TestAcceptanceGuardUsesSelectedPeriodCohortsAndMissingTasks(t *testing.T) {
	d := balanceFixture(t, 31, nil, func(arm, cluster int, row *clusterOutcome, extra map[string]any) {
		row.Period = 1
		if cluster == 30 {
			row.Period = 2
		}
	})
	for i, row := range d.outcomes {
		if row.Period == 1 {
			d.extra[i].MissingTasks = 100
		}
		if row.Period == 2 && row.treated() {
			d.extra[i].MissingTasks = 9
		}
	}
	d.s.Model.TargetPeriod = 2
	d.s.Fit = &modelFit{drawSet: drawSet{Draws: map[string][]float64{"A/m/s/neutral": {0.1, 0.1}, "A/m/s/sceptical": {0.1, 0.1}}}}
	got := d.acceptance(d.scopes[1])
	if got.Status != checkNotShown || got.Evidence["withheld cohorts"] != 1 || got.Evidence["delivered cohorts"] != 1 {
		t.Fatalf("historical cohorts satisfied a current guard: %+v", got)
	}
	if share := d.missingTaskShare(d.scopes[1]); share != [2]float64{0, 0.9} {
		t.Fatalf("current missing share %v, want [0 0.9]", share)
	}
	d.s.Model.TargetPeriod = 1
	if got := d.acceptance(d.scopes[1]); got.Status != checkPass || got.Evidence["withheld cohorts"] != 30 {
		t.Fatalf("explicit earlier-period guard used another period: %+v", got)
	}
}

func TestSensitivityUsesExplicitEarlierPeriodWithoutCensoring(t *testing.T) {
	d := balanceFixture(t, 31, nil, func(arm, cluster int, row *clusterOutcome, extra map[string]any) {
		row.Period, row.Operating = 1, apiCost{known: true}
		if arm == 1 {
			row.Operating.usd = 1
		}
		if cluster == 30 {
			row.Period = 2
			if arm == 1 {
				row.Operating.usd = 100
			}
		}
	})
	o := defaultModelOptions()
	o.TargetPeriod, o.Chains, o.Draws, o.Seed = 1, 1, 400, 23
	fit := &modelFit{Seed: o.Seed, drawSet: drawSet{Draws: map[string][]float64{"G/m/s": make([]float64, o.Draws)}}, Unknown: map[string]string{}}
	for j := range o.Draws {
		fit.Draws["G/m/s"][j] = 1.1
	}
	design, err := newModelDesign(d.outcomes)
	if err != nil {
		t.Fatal(err)
	}
	design.predict(1)
	setTreated(fit, o.Draws, map[string]float64{"m/s": 1})
	addSpend(d.outcomes, design, o, fit)
	d.s.Model, d.s.Fit = o, fit
	got := d.sensitivity(d.scopes[1])
	if got.Status != checkPass || got.Evidence["call"] != float64(callKeep) || math.Abs(got.Evidence["reporting utility mean"]-0.1) > 1e-10 {
		t.Fatalf("later spend invented a tipping point with no incomplete outcomes: %+v", got)
	}
}

func TestPredictiveSensitivityHandlesSparseCompleteSourceArms(t *testing.T) {
	var rows []clusterOutcome
	for period := range 3 {
		n := 60
		if period == 0 {
			n = 1
		}
		for i := range n {
			row := clusterOutcome{Cluster: fmt.Sprintf("%d/%d", period, i), Period: period, Agent: "m", Stimulus: "s", Arm: armDelivered, Status: statusComplete, USD: 1, Operating: apiCost{known: true}}
			if i%2 == 1 {
				row.Arm = armWithheld
			}
			rows = append(rows, row)
		}
	}
	o := defaultModelOptions()
	o.TargetPeriod, o.Chains, o.Draws = 3, 1, 400
	design, err := newModelDesign(rows)
	if err != nil {
		t.Fatal(err)
	}
	design.predict(3)
	fit := &modelFit{Seed: o.Seed, drawSet: drawSet{Draws: map[string][]float64{"G/m/s": make([]float64, o.Draws)}}, Unknown: map[string]string{}}
	for j := range o.Draws {
		fit.Draws["G/m/s"][j] = 0.1
	}
	setTreated(fit, o.Draws, map[string]float64{"m/s": 1})
	addSpend(rows, design, o, fit)
	s := quickCheckSettings()
	s.Model, s.Fit = o, fit
	d := newCheckData(rows, nil, s)
	if got := d.sensitivity(d.scopes[1]); got.Status != checkPass {
		t.Fatalf("an absent source arm invented incomplete outcomes: %+v", got)
	}
}

func TestPredictiveSensitivityPreservesPerPeriodMissingness(t *testing.T) {
	var rows []clusterOutcome
	for period := 1; period <= 2; period++ {
		n := 400
		if period == 2 {
			n = 60
		}
		for i := range n {
			row := clusterOutcome{Cluster: fmt.Sprintf("%d/%d", period, i), Period: period, Agent: "m", Stimulus: "s", Arm: armDelivered, Status: statusComplete, USD: 1, Operating: apiCost{known: true}}
			if i%2 == 1 {
				row.Arm = armWithheld
			} else if period == 2 {
				// Every current delivered outcome is incomplete. Truncated
				// rather than missing: a period whose delivered costs are all
				// unobserved has no spend rate.
				row.Status = statusCensored
			}
			rows = append(rows, row)
		}
	}
	o := defaultModelOptions()
	o.TargetPeriod, o.Chains, o.Draws = 3, 1, 400
	design, err := newModelDesign(rows)
	if err != nil {
		t.Fatal(err)
	}
	design.predict(3)
	fit := &modelFit{Seed: o.Seed, drawSet: drawSet{Draws: map[string][]float64{"G/m/s": make([]float64, o.Draws)}}, Unknown: map[string]string{},
		completion: map[int][]float64{}}
	for j := range o.Draws {
		fit.Draws["G/m/s"][j] = 0.05
	}
	for i, row := range rows {
		if row.Status == statusCensored {
			fit.completion[i] = make([]float64, o.Draws)
			for j := range o.Draws {
				fit.completion[i][j] = 2
			}
		}
	}
	setTreated(fit, o.Draws, map[string]float64{"m/s": 1})
	addSpend(rows, design, o, fit)
	s := quickCheckSettings()
	s.Model, s.Fit = o, fit
	d := newCheckData(rows, nil, s)
	got := d.sensitivity(d.scopes[1])
	if got.Status != checkFail || math.Abs(got.Evidence["tipping shift"]-0.05) > 1e-6 {
		t.Fatalf("large older period hid current missingness: %+v", got)
	}
}

func TestAcceptanceForecastGuardRequiresRecentEvidence(t *testing.T) {
	d := balanceFixture(t, 102, nil, func(arm, cluster int, row *clusterOutcome, extra map[string]any) {
		row.Period = 1
		if cluster == 100 {
			row.Period = 2
		}
		if cluster == 101 {
			row.Period = 3
		}
	})
	for i, row := range d.outcomes {
		if row.Period == 1 {
			d.extra[i].MissingTasks = 100
		}
		if row.Period == 3 && row.treated() {
			d.extra[i].MissingTasks = 9
		}
	}
	d.s.Model.TargetPeriod = 4
	d.s.Fit = &modelFit{drawSet: drawSet{Draws: map[string][]float64{"A/m/s/neutral": {0.1}, "A/m/s/sceptical": {0.1}}}}
	got := d.acceptance(d.scopes[1])
	if got.Status != checkNotShown || got.Evidence["withheld cohorts"] != 2 || got.Evidence["delivered cohorts"] != 2 {
		t.Fatalf("stale cohorts supported a forecast guard: %+v", got)
	}
	if missing := d.missingTaskShare(d.scopes[1]); missing != [2]float64{0, 9.0 / 11} {
		t.Fatalf("missing sensitivity used another evidence window: %v", missing)
	}
}

// TestSpendSupportNeedsEnoughRatedOutcomes: C, U, S and N are shown only when
// every source period has minSpendRows treated outcomes with an observed cost;
// with fewer the check is not shown and blocks U.
func TestSpendSupportNeedsEnoughRatedOutcomes(t *testing.T) {
	for _, observed := range []int{minSpendRows - 1, minSpendRows} {
		d := balanceFixture(t, 40, nil, func(arm, cluster int, row *clusterOutcome, extra map[string]any) {
			if arm == 1 && cluster >= observed {
				row.Status, row.USD = statusMissing, 0
			}
		})
		got := d.spendSupport(d.scopes[1])
		want := checkPass
		if observed < minSpendRows {
			want = checkNotShown
		}
		if got.Status != want || got.Evidence["treated outcomes with an observed cost"] != float64(observed) ||
			got.Evidence["minimum"] != minSpendRows || !slices.Contains(got.Blocks, "U/m/s") {
			t.Errorf("%d rated outcomes: %+v, want %s", observed, got, want)
		}
	}
}

// A deployment with one workspace is not a fault. Assignment is randomised
// inside the workspace, so the effect there is identified; the check passes
// with a note that the estimate is scoped to this deployment. A workspace term
// that persists across periods still fails where it can be measured
// (TestChecksResidualCorrelationFromFit).
func TestChecksOneWorkspaceIsScopedNotFailed(t *testing.T) {
	t.Parallel()
	dep := newDeployment(240)
	dep.oneWorkspace = true
	outs, rows := dep.rows(t)
	find := func(s checkSettings) checkResult {
		for _, r := range runChecks(outs, rows, s) {
			if r.Name == "workspace dependence" {
				return r
			}
		}
		t.Fatal("no workspace dependence result")
		return checkResult{}
	}
	// Without a fit the residual part is not shown, and nothing has failed.
	if r := find(quickCheckSettings()); r.Status != checkNotShown || r.Evidence["scoped to this deployment"] != 1 {
		t.Fatalf("no fit: %s (%s) %v", r.Status, r.Reason, r.Evidence)
	}
	o := testModelOptions(9)
	o.SkipAcceptance = true
	fit, err := fitModel(outs, o)
	if err != nil {
		t.Fatal(err)
	}
	s := quickCheckSettings()
	s.Fit = fit
	r := find(s)
	if r.Status != checkPass || !strings.Contains(r.Reason, "scoped to this deployment: 1 workspace") {
		t.Fatalf("one workspace: %s (%s) %v", r.Status, r.Reason, r.Evidence)
	}
	// Many balanced workspaces carry no scope note.
	many := newDeployment(240)
	many.sim.Workspaces = 8
	mo, mr := many.rows(t)
	for _, r := range runChecks(mo, mr, quickCheckSettings()) {
		if r.Name == "workspace dependence" && r.Evidence["scoped to this deployment"] != 0 {
			t.Errorf("eight workspaces scoped: %v", r.Evidence)
		}
	}
}

func TestChecksTwoWorkspacesWithSparsePeriodsAreScoped(t *testing.T) {
	t.Parallel()
	outs := []clusterOutcome{
		{Cluster: "a1", Workspace: "a", Period: 1, Status: statusComplete, USD: 1},
		{Cluster: "a2", Workspace: "a", Period: 2, Status: statusComplete, USD: 1},
		{Cluster: "b2", Workspace: "b", Period: 2, Status: statusComplete, USD: 1},
	}
	fit := &modelFit{
		drawSet: drawSet{Draws: map[string][]float64{"N/gross": {1}}},
		Variance: varianceTerms{Draws: 1, SigmaOverall: .1, CellSD: 1,
			Cells: []string{"a\x001", "a\x002", "b\x002"}, Cell: []float64{-10, -10.01, 10}},
	}
	for _, tc := range []struct {
		name   string
		fit    *modelFit
		status checkStatus
		reason string
	}{
		{"no fit", nil, checkNotShown, "needs the model fit"},
		{"unsupported system fit", &modelFit{Variance: fit.Variance}, checkNotShown, "needs a supported system cost fit"},
		{"one workspace spans two periods", fit, checkPass, "scoped to this deployment: 2 workspace(s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := quickCheckSettings()
			s.Fit = tc.fit
			r := newCheckData(outs, nil, s).workspaceDependence()
			if r.Status != tc.status || !strings.Contains(r.Reason, tc.reason) || r.Evidence["workspaces"] != 2 || r.Evidence["scoped to this deployment"] != 1 {
				t.Fatalf("sparse workspace periods: %+v, want %s with %q", r, tc.status, tc.reason)
			}
		})
	}
	outs = append(outs, clusterOutcome{Cluster: "b1", Workspace: "b", Period: 1, Status: statusComplete, USD: 1})
	fit.Variance.Cells = append(fit.Variance.Cells, "b\x001")
	fit.Variance.Cell = append(fit.Variance.Cell, 10.01)
	s := quickCheckSettings()
	s.Fit = fit
	r := newCheckData(outs, nil, s).workspaceDependence()
	if r.Status != checkFail || !strings.Contains(r.Reason, "residual correlation") || r.Evidence["scoped to this deployment"] != 1 {
		t.Fatalf("measurable dependence passed in a scoped deployment: %+v", r)
	}
}

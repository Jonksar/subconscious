package subconscious

import (
	"bytes"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func knownCost(usd float64) trialParts { return trialParts{main: usd, priced: true, billed: true} }

// typicalPath simulates clusters with the live costs' spread (sd 1.9 in logs)
// and the given relative change in the enabled arm, reading the interval as it goes.
func typicalPath(rng *rand.Rand, n int, change float64, look func(i int, r *typicalResult)) {
	var e typicalEvidence
	for i := 1; i <= n; i++ {
		usd := math.Exp(0.5 + 1.9*rng.NormFloat64())
		off := rng.Float64() < 0.5
		if !off {
			usd *= 1 + change
		}
		e.add(off, 0.5, knownCost(usd))
		if i%50 == 0 {
			look(i, e.result())
		}
	}
}

// TestTypicalIntervalHoldsAtEveryLook: the share of paths on which the interval
// ever misses the true change stays under 5%.
func TestTypicalIntervalHoldsAtEveryLook(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 11))
	const paths = 200
	for _, change := range []float64{0, -0.5, 1} {
		missed := 0
		for range paths {
			miss := false
			typicalPath(rng, 1500, change, func(_ int, r *typicalResult) {
				// The limits clip almost nothing at this spread; allow 1 point for it.
				miss = miss || r.Change.Low > change+0.01 || r.Change.High < change-0.01
			})
			if miss {
				missed++
			}
		}
		t.Logf("change %+.0f%%: %d of %d paths ever missed", 100*change, missed, paths)
		if missed > paths/20 {
			t.Errorf("change %+.0f%%: %d of %d paths ever missed the truth", 100*change, missed, paths)
		}
	}
}

func TestTypicalReadsALargeChange(t *testing.T) {
	for change, want := range map[float64]string{-0.6: "cheaper", 1.5: "dearer", 0: "not shown"} {
		var last *typicalResult
		typicalPath(rand.New(rand.NewPCG(3, 5)), 3000, change, func(_ int, r *typicalResult) { last = r })
		if last.Reading != want {
			t.Errorf("change %+.0f%% read as %q: %+v", 100*change, last.Reading, last)
		}
	}
}

// TestTypicalMissingCostsCanOnlyWiden: replacing known costs by their lower
// bounds must keep every value the full data allowed.
func TestTypicalMissingCostsCanOnlyWiden(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 9))
	var full, partial, unbilled typicalEvidence
	for i := range 400 {
		usd, off := math.Exp(1.9*rng.NormFloat64()), rng.Float64() < 0.5
		full.add(off, 0.5, knownCost(usd))
		if i >= 380 {
			partial.add(off, 0.5, trialParts{main: usd / 2})
			unbilled.add(off, 0.5, trialParts{main: usd, priced: true})
		} else {
			partial.add(off, 0.5, knownCost(usd))
			unbilled.add(off, 0.5, knownCost(usd))
		}
	}
	a, b := full.result(), partial.result()
	if b.Gaps != 20 || !(b.Change.Low < a.Change.Low && b.Change.High > a.Change.High) {
		t.Fatalf("full %+v, partial %+v", a, b)
	}
	// Unknown spend beside a known main cost is a much smaller gap.
	c := unbilled.result()
	if c.Gaps != 20 || !(c.Change.Low < a.Change.Low && c.Change.High > a.Change.High) || !(c.Change.High < b.Change.High && c.Change.Low > b.Change.Low) {
		t.Fatalf("full %+v, unbilled %+v, partial %+v", a, c, b)
	}
	if !(b.Complete.High-b.Complete.Low < b.Change.High-b.Change.Low) {
		t.Fatalf("complete-only interval is not the narrower one: %+v", b)
	}
}

// TestTypicalLimitsAreThePreStatedOnes takes its limits from docs/design/goal.md:
// costs count between $0.01 and $10,000, and unpriced spend adds at most $10.
func TestTypicalLimitsAreThePreStatedOnes(t *testing.T) {
	change := func(v trialParts) scoreRange {
		rng := rand.New(rand.NewPCG(1, 2))
		var e typicalEvidence
		for i := range 400 {
			e.add(i%2 == 0, 0.5, knownCost(math.Exp(0.5+1.9*rng.NormFloat64())))
		}
		e.add(false, 0.5, v)
		return e.result().Change
	}
	known := func(usd float64) scoreRange { return change(knownCost(usd)) }
	for _, c := range []struct{ beyond, limit, inside float64 }{{0.001, 0.01, 0.02}, {20_000, 10_000, 9_000}} {
		if known(c.beyond) != known(c.limit) {
			t.Errorf("$%g does not count as $%g", c.beyond, c.limit)
		}
		if known(c.inside) == known(c.limit) {
			t.Errorf("$%g counts as $%g", c.inside, c.limit)
		}
	}
	for _, c := range []struct {
		name string
		v    trialParts
		most float64
	}{
		{"unknown spend", trialParts{main: 3, priced: true}, 13},
		{"unknown main cost", trialParts{main: 3}, 10_000},
	} {
		want := scoreRange{Low: known(3).Low, High: known(c.most).High}
		if got := change(c.v); got != want {
			t.Errorf("%s: %+v, want %+v", c.name, got, want)
		}
	}
}

// TestTypicalLateSettlementOnlyNarrows: a look taken while early costs are
// unknown must contain every later look at the same clusters, whatever they
// turn out to be. That keeps the error rate over all looks at one sequence's.
func TestTypicalLateSettlementOnlyNarrows(t *testing.T) {
	rng := rand.New(rand.NewPCG(4, 2))
	for path := range 300 {
		h := []float64{0.5, 0.6, 0.9}[path%3]
		type cluster struct {
			off    bool
			before trialParts
			after  trialParts
		}
		clusters := make([]cluster, 120)
		for i := range clusters {
			c := cluster{off: rng.Float64() < h, after: knownCost(math.Exp(0.5 + 1.9*rng.NormFloat64()))}
			if rng.Float64() < 0.2 {
				c.after.main = 0
			}
			if !c.off {
				c.after.spend = 0.3 * rng.Float64()
			}
			c.before = c.after
			if i < 10 {
				switch rng.IntN(3) {
				case 0:
					c.before = trialParts{}
				case 1:
					c.before = trialParts{main: c.after.main / 2, spend: c.after.spend}
				case 2:
					c.before.spend, c.before.billed = 0, false
				}
			}
			clusters[i] = c
		}
		var before, after typicalEvidence
		for _, c := range clusters {
			before.add(c.off, h, c.before)
			after.add(c.off, h, c.after)
		}
		a, b := before.result(), after.result()
		if a == nil || b == nil || b.Change.EmptyIntersection {
			continue
		}
		if a.Change.Low > b.Change.Low+1e-9 || a.Change.High < b.Change.High-1e-9 {
			t.Fatalf("path %d: early look %+v does not contain the later one %+v", path, a.Change, b.Change)
		}
	}
}

func TestTypicalIgnoresTheOldHoldoutAndNeedsBothArms(t *testing.T) {
	var e typicalEvidence
	for range 50 {
		e.add(true, 0.1, knownCost(5))
		e.add(false, 0.1, knownCost(1))
		e.add(true, 0.49, knownCost(5))
		e.add(false, 0.49, knownCost(1))
		e.add(false, 0.5, knownCost(1))
	}
	if r := e.result(); r != nil {
		t.Fatalf("clusters assigned below 0.5 or one arm gave a comparison: %+v", r)
	}
	e.add(true, 0.5, knownCost(2))
	if r := e.result(); r == nil || r.Off != 1 || r.On != 50 {
		t.Fatalf("clusters at 0.5: %+v", r)
	}
	var gaps typicalEvidence
	gaps.add(true, 0.5, trialParts{})
	gaps.add(false, 0.5, trialParts{})
	if r := gaps.result(); r.Reading != "not shown" || r.Complete.Low > -0.99 || r.Complete.High < 1 {
		t.Fatalf("no complete cost at all: %+v", r)
	}
}

// TestTypicalCountsFreeClustersAtTheReference runs the ledger path: the enabled
// bill counts sub-mind spend, and a cluster without main cost is no saving,
// whether or not a proof that no model answered arrives later.
func TestTypicalCountsFreeClustersAtTheReference(t *testing.T) {
	var rows []settleRow
	add := func(line string) {
		r, ok := parseSettleRow(len(rows), []byte(line))
		if !ok {
			t.Fatal(line)
		}
		rows = append(rows, r)
	}
	for i, c := range []struct {
		off  bool
		bill string
	}{{true, `"usd":4`}, {false, `"usd":1,"spend_usd":1`}, {true, `"usd":0`}, {false, `"usd":0,"spend_usd":1`}} {
		draw := map[bool]float64{true: 0.1, false: 0.9}[c.off]
		add(fmt.Sprintf(`{"event":"cluster_started","cluster":"c%d","holdout":%v,"draw":%v,"holdout_p":0.5,"at":10}`, i, c.off, draw))
		add(fmt.Sprintf(`{"event":"outcome_settled","cluster":"c%d","kind":"system_cost","holdout":%v,"window":[10,20],"status":"complete",%s}`, i, c.off, c.bill))
	}
	estimate := func() *typicalResult {
		return continuousEstimate(rows, &settleIndex{in: settleInput{now: 30, set: clusterSettings{Horizon: 10}}}, 0, nil).Typical
	}
	first := estimate()
	add(`{"event":"outcome_unanswered","kind":"system_cost","cluster":"c2","window":[10,20],"at":25}`)
	add(`{"event":"outcome_unanswered","kind":"system_cost","cluster":"c3","window":[10,20],"at":25}`)
	r := estimate()
	if !reflect.DeepEqual(r, first) {
		t.Fatalf("a late proof changed the comparison from %+v to %+v", first, r)
	}
	var paid typicalEvidence
	for _, c := range []struct {
		off bool
		usd float64
	}{{true, 4}, {false, 2}, {true, 2}, {false, 3}} {
		paid.add(c.off, 0.5, knownCost(c.usd))
	}
	want := paid.result()
	want.OffFree, want.OnFree = 1, 1
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("got %+v, want %+v", r, want)
	}
}

func TestPrintEstimateTypicalSession(t *testing.T) {
	rep := estimateReport{Continuous: continuousReport{Typical: &typicalResult{Off: 12, On: 14, Gaps: 1, OffFree: 2, OnFree: 3, Reading: "cheaper",
		Change: scoreRange{Low: -0.42, High: -0.05}}}}
	var out bytes.Buffer
	if err := printEstimate(&out, rep); err != nil {
		t.Fatal(err)
	}
	const want = "Typical session cost, enabled against off: -42% to -5%, cheaper (95% repeated-look interval; 12 off, 14 enabled, 1 incomplete; no main-agent cost: 2 off, 3 enabled). Distrust it if those shares differ much. Not a dollar saving.\n"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("missing %q in:\n%s", want, out.String())
	}
}

func TestExperimentHoldoutStartsAPeriod(t *testing.T) {
	h, clock, cwd := assignmentHarness(t, assignSettings(0.1, 0.3))
	var before experiment
	path := filepath.Join(h.a.state, experimentFile)
	if err := readJSON(path, &before); err != nil {
		t.Fatal(err)
	}
	before.Watch = map[string]float64{"m/prompt": 0.5}
	if err := writeJSON(path, before); err != nil {
		t.Fatal(err)
	}
	clock.at += 60
	run := func(args ...string) (int, string) {
		var out, errOut bytes.Buffer
		code := h.a.run(append([]string{"experiment"}, args...), nil, &out, &errOut)
		return code, out.String() + errOut.String()
	}
	for _, bad := range []string{"0", "0.6", "1", "-0.1", "NaN", "half", "0.1"} {
		if code, text := run("holdout", bad); code == 0 {
			t.Errorf("holdout %s accepted: %s", bad, text)
		}
	}
	var same experiment
	if err := readJSON(path, &same); err != nil || !reflect.DeepEqual(same, before) {
		t.Fatalf("a refused change altered the experiment: %+v, %v", same, err)
	}
	override := filepath.Join(h.a.state, experimentOverride)
	if err := writeJSON(override, map[string]any{"settings": map[string]float64{"withhold_p": 0.2}}); err != nil {
		t.Fatal(err)
	}
	if code, text := run("holdout", "0.5"); code == 0 || !strings.Contains(text, experimentOverride) {
		t.Fatalf("changed the holdout under an override: %s", text)
	}
	if err := os.Remove(override); err != nil {
		t.Fatal(err)
	}
	if code, text := run("holdout", "0.5"); code != 0 || !strings.Contains(text, "period 2 started with holdout probability 0.5") {
		t.Fatalf("exit %d: %s", code, text)
	}
	var after experiment
	if err := readJSON(path, &after); err != nil {
		t.Fatal(err)
	}
	want := before
	want.Period, want.Started, want.Seed, want.Settings.HoldoutP = 2, after.Started, after.Seed, 0.5
	if !reflect.DeepEqual(after, want) || after.Seed == before.Seed || after.Started <= before.Started {
		t.Fatalf("after %+v, want %+v", after, want)
	}
	rows := hookEvents(t, h.a.state, "period_started")
	last := rows[len(rows)-1]
	settings, _ := last["settings"].(map[string]any)
	if len(rows) != 2 || last["period"] != 2.0 || last["seed"] != after.Seed || settings["holdout_p"] != 0.5 || last["watch"] == nil {
		t.Fatalf("ledger rows %v", rows)
	}
	// The next cluster draws at the new probability.
	event := hookTestEvent("s-new")
	event["cwd"] = cwd
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	started := hookEvents(t, h.a.state, "cluster_started")
	if len(started) == 0 || started[len(started)-1]["holdout_p"] != 0.5 || started[len(started)-1]["period"] != 2.0 {
		t.Fatalf("clusters %v", started)
	}
	t.Setenv("SUBCONSCIOUS_LEARNING", "0")
	if code, _ := run("holdout", "0.2"); code == 0 {
		t.Error("changed the holdout with learning off")
	}
}

// TestExperimentHoldoutAfterThePeriodEndsUpdatesWatchShares: a period that ran
// its course hands over to the watch experiment, whoever ends it.
func TestExperimentHoldoutAfterThePeriodEndsUpdatesWatchShares(t *testing.T) {
	h, clock, _ := assignmentHarness(t, assignSettings(0.1, 0.3))
	if err := h.a.ledger(map[string]any{"event": "rule_eligible", "cluster": "c", "agent": "m", "stimulus": "prompt", "period": 1, "at": clock.at}); err != nil {
		t.Fatal(err)
	}
	clock.advance(8 * 24 * time.Hour)
	var out, errOut bytes.Buffer
	if code := h.a.run([]string{"experiment", "holdout", "0.5"}, nil, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var e experiment
	if err := readJSON(filepath.Join(h.a.state, experimentFile), &e); err != nil {
		t.Fatal(err)
	}
	// A rule without evidence is watched in half the clusters.
	if e.Period != 2 || !reflect.DeepEqual(e.Watch, map[string]float64{"m/prompt": 0.5}) {
		t.Errorf("experiment %+v", e)
	}
	rows := hookEvents(t, h.a.state, "period_started")
	if last := rows[len(rows)-1]; last["period"] != 2.0 || !reflect.DeepEqual(last["watch"], map[string]any{"m/prompt": 0.5}) {
		t.Errorf("ledger row %v", last)
	}
}

func TestExperimentHoldoutKeepsDefaultSettings(t *testing.T) {
	h, _, _ := assignmentHarness(t, assignSettings(0.1, 0.3))
	path := filepath.Join(h.a.state, experimentFile)
	if err := writeJSON(path, map[string]any{"period": 1, "started": 1, "seed": "s", "learning": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.a.setHoldout(0.5); err != nil {
		t.Fatal(err)
	}
	var e experiment
	if err := readJSON(path, &e); err != nil {
		t.Fatal(err)
	}
	want := defaultExperimentSettings
	want.HoldoutP = 0.5
	if e.Settings != want {
		t.Fatalf("settings %+v, want %+v", e.Settings, want)
	}
}

// TestArmChecksUseOneHoldoutProbability: with a drift over time and no arm
// effect, pooling periods held out at 0.1 and 0.5 would show a false gap.
func TestArmChecksUseOneHoldoutProbability(t *testing.T) {
	d := &checkData{}
	add := func(period int, p float64, off, on int) {
		for i := range off + on {
			d.clusters = append(d.clusters, assignRecord{cluster: fmt.Sprint(period, "-", i), period: period, treated: i >= off, p: &p})
			d.outcomes = append(d.outcomes, clusterOutcome{Cluster: fmt.Sprint(period, "-", i), Period: period, Holdout: i < off, Status: statusComplete, USD: 1})
		}
	}
	add(1, 0.1, 10, 90)
	add(2, 0.5, 50, 50)
	d.s.Model.TargetPeriod = 3
	all := make([]int, len(d.outcomes))
	for i := range all {
		all[i] = i
	}
	periods := func(rows []int) map[int]int {
		n := map[int]int{}
		for _, i := range rows {
			n[d.outcomes[i].Period]++
		}
		return n
	}
	system := checkScope{rows: all, system: true}
	if got := periods(d.evidenceRows(system, 2)); !reflect.DeepEqual(got, map[int]int{2: 100}) {
		t.Errorf("arm checks pooled periods %v", got)
	}
	if got := periods(d.evidenceRows(system, 0)); len(got) != 2 {
		t.Errorf("the model lost a period: %v", got)
	}
	if got := periods(d.evidenceRows(checkScope{rows: all}, 2)); len(got) != 2 {
		t.Errorf("a rule check, whose arms don't depend on the holdout, lost a period: %v", got)
	}
	add(3, 0.5, 50, 50)
	d.s.Model.TargetPeriod = 4
	for i := len(all); i < len(d.outcomes); i++ {
		all = append(all, i)
	}
	if got := periods(d.evidenceRows(checkScope{rows: all, system: true}, 2)); !reflect.DeepEqual(got, map[int]int{2: 100, 3: 100}) {
		t.Errorf("two periods at one probability: %v", got)
	}
}

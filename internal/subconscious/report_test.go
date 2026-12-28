package subconscious

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// reportState writes rows as the ledger of a fresh state directory with no
// transcripts and no price card, and returns the app at a fixed clock.
func reportState(t *testing.T, rows []settleRow, at float64) app {
	t.Helper()
	state := t.TempDir()
	t.Setenv("SUBCONSCIOUS_STATE", state)
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	var ledger bytes.Buffer
	for _, r := range rows {
		ledger.Write(r.raw)
		ledger.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(state, "ledger.jsonl"), ledger.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return app{state: state, now: func() float64 { return at }}
}

func quickReportOptions() reportOptions {
	o := defaultReportOptions()
	o.Model = testModelOptions(3)
	o.Model.SkipAcceptance = true
	o.Checks = quickCheckSettings()
	o.Checks.UnmeasuredShare = nil
	return o
}

func learningCostReport(t *testing.T, seed uint64, entries ...map[string]any) reportNumber {
	t.Helper()
	var rows []settleRow
	for i, entry := range entries {
		entry["event"], entry["agent"], entry["stimulus"] = "outcome_settled", "mind", "prompt"
		if entry["kind"] == nil {
			entry["kind"] = "rule_cost"
		}
		entry["status"], entry["usd"], entry["arm"] = statusComplete, 20, armDelivered
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		row, ok := parseSettleRow(i, raw)
		if !ok {
			t.Fatal("invalid learning fixture")
		}
		rows = append(rows, row)
	}
	outcomes := settledOutcomes(rows)
	x := newSettleIndex(settleInput{rows: rows, set: defaultClusterSettings})
	checks := []checkResult{{Name: "audit", Scope: "system", Status: checkPass, Blocks: []string{allDecisions}}}
	return reportRulesOf(outcomes, rows, x, nil, checks, "", seed)[0].Learning
}

func TestRuleLearningCostHasSeededClusterInterval(t *testing.T) {
	entries := []map[string]any{{"cluster": "c1", "learning_usd": 1}, {"cluster": "c1", "learning_usd": 0}, {"cluster": "c2", "learning_usd": 10}}
	n := learningCostReport(t, 42, entries...)
	again := learningCostReport(t, 42, entries...)
	other := learningCostReport(t, 43, entries...)
	if n.Mean == nil || *n.Mean != 5 || n.Lo == nil || n.Hi == nil || n.Status != statusTrusted {
		t.Fatalf("learning cost = %+v, want trusted mean 5 with interval", n)
	}
	if math.Abs(*n.Lo-.5) > .25 || math.Abs(*n.Hi-9.5) > .25 {
		t.Fatalf("learning interval = [%v, %v], want about [0.5, 9.5]", *n.Lo, *n.Hi)
	}
	if *n.Lo != *again.Lo || *n.Hi != *again.Hi || *n.Lo == *other.Lo && *n.Hi == *other.Hi {
		t.Fatal("learning interval did not follow its seed")
	}
}

func TestRuleLearningCostUnknownHasNoInterval(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries []map[string]any
	}{
		{"unknown cost", []map[string]any{{"cluster": "c1", "learning_usd": 1}, {"cluster": "c2"}}},
		{"acceptance with unknown learning cost", []map[string]any{{"cluster": "c1", "learning_usd": 1}, {"cluster": "c2"}, {"cluster": "c2", "kind": "rule_acceptance", "tasks": 1, "accepted": 1}}},
		{"negative cost", []map[string]any{{"cluster": "c1", "learning_usd": -1}}},
		{"all learning costs unknown", []map[string]any{{"cluster": "c1"}, {"cluster": "c1", "kind": "rule_acceptance", "tasks": 1, "accepted": 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := learningCostReport(t, 42, tc.entries...)
			if n.Mean != nil || n.Lo != nil || n.Hi != nil || n.Status != statusUnknown || n.Reason == "" {
				t.Fatalf("unknown learning cost gained a value or interval: %+v", n)
			}
		})
	}
	n := bootstrapMean(nil, nil, "G/mind/prompt", reasonNoSettled, 42)
	if n.Mean != nil || n.Lo != nil || n.Hi != nil || n.Reason != reasonNoSettled {
		t.Fatalf("empty learning cost = %+v", n)
	}
}

func TestUnmeasuredSpendRequiresCompleteCoverage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		coverage stepCoverage
		unknown  int
		err      error
	}{
		{name: "complete"},
		{name: "unreadable transcript", coverage: stepCoverage{Unreadable: []string{"unreadable.jsonl"}, gaps: []stepGap{{session: "s", reason: "unreadable transcript"}}}},
		{name: "bad transcript line", coverage: stepCoverage{BadLines: 1, gaps: []stepGap{{session: "s", reason: "unparsed transcript call"}}}},
		{name: "missing timestamp", coverage: stepCoverage{Skipped: skipCounts{NoTimestamp: 1}, gaps: []stepGap{{session: "s", reason: "untimed transcript call"}}}},
		{name: "missing message ID", coverage: stepCoverage{Skipped: skipCounts{NoID: 1}, gaps: []stepGap{{session: "s", reason: "unparsed transcript call"}}}},
		{name: "reconciliation failed", err: errors.New("unreconciled")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := reconcileReport{StepTotal: reconcileBucket{Steps: 10, USD: 100, UnknownSteps: tc.unknown},
				Steps: map[string]*reconcileBucket{bucketMeasured: {Steps: 9, USD: 90}, bucketOutside: {Steps: 1, USD: 10, UnknownSteps: tc.unknown}}}
			share := unmeasuredShare(tc.coverage, r, tc.err)
			if tc.name == "complete" {
				if share == nil || *share != 0.1 {
					t.Fatalf("complete spend share = %v, want 0.1", share)
				}
			} else if share != nil {
				t.Fatalf("incomplete coverage claimed unmeasured spend share %v", *share)
			}
		})
	}
}

func TestUnmeasuredSpendCountsUnknownCostAtTheLargestStep(t *testing.T) {
	r := reconcileReport{StepTotal: reconcileBucket{Steps: 12, USD: 100, UnknownSteps: 3, MaxUSD: 25},
		Steps: map[string]*reconcileBucket{bucketMeasured: {Steps: 10, USD: 90, UnknownSteps: 1}, bucketOutside: {Steps: 2, USD: 10, UnknownSteps: 2}}}
	// Two unknown steps outside the windows at $25 each: (10+50)/(100+50).
	if share := unmeasuredShare(stepCoverage{}, r, nil); share == nil || math.Abs(*share-.4) > 1e-12 {
		t.Fatalf("unknown-cost steps were not bounded: %v", share)
	}
	// A context that ran on from before recording began there is on neither side.
	r.StepTotal.Steps, r.StepTotal.USD, r.StepTotal.UnknownSteps = 20, 300, 4
	r.Steps[bucketBefore] = &reconcileBucket{Steps: 8, USD: 200, UnknownSteps: 1}
	if share := unmeasuredShare(stepCoverage{}, r, nil); share == nil || math.Abs(*share-.4) > 1e-12 {
		t.Fatalf("steps before a context's first row moved the share: %v", share)
	}
	delete(r.Steps, bucketBefore)
	r.StepTotal.MaxUSD, r.StepTotal.UnknownSteps = 0, 3
	r.StepTotal.USD, r.Steps[bucketMeasured].USD, r.Steps[bucketOutside].USD = 0, 0, 0
	if share := unmeasuredShare(stepCoverage{}, r, nil); share != nil {
		t.Fatalf("no priced step yet gave a share: %v", *share)
	}
}

func TestUnmeasuredSpendIgnoresDatedGapsOutsideWindow(t *testing.T) {
	for _, offset := range []time.Duration{-time.Hour, 0, time.Minute, time.Hour} {
		t.Run(offset.String(), func(t *testing.T) {
			root := stepsRoot(t, []string{stepLine("priced", "m", valueT0.Add(time.Minute), nil), stepLine("", "m", valueT0.Add(offset), nil)}, nil)
			_, coverage, err := readSteps(root, valueT0, valueT0.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if coverage.Skipped.NoID != 1 {
				t.Fatal("raw missing-ID coverage was discarded")
			}
			r := reconcileReport{StepTotal: reconcileBucket{Steps: 1, USD: 1}, Steps: map[string]*reconcileBucket{bucketMeasured: {Steps: 1, USD: 1}}}
			share := unmeasuredShare(coverage, r, nil)
			if offset < 0 || offset >= time.Hour {
				if share == nil || *share != 0 {
					t.Fatalf("old/outside gap blocked current spend share: %v", share)
				}
			} else if share != nil {
				t.Fatalf("current-window gap produced spend share: %v", *share)
			}
		})
	}
}

func TestUnmeasuredSpendCoverageStartsAtSessionRecording(t *testing.T) {
	for _, tc := range []struct {
		name, session string
		at            float64
		known         bool
	}{
		{"before session", "s1", settleT - day, true},
		{"at session start", "s1", settleT, false},
		{"after session start", "s1", settleT + 1, false},
		{"before global fallback", "s2", settleT - 3*day, true},
		{"at global fallback", "s2", settleT - 2*day, false},
		{"after global fallback", "s2", settleT - day, false},
		{"undated", "s1", 0, false},
	} {
		for _, agent := range []string{"", "helper"} {
			t.Run(tc.name+"/"+agent, func(t *testing.T) {
				f := newSettleFixture(t)
				f.clock = settleT + day
				c := clusterID("s1", 1, settleT)
				f.rows(map[string]any{"event": "period_started", "period": 1, "at": settleT - 2*day},
					segmentStarted("s0", 1, settleT-2*day), segmentStarted("s1", 1, settleT),
					taskStarted(taskA, "feat/a", settleT, "s1"), taskSeen(taskA, "s1", 1, settleT),
					map[string]any{"event": "cluster_started", "cluster": c, "at": settleT, "learning": true},
					map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": c, "status": statusComplete, "usd": 1})
				f.step("s1", "", "measured", settleT+100, "feat/a", 1, "m")
				f.step("s2", "", "outside", settleT+100, "feat/a", 1, "m")
				at := time.Time{}
				if tc.at != 0 {
					at = dashboardTime(tc.at)
				}
				path := filepath.Join(f.root, "p", tc.session+".jsonl")
				line := stepLine("", "m", at, nil)
				if agent != "" {
					path = filepath.Join(f.root, "p", tc.session, "subagents", "agent-"+agent+".jsonl")
					line = subagentLine("", "m", at)
				}
				f.files[path] = append(f.files[path], line)
				f.flush()
				rep, err := f.a.buildEstimate(quickReportOptions())
				if err != nil {
					t.Fatal(err)
				}
				if rep.Acceptance.Coverage.Skipped.NoID != 1 {
					t.Fatal("raw missing-ID coverage was discarded")
				}
				found := false
				for _, check := range rep.Checks {
					if check.Name == "cluster size" {
						found = true
						share, known := check.Evidence["unmeasured spend share"]
						if known != tc.known || known && share != .5 {
							t.Errorf("report spend share = %v, known %v; want .5, known %v", share, known, tc.known)
						}
					}
				}
				if !found {
					t.Fatal("cluster-size check missing")
				}
				rows, err := f.a.settleLedger()
				if err != nil {
					t.Fatal(err)
				}
				exp, err := f.a.readExperiment()
				if err != nil {
					t.Fatal(err)
				}
				r, coverage, err := f.a.contractSpend(settleInput{rows: rows, set: exp.clusterSettings(),
					now: f.clock, state: f.a.state, book: valueBook}, readStepsWith)
				share := unmeasuredShare(coverage, r, err)
				if (share != nil) != tc.known || share != nil && *share != .5 {
					t.Errorf("checks spend share = %v, want .5, known %v", share, tc.known)
				}
				_, raw, err := f.a.reconcileDaysCoverage(14)
				if err != nil || !raw.incomplete() {
					t.Fatalf("ordinary reconciliation lost its coverage gap: %+v, %v", raw, err)
				}
			})
		}
	}
}

func TestUnmeasuredSpendUsesAllContractHistory(t *testing.T) {
	f := newSettleFixture(t)
	f.clock = settleT + 30*day
	c := clusterID("s1", 1, settleT)
	f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT, "s1"), taskSeen(taskA, "s1", 1, settleT),
		map[string]any{"event": "cluster_started", "cluster": c, "at": settleT, "learning": true},
		map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": c, "status": statusComplete, "usd": 1})
	f.step("s1", "", "before", settleT-day, "feat/a", 100, "m")
	f.step("s1", "", "measured", settleT+100, "feat/a", 1, "m")
	f.step("s2", "", "outside", settleT+100, "feat/a", 1, "m")
	f.step("s2", "", "unknown", settleT+200, "feat/a", 1, "unpriced")
	f.step("s1", "", "recent", f.clock-100, "feat/a", 1, "m")
	f.flush()
	rep, err := f.a.refreshEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	// Three outside dollars, including the unknown step bounded at the largest
	// observed dollar, against one measured dollar. Pre-contract $100 is absent.
	found := false
	for _, check := range rep.Checks {
		if check.Name == "cluster size" {
			found = true
			if share, ok := check.Evidence["unmeasured spend share"]; !ok || share != .75 {
				t.Fatalf("historical report share = %v, known %v; want .75", share, ok)
			}
		}
	}
	if !found || rep.Acceptance.Coverage.StepTotal.Count != 1 || rep.Acceptance.Coverage.StepTotal.USD != 1 {
		t.Fatalf("rolling display changed: %+v", rep.Acceptance.Coverage)
	}
	var out bytes.Buffer
	if err := f.a.checksCLI([]string{"--checks", "--replicates", "0"}, &out); err != nil {
		t.Fatal(err)
	}
	var checks checkReport
	text := out.String()
	if err := json.Unmarshal([]byte(text[strings.Index(text, "{"):]), &checks); err != nil {
		t.Fatal(err)
	}
	found = false
	for _, check := range checks.Checks {
		if check.Name == "cluster size" {
			found = true
			if share, ok := check.Evidence["unmeasured spend share"]; !ok || share != .75 {
				t.Fatalf("checks historical share = %v, known %v; want .75", share, ok)
			}
		}
	}
	if !found {
		t.Fatal("checks omitted the cluster-size guard")
	}
	if cached := f.a.cachedEstimate(); cached.Cache != "current" {
		t.Fatalf("fresh historical report = %+v", cached)
	}
	f.step("s2", "", "old-addition", settleT+300, "feat/a", 2, "m")
	f.flush()
	if cached := f.a.cachedEstimate(); cached.Cache != "stale" {
		t.Fatalf("old contract spend did not invalidate cache: %+v", cached)
	}
}

func TestEstimateDoesNotClaimSpendShareWithUnknownOutsideCost(t *testing.T) {
	_, rows := newDeployment(2).rows(t)
	a := reportState(t, rows, float64(valueT0.Add(time.Hour).Unix()))
	root := os.Getenv("SUBCONSCIOUS_TRANSCRIPTS")
	var tr transcript
	tr.step("m").step("unlisted")
	contractFile(t, filepath.Join(root, "p", "s.jsonl"), tr.text())
	card := filepath.Join(t.TempDir(), "rates.json")
	if err := writeJSON(card, valueBook); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	opts := quickReportOptions()
	share := 0.01
	opts.Checks.UnmeasuredShare = &share
	rep, err := a.buildEstimate(opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range rep.Checks {
		if check.Name == "cluster size" {
			if _, present := check.Evidence["unmeasured spend share"]; present || !strings.Contains(check.Reason, "unmeasured spend share not reconciled") {
				t.Fatalf("unknown transcript cost produced spend evidence: %+v", check)
			}
			return
		}
	}
	t.Fatal("cluster size check missing")
}

// zeroForUnknown finds a number rendered as 0 next to a reason: an unknown
// written as zero.
var zeroMean = regexp.MustCompile(`"mean":\s*0[,}]`)

// TestEstimatePayloadFromSettledOutcomes: the payload's numbers are the
// estimator's, a rule blocked by a failing check is unknown with that check in
// blocked_by, and nothing is trusted while a system check is not shown.
func TestEstimatePayloadFromSettledOutcomes(t *testing.T) {
	outs, rows := newDeployment(120).rows(t)
	a := reportState(t, rows, 1e9)
	exp := experiment{Period: 2, Settings: defaultExperimentSettings}
	if err := writeJSON(filepath.Join(a.state, experimentFile), exp); err != nil {
		t.Fatal(err)
	}
	opts := quickReportOptions()
	rep, err := a.buildEstimate(opts)
	if err != nil {
		t.Fatal(err)
	}
	mo := opts.Model
	mo.Holdout = defaultExperimentSettings.HoldoutP
	mo.TargetPeriod = 2
	fit, err := fitModel(outs, mo)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Experiment.Period != 2 || rep.Model.InputsHash != fit.InputHash || rep.Inputs == "" {
		t.Errorf("period prediction metadata = %+v, hash %s", rep.Experiment, rep.Model.InputsHash)
	}
	rule := rep.Rules[0]
	for _, quantity := range []struct {
		name   string
		number reportNumber
	}{{"N", rep.System.N}, {"S", rep.System.Spend}, {"C/" + rule.Rule, rule.C}, {"U/" + rule.Rule, rule.U}} {
		mean, lo, hi, known := fit.summary(quantity.name)
		if !known || quantity.number.Mean == nil || quantity.number.Lo == nil || quantity.number.Hi == nil ||
			*quantity.number.Mean != mean || *quantity.number.Lo != lo || *quantity.number.Hi != hi {
			t.Errorf("predictive %s = %+v, estimator %.6f [%.6f, %.6f], known %v", quantity.name, quantity.number, mean, lo, hi, known)
		}
	}
	g, _, _, _ := fit.summary("G/" + rule.Rule)
	if rule.G.Mean == nil || *rule.G.Mean != g {
		t.Errorf("G %v, want %v", rule.G.Mean, g)
	}
	if rule.Clusters[armDelivered]+rule.Clusters[armWithheld] == 0 || rule.UtilityPerWake.Mean != nil ||
		rule.UtilityPerWake.Status != statusUnknown || rule.WakeRatePeriod != nil {
		t.Errorf("historical clusters or unavailable wake support = %+v", rule)
	}
	if rep.Waiting != nil {
		t.Errorf("waiting with settled outcomes: %+v", rep.Waiting)
	}
	// Model-based system checks are not shown, so nothing is trusted.
	for _, n := range []reportNumber{rep.System.N, rule.G, rule.C, rule.U} {
		if n.Status == statusTrusted || len(n.BlockedBy) == 0 {
			t.Errorf("trusted or unblocked with system checks not shown: %+v", n)
		}
	}
	if rep.System.Status != statusUnknown || !slices.ContainsFunc(rep.System.BlockedBy, func(s string) bool { return strings.HasPrefix(s, "balance") }) {
		t.Errorf("system %s blocked by %v", rep.System.Status, rep.System.BlockedBy)
	}
	if len(rep.Checks) == 0 {
		t.Error("no checks")
	}

	x := newSettleIndex(settleInput{rows: rows, set: exp.clusterSettings()})
	passing := []checkResult{{Name: "audit", Scope: "system", Status: checkPass, Blocks: []string{allDecisions}}}
	failing := append(slices.Clone(passing), checkResult{Name: "placebo", Scope: rule.Rule, Status: checkFail,
		Blocks: []string{"G/" + rule.Rule, "U/" + rule.Rule}})
	blocked := reportRulesOf(outs, rows, x, fit, failing, "", opts.Model.Seed)[0]
	if blocked.Status != statusUnknown || blocked.G.Mean == nil || blocked.C.Mean == nil || blocked.U.Mean == nil ||
		len(blocked.BlockedBy) != 1 || !strings.HasPrefix(blocked.BlockedBy[0], "placebo") {
		t.Errorf("failing placebo: %s %v", blocked.Status, blocked.BlockedBy)
	}
	ok := reportRulesOf(outs, rows, x, fit, passing, "", opts.Model.Seed)[0]
	if ok.G.Status != statusTrusted || ok.C.Status != statusTrusted || ok.U.Status != statusTrusted || ok.U.Mean == nil {
		t.Errorf("predictive rule remained unknown despite passing checks: %+v", ok)
	}
	predictedSystem := reportSystemOf(outs, fit, passing, "", mo.Holdout)
	if predictedSystem.N.Status != statusTrusted || predictedSystem.Spend.Status != statusTrusted || predictedSystem.N.Mean == nil || predictedSystem.Spend.Mean == nil {
		t.Errorf("predictive system remained unknown despite passing checks: %+v", predictedSystem)
	}
	mo.TargetPeriod = 1
	observedFit, err := fitModel(outs, mo)
	if err != nil {
		t.Fatal(err)
	}
	observed := reportRulesOf(outs, rows, x, observedFit, passing, "", opts.Model.Seed)[0]
	if observed.G.Status != statusTrusted || observed.C.Status != statusTrusted || observed.U.Status != statusTrusted || observed.U.Mean == nil {
		t.Errorf("observed-period rule remained unknown despite passing checks: %+v", observed)
	}
	system := reportSystemOf(outs, observedFit, passing, "", mo.Holdout)
	if system.N.Status != statusTrusted || system.Spend.Status != statusTrusted || system.N.Mean == nil || system.Spend.Mean == nil {
		t.Errorf("observed-period system remained unknown despite passing checks: %+v", system)
	}
}

func TestEstimateSpendQuantitiesNeedEverySourcePeriodSupported(t *testing.T) {
	for _, counts := range [][2]int{{14, 15}, {15, 14}, {15, 15}} {
		t.Run(fmt.Sprint(counts), func(t *testing.T) {
			a := reportState(t, nil, settleT+3*day)
			ledger := filepath.Join(a.state, "ledger.jsonl")
			for period, count := range counts {
				for _, delivered := range []bool{false, true} {
					for i := range count {
						cluster := fmt.Sprintf("p%d-%t-%d", period, delivered, i)
						usd := 3 + float64(i*i)/10 + float64(period)
						arm := armWithheld
						if delivered {
							arm, usd = armDelivered, .8*usd
						}
						checkinRows(t, ledger,
							map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": cluster,
								"period": period, "holdout": !delivered, "status": statusComplete, "usd": usd, "spend_usd": .2},
							map[string]any{"event": "outcome_settled", "kind": "rule_cost", "cluster": cluster,
								"agent": "mind", "stimulus": "prompt", "period": period, "arm": arm,
								"status": statusComplete, "usd": usd, "operating_usd": .1, "window": []float64{settleT, settleT + day}})
						if delivered {
							checkinRows(t, ledger, map[string]any{"event": "started", "job": cluster, "cluster": cluster,
								"agent": "mind", "stimulus": "prompt", "at": settleT + 100})
						}
					}
				}
			}
			rows, err := a.settleLedger()
			if err != nil {
				t.Fatal(err)
			}
			outcomes := settledOutcomes(rows)
			s := defaultCheckSettings()
			s.Model.TargetPeriod = 2
			d := newCheckData(outcomes, rows, s)
			checks := []checkResult{}
			for _, scope := range d.scopes {
				checks = append(checks, d.spendSupport(scope))
			}
			fit := &modelFit{drawSet: drawSet{Draws: map[string][]float64{
				"G/mind/prompt": {8, 10, 12}, "C/mind/prompt": {1, 2, 3}, "U/mind/prompt": {7, 8, 9},
				"N/gross": {18, 20, 22}, "S": {3, 4, 5}, "N": {15, 16, 17},
			}}}
			x := newSettleIndex(settleInput{rows: rows, set: defaultClusterSettings, state: a.state})
			payload := estimateReport{Checks: checks,
				System: reportSystemOf(outcomes, fit, checks, "", .1),
				Rules:  reportRulesOf(outcomes, rows, x, fit, checks, "", 1)}
			encoded, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			var rep estimateReport
			if err := json.Unmarshal(encoded, &rep); err != nil {
				t.Fatal(err)
			}
			if len(rep.Rules) != 1 {
				t.Fatalf("rules = %+v, want one rule", rep.Rules)
			}
			rule := rep.Rules[0]
			thin := counts[0] == 14 || counts[1] == 14
			for _, quantity := range []struct {
				number       reportNumber
				mean, lo, hi float64
			}{{rep.System.N, 16, 15, 17}, {rep.System.Spend, 4, 3, 5}, {rule.C, 2, 1, 3},
				{rule.U, 8, 7, 9}, {rule.UtilityPerWake, 16, 14, 18}} {
				n := quantity.number
				if thin {
					if n.Mean != nil || n.Lo != nil || n.Hi != nil || n.Status != statusUnknown ||
						n.Reason != "14 treated outcomes with an observed cost in a source period; spend intervals reach nominal coverage from 15" ||
						!slices.ContainsFunc(n.BlockedBy, func(s string) bool { return strings.HasPrefix(s, "spend support (") }) {
						t.Errorf("thin spend quantity remained visible: %+v", n)
					}
				} else if n.Mean == nil || *n.Mean != quantity.mean || n.Lo == nil || *n.Lo != quantity.lo ||
					n.Hi == nil || *n.Hi != quantity.hi || n.Status != statusTrusted {
					t.Errorf("supported spend quantity changed: %+v, want %v [%v, %v]", n, quantity.mean, quantity.lo, quantity.hi)
				}
			}
			for _, quantity := range []struct {
				number       reportNumber
				mean, lo, hi float64
			}{{rep.System.Gross, 20, 18, 22}, {rule.G, 10, 8, 12}} {
				n := quantity.number
				if n.Mean == nil || *n.Mean != quantity.mean || n.Lo == nil || *n.Lo != quantity.lo || n.Hi == nil || *n.Hi != quantity.hi {
					t.Errorf("spend support changed gross saving: %+v", n)
				}
			}
		})
	}
}

func TestEstimateUtilityPerWakeUsesLatestCompletePeriod(t *testing.T) {
	a := reportState(t, nil, settleT+3*day)
	ledger := filepath.Join(a.state, "ledger.jsonl")
	costs := []float64{3.1, 4.2, 5.6, 6.7, 8.9, 10.3, 12.8, 15.2, 18.6, 23.1, 29.7, 40.5, 43.2, 46.7, 50.1, 55.8}
	for period := 1; period <= 2; period++ {
		wakes := 1
		if period == 2 {
			wakes = 10
		}
		for _, agent := range []string{"mind", "earlier"} {
			for _, arm := range []string{armDelivered, armWithheld} {
				for i, usd := range costs {
					cluster := fmt.Sprintf("%s-p%d-%s-%d", agent, period, arm, i)
					usd *= 1 + .1*float64(period-1)
					if arm == armDelivered {
						usd *= .8
					}
					status := statusComplete
					if agent == "earlier" && period == 2 {
						status = statusCensored
						if i == 0 {
							status = statusMissing
						}
					}
					checkinRows(t, ledger, map[string]any{"event": "outcome_settled", "kind": "rule_cost", "cluster": cluster,
						"agent": agent, "stimulus": "prompt", "period": period, "arm": arm, "status": status,
						"usd": usd, "operating_usd": 1, "window": []float64{settleT, settleT + day}})
					if arm == armDelivered {
						for wake := 0; wake < wakes; wake++ {
							checkinRows(t, ledger, map[string]any{"event": "started", "job": fmt.Sprintf("%s-%d", cluster, wake),
								"cluster": cluster, "agent": agent, "stimulus": "prompt", "at": settleT + 100})
						}
					}
				}
			}
		}
	}
	for _, target := range []int{1, 2, 0, 3} {
		t.Run(fmt.Sprintf("target=%d", target), func(t *testing.T) {
			if err := writeJSON(filepath.Join(a.state, experimentFile), experiment{Period: target}); err != nil {
				t.Fatal(err)
			}
			var out, errOut bytes.Buffer
			if code := a.run([]string{"estimate", "--json"}, nil, &out, &errOut); code != 0 {
				t.Fatalf("estimate exited %d: %s", code, &errOut)
			}
			var rep estimateReport
			if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
				t.Fatal(err)
			}
			if len(rep.Rules) != 2 {
				t.Fatalf("rules = %+v, want both rules", rep.Rules)
			}
			for _, rule := range rep.Rules {
				period, wakes := 2, 160
				if rule.SubMind == "earlier" {
					period, wakes = 1, 16
				}
				if rule.U.Mean == nil {
					t.Fatalf("utility unavailable: model %+v, rule %+v", rep.Model, rule)
				}
				if rule.WakeRatePeriod == nil || *rule.WakeRatePeriod != period || rule.Wakes != wakes ||
					rule.Clusters[armDelivered] != 32 || rule.Clusters[armWithheld] != 32 || rule.UtilityPerWake.Mean == nil ||
					math.Abs(*rule.UtilityPerWake.Mean-*rule.U.Mean*32/float64(wakes)) > 1e-12 {
					t.Fatalf("utility per wake did not use latest complete period %d: %+v", period, rule)
				}
			}
		})
	}
}

func TestEstimateUtilityPerWakeWithoutCompletePeriodStaysUnknown(t *testing.T) {
	a := reportState(t, nil, settleT+3*day)
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), map[string]any{"event": "outcome_settled", "kind": "rule_cost",
		"cluster": "missing", "agent": "mind", "stimulus": "prompt", "period": 1, "arm": armDelivered,
		"status": statusMissing, "operating_usd": 1, "window": []float64{settleT, settleT + day}})
	var out, errOut bytes.Buffer
	if code := a.run([]string{"estimate", "--json"}, nil, &out, &errOut); code != 0 {
		t.Fatalf("estimate exited %d: %s", code, &errOut)
	}
	var rep estimateReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Rules) != 1 {
		t.Fatalf("missing-only rules = %+v", rep.Rules)
	}
	rule := rep.Rules[0]
	if rule.WakeRatePeriod != nil || rule.Wakes != 0 || rule.Clusters[armDelivered] != 1 ||
		rule.UtilityPerWake.Mean != nil || rule.UtilityPerWake.Lo != nil || rule.UtilityPerWake.Hi != nil ||
		rule.UtilityPerWake.Status != statusUnknown || rule.UtilityPerWake.Reason != "no complete settled rule-cost period for wake rate" {
		t.Fatalf("missing-only rule gained a wake rate: %+v", rule)
	}
}

func TestEstimateUnavailablePredictiveSpendStaysUnknownWhenChecksPass(t *testing.T) {
	for _, unknownSource := range []bool{false, true} {
		name := "insufficient history"
		if unknownSource {
			name = "unknown source"
		}
		t.Run(name, func(t *testing.T) {
			outcomes := []clusterOutcome{
				{Cluster: "a", Period: 0, Status: statusComplete, USD: 10, Spend: apiCost{known: true, usd: 2}},
				{Cluster: "a", Period: 0, Agent: "m", Stimulus: "s", Arm: armDelivered, Status: statusComplete, USD: 10, Operating: apiCost{known: true, usd: 1}},
				{Cluster: "b", Period: 1, Status: statusComplete, USD: 10, Spend: apiCost{known: true, usd: 4}},
				{Cluster: "b", Period: 1, Agent: "m", Stimulus: "s", Arm: armDelivered, Status: statusComplete, USD: 10, Operating: apiCost{known: true, usd: 3}},
			}
			if unknownSource {
				outcomes[0].Spend, outcomes[1].Operating = apiCost{}, apiCost{}
			} else {
				outcomes = outcomes[:2]
			}
			d, err := newModelDesign(outcomes)
			if err != nil {
				t.Fatal(err)
			}
			d.predict(2)
			o := defaultModelOptions()
			o.TargetPeriod, o.Chains, o.Draws = 2, 1, 4
			fit := &modelFit{drawSet: drawSet{Draws: map[string][]float64{"G/m/s": {8, 8, 8, 8}, "N/gross": {10, 10, 10, 10}}}, Unknown: map[string]string{}}
			setTreated(fit, 4, map[string]float64{"m/s": 10, "": 10})
			addSpend(outcomes, d, o, fit)
			for _, name := range []string{"C/m/s", "S"} {
				if strings.Contains(fit.Unknown[name], "treated cost draws") {
					t.Fatalf("%s unknown for the wrong reason: %q", name, fit.Unknown[name])
				}
			}
			passing := []checkResult{{Name: "audit", Scope: "system", Status: checkPass, Blocks: []string{allDecisions}}}
			x := newSettleIndex(settleInput{})
			rule := reportRulesOf(outcomes, nil, x, fit, passing, "", o.Seed)[0]
			system := reportSystemOf(outcomes, fit, passing, "", o.Holdout)
			for _, quantity := range []struct {
				name   string
				number reportNumber
			}{{"C/m/s", rule.C}, {"U/m/s", rule.U}, {"S", system.Spend}, {"N", system.N}} {
				if quantity.number.Mean != nil || quantity.number.Lo != nil || quantity.number.Hi != nil || quantity.number.Status != statusUnknown ||
					fit.Unknown[quantity.name] == "" || quantity.number.Reason != fit.Unknown[quantity.name] {
					t.Errorf("passing checks manufactured %s: %+v, estimator reason %q", quantity.name, quantity.number, fit.Unknown[quantity.name])
				}
			}
			if rule.G.Status != statusTrusted || rule.G.Mean == nil || *rule.G.Mean != 8 {
				t.Errorf("unavailable spend erased supported gross saving: %+v", rule.G)
			}
		})
	}
}

// TestEstimatePayloadEmptyStates: an empty ledger, and one with clusters but
// none settled, give the empty state and no zero standing in for an unknown.
func TestEstimatePayloadEmptyStates(t *testing.T) {
	start := 1.7e9
	started := func(id string, at float64) settleRow {
		raw, _ := json.Marshal(map[string]any{"event": "cluster_started", "cluster": id, "session": "s", "segment": 1,
			"period": 1, "holdout": false, "holdout_p": 0.1, "tasks": []string{"t"}, "workspace": "w", "at": at})
		row, _ := parseSettleRow(0, raw)
		return row
	}
	for _, c := range []struct {
		name   string
		rows   []settleRow
		reason string
	}{
		{"empty ledger", nil, reasonNoRowsSeen},
		{"clusters, none settled", []settleRow{started("c1", start), started("c2", start+60)}, reasonNoSettled},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := reportState(t, c.rows, start+3600)
			rep, err := a.buildEstimate(quickReportOptions())
			if err != nil {
				t.Fatal(err)
			}
			if rep.Waiting == nil || rep.Waiting.Reason != c.reason {
				t.Fatalf("waiting %+v, want %q", rep.Waiting, c.reason)
			}
			if c.rows != nil {
				exp, err := a.readExperiment()
				if err != nil {
					t.Fatal(err)
				}
				set := exp.clusterSettings()
				want := time.Unix(int64(start+set.Admission+set.Horizon), 0).UTC()
				if rep.Waiting.ClustersStarted != 2 || rep.Waiting.FirstCanClose == nil || !rep.Waiting.FirstCanClose.Equal(want) {
					t.Errorf("waiting %+v, first close want %v", rep.Waiting, want)
				}
			}
			if rep.System.N.Mean != nil || rep.System.N.Reason == "" || rep.System.Status != statusUnknown ||
				len(rep.System.BlockedBy) != 1 || !strings.HasPrefix(rep.System.BlockedBy[0], "checks not run") {
				t.Errorf("N %+v, blocked by %v", rep.System.N, rep.System.BlockedBy)
			}
			body, _ := json.Marshal(rep)
			if zeroMean.Match(body) {
				t.Errorf("an unknown rendered as 0: %s", body)
			}
			if rep.Rules == nil || rep.Checks == nil {
				t.Error("rules or checks null instead of empty")
			}
			for _, i := range rep.Acceptance.Items {
				if i.Status == itemOK && strings.HasPrefix(i.Name, "A4") {
					t.Errorf("%s ok with nothing closed", i.Name)
				}
			}
		})
	}
}

// The report must say how many clusters in each arm are past their window
// without a cost row.
func TestEstimateShowsOverdueClustersPerArm(t *testing.T) {
	start := 1.7e9
	row := func(fields map[string]any) settleRow {
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		r, _ := parseSettleRow(0, raw)
		return r
	}
	started := func(id string, holdout bool, at float64) settleRow {
		return row(map[string]any{"event": "cluster_started", "cluster": id, "session": "s-" + id, "segment": 1,
			"period": 1, "holdout": holdout, "holdout_p": 0.1, "tasks": []string{"t-" + id}, "workspace": "w", "at": at})
	}
	paused := row(map[string]any{"event": "cluster_started", "cluster": "paused", "session": "s-paused", "segment": 1, "period": 1,
		"holdout": false, "learning": false, "tasks": []string{"t-paused"}, "workspace": "w", "at": start})
	missing := func(id string) settleRow {
		return row(map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": id, "workspace": "w", "period": 1,
			"holdout": false, "status": statusMissing, "reason": "missing session transcript", "window": []float64{start, start + week},
			"logic": settleLogic, "at": start + 8*day})
	}
	// Session b meets the task of a's cluster a day in, which ends both windows.
	a, b := clusterID("a", 1, start+10), clusterID("b", 1, start+20)
	var collided []settleRow
	for _, fields := range []map[string]any{
		segmentStarted("a", 1, start), taskStarted(taskA, "feat/a", start+10, "a"), taskSeen(taskA, "a", 1, start+10),
		segmentStarted("b", 1, start), taskStarted(taskB, "feat/b", start+20, "b"), taskSeen(taskB, "b", 1, start+20),
		taskSeen(taskA, "b", 1, start+day),
	} {
		collided = append(collided, row(fields))
	}
	collided = append(collided, started(a, false, start+10), started(b, true, start+20))
	for _, tc := range []struct {
		name string
		rows []settleRow
		want map[string]int
		line string
		at   float64
	}{
		{"collided before the horizon", collided, map[string]int{"holdout": 1, "non-holdout": 1},
			"Past their window without a cost row: 1 off, 1 enabled.", start + 2*day},
		{"not collided yet", slices.Delete(slices.Clone(collided), 6, 7), map[string]int{"holdout": 0, "non-holdout": 0}, "", start + 2*day},
		{"overdue in both arms", []settleRow{started("late1", false, start), started("late2", false, start), started("lateoff", true, start),
			started("open", false, start+5*day), started("counted", false, start), missing("counted")},
			map[string]int{"holdout": 1, "non-holdout": 2},
			"Past their window without a cost row: 1 off, 2 enabled.", start + 8*day},
		{"none overdue", []settleRow{paused, started("open", false, start+5*day), started("counted", false, start), missing("counted")},
			map[string]int{"holdout": 0, "non-holdout": 0}, "", start + 8*day},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep, err := reportState(t, tc.rows, tc.at).buildEstimate(quickReportOptions())
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(rep.System.OverduePerArm, tc.want) {
				t.Errorf("overdue %v, want %v", rep.System.OverduePerArm, tc.want)
			}
			raw, err := json.Marshal(rep)
			if err != nil {
				t.Fatal(err)
			}
			var published struct {
				System map[string]json.RawMessage `json:"system"`
			}
			if err := json.Unmarshal(raw, &published); err != nil {
				t.Fatal(err)
			}
			var overdue map[string]int
			if err := json.Unmarshal(published.System["overdue_per_arm"], &overdue); err != nil || !maps.Equal(overdue, tc.want) {
				t.Errorf("system.overdue_per_arm %v, %v, want %v", overdue, err, tc.want)
			}
			var out bytes.Buffer
			if err := printEstimate(&out, rep); err != nil {
				t.Fatal(err)
			}
			if tc.line == "" && strings.Contains(out.String(), "Past their window without a cost row") {
				t.Errorf("printed an empty overdue count:\n%s", out.String())
			} else if tc.line != "" && !slices.Contains(strings.Split(out.String(), "\n"), tc.line) {
				t.Errorf("missing line %q in:\n%s", tc.line, out.String())
			}
		})
	}
}

// TestEstimateCoverageSumsAndUnpricedModels: step buckets sum to the total,
// and a model without a price row shows 100% unknown and is listed.
func TestEstimateCoverageSumsAndUnpricedModels(t *testing.T) {
	a := reportState(t, nil, float64(valueT0.Add(time.Hour).Unix()))
	root := os.Getenv("SUBCONSCIOUS_TRANSCRIPTS")
	if err := os.Mkdir(filepath.Join(root, "p"), 0o700); err != nil {
		t.Fatal(err)
	}
	var tr transcript
	tr.step("m").step("m").step("unlisted")
	if err := os.WriteFile(filepath.Join(root, "p", "s.jsonl"), []byte(tr.text()), 0o600); err != nil {
		t.Fatal(err)
	}
	card := filepath.Join(t.TempDir(), "rates.json")
	if err := writeJSON(card, valueBook); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"event": "segment_started", "session": "s", "segment": 1, "cause": "start", "at": valueT0.Unix() + 90})
	rep, err := a.buildEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	c := rep.Acceptance.Coverage
	count, usd, unknown := 0, 0.0, 0
	for _, b := range c.StepBuckets {
		count, usd, unknown = count+b.Count, usd+b.USD, unknown+b.UnknownCount
	}
	if count != c.StepTotal.Count || unknown != c.StepTotal.UnknownCount || !closeTo(usd, c.StepTotal.USD) || c.StepTotal.Count != 3 {
		t.Errorf("buckets %d/%d/%v, total %+v", count, unknown, usd, c.StepTotal)
	}
	if c.AssistantLines != c.Steps+c.Skipped.total() {
		t.Errorf("lines %d, steps %d + skipped %d", c.AssistantLines, c.Steps, c.Skipped.total())
	}
	var unlisted *modelSpend
	for i, m := range rep.Acceptance.Accuracy.Models {
		if m.Model == "unlisted" {
			unlisted = &rep.Acceptance.Accuracy.Models[i]
		}
	}
	if unlisted == nil || unlisted.UnknownShare != 1 || unlisted.Priced != 0 {
		t.Errorf("unlisted model %+v", unlisted)
	}
	if !slices.Equal(rep.Acceptance.Accuracy.NoRow, []string{"unlisted"}) ||
		len(rep.Acceptance.Accuracy.Rows) != 1 || rep.Acceptance.Accuracy.Rows[0].Version != "v1" {
		t.Errorf("rows %v, no row %v", rep.Acceptance.Accuracy.Rows, rep.Acceptance.Accuracy.NoRow)
	}
	byName := map[string]reportItem{}
	for _, i := range rep.Acceptance.Items {
		byName[i.Name] = i
	}
	if i := byName["B models with a price row"]; i.Status != itemGap || i.Number == nil || *i.Number != 1 {
		t.Errorf("price row item %+v", i)
	}
	if i := byName["A1 assistant lines accounted"]; i.Status != itemOK {
		t.Errorf("lines item %+v", i)
	}
}

func TestEstimateCLIMalformedTranscriptLinesAreCoverageGaps(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		t.Run(fmt.Sprintf("with-assistant=%v", mixed), func(t *testing.T) {
			a := reportState(t, nil, float64(valueT0.Add(time.Hour).Unix()))
			lines := []string{"{malformed"}
			if mixed {
				lines = append(lines, stepLine("priced", "m", valueT0, nil))
			}
			stepsRoot(t, lines, nil)
			var out, errOut bytes.Buffer
			if code := a.run([]string{"estimate", "--json"}, nil, &out, &errOut); code != 0 {
				t.Fatalf("estimate exited %d: %s", code, &errOut)
			}
			var rep estimateReport
			if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
				t.Fatal(err)
			}
			if rep.Acceptance.Coverage.UnparsedLines != 1 {
				t.Fatalf("malformed-line coverage = %+v", rep.Acceptance.Coverage)
			}
			for _, item := range rep.Acceptance.Items {
				if item.Name == "A1 assistant lines accounted" {
					if item.Status != itemGap || item.Number == nil || *item.Number != 1 || !strings.Contains(item.Detail, "1 unparsed lines") {
						t.Fatalf("malformed transcript line was accounted: %+v", item)
					}
					return
				}
			}
			t.Fatal("assistant-line coverage item missing")
		})
	}
}

func TestEstimateCLIUnknownModelsArePriceCoverageGaps(t *testing.T) {
	for _, scenario := range []string{"scalar unknown", "unknown advisor", "unknown parent with named child", "named iterations"} {
		t.Run(scenario, func(t *testing.T) {
			a := reportState(t, nil, float64(valueT0.Add(time.Hour).Unix()))
			line := stepLine("priced", "", valueT0, nil)
			if scenario != "scalar unknown" {
				model, usage := "m", advisorUsage(661)
				iterations := usage["iterations"].([]map[string]any)
				iterations[1]["model"] = "m"
				if scenario == "unknown advisor" {
					delete(iterations[1], "model")
				}
				if scenario == "unknown parent with named child" {
					model = ""
				}
				line = stepLine("priced", model, valueT0, map[string]any{"message": map[string]any{
					"id": "priced", "model": model, "usage": usage}})
			}
			stepsRoot(t, []string{line}, nil)
			var out, errOut bytes.Buffer
			if code := a.run([]string{"estimate", "--json"}, nil, &out, &errOut); code != 0 {
				t.Fatalf("estimate exited %d: %s", code, &errOut)
			}
			var rep estimateReport
			if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
				t.Fatal(err)
			}
			want := itemGap
			missing := []string{"(unknown model)"}
			if scenario == "named iterations" {
				want, missing = itemOK, []string{}
			}
			if !slices.Equal(rep.Acceptance.Accuracy.NoRow, missing) {
				t.Fatalf("models without price rows = %v, want %v", rep.Acceptance.Accuracy.NoRow, missing)
			}
			if scenario != "scalar unknown" {
				if len(rep.Acceptance.Accuracy.Rows) != 1 || rep.Acceptance.Accuracy.Rows[0].Model != "m" {
					t.Fatalf("named model price row lost: %+v", rep.Acceptance.Accuracy.Rows)
				}
				priced := false
				for _, model := range rep.Acceptance.Accuracy.Models {
					priced = priced || model.Model == "m" && model.Priced == 1 && model.USD > 0
				}
				if !priced {
					t.Fatalf("named model usage lost: %+v", rep.Acceptance.Accuracy.Models)
				}
			}
			seen := 0
			for _, item := range rep.Acceptance.Items {
				if item.Name == "B steps priced" || item.Name == "B models with a price row" {
					seen++
					if item.Status != want || want == itemGap && (item.Number == nil || *item.Number != 1) {
						t.Errorf("model coverage = %+v, want %s", item, want)
					}
				}
			}
			if seen != 2 {
				t.Fatalf("model coverage items = %d, want 2", seen)
			}
		})
	}
}

// TestEstimateCLIRefreshWritesTheCache: --refresh writes estimate.json and
// --json prints the same payload.
func TestEstimateCLIRefreshWritesTheCache(t *testing.T) {
	a := reportState(t, nil, 1.7e9)
	var out, errOut bytes.Buffer
	if code := a.run([]string{"estimate", "--refresh", "--json"}, nil, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var printed, cached estimateReport
	if err := json.Unmarshal(out.Bytes(), &printed); err != nil {
		t.Fatal(err)
	}
	if err := readJSON(a.estimatePath(), &cached); err != nil {
		t.Fatal(err)
	}
	if !printed.Generated.Equal(cached.Generated) || cached.Waiting == nil {
		t.Errorf("printed %v, cached %+v", printed.Generated, cached.Waiting)
	}
	out.Reset()
	if code := a.run([]string{"estimate"}, nil, &out, &errOut); code != 0 || !strings.Contains(out.String(), "unknown") {
		t.Errorf("table exit %d:\n%s", code, out.String())
	}
	if code := a.run([]string{"estimate", "--bogus"}, nil, &out, &errOut); code == 0 {
		t.Error("bad arguments accepted")
	}
}

func TestPrintEstimateRepeatedLookIntervals(t *testing.T) {
	dollars := scoreRange{Low: -12.3456, High: 3.125}
	acceptance := scoreRange{Low: -.125, High: .0325}
	const dollarLine = "Capped policy effect: -12.3456 to 3.1250 USD per cluster."
	const acceptanceLine = "Cohort acceptance, enabled minus off: -12.50 to 3.25 percentage points (6 incomplete cohorts)."
	for _, tt := range []struct {
		name                       string
		dollars, acceptance        scoreRange
		wantDollar, wantAcceptance string
	}{
		{"no conflict", dollars, acceptance, dollarLine, acceptanceLine},
		{"capped effect conflict", scoreRange{Low: -50, High: 50, EmptyIntersection: true}, acceptance,
			"Capped policy effect: -50.0000 to 50.0000 USD per cluster (bounds conflict; showing full range).", acceptanceLine},
		{"acceptance conflict", dollars, scoreRange{Low: -1, High: 1, EmptyIntersection: true}, dollarLine,
			"Cohort acceptance, enabled minus off: -100.00 to 100.00 percentage points (6 incomplete cohorts) (bounds conflict; showing full range)."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rep := estimateReport{Continuous: continuousReport{
				Limit:      100,
				Net:        &trialResult{Low: -4, High: 7, Radius: 2, Gaps: 3, Sequence: &tt.dollars},
				Acceptance: &acceptanceContrast{Gaps: 6, Sequence: tt.acceptance},
			}}
			var out bytes.Buffer
			if err := printEstimate(&out, rep); err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(out.String(), "\n")
			for _, want := range []string{tt.wantDollar, tt.wantAcceptance,
				"Exploratory policy contrast (USD per cluster, capped at 100.00): -4.0000 to 7.0000 before sampling uncertainty; fixed-look 95% radius 2.0000, 3 incomplete. Not a trusted N.",
			} {
				if !slices.Contains(lines, want) {
					t.Errorf("missing line %q in:\n%s", want, out.String())
				}
			}
		})
	}
}

// TestSettleRefreshesTheCacheAfterOutcomes: the detached settle run rewrites
// estimate.json only when it wrote an outcome.
func TestSettleRefreshesTheCacheAfterOutcomes(t *testing.T) {
	a := reportState(t, nil, 1.7e9)
	acceptance := settleRun{rows: []map[string]any{{"event": "acceptance_checked"}}}
	if err := a.refreshAfterSettle(acceptance, quickReportOptions()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.estimatePath()); !os.IsNotExist(err) {
		t.Fatalf("cache written without an outcome: %v", err)
	}
	for _, event := range []string{"outcome_settled", unansweredEvent} {
		_ = os.Remove(a.estimatePath())
		if err := a.refreshAfterSettle(settleRun{rows: []map[string]any{{"event": event}}}, quickReportOptions()); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(a.estimatePath()); err != nil {
			t.Fatalf("cache not written after %s: %v", event, err)
		}
	}
}

func TestDashboardStaleEstimateKeepsNumbersWithoutCurrentTrust(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stale bool
		mean  float64
	}{
		{"current saving", false, 1.25},
		{"current costing", false, -.5},
		{"stale saving", true, 1.25},
		{"stale costing", true, -.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testAgentsDir(t)
			a := reportState(t, nil, 1.7e9)
			rep, err := a.buildEstimate(quickReportOptions())
			if err != nil {
				t.Fatal(err)
			}
			lo, hi := tc.mean-1, tc.mean+1
			number := reportNumber{Mean: &tc.mean, Lo: &lo, Hi: &hi, Status: statusTrusted, BlockedBy: []string{}}
			rep.System = reportSystem{
				N: number, Gross: number, HoldoutMean: number, NonHoldoutMean: number, Spend: number,
				Status: statusTrusted, BlockedBy: []string{}}
			rep.Rules = []reportRule{{Rule: "mind/prompt",
				G: number, C: number, U: number, Learning: number, UtilityPerWake: number, Status: statusTrusted, BlockedBy: []string{}}}
			if tc.stale {
				checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), map[string]any{
					"event": "outcome_settled", "kind": "system_cost", "cluster": "c", "status": statusComplete, "usd": 1})
			}
			if err := writeJSON(a.estimatePath(), rep); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(a.estimatePath())
			if err != nil {
				t.Fatal(err)
			}
			response := dashboardHTTPRequest(dashboardTestHandler(t, a, "127.0.0.1", "7843"), "GET", "/data.json", "localhost:7843", "")
			var body struct {
				Estimate cachedEstimate `json:"estimate"`
			}
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Estimate.Report == nil {
				t.Fatalf("dashboard response %d: %s", response.Code, response.Body)
			}
			wantCache, wantStatus := "current", statusTrusted
			if tc.stale {
				wantCache, wantStatus = "stale", statusUnknown
			}
			got := body.Estimate.Report
			if body.Estimate.Cache != wantCache || got.System.Status != wantStatus || len(got.Rules) != 1 || got.Rules[0].Status != wantStatus {
				t.Fatalf("cache %s, system %+v, rules %+v", body.Estimate.Cache, got.System, got.Rules)
			}
			rule := got.Rules[0]
			for _, n := range []reportNumber{got.System.N, got.System.Gross, got.System.HoldoutMean, got.System.NonHoldoutMean,
				got.System.Spend, rule.G, rule.C, rule.U, rule.Learning, rule.UtilityPerWake} {
				if n.Status != wantStatus || n.Mean == nil || *n.Mean != tc.mean || n.Lo == nil || *n.Lo != lo || n.Hi == nil || *n.Hi != hi {
					t.Errorf("quantity %+v lost its historical values or has wrong trust status", n)
				}
				if tc.stale && !strings.Contains(strings.Join(n.BlockedBy, "; "), body.Estimate.Reason) {
					t.Errorf("stale quantity has no cache blocker: %+v", n)
				}
			}
			after, err := os.ReadFile(a.estimatePath())
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("request changed the persisted estimate: %v", err)
			}
		})
	}
}

func TestDashboardCachedThinSpendHidesHistoricalNumbersWithoutWriting(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprintf("stale=%t", stale), func(t *testing.T) {
			testAgentsDir(t)
			a := reportState(t, nil, 1.7e9)
			rep, err := a.buildEstimate(quickReportOptions())
			if err != nil {
				t.Fatal(err)
			}
			mean, lo, hi := 1.25, .25, 2.25
			number := reportNumber{Mean: &mean, Lo: &lo, Hi: &hi, Status: statusTrusted, BlockedBy: []string{}}
			rep.System = reportSystem{N: number, Spend: number, Gross: number, Status: statusTrusted, BlockedBy: []string{}}
			rep.Rules = []reportRule{{Rule: "mind/prompt", G: number, C: number, U: number, UtilityPerWake: number,
				Status: statusTrusted, BlockedBy: []string{}}}
			rep.Checks = []checkResult{
				{Name: "spend support", Scope: "system", Status: checkNotShown, Reason: "thin system spend", Blocks: []string{"N"}},
				{Name: "spend support", Scope: "mind/prompt", Status: checkNotShown, Reason: "thin rule spend", Blocks: []string{"U/mind/prompt"}},
			}
			if stale {
				rep.Inputs = "previous-report-algorithm"
			}
			if err := writeJSON(a.estimatePath(), rep); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(a.estimatePath())
			if err != nil {
				t.Fatal(err)
			}
			response := dashboardHTTPRequest(dashboardTestHandler(t, a, "127.0.0.1", "7843"), "GET", "/data.json", "localhost:7843", "")
			var body struct {
				Estimate cachedEstimate `json:"estimate"`
			}
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Estimate.Report == nil {
				t.Fatalf("dashboard response %d: %s", response.Code, response.Body)
			}
			got := body.Estimate.Report
			wantCache, wantGrossStatus, wantBlockers := "current", statusTrusted, 1
			if stale {
				wantCache, wantGrossStatus, wantBlockers = "stale", statusUnknown, 2
			}
			if body.Estimate.Cache != wantCache || len(got.Rules) != 1 || got.System.Status != statusUnknown || got.Rules[0].Status != statusUnknown {
				t.Fatalf("cache retained thin aggregate trust: %+v", body.Estimate)
			}
			rule := got.Rules[0]
			for _, quantity := range []struct {
				number reportNumber
				reason string
			}{{got.System.N, "thin system spend"}, {got.System.Spend, "thin system spend"},
				{rule.C, "thin rule spend"}, {rule.U, "thin rule spend"}, {rule.UtilityPerWake, "thin rule spend"}} {
				n := quantity.number
				if n.Mean != nil || n.Lo != nil || n.Hi != nil || n.Status != statusUnknown || n.Reason != quantity.reason || len(n.BlockedBy) != wantBlockers {
					t.Errorf("cached thin quantity remained visible: %+v", n)
				}
			}
			if !slices.Equal(got.System.BlockedBy, got.System.N.BlockedBy) || !slices.Equal(rule.BlockedBy, rule.U.BlockedBy) {
				t.Errorf("aggregate blockers differ from hidden quantity: system %+v, rule %+v", got.System, rule)
			}
			for _, n := range []reportNumber{got.System.Gross, rule.G} {
				if n.Mean == nil || *n.Mean != mean || n.Lo == nil || *n.Lo != lo || n.Hi == nil || *n.Hi != hi || n.Status != wantGrossStatus {
					t.Errorf("spend support changed cached gross saving: %+v", n)
				}
			}
			after, err := os.ReadFile(a.estimatePath())
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("request changed the persisted estimate: %v", err)
			}
		})
	}
}

func TestEstimateCacheTracksSettledInputsAndPreservesReasons(t *testing.T) {
	a := reportState(t, nil, 1.7e9)
	ledger := filepath.Join(a.state, "ledger.jsonl")
	checkinRows(t, ledger, map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": "c", "status": statusComplete, "usd": 1})
	rep, err := a.buildEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	rep.Checks = []checkResult{{Name: "audit", Status: checkPass, Blocks: []string{allDecisions}}}
	mean, lo, hi := 1.25, .25, 2.25
	rep.Rules = []reportRule{{Rule: "mind/prompt", Status: statusTrusted, BlockedBy: []string{"rule summary blocker"}, Reason: "rule summary reason"}}
	rep.System.Status, rep.System.BlockedBy = statusUnknown, []string{"system summary blocker"}
	numbers := func(r *estimateReport) []*reportNumber {
		return []*reportNumber{&r.System.N, &r.System.Gross, &r.System.HoldoutMean, &r.System.NonHoldoutMean, &r.System.Spend,
			&r.Rules[0].G, &r.Rules[0].C, &r.Rules[0].U, &r.Rules[0].Learning, &r.Rules[0].UtilityPerWake}
	}
	names := []string{"net", "gross", "holdout", "non-holdout", "spend", "gain", "cost", "utility", "learning", "per wake"}
	for i, n := range numbers(&rep) {
		*n = reportNumber{Mean: &mean, Lo: &lo, Hi: &hi, Status: statusTrusted,
			BlockedBy: []string{names[i] + " blocker"}, Reason: names[i] + " reason"}
	}
	rep.System.Spend.Status, rep.Rules[0].Learning.Status = statusUnknown, statusUnknown
	if err := writeJSON(a.estimatePath(), rep); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(a.estimatePath())
	if err != nil {
		t.Fatal(err)
	}
	check := func(stale bool) {
		t.Helper()
		cached := a.cachedEstimate()
		wantCache := "current"
		if stale {
			wantCache = "stale"
		}
		if cached.Cache != wantCache || cached.Report == nil {
			t.Fatalf("cache = %+v, want %s", cached, wantCache)
		}
		got := cached.Report
		for i, original := range numbers(&rep) {
			n := numbers(got)[i]
			wantStatus, wantBlockers := original.Status, slices.Clone(original.BlockedBy)
			if stale {
				wantStatus = statusUnknown
				wantBlockers = append(wantBlockers, "estimate cache is stale: "+cached.Reason)
			}
			if n.Status != wantStatus || n.Reason != original.Reason || !slices.Equal(n.BlockedBy, wantBlockers) ||
				n.Mean == nil || *n.Mean != mean || n.Lo == nil || *n.Lo != lo || n.Hi == nil || *n.Hi != hi {
				t.Errorf("%s lost values or independent trust reasons: %+v", names[i], n)
			}
		}
		wantSystem, wantRule := slices.Clone(rep.System.BlockedBy), slices.Clone(rep.Rules[0].BlockedBy)
		wantRuleStatus := statusTrusted
		if stale {
			wantSystem = append(wantSystem, "estimate cache is stale: "+cached.Reason)
			wantRule = append(wantRule, "estimate cache is stale: "+cached.Reason)
			wantRuleStatus = statusUnknown
		}
		if got.System.Status != statusUnknown || !slices.Equal(got.System.BlockedBy, wantSystem) ||
			got.Rules[0].Status != wantRuleStatus || !slices.Equal(got.Rules[0].BlockedBy, wantRule) || got.Rules[0].Reason != rep.Rules[0].Reason {
			t.Errorf("summary lost independent trust reasons: system %+v, rule %+v", got.System, got.Rules[0])
		}
		if got.Model != rep.Model || got.Inputs != rep.Inputs || !got.Generated.Equal(rep.Generated) {
			t.Error("cache read changed historical model metadata")
		}
		after, err := os.ReadFile(a.estimatePath())
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("cache read changed the persisted estimate: %v", err)
		}
	}
	check(false)
	for _, event := range []string{"segment_started", "task_started", "acceptance_checked"} {
		checkinRows(t, ledger, map[string]any{"event": event, "cluster": "c", "task": "t", "accepted": true})
		check(false)
	}
	if err := writeJSON(filepath.Join(a.state, experimentFile), experiment{Period: 1}); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := os.Remove(filepath.Join(a.state, experimentFile)); err != nil {
		t.Fatal(err)
	}
	check(false)
	checkinRows(t, ledger, map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": "c", "status": statusComplete, "usd": 2})
	check(true)
}

func TestEstimateCacheCannotTrustUnreadableInputs(t *testing.T) {
	for _, name := range []string{experimentFile, "ledger.jsonl"} {
		t.Run(name, func(t *testing.T) {
			a := reportState(t, nil, 1.7e9)
			rep, err := a.buildEstimate(quickReportOptions())
			if err != nil {
				t.Fatal(err)
			}
			rep.System.Status, rep.System.N.Status = statusTrusted, statusTrusted
			if err := writeJSON(a.estimatePath(), rep); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(a.state, name)
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			cached := a.cachedEstimate()
			if cached.Cache != "stale" || !strings.Contains(cached.Reason, name) || cached.Report == nil ||
				cached.Report.System.Status != statusUnknown || cached.Report.System.N.Status != statusUnknown {
				t.Fatalf("unreadable inputs retained trust: %+v", cached)
			}
		})
	}
}

func TestEstimateCacheTracksCheckInputsWithoutModelChanges(t *testing.T) {
	for _, tc := range []struct {
		name string
		row  map[string]any
	}{
		{"eligibility", map[string]any{"event": "rule_eligible", "cluster": "c", "agent": "mind", "stimulus": "prompt", "withhold_p": .3}},
		{"assignment", map[string]any{"event": "cluster_started", "cluster": "c", "holdout_p": .2}},
		{"placebo evidence", map[string]any{"pre_usd": 2}},
		{"later-work evidence", map[string]any{"later_tasks": 3}},
		{"cohort evidence", map[string]any{"cohort_usd": 4}},
		{"learning cost", map[string]any{"learning_usd": 5}},
		{"missing-task evidence", map[string]any{"kind": "rule_acceptance", "missing_tasks": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := reportState(t, nil, 1.7e9)
			ledger := filepath.Join(a.state, "ledger.jsonl")
			outcome := map[string]any{"event": "outcome_settled", "kind": "rule_cost", "cluster": "c",
				"agent": "mind", "stimulus": "prompt", "status": statusComplete, "usd": 1}
			checkinRows(t, ledger, outcome)
			rep, err := a.refreshEstimate(quickReportOptions())
			if err != nil {
				t.Fatal(err)
			}
			if _, event := tc.row["event"]; event {
				checkinRows(t, ledger, tc.row)
			} else {
				for key, value := range tc.row {
					outcome[key] = value
				}
				checkinRows(t, ledger, outcome)
			}
			rows, err := a.settleLedger()
			if err != nil {
				t.Fatal(err)
			}
			if hashModelInputs(settledOutcomes(rows), 0) != rep.Model.InputsHash {
				t.Fatal("fixture changed model inputs instead of only report inputs")
			}
			if cached := a.cachedEstimate(); cached.Cache != "stale" || cached.Report == nil {
				t.Fatalf("changed %s retained current report: %+v", tc.name, cached)
			}
		})
	}
}

func TestEstimateCacheTracksReplayedMeasuredWindows(t *testing.T) {
	f := newSettleFixture(t)
	f.clock = settleT + day
	c := clusterID("s1", 1, settleT)
	f.rows(map[string]any{"event": "period_started", "period": 1, "at": settleT},
		segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT, "s1"), taskSeen(taskA, "s1", 1, settleT),
		map[string]any{"event": "cluster_started", "cluster": c, "at": settleT, "learning": true},
		map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": c, "status": statusComplete, "usd": 1})
	f.step("s1", "", "one", settleT+100, "feat/a", 1, "m")
	f.flush()
	before, err := f.a.refreshEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	share := func(rep estimateReport) float64 {
		t.Helper()
		for _, check := range rep.Checks {
			if check.Name == "cluster size" {
				if value, ok := check.Evidence["unmeasured spend share"]; ok {
					return value
				}
			}
		}
		t.Fatal("unmeasured spend share was not measured")
		return 0
	}
	if got := share(before); got != 0 {
		t.Fatalf("initial measured spend share = %v", got)
	}
	f.rows(map[string]any{"event": "learning_switched", "on": false, "at": settleT + 50})
	if cached := f.a.cachedEstimate(); cached.Cache != "stale" {
		t.Fatalf("changed replayed window retained current report: %+v", cached)
	}
	after, err := f.a.buildEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	if after.Model.InputsHash != before.Model.InputsHash || share(after) != 1 {
		t.Fatalf("window change did not alter coverage independently of the model: before %+v, after %+v", before.Model, after.Model)
	}
}

func TestEstimateCacheIgnoresUnrelatedAndFutureSessionRows(t *testing.T) {
	f := newSettleFixture(t)
	f.clock = settleT + day
	c := clusterID("s1", 1, settleT)
	f.rows(map[string]any{"event": "period_started", "period": 1, "at": settleT},
		segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT, "s1"), taskSeen(taskA, "s1", 1, settleT),
		map[string]any{"event": "cluster_started", "cluster": c, "at": settleT, "learning": true},
		map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": c, "status": statusComplete, "usd": 1})
	f.step("s1", "", "one", settleT+100, "feat/a", 1, "m")
	f.flush()
	before, err := f.a.refreshEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	futureCluster := clusterID("s2", 1, f.clock+1)
	for _, row := range []map[string]any{
		segmentStarted("s2", 1, f.clock),
		taskStarted("other-task", "feat/other", f.clock, "s2"),
		{"event": "cluster_started", "cluster": futureCluster, "at": f.clock + 1, "learning": true},
		{"event": "task_seen", "task": "other-task", "session": "s2", "segment": 1, "cluster": futureCluster, "at": f.clock + 1},
		{"event": "rule_eligible", "cluster": futureCluster, "agent": "ma", "stimulus": "saa", "period": 1, "at": f.clock + 2},
		{"event": "acceptance_checked", "task": "other-task", "accepted": true, "at": f.clock},
		segmentStarted("s1", 2, f.clock+10),
		taskStarted("future-task", "feat/future", f.clock+10, "s1"),
		{"event": "acceptance_checked", "task": "future-task", "accepted": true, "at": f.clock + 10},
		taskSeen(taskA, "s1", 2, f.clock+10),
		{"event": "learning_switched", "on": false, "at": f.clock + 20},
	} {
		f.rows(row)
		if cached := f.a.cachedEstimate(); cached.Cache != "current" {
			t.Fatalf("unrelated %s changed report trust inputs: %+v", row["event"], cached)
		}
	}
	after, err := f.a.buildEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	if before.Model.InputsHash != after.Model.InputsHash || !slices.Equal(before.Acceptance.Coverage.StepBuckets, after.Acceptance.Coverage.StepBuckets) {
		t.Fatalf("routine future rows changed historical coverage: before %+v, after %+v", before.Acceptance.Coverage, after.Acceptance.Coverage)
	}
}

func TestEstimateCacheTracksRecordingCoverageChanges(t *testing.T) {
	f := newSettleFixture(t)
	f.clock = settleT + day
	c := clusterID("s1", 1, settleT)
	f.rows(map[string]any{"event": "period_started", "period": 1, "at": settleT},
		segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT, "s1"), taskSeen(taskA, "s1", 1, settleT),
		map[string]any{"event": "cluster_started", "cluster": c, "at": settleT, "learning": true},
		map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": c, "status": statusComplete, "usd": 1})
	f.step("s1", "", "measured", settleT+100, "feat/a", 1, "m")
	f.files[filepath.Join(f.root, "p", "s2.jsonl")] = []string{stepLine("", "m", dashboardTime(settleT+20), nil)}
	f.flush()
	before, err := f.a.refreshEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	f.rows(segmentStarted("s2", 1, settleT+50))
	if cached := f.a.cachedEstimate(); cached.Cache != "stale" {
		t.Fatalf("changed recording coverage retained current trust: %+v", cached)
	}
	after, err := f.a.buildEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	if before.Model.InputsHash != after.Model.InputsHash || !slices.Equal(before.Acceptance.Coverage.StepBuckets, after.Acceptance.Coverage.StepBuckets) {
		t.Fatal("fixture changed model inputs or step buckets instead of only gap relevance")
	}
	for i, rep := range []estimateReport{before, after} {
		found := false
		for _, check := range rep.Checks {
			if check.Name == "cluster size" {
				found = true
				share, known := check.Evidence["unmeasured spend share"]
				if known != (i == 1) || share != 0 {
					t.Errorf("recording coverage spend share = %v, known %v, inputs %s", share, known, rep.Inputs)
				}
			}
		}
		if !found {
			t.Fatal("cluster-size check missing")
		}
	}
}

func TestEstimateCacheTracksFutureAssignmentOfHistoricalSegment(t *testing.T) {
	f := newSettleFixture(t)
	f.clock = settleT + day
	c := clusterID("s1", 1, settleT)
	f.rows(map[string]any{"event": "period_started", "period": 1, "at": settleT},
		segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT, "s1"), taskSeen(taskA, "s1", 1, settleT),
		map[string]any{"event": "cluster_started", "cluster": c, "at": settleT, "learning": true},
		segmentStarted("s2", 1, settleT),
		map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": c, "status": statusComplete, "usd": 1})
	f.step("s1", "", "one", settleT+100, "feat/a", 1, "m")
	f.step("s2", "", "two", settleT+100, "feat/a", 1, "m")
	f.flush()
	before, err := f.a.refreshEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	seen := taskSeen(taskA, "s2", 1, f.clock+10)
	seen["cluster"] = c
	f.rows(seen)
	if cached := f.a.cachedEstimate(); cached.Cache != "stale" {
		t.Fatalf("historical segment reassignment retained current trust: %+v", cached)
	}
	after, err := f.a.buildEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	share := func(rep estimateReport) float64 {
		t.Helper()
		for _, check := range rep.Checks {
			if check.Name == "cluster size" {
				if value, ok := check.Evidence["unmeasured spend share"]; ok {
					return value
				}
			}
		}
		t.Fatal("unmeasured spend share was not measured")
		return 0
	}
	if before.Model.InputsHash != after.Model.InputsHash || share(before) != .5 || share(after) != 0 {
		t.Fatalf("assignment did not change historical coverage independently: before %+v, after %+v", before.Acceptance.Coverage, after.Acceptance.Coverage)
	}
}

func TestEstimateCacheTracksEffectiveExperimentSettings(t *testing.T) {
	for _, name := range []string{"holdout_p", "withhold_p", "admission_hours", "horizon_days", "period_days", "learning"} {
		t.Run(name, func(t *testing.T) {
			a := reportState(t, nil, 1.7e9)
			if _, err := a.refreshEstimate(quickReportOptions()); err != nil {
				t.Fatal(err)
			}
			path, change := filepath.Join(a.state, experimentOverride), any(map[string]any{"settings": map[string]float64{name: .25}})
			if name == "learning" {
				path, change = filepath.Join(a.state, experimentFile), experiment{Learning: true}
			}
			if err := writeJSON(path, change); err != nil {
				t.Fatal(err)
			}
			if cached := a.cachedEstimate(); cached.Cache != "stale" {
				t.Fatalf("changed %s retained current report: %+v", name, cached)
			}
		})
	}
}

func TestEstimateCacheTracksUtilityPerWakeInputs(t *testing.T) {
	for _, source := range []string{"ledger", "persisted"} {
		t.Run(source, func(t *testing.T) {
			f := newSettleFixture(t)
			f.clock = settleT + day
			c := clusterID("s1", 1, settleT)
			f.rows(map[string]any{"event": "period_started", "period": 1, "at": settleT},
				segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT, "s1"), taskSeen(taskA, "s1", 1, settleT),
				map[string]any{"event": "cluster_started", "cluster": c, "at": settleT, "learning": true},
				map[string]any{"event": "outcome_settled", "kind": "rule_cost", "cluster": c, "agent": "mind", "stimulus": "prompt", "window": []float64{settleT, settleT + 2*day}, "status": statusComplete, "usd": 1},
				map[string]any{"event": "started", "job": "first", "cluster": c, "session": "s1", "agent": "mind", "stimulus": "prompt", "at": settleT + 100})
			fit := &modelFit{drawSet: drawSet{Draws: map[string][]float64{"U/mind/prompt": {12, 12, 12}}}}
			checks := []checkResult{{Name: "audit", Status: checkPass, Blocks: []string{allDecisions}}}
			rule := func() reportRule {
				t.Helper()
				rows, err := f.a.settleLedger()
				if err != nil {
					t.Fatal(err)
				}
				x := newSettleIndex(settleInput{rows: rows, set: defaultClusterSettings, state: f.a.state})
				return reportRulesOf(settledOutcomes(rows), rows, x, fit, checks, "", 1)[0]
			}
			rep, err := f.a.buildEstimate(quickReportOptions())
			if err != nil {
				t.Fatal(err)
			}
			rep.Rules = []reportRule{rule()}
			rep.Checks = checks // the hand-set utility stands for a report whose spend support passed
			if rep.Rules[0].Wakes != 1 || rep.Rules[0].UtilityPerWake.Mean == nil || *rep.Rules[0].UtilityPerWake.Mean != 12 || rep.Rules[0].UtilityPerWake.Status != statusTrusted {
				t.Fatalf("initial per-wake utility = %+v", rep.Rules[0])
			}
			if err := writeJSON(f.a.estimatePath(), rep); err != nil {
				t.Fatal(err)
			}
			add := func(id, agent string) {
				t.Helper()
				if source == "ledger" {
					f.rows(map[string]any{"event": "started", "job": id, "cluster": c, "session": "s1", "agent": agent, "stimulus": "prompt", "at": f.clock + 10})
				} else {
					if err := f.a.writeState(filepath.Join(f.a.state, "runs", id, "job.json"), job{ID: id, Session: "s1", Agent: agent, Stimulus: "prompt", Cluster: c, Created: f.clock + 10}); err != nil {
						t.Fatal(err)
					}
					if cached := f.a.cachedEstimate(); cached.Cache != "current" {
						t.Fatalf("unlaunched saved job changed wake inputs: %+v", cached)
					}
					f.rows(map[string]any{"event": "utility_attempt_started", "phase": "judge", "job": id, "attempt_id": id, "at": f.clock + 10})
				}
			}
			f.rows(map[string]any{"event": "started", "job": "failed", "cluster": c, "session": "s1", "agent": "mind", "stimulus": "prompt", "at": f.clock + 10},
				map[string]any{"event": "finished", "job": "failed", "cause": "launch_failed", "woke": false, "at": f.clock + 10})
			if got := rule(); got.Wakes != 1 {
				t.Fatalf("failed launch counted as a wake: %+v", got)
			}
			add("unrelated", "other")
			if cached := f.a.cachedEstimate(); cached.Cache != "current" {
				t.Fatalf("unrelated job changed per-wake inputs: %+v", cached)
			}
			add("second", "mind")
			cached := f.a.cachedEstimate()
			if cached.Cache != "stale" || cached.Report == nil || cached.Report.Rules[0].UtilityPerWake.Status != statusUnknown ||
				cached.Report.Rules[0].UtilityPerWake.Mean == nil || *cached.Report.Rules[0].UtilityPerWake.Mean != 12 {
				t.Fatalf("changed wake count retained current trust or lost historical value: %+v", cached)
			}
			if got := rule(); got.Wakes != 2 || got.UtilityPerWake.Mean == nil || *got.UtilityPerWake.Mean != 6 || got.UtilityPerWake.Status != statusTrusted {
				t.Fatalf("new wake did not change per-wake utility: %+v", got)
			}
		})
	}
}

func TestEstimateCacheTracksTranscriptAndPriceSources(t *testing.T) {
	for _, name := range []string{"main contents", "subagent added", "transcript removed", "transcript directory unreadable", "price mtime", "price removed", "price selection"} {
		t.Run(name, func(t *testing.T) {
			a := reportState(t, nil, 1.7e9)
			root := stepsRoot(t, []string{stepLine("main", "m", time.Unix(1_700_000_000, 0), nil)}, nil)
			t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", root)
			if _, err := a.refreshEstimate(quickReportOptions()); err != nil {
				t.Fatal(err)
			}
			if cached := a.cachedEstimate(); cached.Cache != "current" {
				t.Fatalf("unchanged sources are stale: %+v", cached)
			}
			main := filepath.Join(root, "p", "s1.jsonl")
			switch name {
			case "main contents":
				contractFile(t, main, stepLine("changed", "unlisted", time.Unix(1_699_999_999, 0), nil)+"\n")
			case "price mtime":
				path := os.Getenv("SUBCONSCIOUS_PRICE_CARD")
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				later := info.ModTime().Add(time.Second)
				if err := os.Chtimes(path, later, later); err != nil {
					t.Fatal(err)
				}
			case "subagent added":
				contractFile(t, filepath.Join(root, "p", "s1", "subagents", "agent-new.jsonl"), subagentLine("sub", "m", time.Unix(1_700_000_000, 0)))
			case "transcript removed", "price removed":
				path := main
				if name == "price removed" {
					path = os.Getenv("SUBCONSCIOUS_PRICE_CARD")
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "transcript directory unreadable":
				other := filepath.Join(t.TempDir(), "not-a-directory")
				contractFile(t, other, "unreadable as a directory")
				t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", other)
			case "price selection":
				t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
			}
			if cached := a.cachedEstimate(); cached.Cache != "stale" {
				t.Fatalf("changed %s retained current report: %+v", name, cached)
			}
		})
	}
}

func TestEstimateCacheExpiresOutsideItsReportWindow(t *testing.T) {
	a := reportState(t, nil, 1.7e9)
	rep, err := a.refreshEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	expires := seconds(rep.Generated.Add(rep.Window[1].Sub(rep.Window[0])))
	a.now = func() float64 { return expires - 1 }
	if cached := a.cachedEstimate(); cached.Cache != "current" {
		t.Fatalf("cache expired before its window: %+v", cached)
	}
	a.now = func() float64 { return expires }
	if cached := a.cachedEstimate(); cached.Cache != "stale" || !strings.Contains(cached.Reason, "window") {
		t.Fatalf("expired report remained current: %+v", cached)
	}
}

func TestEstimateGeneratedPreservesFractionalClock(t *testing.T) {
	a := reportState(t, nil, 1_700_000_000.25)
	rep, err := a.buildEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	want := time.Unix(1_700_000_000, 250_000_000).UTC()
	if !rep.Generated.Equal(want) || !rep.Window[1].Equal(want) {
		t.Fatalf("generated %v, window end %v, want %v", rep.Generated, rep.Window[1], want)
	}
}

func TestEstimateAccuracyRequiresIndependentVerification(t *testing.T) {
	a := reportState(t, nil, float64(valueT0.Add(time.Hour).Unix()))
	root := os.Getenv("SUBCONSCIOUS_TRANSCRIPTS")
	var tr transcript
	tr.step("m")
	contractFile(t, filepath.Join(root, "p", "s.jsonl"), tr.text())
	card := filepath.Join(t.TempDir(), "rates.json")
	if err := writeJSON(card, valueBook); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	rep, err := a.buildEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	items := map[string]reportItem{}
	for _, item := range rep.Acceptance.Items {
		items[item.Name] = item
	}
	for _, name := range []string{"B1 provider price rows verified", "B2 billed usage hand-checked", "B3 settled outcomes hand-recomputed"} {
		if item, ok := items[name]; !ok || item.Status != itemNotMeasured || item.Number != nil || item.Detail == "" {
			t.Errorf("%s has no honest verification gap: %+v", name, item)
		}
	}
	for _, name := range []string{"B steps priced", "B models with a price row"} {
		if item := items[name]; item.Status != itemOK {
			t.Errorf("priced coverage counter %s = %+v, want ok", name, item)
		}
	}
}

func TestEstimateCacheIgnoresTranscriptAppendsOutsideReadWindow(t *testing.T) {
	a := reportState(t, nil, 1.7e9)
	root := stepsRoot(t, []string{stepLine("main", "m", time.Unix(1_699_999_999, 0), nil)}, nil)
	if _, err := a.refreshEstimate(quickReportOptions()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "p", "s1.jsonl")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime().Add(time.Second), info.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, at := range []time.Time{time.Unix(1_700_000_060, 0), time.Unix(1_600_000_000, 0)} {
		if _, err := file.WriteString(stepLine(at.String(), "m", at, nil) + "\n"); err != nil {
			t.Fatal(err)
		}
		if cached := a.cachedEstimate(); cached.Cache != "current" {
			t.Fatalf("outside-window append invalidated stored report: %+v", cached)
		}
	}
	for _, added := range []string{filepath.Join(root, "p", "later.jsonl"), filepath.Join(root, "p", "s1", "subagents", "agent-later.jsonl")} {
		contractFile(t, added, stepLine(added, "m", time.Unix(1_700_000_060, 0), nil)+"\n")
		if cached := a.cachedEstimate(); cached.Cache != "current" {
			t.Fatalf("outside-window file invalidated stored report: %+v", cached)
		}
	}
}

func TestEstimateCacheTracksWindowReconciliationSpend(t *testing.T) {
	for _, event := range []string{"finished", "utility_attempt_finished", "inventor_call_finished"} {
		t.Run(event, func(t *testing.T) {
			a := reportState(t, nil, 1.7e9)
			before, err := a.refreshEstimate(quickReportOptions())
			if err != nil {
				t.Fatal(err)
			}
			checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), map[string]any{
				"event": event, "job": "job", "attempt_id": "attempt", "phase": "judge", "at": a.clock() - 10, "priced_calls": bill(.25)})
			if cached := a.cachedEstimate(); cached.Cache != "stale" {
				t.Fatalf("new window spend retained current report: %+v", cached)
			}
			after, err := a.buildEstimate(quickReportOptions())
			if err != nil {
				t.Fatal(err)
			}
			if after.Model.InputsHash != before.Model.InputsHash || after.Acceptance.Coverage.SpendTotal.Count != 1 || after.Acceptance.Coverage.SpendTotal.USD != .25 {
				t.Fatalf("spend did not change independently of model: before %+v, after %+v", before.Acceptance.Coverage, after.Acceptance.Coverage)
			}
		})
	}
}

// The cached estimate is checked against the rows as of its generation. Rows
// of clusters started later are dropped, and a row kept after them must still
// be found by its line.
func TestEstimateCacheReadsRowsKeptAfterDroppedLaterClusters(t *testing.T) {
	f := newSettleFixture(t)
	f.clock = settleT + day
	c := clusterID("s1", 1, settleT)
	f.rows(map[string]any{"event": "period_started", "period": 1, "at": settleT},
		segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT, "s1"), taskSeen(taskA, "s1", 1, settleT),
		map[string]any{"event": "cluster_started", "cluster": c, "at": settleT, "learning": true},
		map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": c, "status": statusComplete, "usd": 1})
	f.step("s1", "", "one", settleT+100, "feat/a", 1, "m")
	f.flush()
	if _, err := f.a.refreshEstimate(quickReportOptions()); err != nil {
		t.Fatal(err)
	}
	later := clusterID("s2", 1, f.clock+1)
	f.rows(segmentStarted("s2", 1, f.clock),
		map[string]any{"event": "cluster_started", "cluster": later, "at": f.clock + 1, "learning": true},
		map[string]any{"event": "task_seen", "task": "other-task", "session": "s2", "segment": 1, "cluster": later, "at": f.clock + 1},
		map[string]any{"event": "rule_eligible", "cluster": later, "agent": "ma", "stimulus": "saa", "period": 1, "at": f.clock + 2})
	f.rows(attempt("judge", "j-later", "k1", f.clock+5, .02)...)
	if cached := f.a.cachedEstimate(); cached.Report == nil {
		t.Fatalf("cached estimate lost its report: %+v", cached)
	}
}

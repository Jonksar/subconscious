package subconscious

// The estimate report of docs/plans/goal-delivery.md "S9": one payload built
// from the live ledger and transcripts, printed by `subconscious estimate` and
// served by the dashboard from its cache, estimate.json. It is an adapter: it
// names the model's draws (estimate.go), the checks (checks.go) and the
// reconciliation (settle.go) for the reader.
//
// Unknown is never 0: a number without a value is null with a reason. A number
// is "trusted" only when it is known and trusted() passes every check that
// blocks it; otherwise it is "unknown" with what blocks it.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

const (
	estimateFile     = "estimate.json"
	estimateDays     = 14 // the report's rolling coverage and pricing window
	statusTrusted    = "trusted"
	statusUnknown    = "unknown"
	itemOK           = "ok"
	itemGap          = "gap"
	itemNotMeasured  = "not yet measurable"
	reasonNoSettled  = "no answered settled clusters yet"
	reasonNoFit      = "no model fit"
	reasonNoRowsSeen = "no ledger rows"
)

// reportNumber is one reported quantity with its 90% interval. Mean is null
// when unknown, with the reason.
type reportNumber struct {
	Mean      *float64 `json:"mean"`
	Lo        *float64 `json:"lo"`
	Hi        *float64 `json:"hi"`
	Status    string   `json:"status"`
	BlockedBy []string `json:"blocked_by"`
	Reason    string   `json:"reason,omitempty"`
}

type reportSystem struct {
	N              reportNumber   `json:"n"`
	Gross          reportNumber   `json:"gross"`            // (1 − h)(holdout − non-holdout mean)
	HoldoutMean    reportNumber   `json:"holdout_mean"`     // observed, complete outcomes
	NonHoldoutMean reportNumber   `json:"non_holdout_mean"` // observed, complete outcomes
	Spend          reportNumber   `json:"mean_spend"`       // S
	H              float64        `json:"h"`
	Clusters       map[string]int `json:"clusters"` // system outcomes by status
	ClustersPerArm map[string]int `json:"clusters_per_arm"`
	OverduePerArm  map[string]int `json:"overdue_per_arm"` // past their window with no cost row
	Status         string         `json:"status"`
	BlockedBy      []string       `json:"blocked_by"`
}

type reportRule struct {
	Rule           string         `json:"rule"`
	SubMind        string         `json:"sub_mind"`
	Stimulus       string         `json:"stimulus"`
	G              reportNumber   `json:"g"`
	C              reportNumber   `json:"c"`
	U              reportNumber   `json:"u"`
	Learning       reportNumber   `json:"learning_cost"`
	UtilityPerWake reportNumber   `json:"utility_per_wake"`
	WakeRatePeriod *int           `json:"wake_rate_period"`
	Clusters       map[string]int `json:"clusters_per_arm"` // eligible clusters with a settled cost outcome
	Wakes          int            `json:"wakes"`
	Status         string         `json:"status"`
	BlockedBy      []string       `json:"blocked_by"`
	Reason         string         `json:"reason,omitempty"`
}

type reportItem struct {
	Name   string   `json:"name"`
	Status string   `json:"status"` // ok, gap, not yet measurable
	Number *float64 `json:"number"` // the gap's size, when a gap
	Detail string   `json:"detail"`
}

type reportBucket struct {
	Name         string  `json:"name"`
	Count        int     `json:"count"`
	UnknownCount int     `json:"unknown_count"`
	USD          float64 `json:"priced_usd"`
}

type reportPriceRow struct {
	Model     string `json:"model"`
	Version   string `json:"version"`
	Effective string `json:"effective"`
}

type reportCoverage struct {
	FilesRead       int            `json:"files_read"`
	MainFiles       int            `json:"main_files"`
	SubagentFiles   int            `json:"subagent_files"`
	Unreadable      []string       `json:"unreadable_files"`
	UnparsedLines   int            `json:"unparsed_lines"`
	AssistantLines  int            `json:"assistant_lines"`
	Steps           int            `json:"steps"`
	Skipped         skipCounts     `json:"skipped"`
	StepBuckets     []reportBucket `json:"step_buckets"`
	StepTotal       reportBucket   `json:"step_total"`
	SpendBuckets    []reportBucket `json:"spend_buckets"`
	SpendTotal      reportBucket   `json:"spend_total"`
	ClosedSettled   int            `json:"closed_clusters_settled"`
	ClosedUnsettled int            `json:"closed_clusters_not_settled"`
	OpenClusters    int            `json:"open_clusters"`
	Error           string         `json:"error,omitempty"`
}

type reportAccuracy struct {
	Models  []modelSpend     `json:"models"`
	Rows    []reportPriceRow `json:"price_rows_in_use"`
	NoRow   []string         `json:"models_without_row"`
	Card    string           `json:"price_card"`
	CardErr string           `json:"price_card_error,omitempty"`
}

type reportAcceptance struct {
	Coverage reportCoverage `json:"coverage"`
	Accuracy reportAccuracy `json:"accuracy"`
	Items    []reportItem   `json:"items"`
}

type reportModel struct {
	Seed        uint64  `json:"seed"`
	InputsHash  string  `json:"inputs_hash"`
	Outcomes    int     `json:"outcomes"`
	Divergences int     `json:"divergences"`
	MaxRhat     float64 `json:"max_rhat"`
	MinBulkESS  float64 `json:"min_bulk_ess"`
	Error       string  `json:"error,omitempty"`
}

type reportExperiment struct {
	Period   int                `json:"period"`
	Started  *time.Time         `json:"started"`
	Learning bool               `json:"learning"`
	Settings experimentSettings `json:"settings"`
}

// reportWaiting is the empty state: what the report waits for.
type reportWaiting struct {
	Reason          string     `json:"reason"`
	ClustersStarted int        `json:"clusters_started"`
	ClustersClosed  int        `json:"clusters_closed"`
	FirstStarted    *time.Time `json:"first_cluster_started"`
	FirstCanClose   *time.Time `json:"first_clusters_can_close"`
}

type estimateReport struct {
	Continuous continuousReport `json:"continuous"`
	Generated  time.Time        `json:"generated"`
	Window     [2]time.Time     `json:"window"`
	Inputs     string           `json:"inputs"`
	Experiment reportExperiment `json:"experiment"`
	Model      reportModel      `json:"model"`
	Waiting    *reportWaiting   `json:"waiting"`
	System     reportSystem     `json:"system"`
	Rules      []reportRule     `json:"rules"`
	Checks     []checkResult    `json:"checks"`
	Acceptance reportAcceptance `json:"acceptance"`
}

// reportOptions are the knobs tests turn down; the defaults are the report's.
type reportOptions struct {
	Days   int
	Model  modelOptions
	Checks checkSettings
}

func defaultReportOptions() reportOptions {
	return reportOptions{Days: estimateDays, Model: defaultModelOptions(), Checks: defaultCheckSettings()}
}

// buildEstimate builds the report from the state directory's ledger and the
// transcripts under the transcript root. It fits the model: never call it in
// an HTTP request.
func (a app) buildEstimate(opts reportOptions) (estimateReport, error) {
	now := a.clock()
	rep := estimateReport{Generated: dashboardTime(now).UTC(), Rules: []reportRule{}, Checks: []checkResult{}}
	from := now - float64(opts.Days)*24*3600
	rep.Window = [2]time.Time{dashboardTime(from).UTC(), rep.Generated}
	exp, err := a.readExperiment()
	if err != nil {
		return rep, err
	}
	rep.Experiment = reportExperiment{Period: exp.Period, Learning: exp.Learning, Settings: exp.Settings}
	if exp.Started > 0 {
		t := time.Unix(int64(exp.Started), 0).UTC()
		rep.Experiment.Started = &t
	}
	rows, err := a.settleLedger()
	if err != nil {
		return rep, err
	}
	in := settleInput{rows: rows, set: exp.clusterSettings(), now: now, state: a.state}
	book, bookErr := readPrices()
	in.book = book
	card, _, _ := priceCardPath()
	rep.Acceptance.Accuracy.Card = card
	if bookErr != nil {
		rep.Acceptance.Accuracy.CardErr = bookErr.Error()
	}
	steps, coverage := readStepsWith(transcriptRoot(), rep.Window[0], time.Unix(int64(now)+1, 0), book)
	in.steps = steps
	in.coverage = &coverage
	x := newSettleIndex(in)
	recon, reconErr := reconcile(x, from, now)
	// The share of spend left unmeasured is taken since the contract's first
	// row: spend from before anything was recorded is not the experiment's.
	since, sinceCoverage, sinceErr, trial := a.contractTrial(x, readStepsWith, from)
	rep.Continuous = trial
	rep.Inputs = a.reportInputs(exp, x, coverage, recon, since, sinceCoverage, rep.Window, bookErr, reconErr, sinceErr, trial)
	rep.Acceptance.Coverage = reportCoverageOf(coverage, recon, reconErr)
	rep.Acceptance.Accuracy.Models = modelTable(steps)
	rep.Acceptance.Accuracy.Rows, rep.Acceptance.Accuracy.NoRow = priceRowsInUse(steps, book)

	outcomes := settledOutcomes(rows)
	cs := opts.Checks
	cs.UnmeasuredShare = unmeasuredShare(sinceCoverage, since, sinceErr)
	var fit *modelFit
	mo := opts.Model
	mo.Holdout = exp.Settings.HoldoutP
	mo.TargetPeriod = exp.Period
	rep.Model = reportModel{Seed: mo.Seed, InputsHash: hashModelInputs(outcomes, mo.TargetPeriod), Outcomes: len(outcomes)}
	if len(outcomes) == 0 {
		rep.Model.Error = reasonNoSettled
	} else if fit, err = fitModel(outcomes, mo); err != nil {
		rep.Model.Error, fit = err.Error(), nil
	} else {
		rep.Model.Divergences, rep.Model.MaxRhat, rep.Model.MinBulkESS = fit.Divergences, fit.MaxRhat, fit.MinBulkESS
	}
	cs.Fit = fit
	cs.Model = mo
	if len(outcomes) > 0 {
		rep.Checks = runChecks(outcomes, rows, cs)
	}
	rep.System = reportSystemOf(outcomes, fit, rep.Checks, rep.Model.Error, exp.Settings.HoldoutP)
	rep.System.OverduePerArm = overduePerArm(x)
	rep.Rules = reportRulesOf(outcomes, rows, x, fit, rep.Checks, rep.Model.Error, mo.Seed)
	if len(outcomes) == 0 {
		rep.Waiting = waitingFor(rows, in.set)
	}
	rep.Acceptance.Items = acceptanceItems(rep.Acceptance, reconErr, len(x.segStarts) > 0)
	return rep, nil
}

// reportQuantity reads a quantity from the fit; why says why it is unknown when
// the fit lacks it. Its status is trusted only when it is known and every check
// blocking quantity passed.
func reportQuantity(fit *modelFit, name string, checks []checkResult, quantity, why string) reportNumber {
	n := reportNumber{Status: statusUnknown, BlockedBy: []string{}}
	if mean, lo, hi, ok := fit.summary(name); ok {
		n.Mean, n.Lo, n.Hi = &mean, &lo, &hi
	} else if fit != nil && fit.Unknown[name] != "" {
		n.Reason = fit.Unknown[name]
	} else {
		n.Reason = why
	}
	return withTrust(n, checks, quantity)
}

func withTrust(n reportNumber, checks []checkResult, quantity string) reportNumber {
	if len(checks) == 0 { // nothing settled: no check has run
		n.BlockedBy = []string{"checks not run: " + reasonNoSettled}
		return n
	}
	ok, by := trusted(checks, quantity)
	if by != nil {
		n.BlockedBy = by
	}
	for _, check := range checks {
		if check.Name == "spend support" && check.Status != checkPass &&
			(slices.Contains(check.Blocks, quantity) || slices.Contains(check.Blocks, allDecisions)) {
			// A number already unknown keeps its own, more specific reason.
			if n.Mean != nil || n.Reason == "" {
				n.Reason = check.Reason
			}
			n.Mean, n.Lo, n.Hi, n.Status = nil, nil, nil, statusUnknown
		}
	}
	if ok && n.Mean != nil {
		n.Status = statusTrusted
	}
	return n
}

// observedMean is a mean of known values with no interval, unknown when there
// are none or any is unknown.
func observedMean(values []apiCost, checks []checkResult, quantity, why string) reportNumber {
	n := reportNumber{Status: statusUnknown, BlockedBy: []string{}}
	if len(values) == 0 {
		n.Reason = why
		return withTrust(n, checks, quantity)
	}
	cost := meanCost(values)
	if !cost.known {
		n.Reason = "a value is unknown"
		return withTrust(n, checks, quantity)
	}
	n.Mean = &cost.usd
	return withTrust(n, checks, quantity)
}

func bootstrapMean(values []apiCost, checks []checkResult, quantity, why string, seed uint64) reportNumber {
	n := observedMean(values, checks, quantity, why)
	if n.Mean == nil {
		return n
	}
	boot := bayesianBootstrap{rng: rand.New(rand.NewPCG(seed, 0x1ea))}
	lo, hi := centralInterval(boot.means(2000, len(values), func(_, i int) float64 { return values[i].usd }), 0.90)
	n.Lo, n.Hi = &lo, &hi
	return n
}

func reportSystemOf(outcomes []clusterOutcome, fit *modelFit, checks []checkResult, fitErr string, h float64) reportSystem {
	s := reportSystem{H: h, Clusters: map[string]int{statusComplete: 0, statusCensored: 0, statusMissing: 0},
		ClustersPerArm: armCounts()}
	var holdout, rest []apiCost
	for _, o := range outcomes {
		if !o.system() {
			continue
		}
		s.Clusters[o.Status]++
		s.ClustersPerArm[armName(o.Holdout)]++
		if o.Status != statusComplete {
			continue
		}
		if o.Holdout {
			holdout = append(holdout, apiCost{usd: o.USD, known: true})
		} else {
			rest = append(rest, apiCost{usd: o.USD, known: true})
		}
	}
	why := fitErr
	if why == "" {
		why = reasonNoFit
	}
	s.N = reportQuantity(fit, "N", checks, "N", why)
	s.Gross = reportQuantity(fit, "N/gross", checks, "N/gross", why)
	s.Spend = reportQuantity(fit, "S", checks, "N", why)
	s.HoldoutMean = observedMean(holdout, checks, "N/gross", "no complete holdout outcome")
	s.NonHoldoutMean = observedMean(rest, checks, "N/gross", "no complete non-holdout outcome")
	s.Status, s.BlockedBy = s.N.Status, s.N.BlockedBy
	return s
}

func armName(holdout bool) string {
	if holdout {
		return "holdout"
	}
	return "non-holdout"
}

func armCounts() map[string]int { return map[string]int{armName(true): 0, armName(false): 0} }

// overduePerArm counts the clusters whose window has ended, at the horizon or at
// an earlier censoring, and that have no cost row, not even a missing one. It reads the assignments themselves, so a
// cluster settlement never reaches still counts. One started while learning
// was off is measured in neither arm.
func overduePerArm(x *settleIndex) map[string]int {
	counts, done := armCounts(), map[string]bool{} // done: has a cost row or is counted
	for _, row := range x.in.rows {
		if row.Event == "outcome_settled" && row.Kind == "system_cost" {
			done[row.Cluster] = true
		}
	}
	for _, row := range x.in.rows {
		if row.Event != "cluster_started" || done[row.Cluster] || row.Learning != nil && !*row.Learning {
			continue
		}
		end := row.At + x.in.set.Horizon
		if c := x.byID[row.Cluster]; c != nil {
			end, _ = x.window(c, c.Started)
		}
		if end <= x.in.now {
			done[row.Cluster] = true
			counts[armName(row.Holdout != nil && *row.Holdout)]++
		}
	}
	return counts
}

type reportWakeRate struct {
	Period, Clusters, Wakes int
}

func reportWakeRates(rows []settleRow, x *settleIndex) map[string]reportWakeRate {
	rates := map[string]reportWakeRate{}
	windows := map[string]map[string][2]float64{}
	unanswered := unansweredOutcomes(rows)
	for _, row := range rows {
		if row.Event != "outcome_settled" || row.Kind != "rule_cost" || row.extra.Status != statusComplete || len(row.extra.Window) != 2 || row.extra.Window[1] <= row.extra.Window[0] ||
			unanswered[outcomeKey(row.Kind, row.Cluster, row.Agent, row.Stimulus)] {
			continue
		}
		rule := row.Agent + "\x00" + row.Stimulus
		rate, exists := rates[rule]
		if !exists || row.Period > rate.Period {
			rates[rule] = reportWakeRate{Period: row.Period}
			windows[rule] = map[string][2]float64{}
		}
		if row.Period == rates[rule].Period {
			windows[rule][row.Cluster] = [2]float64{row.extra.Window[0], row.extra.Window[1]}
		}
	}
	for rule, clusters := range windows {
		rate := rates[rule]
		rate.Clusters = len(clusters)
		rates[rule] = rate
	}
	for _, j := range x.jobs {
		window, settled := windows[j.rule][j.cluster]
		if !j.launchFailed && settled && j.at >= window[0] && j.at < window[1] {
			rate := rates[j.rule]
			rate.Wakes++
			rates[j.rule] = rate
		}
	}
	return rates
}

// reportRulesOf lists every rule with a settled outcome or an eligibility. G
// and the learning cost carry the rule's guards (G/<rule>); C, U and utility
// per wake carry the keep checks too (U/<rule>).
func reportRulesOf(outcomes []clusterOutcome, rows []settleRow, x *settleIndex, fit *modelFit, checks []checkResult, fitErr string, seed uint64) []reportRule {
	type ruleRows struct {
		agent, stimulus string
		clusters        map[string]int
		settled         map[string]bool
		learning        map[string]apiCost
	}
	byRule := map[string]*ruleRows{}
	get := func(agent, stimulus string) *ruleRows {
		name := agent + "/" + stimulus
		if byRule[name] == nil {
			byRule[name] = &ruleRows{agent: agent, stimulus: stimulus,
				clusters: map[string]int{armDelivered: 0, armWithheld: 0}, settled: map[string]bool{}, learning: map[string]apiCost{}}
		}
		return byRule[name]
	}
	for _, o := range outcomes {
		if o.system() {
			continue
		}
		r := get(o.Agent, o.Stimulus)
		r.clusters[o.Arm]++
		r.settled[o.Cluster] = true
	}
	for _, row := range rows {
		switch {
		case row.Event == "rule_eligible":
			get(row.Agent, row.Stimulus)
		case row.Event == "outcome_settled" && row.Kind == "rule_cost":
			var extra struct {
				Learning *float64 `json:"learning_usd"`
			}
			_ = json.Unmarshal(row.raw, &extra)
			r := get(row.Agent, row.Stimulus)
			if extra.Learning == nil {
				r.learning[row.Cluster] = apiCost{}
			} else {
				r.learning[row.Cluster] = apiCost{usd: *extra.Learning, known: true}
			}
		}
	}
	why := fitErr
	if why == "" {
		why = reasonNoFit
	}
	rates := reportWakeRates(rows, x)
	out := []reportRule{}
	for _, name := range sortedKeys(byRule) {
		r := byRule[name]
		rate, hasRate := rates[r.agent+"\x00"+r.stimulus]
		rule := reportRule{Rule: name, SubMind: r.agent, Stimulus: r.stimulus, Clusters: r.clusters, Wakes: rate.Wakes}
		if hasRate {
			rule.WakeRatePeriod = &rate.Period
		}
		ruleWhy := why
		if len(r.settled) == 0 {
			ruleWhy, rule.Reason = reasonNoSettled, reasonNoSettled
		}
		rule.G = reportQuantity(fit, "G/"+name, checks, "G/"+name, ruleWhy)
		rule.C = reportQuantity(fit, "C/"+name, checks, "U/"+name, ruleWhy) // C is trusted with U, which includes spend support
		rule.U = reportQuantity(fit, "U/"+name, checks, "U/"+name, ruleWhy)
		learning := make([]apiCost, 0, len(r.settled))
		for _, cluster := range sortedKeys(r.settled) {
			learning = append(learning, r.learning[cluster])
		}
		rule.Learning = bootstrapMean(learning, checks, "G/"+name, reasonNoSettled, seed)
		rule.UtilityPerWake = perWake(rule.U, rate.Wakes, rate.Clusters)
		rule.Status, rule.BlockedBy = rule.U.Status, rule.U.BlockedBy
		out = append(out, rule)
	}
	return out
}

// perWake divides utility per eligible cluster by wakes per eligible cluster.
func perWake(u reportNumber, wakes, clusters int) reportNumber {
	n := u
	n.BlockedBy = slices.Clone(u.BlockedBy)
	if clusters == 0 {
		n.Mean, n.Lo, n.Hi, n.Status, n.Reason = nil, nil, nil, statusUnknown, "no complete settled rule-cost period for wake rate"
		return n
	}
	if u.Mean == nil {
		return n
	}
	if wakes == 0 {
		n.Mean, n.Lo, n.Hi, n.Status, n.Reason = nil, nil, nil, statusUnknown, "no wakes in its settled clusters"
		return n
	}
	scale := float64(clusters) / float64(wakes)
	mean, lo, hi := *u.Mean*scale, *u.Lo*scale, *u.Hi*scale
	n.Mean, n.Lo, n.Hi = &mean, &lo, &hi
	return n
}

func waitingFor(rows []settleRow, set clusterSettings) *reportWaiting {
	w := &reportWaiting{Reason: reasonNoSettled}
	first := 0.0
	for _, row := range rows {
		switch row.Event {
		case "cluster_started":
			w.ClustersStarted++
			if first == 0 || row.At < first {
				first = row.At
			}
		case "cluster_closed":
			w.ClustersClosed++
		}
	}
	switch {
	case len(rows) == 0:
		w.Reason = reasonNoRowsSeen
	case w.ClustersStarted == 0:
		w.Reason = "no cluster started yet"
	}
	if first > 0 {
		started := time.Unix(int64(first), 0).UTC()
		closes := time.Unix(int64(first+set.Admission+set.Horizon), 0).UTC()
		w.FirstStarted, w.FirstCanClose = &started, &closes
	}
	return w
}

func (x *settleIndex) coverageSinceContract(c stepCoverage) stepCoverage {
	contract := x.contractStart()
	c.gaps = slices.DeleteFunc(slices.Clone(c.gaps), func(gap stepGap) bool {
		from := contract
		if starts := x.segStarts[gap.session]; len(starts) > 0 {
			from = starts[0].At
		}
		return !gap.at.IsZero() && seconds(gap.at) < from
	})
	return c
}

// unmeasuredShare is the share of main-agent spend outside every measured
// window, over the reconciled period, as an upper bound. A context that was
// already running when recording began has no contract row until it next
// resumes; its steps before that row are from before recording began there and
// are counted on neither side. A step of unknown cost inside a window also
// makes that outcome missing, which the missing-share guard counts.
func unmeasuredShare(c stepCoverage, r reconcileReport, err error) *float64 {
	if err != nil || c.incomplete() || r.StepTotal.USD <= 0 {
		return nil
	}
	measured := r.Steps[bucketMeasured]
	if measured == nil {
		return nil
	}
	// An upper bound. A step of unknown cost outside the measured windows
	// counts at the largest step cost seen, never at zero; one inside them is
	// left out of the measured spend, which only raises the share.
	total, unknown := r.StepTotal.USD, r.StepTotal.UnknownSteps-measured.UnknownSteps
	if before := r.Steps[bucketBefore]; before != nil {
		total, unknown = total-before.USD, unknown-before.UnknownSteps
	}
	outside := float64(unknown) * r.StepTotal.MaxUSD
	if total+outside <= 0 {
		return nil
	}
	share := (total - measured.USD + outside) / (total + outside)
	return &share
}

func reportCoverageOf(c stepCoverage, r reconcileReport, err error) reportCoverage {
	out := reportCoverage{FilesRead: c.readFiles, MainFiles: c.MainFiles,
		SubagentFiles: c.SubagentFiles, Unreadable: c.Unreadable, UnparsedLines: c.BadLines,
		AssistantLines: c.AssistantLines, Steps: c.Steps, Skipped: c.Skipped,
		StepBuckets: []reportBucket{}, SpendBuckets: []reportBucket{},
		ClosedSettled: r.Settled, ClosedUnsettled: len(r.Unsettled), OpenClusters: r.OpenClusters}
	if out.Unreadable == nil {
		out.Unreadable = []string{}
	}
	if err != nil {
		out.Error = err.Error()
	}
	for _, name := range []string{bucketMeasured, bucketOutside, bucketUnmeasured, bucketNoSegment, bucketBefore} {
		if b := r.Steps[name]; b != nil {
			out.StepBuckets = append(out.StepBuckets, reportBucket{name, b.Steps, b.UnknownSteps, b.USD})
		}
	}
	out.StepTotal = reportBucket{"total", r.StepTotal.Steps, r.StepTotal.UnknownSteps, r.StepTotal.USD}
	for _, name := range slices.Sorted(maps.Keys(r.Spend)) {
		b := r.Spend[name]
		out.SpendBuckets = append(out.SpendBuckets, reportBucket{name, b.Calls, b.UnknownCalls, b.USD})
	}
	out.SpendTotal = reportBucket{"total", r.SpendTotal.Calls, r.SpendTotal.UnknownCalls, r.SpendTotal.USD}
	return out
}

const unknownModel = "(unknown model)"

// priceRowsInUse lists the price-card rows the window's steps were priced at,
// and the models no row covers at a step's time.
func priceRowsInUse(steps []mainStep, book priceBook) ([]reportPriceRow, []string) {
	used, missing := map[reportPriceRow]bool{}, map[string]bool{}
	for _, st := range steps {
		if st.boundary {
			continue
		}
		models := []string{st.model}
		for _, p := range st.parts {
			models = append(models, p.model)
		}
		for _, model := range models {
			if model == "" {
				missing[unknownModel] = true
				continue
			}
			if rate := book.rate(model, st.at); rate != nil {
				used[reportPriceRow{rate.Model, rate.Version, rate.Effective}] = true
			} else {
				missing[model] = true
			}
		}
	}
	rows := slices.SortedFunc(maps.Keys(used), func(a, b reportPriceRow) int {
		return strings.Compare(a.Model+"\x00"+a.Effective, b.Model+"\x00"+b.Effective)
	})
	return append([]reportPriceRow{}, rows...), append([]string{}, slices.Sorted(maps.Keys(missing))...)
}

func reportCheck(name string, gap float64, measurable bool, detail string) reportItem {
	switch {
	case !measurable:
		return reportItem{Name: name, Status: itemNotMeasured, Detail: detail}
	case gap > 0:
		return reportItem{Name: name, Status: itemGap, Number: &gap, Detail: detail}
	}
	return reportItem{Name: name, Status: itemOK, Detail: detail}
}

// acceptanceItems marks the orchestrator's coverage and accuracy criteria.
func acceptanceItems(acc reportAcceptance, reconErr error, contract bool) []reportItem {
	c := acc.Coverage
	accounted := c.Steps + c.Skipped.total()
	diff := c.AssistantLines - accounted
	if diff < 0 {
		diff = -diff
	}
	items := []reportItem{
		reportCheck("A1 transcript files read", float64(len(c.Unreadable)), c.MainFiles+c.SubagentFiles > 0,
			fmt.Sprintf("%d read, %d unreadable", c.FilesRead, len(c.Unreadable))),
		reportCheck("A1 assistant lines accounted", float64(diff+c.UnparsedLines), c.AssistantLines+c.UnparsedLines > 0,
			fmt.Sprintf("%d lines = %d steps + %d skipped; %d unparsed lines", c.AssistantLines, c.Steps, c.Skipped.total(), c.UnparsedLines)),
	}
	if reconErr != nil {
		items = append(items, reportItem{Name: "A2 steps in exactly one bucket", Status: itemGap, Detail: reconErr.Error()})
	} else {
		items = append(items, reportCheck("A2 steps in exactly one bucket", 0, contract && c.StepTotal.Count > 0,
			fmt.Sprintf("%d steps, $%.2f priced, %d unknown", c.StepTotal.Count, c.StepTotal.USD, c.StepTotal.UnknownCount)))
	}
	unpriced := 0
	for _, m := range acc.Accuracy.Models {
		unpriced += m.Steps - m.Priced
	}
	return append(items,
		reportCheck("A3 sub-mind spend reconciles", float64(c.SpendTotal.UnknownCount), reconErr == nil && c.SpendTotal.Count > 0,
			fmt.Sprintf("%d rows, $%.2f priced, %d unknown-cost rows", c.SpendTotal.Count, c.SpendTotal.USD, c.SpendTotal.UnknownCount)),
		reportCheck("A4 closed clusters settled", float64(c.ClosedUnsettled), c.ClosedSettled+c.ClosedUnsettled > 0,
			fmt.Sprintf("%d settled, %d not settled, %d open", c.ClosedSettled, c.ClosedUnsettled, c.OpenClusters)),
		reportCheck("B1 provider price rows verified", 0, false, "No recorded comparison of every model/effective-date price row with provider-published rates."),
		reportCheck("B2 billed usage hand-checked", 0, false, "No recorded hand count of at least 20 sessions compared with raw usage and host totalCostUSD."),
		reportCheck("B3 settled outcomes hand-recomputed", 0, false, "No recorded hand recomputation of three settled outcomes per kind from transcripts."),
		reportCheck("B steps priced", float64(unpriced), len(acc.Accuracy.Models) > 0,
			fmt.Sprintf("%d models, %d unpriced model-steps", len(acc.Accuracy.Models), unpriced)),
		reportCheck("B models with a price row", float64(len(acc.Accuracy.NoRow)), len(acc.Accuracy.Models) > 0,
			strings.Join(acc.Accuracy.NoRow, ", ")),
	)
}

// ---- the cache ----

func (a app) estimatePath() string { return filepath.Join(a.state, estimateFile) }

func (a app) contractTrial(x *settleIndex, read func(string, time.Time, time.Time, priceBook) ([]mainStep, stepCoverage), from float64) (reconcileReport, stepCoverage, error, continuousReport) {
	// Reuse the lifetime coverage scan. Legacy labels are accepted only when
	// their total reconciles with the original immutable cluster bill.
	legacy := map[string]workBill{}
	sessions := map[string]bool{}
	for _, r := range x.in.rows {
		if r.Event != "outcome_settled" || r.Kind != "system_cost" || r.OutcomeUSD == nil || *r.OutcomeUSD <= 0 || bytes.Contains(r.raw, []byte(`"work_v1"`)) {
			continue
		}
		if c := x.byID[r.Cluster]; c != nil {
			for _, session := range c.Sessions {
				sessions[session] = true
			}
		}
	}
	since, coverage, err := a.contractSpend(x.in, func(root string, start, end time.Time, book priceBook) ([]mainStep, stepCoverage) {
		steps, cov := read(root, start, end, book)
		for _, st := range steps {
			if st.boundary || !st.cost.known || !sessions[st.session] {
				continue
			}
			at := seconds(st.at)
			id := x.clusterAt(st.session, at)
			c := x.byID[id]
			if c == nil || at < c.Started || at >= c.Started+x.in.set.Horizon {
				continue
			}
			w := legacy[id]
			w.add(st.work, st.cost.usd)
			legacy[id] = w
		}
		return steps, cov
	})
	return since, coverage, err, continuousEstimate(x.in.rows, x, from, legacy)
}

func (a app) reportInputs(exp experiment, x *settleIndex, coverage stepCoverage, recon, since reconcileReport, sinceCoverage stepCoverage, window [2]time.Time, bookErr, reconErr, sinceErr error, trial continuousReport) string {
	rows := x.in.rows
	h := sha256.New()
	enc := json.NewEncoder(h)
	_ = enc.Encode("estimate/continuous/v11")
	_ = enc.Encode(trial)
	_ = enc.Encode(exp)
	_ = enc.Encode(window)
	// An eligibility drawn after the window is not evidence this report used.
	for _, row := range rows {
		switch row.Event {
		case "period_started", "outcome_settled", unansweredEvent, "cluster_started":
			_ = enc.Encode(json.RawMessage(row.raw))
		case "rule_eligible":
			if row.At <= seconds(window[1]) {
				_ = enc.Encode(json.RawMessage(row.raw))
			}
		}
	}
	_ = enc.Encode(reportWakeRates(rows, x))
	_ = enc.Encode(recon)
	_ = enc.Encode([]any{since.StepTotal, since.StepTotal.MaxUSD, since.Steps, sinceCoverage.incomplete(), fmt.Sprint(sinceErr)})
	_ = enc.Encode(modelTable(x.in.steps))
	used, missing := priceRowsInUse(x.in.steps, x.in.book)
	_ = enc.Encode([]any{used, missing, coverage.Unreadable, coverage.BadLines, fmt.Sprint(bookErr), fmt.Sprint(reconErr)})
	for _, gap := range coverage.gaps {
		if gap.at.IsZero() || !gap.at.Before(coverage.from) && gap.at.Before(coverage.to) {
			_ = enc.Encode([]any{gap.session, gap.at, gap.reason})
		}
	}
	card, _, err := priceCardPath()
	_ = enc.Encode([]any{card, fmt.Sprint(err)})
	if card != "" {
		info, err := os.Stat(card)
		if err != nil {
			_ = enc.Encode(err.Error())
		} else {
			_ = enc.Encode([]any{info.Size(), info.ModTime().UnixNano(), info.Mode()})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (r estimateReport) expired(now time.Time) bool {
	window := r.Window[1].Sub(r.Window[0])
	return window <= 0 || !now.Before(r.Generated.Add(window))
}

// refreshEstimate builds the report and writes the cache.
func (a app) refreshEstimate(opts reportOptions) (estimateReport, error) {
	rep, err := a.buildEstimate(opts)
	if err != nil {
		return rep, err
	}
	return rep, writeJSONAtomic(a.estimatePath(), rep)
}

// cachedEstimate serves stored estimates without fitting in the request.
type cachedEstimate struct {
	LastMatch bool            `json:"last_match,omitempty"`
	Report    *estimateReport `json:"report"`
	Cache     string          `json:"cache"` // missing, unreadable, stale, checking, current
	Reason    string          `json:"reason,omitempty"`
}

func (a app) storedEstimate() cachedEstimate {
	var rep estimateReport
	if err := readJSON(a.estimatePath(), &rep); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cachedEstimate{Cache: "missing", Reason: "no estimate yet: settlement writes it, or run subconscious estimate --refresh"}
		}
		return cachedEstimate{Cache: "unreadable", Reason: err.Error()}
	}
	for _, check := range rep.Checks {
		if check.Name != "spend support" || check.Status == checkPass {
			continue
		}
		if slices.Contains(check.Blocks, "N") || slices.Contains(check.Blocks, allDecisions) {
			rep.System.N = withTrust(rep.System.N, rep.Checks, "N")
			rep.System.Spend = withTrust(rep.System.Spend, rep.Checks, "N")
			rep.System.Status, rep.System.BlockedBy = rep.System.N.Status, rep.System.N.BlockedBy
		}
		for i := range rep.Rules {
			rule := &rep.Rules[i]
			quantity := "U/" + rule.Rule
			if slices.Contains(check.Blocks, quantity) || slices.Contains(check.Blocks, allDecisions) {
				rule.C = withTrust(rule.C, rep.Checks, quantity)
				rule.U = withTrust(rule.U, rep.Checks, quantity)
				rule.UtilityPerWake = withTrust(rule.UtilityPerWake, rep.Checks, quantity)
				rule.Status, rule.BlockedBy = rule.U.Status, rule.U.BlockedBy
			}
		}
	}
	return cachedEstimate{Report: &rep, Cache: "current"}
}

func (a app) cachedEstimate() cachedEstimate {
	return a.cachedEstimateWith(readStepsWith)
}

func (a app) cachedEstimateWith(readSteps func(string, time.Time, time.Time, priceBook) ([]mainStep, stepCoverage)) cachedEstimate {
	c := a.storedEstimate()
	if c.Report == nil {
		return c
	}
	rep := c.Report
	exp, err := a.readExperiment()
	if err != nil {
		c.Reason = "cannot read current estimate inputs: " + err.Error()
	} else if rows, err := a.settleLedger(); err != nil {
		c.Reason = "cannot read current estimate inputs: " + err.Error()
	} else {
		rows = rowsAsOf(rows, seconds(rep.Window[1]))
		book, bookErr := readPrices()
		steps, coverage := readSteps(transcriptRoot(), rep.Window[0], rep.Window[1].Truncate(time.Second).Add(time.Second), book)
		x := newSettleIndex(settleInput{rows: rows, set: exp.clusterSettings(), now: seconds(rep.Window[1]), state: a.state, book: book, steps: steps, coverage: &coverage})
		recon, reconErr := reconcile(x, seconds(rep.Window[0]), seconds(rep.Window[1]))
		since, sinceCoverage, sinceErr, trial := a.contractTrial(x, readSteps, seconds(rep.Window[0]))
		if a.reportInputs(exp, x, coverage, recon, since, sinceCoverage, rep.Window, bookErr, reconErr, sinceErr, trial) != rep.Inputs || contentID(rep.Continuous) != contentID(trial) {
			c.Reason = "report inputs changed since this estimate was generated"
		} else if rep.expired(dashboardTime(a.clock())) {
			c.Reason = "estimate generation falls outside the report window"
		}
	}
	if c.Reason != "" {
		return c.stale(c.Reason)
	}
	return c
}

// rowsAsOf drops what began after t: the rows of segments and clusters that
// started later. An estimate describes the ledger as it stood when it was
// generated, and work that began afterwards could not have been in it, so it
// does not make the estimate stale. Every other later row stays, since it can
// change what an earlier segment or cluster means: a settled outcome, or a
// sighting that assigns an earlier segment to a cluster.
func rowsAsOf(rows []settleRow, t float64) []settleRow {
	type segment struct {
		session string
		n       int
	}
	laterSegment, laterCluster := map[segment]bool{}, map[string]bool{}
	for _, row := range rows {
		switch {
		case row.Event == "segment_started" && row.At > t:
			laterSegment[segment{row.Session, row.Segment}] = true
		case row.Event == "cluster_started" && row.At > t:
			laterCluster[row.Cluster] = true
		}
	}
	kept := slices.DeleteFunc(slices.Clone(rows), func(row settleRow) bool {
		if row.At <= t {
			return false
		}
		switch row.Event {
		case "segment_started", "task_seen":
			return laterSegment[segment{row.Session, row.Segment}] || laterCluster[row.Cluster]
		}
		return row.Cluster != "" && laterCluster[row.Cluster]
	})
	// A row's line is its index in the rows it is read with.
	for i := range kept {
		kept[i].line = i
	}
	return kept
}

func (c cachedEstimate) stale(reason string) cachedEstimate {
	c.Cache, c.Reason = "stale", reason
	if rep := c.Report; rep != nil {
		untrust := func(status *string, blockedBy *[]string) {
			if *status == statusTrusted {
				*status = statusUnknown
			}
			*blockedBy = append(*blockedBy, "estimate cache is stale: "+c.Reason)
		}
		for _, n := range []*reportNumber{&rep.System.N, &rep.System.Gross, &rep.System.HoldoutMean, &rep.System.NonHoldoutMean, &rep.System.Spend} {
			untrust(&n.Status, &n.BlockedBy)
		}
		untrust(&rep.System.Status, &rep.System.BlockedBy)
		for i := range rep.Rules {
			rule := &rep.Rules[i]
			for _, n := range []*reportNumber{&rule.G, &rule.C, &rule.U, &rule.Learning, &rule.UtilityPerWake} {
				untrust(&n.Status, &n.BlockedBy)
			}
			untrust(&rule.Status, &rule.BlockedBy)
		}
	}
	return c
}

// ---- command line ----

// estimateCLI is `subconscious estimate [--refresh] [--json]`, or `--checks`
// with its own options.
func (a app) estimateCLI(args []string, out io.Writer) error {
	const use = "usage: subconscious estimate [--refresh] [--json] | --checks [--replicates N] [--seed S]"
	if len(args) > 0 && args[0] == "--checks" {
		return a.checksCLI(args, out)
	}
	refresh, asJSON := false, false
	for _, arg := range args {
		switch arg {
		case "--refresh":
			refresh = true
		case "--json":
			asJSON = true
		default:
			return errors.New(use)
		}
	}
	build := a.buildEstimate
	if refresh {
		build = a.refreshEstimate
	}
	rep, err := build(defaultReportOptions())
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(out, rep, "  ")
	}
	return printEstimate(out, rep)
}

func formatNumber(n reportNumber) string {
	switch {
	case n.Mean == nil:
		return "unknown (" + n.Reason + ")"
	case n.Lo == nil:
		return fmt.Sprintf("%.4f", *n.Mean)
	}
	return fmt.Sprintf("%.4f [%.4f, %.4f]", *n.Mean, *n.Lo, *n.Hi)
}

func boundsConflictNote(r scoreRange) string {
	if r.EmptyIntersection {
		return " (bounds conflict; showing full range)"
	}
	return ""
}

func printEstimate(w io.Writer, rep estimateReport) error {
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	fmt.Fprintf(tw, "generated %s, window %s to %s, period %d\n", rep.Generated.Format(time.RFC3339),
		rep.Window[0].Format(time.DateOnly), rep.Window[1].Format(time.DateOnly), rep.Experiment.Period)
	models := slices.DeleteFunc(slices.Clone(rep.Acceptance.Accuracy.NoRow), func(m string) bool { return m == unknownModel })
	if cardErr := rep.Acceptance.Accuracy.CardErr; cardErr != "" {
		fmt.Fprintf(tw, "WARNING: the price card cannot be read, so nothing settles: %s\n", cardErr)
	} else if len(models) > 0 {
		fmt.Fprintf(tw, "WARNING: no price for %s. Clusters that used it settle without a cost until the price card has a rate.\n", strings.Join(models, ", "))
	}
	if rep.Waiting != nil {
		fmt.Fprintf(tw, "waiting: %s (%d clusters started, %d closed)\n", rep.Waiting.Reason, rep.Waiting.ClustersStarted, rep.Waiting.ClustersClosed)
	}
	if off, on := rep.System.OverduePerArm[armName(true)], rep.System.OverduePerArm[armName(false)]; off+on > 0 {
		fmt.Fprintf(tw, "Past their window without a cost: %d off, %d enabled. Averages leave them out.\n", off, on)
	}
	if n := rep.Continuous.Net; n != nil {
		if q := rep.Continuous.Acceptance; q != nil && n.Sequence != nil {
			fmt.Fprintln(tw, "Exploratory 95% repeated-look intervals, separately under sequential randomization without spillover. Not trust checks.")
			fmt.Fprintf(tw, "Capped policy effect: %.4f to %.4f USD per cluster%s.\n", n.Sequence.Low, n.Sequence.High, boundsConflictNote(*n.Sequence))
			fmt.Fprintf(tw, "Cohort acceptance, enabled minus off: %.2f to %.2f percentage points (%d incomplete cohorts)%s.\n", 100*q.Sequence.Low, 100*q.Sequence.High, q.Gaps, boundsConflictNote(q.Sequence))
		}
		fmt.Fprintf(tw, "Exploratory policy contrast (USD per cluster, capped at %.2f): %.4f to %.4f before sampling uncertainty; fixed-look 95%% radius %.4f, %d incomplete. Not a trusted N.\n", rep.Continuous.Limit, n.Low, n.High, n.Radius, n.Gaps)
	}
	if q := rep.Continuous.Typical; q != nil {
		fmt.Fprintf(tw, "Typical session cost, enabled against off: %+.0f%% to %+.0f%%, %s (95%% repeated-look interval%s; %d off, %d enabled, %d incomplete; no main-agent cost: %d off, %d enabled). Distrust it if those shares differ much. Not a dollar saving.\n",
			100*q.Change.Low, 100*q.Change.High, q.Reading, boundsConflictNote(q.Change), q.Off, q.On, q.Gaps, q.OffFree, q.OnFree)
	}
	if d := rep.Continuous.Delivery; d != nil && d.Invalid > 0 {
		fmt.Fprintf(tw, "First eligible rule: comparison unavailable (%d invalid delivery records).\n", d.Invalid)
	} else if d != nil && d.Main != nil {
		ci := d.Main.Sequence
		fmt.Fprintf(tw, "First eligible rule: %d allowed, %d withheld; capped main-agent reduction per eligible cluster %.4f to %.4f USD (95%% repeated-look interval%s). Excludes background costs.\n", d.Allowed, d.Withheld, ci.Low, ci.High, boundsConflictNote(ci))
	}
	s := rep.System
	fmt.Fprintf(tw, "\nN (USD per cluster)\t%s\t%s\t\n", formatNumber(s.N), s.Status)
	for _, b := range s.BlockedBy {
		fmt.Fprintf(tw, "  blocked by\t%s\t\t\n", b)
	}
	fmt.Fprintln(tw, "\nRULE\tG\tC\tU\tSTATUS")
	for _, r := range rep.Rules {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Rule, formatNumber(r.G), formatNumber(r.C), formatNumber(r.U), r.Status)
	}
	fmt.Fprintln(tw, "\nCHECK\tSCOPE\tSTATUS\tREASON\t")
	for _, c := range rep.Checks {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t\n", c.Name, c.Scope, c.Status, c.Reason)
	}
	fmt.Fprintln(tw, "\nACCEPTANCE\tSTATUS\tDETAIL\t\t")
	for _, i := range rep.Acceptance.Items {
		fmt.Fprintf(tw, "%s\t%s\t%s\t\t\n", i.Name, i.Status, i.Detail)
	}
	return tw.Flush()
}

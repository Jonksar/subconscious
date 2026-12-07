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
	estimateDays     = 14 // the acceptance window, as `estimate --checks` reconciles
	statusTrusted    = "trusted"
	statusUnknown    = "unknown"
	itemOK           = "ok"
	itemGap          = "gap"
	itemNotMeasured  = "not yet measurable"
	reasonNoSettled  = "no settled clusters yet"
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
	rep.Window = [2]time.Time{time.Unix(int64(from), 0).UTC(), rep.Generated}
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
	sources, sessions := estimateSources()
	rep.Inputs = a.reportInputs(rows, exp, sources, sessions, rep.Window)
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
	rep.Acceptance.Coverage = reportCoverageOf(coverage, recon, reconErr)
	rep.Acceptance.Accuracy.Models = modelTable(steps)
	rep.Acceptance.Accuracy.Rows, rep.Acceptance.Accuracy.NoRow = priceRowsInUse(steps, book)

	outcomes := settledOutcomes(rows)
	cs := opts.Checks
	cs.UnmeasuredShare = unmeasuredShare(coverage, recon, reconErr)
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
		ClustersPerArm: map[string]int{"holdout": 0, "non-holdout": 0}}
	var holdout, rest []apiCost
	for _, o := range outcomes {
		if !o.system() {
			continue
		}
		s.Clusters[o.Status]++
		arm := "non-holdout"
		if o.Holdout {
			arm = "holdout"
		}
		s.ClustersPerArm[arm]++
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

func reportWakeCounts(outcomes []clusterOutcome, x *settleIndex) map[string]int {
	settled := map[string]map[string]bool{}
	for _, o := range outcomes {
		if o.system() {
			continue
		}
		rule := o.Agent + "\x00" + o.Stimulus
		if settled[rule] == nil {
			settled[rule] = map[string]bool{}
		}
		settled[rule][o.Cluster] = true
	}
	counts := map[string]int{}
	for _, j := range x.jobs {
		if settled[j.rule][j.cluster] {
			counts[j.rule]++
		}
	}
	return counts
}

// reportRulesOf lists every rule with a settled outcome or an eligibility. G,
// C and the learning cost carry the rule's guards (G/<rule>); U and utility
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
	wakes := reportWakeCounts(outcomes, x)
	out := []reportRule{}
	for _, name := range sortedKeys(byRule) {
		r := byRule[name]
		rule := reportRule{Rule: name, SubMind: r.agent, Stimulus: r.stimulus, Clusters: r.clusters,
			Wakes: wakes[r.agent+"\x00"+r.stimulus]}
		ruleWhy := why
		if len(r.settled) == 0 {
			ruleWhy, rule.Reason = reasonNoSettled, reasonNoSettled
		}
		rule.G = reportQuantity(fit, "G/"+name, checks, "G/"+name, ruleWhy)
		rule.C = reportQuantity(fit, "C/"+name, checks, "G/"+name, ruleWhy)
		rule.U = reportQuantity(fit, "U/"+name, checks, "U/"+name, ruleWhy)
		learning := make([]apiCost, 0, len(r.settled))
		for _, cluster := range sortedKeys(r.settled) {
			learning = append(learning, r.learning[cluster])
		}
		rule.Learning = bootstrapMean(learning, checks, "G/"+name, reasonNoSettled, seed)
		rule.UtilityPerWake = perWake(rule.U, rule.Wakes, len(r.settled))
		rule.Status, rule.BlockedBy = rule.U.Status, rule.U.BlockedBy
		out = append(out, rule)
	}
	return out
}

// perWake divides utility per eligible cluster by wakes per eligible cluster.
func perWake(u reportNumber, wakes, clusters int) reportNumber {
	n := u
	n.BlockedBy = slices.Clone(u.BlockedBy)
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

func unmeasuredShare(c stepCoverage, r reconcileReport, err error) *float64 {
	if err != nil || c.incomplete() || r.StepTotal.UnknownSteps > 0 || r.StepTotal.USD <= 0 {
		return nil
	}
	measured := r.Steps[bucketMeasured]
	if measured == nil {
		return nil
	}
	share := (r.StepTotal.USD - measured.USD) / r.StepTotal.USD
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
		reportCheck("A1 assistant lines accounted", float64(diff), c.AssistantLines > 0,
			fmt.Sprintf("%d lines = %d steps + %d skipped", c.AssistantLines, c.Steps, c.Skipped.total())),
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

func estimateSources() (string, map[string]bool) {
	root := transcriptRoot()
	var coverage stepCoverage
	mains, subagents := discoverTranscripts(root, &coverage)
	paths := slices.Clone(mains)
	sessions := map[string]bool{}
	for _, path := range mains {
		sessions[strings.TrimSuffix(filepath.Base(path), ".jsonl")] = true
	}
	for transcript, files := range subagents {
		paths = append(paths, files...)
		sessions[strings.TrimSuffix(filepath.Base(transcript), ".jsonl")] = true
	}
	card, _, err := priceCardPath()
	var key strings.Builder
	fmt.Fprintf(&key, "transcripts %q unreadable %q\nprice %q %v\n", root, coverage.Unreadable, card, err)
	if card != "" {
		paths = append(paths, card)
	}
	slices.Sort(paths)
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			fmt.Fprintf(&key, "%q %v\n", path, err)
			continue
		}
		fmt.Fprintf(&key, "%q %d %d %v\n", path, info.Size(), info.ModTime().UnixNano(), info.Mode())
	}
	return key.String(), sessions
}

func (a app) reportInputs(rows []settleRow, exp experiment, sources string, sessions map[string]bool, window [2]time.Time) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	_ = enc.Encode(exp)
	_ = enc.Encode(sources)
	_ = enc.Encode(window)
	var inputRows []settleRow
	for _, row := range rows {
		switch row.Event {
		case "outcome_settled", "cluster_started", "rule_eligible":
			_ = enc.Encode(json.RawMessage(row.raw))
		}
		switch row.Event {
		case "period_started", "learning_switched", "task_started", "acceptance_checked", "segment_started", "task_seen", "started",
			"cluster_started", "cluster_joined", "task_admitted", "cluster_closed", "cluster_collided", "rule_eligible":
			inputRows = append(inputRows, row)
		default:
			if row.Job != "" {
				inputRows = append(inputRows, settleRow{ledgerRow: ledgerRow{Job: row.Job, Session: row.Session, At: row.At}})
			}
		}
	}
	x := newSettleIndex(settleInput{rows: inputRows, set: exp.clusterSettings(), state: a.state})
	_ = enc.Encode(reportWakeCounts(settledOutcomes(rows), x))
	if len(sessions) > 0 {
		segments := map[string][]any{}
		covered := map[segKey]bool{}
		for session, starts := range x.segStarts {
			if !sessions[session] {
				continue
			}
			for _, row := range starts {
				if row.At < float64(window[1].Unix()+1) {
					segments[session] = append(segments[session], []any{row.At, row.Segment})
					covered[segKey{session, row.Segment}] = true
				}
			}
		}
		owners := map[string]string{}
		clusters := map[string][]any{}
		for segment, cluster := range x.owner {
			if !covered[segment] {
				continue
			}
			owners[fmt.Sprintf("%s\x00%d", segment.session, segment.segment)] = cluster
			if c := x.byID[cluster]; c != nil {
				censorAt := c.censorAt
				if censorAt >= float64(window[1].Unix()+1) {
					censorAt = 0
				}
				clusters[cluster] = []any{c.Started, c.unmeasured, censorAt}
			}
		}
		_ = enc.Encode([]any{owners, clusters, segments})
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
	Report *estimateReport `json:"report"`
	Cache  string          `json:"cache"` // missing, unreadable, stale, current
	Reason string          `json:"reason,omitempty"`
}

func (a app) cachedEstimate() cachedEstimate {
	var rep estimateReport
	if err := readJSON(a.estimatePath(), &rep); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cachedEstimate{Cache: "missing", Reason: "no estimate yet: settlement writes it, or run subconscious estimate --refresh"}
		}
		return cachedEstimate{Cache: "unreadable", Reason: err.Error()}
	}
	c := cachedEstimate{Report: &rep, Cache: "current"}
	exp, err := a.readExperiment()
	if err != nil {
		c.Reason = "cannot read current estimate inputs: " + err.Error()
	} else if rows, err := a.settleLedger(); err != nil {
		c.Reason = "cannot read current estimate inputs: " + err.Error()
	} else {
		sources, sessions := estimateSources()
		if a.reportInputs(rows, exp, sources, sessions, rep.Window) != rep.Inputs {
			c.Reason = "report inputs changed since this estimate was generated"
		} else if rep.expired(dashboardTime(a.clock())) {
			c.Reason = "estimate generation falls outside the report window"
		}
	}
	if c.Reason != "" {
		c.Cache = "stale"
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

func printEstimate(w io.Writer, rep estimateReport) error {
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	fmt.Fprintf(tw, "generated %s, window %s to %s, period %d\n", rep.Generated.Format(time.RFC3339),
		rep.Window[0].Format(time.DateOnly), rep.Window[1].Format(time.DateOnly), rep.Experiment.Period)
	if rep.Waiting != nil {
		fmt.Fprintf(tw, "waiting: %s (%d clusters started, %d closed)\n", rep.Waiting.Reason, rep.Waiting.ClustersStarted, rep.Waiting.ClustersClosed)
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

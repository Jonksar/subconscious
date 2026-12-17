package subconscious

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var evidenceID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,95}$`)

func contentID(value any) string {
	encoded, _ := json.Marshal(value)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

type agentVersion struct {
	ID    string `json:"version_id"`
	Agent string `json:"agent"`
	Child string `json:"child_id,omitempty"`
	Run   string `json:"inventor_run_id,omitempty"`
}

func (mind agent) version() agentVersion {
	if mind.Lineage.ID != "" {
		return mind.Lineage
	}
	return agentVersion{Agent: mind.Name, ID: contentID([]any{1, mind.Name, mind.Words, mind.When, mind.Instructions})}
}

type decisionEvidence struct {
	Schema            int           `json:"schema"`
	Decision          string        `json:"decision_id"`
	Control           string        `json:"control_id"`
	Session           string        `json:"session"`
	Cohort            string        `json:"cohort"`
	Population        string        `json:"control_population"`
	Version           string        `json:"version_id"`
	Jobs              []string      `json:"jobs"`
	IncludedJobs      []string      `json:"included_incumbent_jobs,omitempty"`
	ControlApproach   string        `json:"control_approach,omitempty"`
	CandidateApproach string        `json:"candidate_approach,omitempty"`
	ResolvedAt        time.Time     `json:"resolved_at"`
	Acceptance        string        `json:"acceptance_ref"`
	Horizon           string        `json:"horizon"`
	OutcomeControl    string        `json:"control_outcome"`
	OutcomeCandidate  string        `json:"candidate_outcome"`
	Basis             string        `json:"basis"`
	Reference         string        `json:"evidence_ref"`
	Paired            *pairedCosts  `json:"paired"`
	Estimated         *avoidedCosts `json:"estimated"`
}

type pairedCosts struct {
	Control   *float64 `json:"control_usd"`
	Candidate *float64 `json:"candidate_usd"`
}
type avoidedCosts struct {
	Research     *float64 `json:"avoided_research_usd"`
	Rework       *float64 `json:"avoided_rework_usd"`
	Verification *float64 `json:"extra_verification_usd"`
	Harm         *float64 `json:"extra_harm_usd"`
}

func (e decisionEvidence) validate(now time.Time) error {
	for _, id := range []string{e.Decision, e.Control, e.Session, e.Cohort, e.Version, e.Population} {
		if !evidenceID.MatchString(id) {
			return fmt.Errorf("invalid evidence identifier")
		}
	}
	if e.Schema != 1 || !costBasis(e.Basis) || e.ResolvedAt.IsZero() || e.ResolvedAt.After(now) ||
		len(e.Jobs)+len(e.IncludedJobs) > 32 || (e.Paired != nil && e.Estimated != nil) ||
		(len(e.IncludedJobs) > 0 && e.Paired == nil) {
		return fmt.Errorf("invalid evidence schema, billing basis, resolution time, jobs or cost method")
	}
	for _, field := range []string{e.Reference, e.Acceptance, e.Horizon} {
		if !shortText(field, 240) {
			return fmt.Errorf("evidence needs bounded references, acceptance test and shared horizon")
		}
	}
	for _, result := range []string{e.OutcomeCandidate, e.OutcomeControl} {
		if result != "correct" && result != "failed" && result != "unknown" {
			return fmt.Errorf("outcome must be correct, failed or unknown")
		}
	}
	for _, approach := range []string{e.ControlApproach, e.CandidateApproach} {
		switch approach {
		case "", "direct", "authoritative", "outside_practice", "prior_local":
		default:
			return fmt.Errorf("unknown approach category")
		}
	}
	var amounts []*float64
	if p := e.Paired; p != nil {
		amounts = []*float64{p.Control, p.Candidate}
	}
	if p := e.Estimated; p != nil {
		amounts = []*float64{p.Research, p.Rework, p.Verification, p.Harm}
	}
	for _, amount := range amounts {
		if amount != nil && !money(*amount) {
			return fmt.Errorf("invalid evidence amount")
		}
	}
	return nil
}

func (e decisionEvidence) delta() (float64, string) {
	if e.OutcomeControl != "correct" || e.OutcomeCandidate != "correct" {
		return 0, "quality_unverified"
	}
	if p := e.Paired; p != nil && p.Control != nil && p.Candidate != nil {
		return *p.Control - *p.Candidate, "paired"
	}
	if p := e.Estimated; p != nil && p.Research != nil && p.Rework != nil && p.Verification != nil && p.Harm != nil {
		return *p.Research + *p.Rework - *p.Verification - *p.Harm, "estimated"
	}
	return 0, "cost_evidence_incomplete"
}

type utilityEvidenceIndex struct {
	decisions, controls, refs, usedJobs map[string]bool
	jobs                                map[string]ledgerRow
	versions                            map[string]agentVersion
	cohorts                             map[string]string
}

func indexEvidence(rows []ledgerRow) utilityEvidenceIndex {
	x := utilityEvidenceIndex{
		decisions: map[string]bool{}, controls: map[string]bool{}, refs: map[string]bool{}, usedJobs: map[string]bool{},
		jobs: map[string]ledgerRow{}, versions: map[string]agentVersion{}, cohorts: map[string]string{},
	}
	for _, r := range rows {
		if r.Version != nil && r.Version.ID != "" {
			x.versions[r.Version.ID] = *r.Version
		}
		if r.Event == "started" {
			x.jobs[r.Job] = r
		}
		if r.Event == "inventor_published" && r.Version != nil && r.Version.Child != "" && r.Version.Run != "" {
			x.cohorts[r.Version.ID] = r.Cohort
		}
	}
	return x
}

func (x utilityEvidenceIndex) accept(e decisionEvidence) error {
	ref := contentID([]string{e.Session, strings.ToLower(strings.Join(strings.Fields(e.Reference), " "))})
	if x.decisions[e.Decision] || x.controls[e.Control] || x.refs[ref] {
		return fmt.Errorf("decision or control already credited")
	}
	if _, ok := x.versions[e.Version]; !ok {
		return fmt.Errorf("unknown version; find version IDs with subconscious utility show")
	}
	if cohort := x.cohorts[e.Version]; cohort != "" && cohort != e.Cohort {
		return fmt.Errorf("candidate evidence must use its recorded cohort")
	}
	jobs := map[string]bool{}
	for _, ids := range [][]string{e.Jobs, e.IncludedJobs} {
		for _, id := range ids {
			row := x.jobs[id]
			if !evidenceID.MatchString(id) || jobs[id] || x.usedJobs[id] || row.Version == nil || row.Session != e.Session {
				return fmt.Errorf("job %q duplicated or does not match the decision session", id)
			}
			jobs[id] = true
		}
	}
	for _, id := range e.Jobs {
		if x.jobs[id].Version.ID != e.Version {
			return fmt.Errorf("job %q does not match the evaluated version", id)
		}
	}
	for _, id := range e.IncludedJobs {
		if x.jobs[id].Version.ID == e.Version {
			return fmt.Errorf("candidate job %q cannot be included in the paired spend", id)
		}
	}
	x.decisions[e.Decision], x.controls[e.Control], x.refs[ref] = true, true, true
	for id := range jobs {
		x.usedJobs[id] = true
	}
	return nil
}

func (a app) utilityCLI(args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "recover-prices" {
		if len(args) == 1 || len(args) == 2 && args[1] == "--apply" {
			return a.recoverPrices(len(args) == 2, out)
		}
		return fmt.Errorf("usage: subconscious utility recover-prices [--apply]")
	}
	if len(args) == 2 && args[0] == "price" {
		return quoteReplayUsage(args[1], out)
	}
	if len(args) == 2 && args[0] == "record" {
		var e decisionEvidence
		if err := readStrictFile(args[1], &e); err != nil {
			return err
		}
		return a.recordDecision(out, e)
	}
	if len(args) == 0 {
		args = []string{"show"}
	}
	if len(args) > 2 || (args[0] != "show" && args[0] != "replay") {
		return fmt.Errorf("usage: subconscious utility {price FILE,record FILE,show [BASIS],replay [BASIS]}")
	}
	basis := "api"
	if len(args) == 2 {
		basis = args[1]
	}
	if !costBasis(basis) {
		return fmt.Errorf("basis must be api or quota_estimate")
	}
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	rows, err := a.readLedgerStrict()
	lock.Close()
	if err != nil {
		return err
	}
	report := measureUtility(rows, basis)
	statuses := a.mindStatuses(rows)
	for _, v := range report.Versions {
		v.Status = statuses[v.Version.Agent].String()
	}
	if args[0] == "show" {
		report.Decisions = nil
	}
	minds, err := a.loadMinds(retiredAgents(a.mindStatuses(rows)), false)
	if err != nil {
		return err
	}
	for _, mind := range minds {
		report.Active = append(report.Active, mind.version())
	}
	return printJSON(out, report, "  ")
}

func (a app) recordDecision(out io.Writer, e decisionEvidence) error {
	if err := e.validate(time.Now()); err != nil {
		return err
	}
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	defer lock.Close()
	rows, err := a.readLedgerStrict()
	if err != nil {
		return err
	}
	x := indexEvidence(rows)
	minds, err := a.loadMinds(retiredAgents(a.mindStatuses(rows)), false)
	if err != nil {
		return err
	}
	for _, mind := range minds {
		v := mind.version()
		x.versions[v.ID] = v
	}
	for _, row := range rows {
		if row.Event == "utility_decision" && row.Decision != nil {
			_ = x.accept(*row.Decision)
		}
	}
	slices.Sort(e.Jobs)
	slices.Sort(e.IncludedJobs)
	if err := x.accept(e); err != nil {
		return err
	}
	if err := writeJSONAtomic(filepath.Join(a.state, retiredReadyFile), false); err != nil {
		return err
	}
	if err := a.ledger(map[string]any{"event": "utility_decision", "decision": e, "agent_version": x.versions[e.Version]}); err != nil {
		return err
	}
	if rows, err := a.readLedger(); err != nil {
		return err
	} else if _, err := a.syncRetirements(rows); err != nil {
		return err
	}
	status := a.queueInventor(e, x.versions[e.Version])
	return printJSON(out, map[string]string{"decision_id": e.Decision, "inventor": status}, "  ")
}

type utilityTotals struct {
	Eligible              int      `json:"eligible_decisions"`
	Paired                int      `json:"priced_pairs"`
	Estimated             int      `json:"complete_estimates"`
	UnknownQuality        int      `json:"unknown_or_failed_quality"`
	UnknownEvidence       int      `json:"unknown_economics"`
	PairedDifference      float64  `json:"paired_main_and_incumbent_delta_usd"`
	EstimatedResearch     float64  `json:"estimated_avoided_research_usd"`
	EstimatedRework       float64  `json:"estimated_avoided_rework_usd"`
	EstimatedVerification float64  `json:"estimated_extra_verification_usd"`
	EstimatedHarm         float64  `json:"estimated_extra_harm_usd"`
	Calls                 int      `json:"attempts"`
	UnknownCalls          int      `json:"unpriced_attempts"`
	PricedUSD             float64  `json:"token_priced_background_usd"`
	IncludedUSD           float64  `json:"background_already_in_paired_delta_usd"`
	KnownNet              float64  `json:"known_subtotal_usd"`
	Net                   *float64 `json:"proposed_net_usd"`
	Per100                *float64 `json:"proposed_net_per_100"`
	Min                   *float64 `json:"min_scored_decision_net_usd"`
	Max                   *float64 `json:"max_scored_decision_net_usd"`
}

func (t *utilityTotals) addSpend(calls int, usd float64, unknown int) {
	t.Calls += max(1, calls)
	t.UnknownCalls += unknown
	t.PricedUSD += usd
}
func (t *utilityTotals) addDecision(e decisionEvidence, method string, diff float64, net *float64) {
	t.Eligible++
	switch method {
	case "paired":
		t.Paired++
		t.PairedDifference += diff
	case "estimated":
		t.Estimated++
		t.EstimatedResearch += *e.Estimated.Research
		t.EstimatedRework += *e.Estimated.Rework
		t.EstimatedVerification += *e.Estimated.Verification
		t.EstimatedHarm += *e.Estimated.Harm
	case "quality_unverified":
		t.UnknownQuality++
	default:
		t.UnknownEvidence++
	}
	if net != nil {
		if t.Min == nil || *net < *t.Min {
			t.Min = net
		}
		if t.Max == nil || *net > *t.Max {
			t.Max = net
		}
	}
}
func (t *utilityTotals) finish() {
	t.KnownNet = t.PairedDifference + t.EstimatedResearch + t.EstimatedRework - t.EstimatedVerification - t.EstimatedHarm - (t.PricedUSD - t.IncludedUSD)
	if t.UnknownCalls+t.UnknownQuality+t.UnknownEvidence == 0 {
		t.Net = &t.KnownNet
		if t.Eligible > 0 {
			v := 100 * t.KnownNet / float64(t.Eligible)
			t.Per100 = &v
		}
	}
}

type utilityVersion struct {
	Version agentVersion `json:"lineage"`
	Status  string       `json:"status"`
	utilityTotals
}

type replayDecision struct {
	Population       string   `json:"control_population"`
	Jobs             int      `json:"linked_jobs"`
	ID               string   `json:"decision_id"`
	Control          string   `json:"control_id"`
	Version          string   `json:"version_id"`
	Cohort           string   `json:"cohort"`
	Method           string   `json:"check"`
	ControlOutcome   string   `json:"control_outcome"`
	CandidateOutcome string   `json:"candidate_outcome"`
	Net              *float64 `json:"proposed_net_usd"`
}

type inventorFitness struct {
	OwnCost         float64  `json:"own_priced_usd"`
	UnknownOwnCalls int      `json:"unpriced_own_attempts"`
	KnownNet        float64  `json:"known_subtotal_usd"`
	Net             *float64 `json:"proposed_net_usd"`
}

type utilityReport struct {
	Unresolved []string                      `json:"unresolved_attempts,omitempty"`
	Schema     int                           `json:"schema"`
	Active     []agentVersion                `json:"active_versions"`
	Basis      string                        `json:"basis"`
	Mode       string                        `json:"mode"`
	Population utilityTotals                 `json:"population"`
	Versions   map[string]*utilityVersion    `json:"versions"`
	Cohorts    map[string]*utilityTotals     `json:"cohorts"`
	Inventor   inventorFitness               `json:"inventor_fitness"`
	Decisions  []replayDecision              `json:"decisions,omitempty"`
	Checks     map[string]*inventorCandidate `json:"offspring_checks"`
}

type utilityScope struct {
	decision     func(decisionEvidence) bool
	spend        func(ledgerRow) bool
	contribution func(float64, float64)
}

func measureUtility(rows []ledgerRow, basis string) utilityReport {
	return measureUtilityScope(rows, basis, utilityScope{})
}

func measureUtilityScope(rows []ledgerRow, basis string, scope utilityScope) utilityReport {
	if scope.decision == nil {
		scope.decision = func(decisionEvidence) bool { return true }
	}
	if scope.spend == nil {
		scope.spend = func(ledgerRow) bool { return true }
	}
	if scope.contribution == nil {
		scope.contribution = func(float64, float64) {}
	}
	addSpend := func(row ledgerRow, included bool, totals ...*utilityTotals) {
		if !scope.spend(row) {
			return
		}
		usd, unknown := addBills(row.Calls, basis)
		for _, total := range totals {
			total.addSpend(len(row.Calls), usd, unknown)
			if included {
				total.IncludedUSD += usd
			}
		}
		if len(row.Calls) > unknown {
			if included {
				usd = 0
			}
			scope.contribution(row.At, -usd)
		}
	}
	result := utilityReport{Schema: 1, Basis: basis, Mode: "shadow", Versions: map[string]*utilityVersion{}, Cohorts: map[string]*utilityTotals{}, Checks: map[string]*inventorCandidate{}}
	x := indexEvidence(rows)
	versions := result.Versions
	ensureVersion := func(v agentVersion) *utilityVersion {
		if versions[v.ID] == nil {
			versions[v.ID] = &utilityVersion{Version: v}
		}
		return versions[v.ID]
	}
	for _, v := range x.versions {
		ensureVersion(v)
	}
	cohort := func(name string) *utilityTotals {
		if name == "" {
			name = "unassigned"
		}
		if result.Cohorts[name] == nil {
			result.Cohorts[name] = &utilityTotals{}
		}
		return result.Cohorts[name]
	}
	jobCohort := map[string]string{}
	included := map[string]bool{}
	var decisions []decisionEvidence
	for _, row := range rows {
		if row.Event == "utility_decision" && row.Decision != nil && x.accept(*row.Decision) == nil {
			e := *row.Decision
			for _, id := range e.Jobs {
				jobCohort[id] = e.Cohort
			}
			for _, id := range e.IncludedJobs {
				jobCohort[id] = e.Cohort
			}
			if e.Basis == basis && scope.decision(e) {
				decisions = append(decisions, e)
				if _, method := e.delta(); method == "paired" {
					for _, id := range e.IncludedJobs {
						included[id] = true
					}
				}
			}
		}
		if row.Event == "inventor_published" && row.Candidate != nil {
			c := *row.Candidate
			c.Markdown = ""
			result.Checks[c.Lineage.Child] = &c
		}
	}
	callsByJob := map[string][]pricedCall{}
	terminal := map[string]bool{}
	reserved := map[string]ledgerRow{}
	pending := map[string]ledgerRow{}
	seen := map[[2]string]bool{}
	var own utilityTotals
	for _, r := range rows {
		switch r.Event {
		case "inventor_call_started":
			reserved[r.Attempt] = r
			continue
		case "inventor_call_finished":
			if _, exists := reserved[r.Attempt]; !exists {
				continue
			}
			delete(reserved, r.Attempt)
			addSpend(r, false, &own, cohort(r.Cohort), &result.Population)
			continue
		case "utility_attempt_started":
			pending[r.Attempt] = r
			continue
		case "utility_attempt_finished":
			delete(pending, r.Attempt)
		case "finished":
		default:
			continue
		}
		id := r.Attempt
		if id == "" {
			id = r.Job
		}
		key := [2]string{r.Event, id}
		if id == "" || seen[key] {
			continue
		}
		seen[key] = true
		if r.Event == "finished" {
			terminal[r.Job] = true
			if r.launchFailed() {
				continue
			}
		}
		v := x.jobs[r.Job].Version
		if v == nil {
			v = r.Version
		}
		if v == nil {
			legacy := agentVersion{Agent: r.Agent, ID: "legacy/" + r.Agent}
			v = &legacy
		}
		c := jobCohort[r.Job]
		if c == "" {
			c = x.cohorts[v.ID]
		}
		version := ensureVersion(*v)
		group := cohort(c)
		addSpend(r, included[r.Job], &version.utilityTotals, group, &result.Population)
		if r.Job != "" {
			bills := r.Calls
			if len(bills) == 0 {
				bills = []pricedCall{{}}
			}
			callsByJob[r.Job] = append(callsByJob[r.Job], bills...)
		}
	}
	for _, row := range reserved {
		result.Unresolved = append(result.Unresolved, row.Attempt)
		row.Calls = nil
		addSpend(row, false, &own, cohort(row.Cohort), &result.Population)
	}
	for _, row := range pending {
		result.Unresolved = append(result.Unresolved, row.Attempt)
		v := row.Version
		if v == nil {
			v = x.jobs[row.Job].Version
		}
		if v == nil {
			v = &agentVersion{Agent: row.Agent, ID: "legacy/" + row.Agent}
		}
		c := jobCohort[row.Job]
		if c == "" {
			c = x.cohorts[v.ID]
		}
		row.Calls = nil
		addSpend(row, false, &ensureVersion(*v).utilityTotals, cohort(c), &result.Population)
		if row.Job != "" {
			callsByJob[row.Job] = append(callsByJob[row.Job], pricedCall{})
		}
	}

	slices.Sort(result.Unresolved)
	for job, row := range x.jobs {
		if terminal[job] {
			continue
		}
		v := row.Version
		if v == nil {
			v = &agentVersion{Agent: row.Agent, ID: "legacy/" + row.Agent}
		}
		c := jobCohort[job]
		if c == "" {
			c = x.cohorts[v.ID]
		}
		row.Calls = nil
		addSpend(row, false, &ensureVersion(*v).utilityTotals, cohort(c), &result.Population)
	}
	for _, e := range decisions {
		diff, method := e.delta()
		var net *float64
		if method == "paired" || method == "estimated" {
			n, complete := diff, true
			for _, id := range e.Jobs {
				usd, unknown := addBills(callsByJob[id], basis)
				n -= usd
				complete = complete && terminal[id] && unknown == 0
			}
			for _, id := range e.IncludedJobs {
				_, unknown := addBills(callsByJob[id], basis)
				if !terminal[id] || unknown != 0 {
					complete = false
					versions[e.Version].UnknownEvidence++
					break
				}
			}
			if complete && !math.IsNaN(n) {
				net = &n
			}
		}
		if method == "paired" || method == "estimated" {
			at := float64(e.ResolvedAt.Unix()) + float64(e.ResolvedAt.Nanosecond())/1e9
			scope.contribution(at, diff)
		}
		result.Decisions = append(result.Decisions, replayDecision{e.Population, len(e.Jobs), e.Decision, e.Control, e.Version, e.Cohort, method, e.OutcomeControl, e.OutcomeCandidate, net})
		versions[e.Version].addDecision(e, method, diff, net)
		cohort(e.Cohort).addDecision(e, method, diff, net)
		result.Population.addDecision(e, method, diff, net)
	}
	own.finish()
	result.Inventor = inventorFitness{OwnCost: own.PricedUSD, UnknownOwnCalls: own.UnknownCalls, KnownNet: -own.PricedUSD}
	complete := own.Net != nil
	ids := make([]string, 0, len(versions))
	for id := range versions {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		v := versions[id]
		v.finish()
		if x.cohorts[id] != "" {
			result.Inventor.KnownNet += v.KnownNet
			complete = complete && v.Net != nil
		}
	}
	if complete {
		result.Inventor.Net = &result.Inventor.KnownNet
	}
	for _, c := range result.Cohorts {
		c.finish()
	}
	result.Population.finish()
	return result
}

package subconscious

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Settlement: the adapter between the ledger and transcripts and the outcome
// rows. It runs detached, started by a hook, and never changes what the main
// agent sees. Acceptance checks run git and gh here and nowhere else.

// settleLedger reads every ledger line settlement can use, with its raw bytes.
func (a app) settleLedger() ([]settleRow, error) {
	data, err := os.ReadFile(filepath.Join(a.state, "ledger.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rows []settleRow
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if row, ok := parseSettleRow(len(rows), line); ok {
			rows = append(rows, row)
		}
	}
	refs := make([]*ledgerRow, len(rows))
	for i := range rows {
		refs[i] = &rows[i].ledgerRow
	}
	hideStaleOutcomes(refs)
	return rows, nil
}

// commandRunner runs one command with a timeout. code is the exit status; err
// is set only when the command could not run or did not finish in time.
type commandRunner interface {
	run(dir string, timeout time.Duration, name string, args ...string) (out []byte, code int, err error)
}

type execRunner struct{}

func (execRunner) run(dir string, timeout time.Duration, name string, args ...string) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GH_PROMPT_DISABLED=1")
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && ctx.Err() == nil {
		return out, exit.ExitCode(), nil
	}
	if err != nil {
		return out, -1, err
	}
	return out, 0, nil
}

type acceptanceResult struct {
	accepted bool
	at       *float64 // known only from pull request metadata
}

// githubSlug reads owner/name from a GitHub remote URL.
func githubSlug(url string) string {
	url = strings.TrimSuffix(strings.TrimSpace(url), ".git")
	for _, prefix := range []string{"git@github.com:", "ssh://git@github.com/", "https://github.com/", "http://github.com/"} {
		if rest, ok := strings.CutPrefix(url, prefix); ok && strings.Count(rest, "/") == 1 {
			return rest
		}
	}
	return ""
}

func checkAcceptance(r commandRunner, repo, branch, base, head string, started float64) (acceptanceResult, error) {
	git := func(timeout time.Duration, args ...string) ([]byte, int, error) {
		return r.run(repo, timeout, "git", append([]string{"--git-dir=" + repo}, args...)...)
	}
	if base == "" || head == "" {
		return acceptanceResult{}, errors.New("missing task base or head")
	}
	out, code, err := git(5*time.Second, "config", "--get", "remote.origin.url")
	if err != nil || code != 0 || githubSlug(string(out)) == "" {
		return acceptanceResult{}, errors.New("GitHub origin unavailable")
	}
	// GitHub's REST API only: `gh pr list` runs a GraphQL query whose cost
	// grows with every pull request's commits, and that quota is shared by
	// every gh caller on the account. The head filter names the origin's own
	// owner, so a pull request from a fork is not seen.
	slug := githubSlug(string(out))
	owner, _, _ := strings.Cut(slug, "/")
	unavailable := errors.New("pull request metadata unavailable")
	rest := func(v any, path string, fields ...string) bool {
		args := []string{"api", "-X", "GET", path}
		for _, field := range append(fields, "per_page=100") {
			args = append(args, "-f", field)
		}
		out, code, err := r.run(repo, 20*time.Second, "gh", args...)
		return err == nil && code == 0 && json.Unmarshal(out, v) == nil
	}
	var prs []struct {
		Number    int             `json:"number"`
		CreatedAt time.Time       `json:"created_at"`
		MergedAt  json.RawMessage `json:"merged_at"`
		Head      struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if !rest(&prs, "repos/"+slug+"/pulls", "head="+owner+":"+branch, "base="+base, "state=all") {
		return acceptanceResult{}, unavailable
	}
	// A rebase or an amend, as a release gate makes, gives the recorded commit
	// a new hash but keeps its author and author time.
	recorded := sync.OnceValue(func() string {
		out, code, err := git(5*time.Second, "show", "-s", "--format=%at %ae", head)
		if err != nil || code != 0 {
			return ""
		}
		return strings.TrimSpace(string(out))
	})
	result := acceptanceResult{}
	matched := false
	for _, pr := range prs {
		var merged *time.Time
		if pr.CreatedAt.IsZero() || pr.Head.SHA == "" || json.Unmarshal(pr.MergedAt, &merged) != nil || merged != nil && (merged.IsZero() || seconds(*merged) < started) {
			continue
		}
		related := pr.Head.SHA == head
		if !related && seconds(pr.CreatedAt) >= math.Floor(started) {
			_, code, err := git(10*time.Second, "merge-base", "--is-ancestor", head, pr.Head.SHA)
			related = err == nil && code == 0
		}
		if !related { // only now is the pull request's own commit list needed
			var commits []struct {
				SHA    string `json:"sha"`
				Commit struct {
					Author struct {
						Date  time.Time `json:"date"`
						Email string    `json:"email"`
					} `json:"author"`
				} `json:"commit"`
			}
			if !rest(&commits, fmt.Sprintf("repos/%s/pulls/%d/commits", slug, pr.Number)) {
				return acceptanceResult{}, unavailable
			}
			for _, commit := range commits {
				author := commit.Commit.Author
				related = related || commit.SHA == head || fmt.Sprintf("%d %s", author.Date.Unix(), author.Email) == recorded()
			}
		}
		if !related {
			continue
		}
		matched = true
		if merged != nil {
			if at := seconds(*merged); result.at == nil || at < *result.at {
				result.accepted, result.at = true, &at
			}
		}
	}
	if !matched {
		return acceptanceResult{}, errors.New("no pull request matches the task history")
	}
	return result, nil
}

type settleOptions struct {
	dryRun bool
	runner commandRunner
}

type settleRun struct {
	rows    []map[string]any // acceptance_checked, then outcome_settled and outcome_unanswered, in order
	waiting []map[string]any // ended outcomes held for late spend; never written
	settled []string         // clusters with every outcome written after this run
	input   settleInput
}

func (a app) settleInput(rows []settleRow, now float64) (settleInput, error) {
	in := settleInput{rows: rows, now: now, state: a.state}
	exp, err := a.readExperiment()
	if err != nil {
		return in, err
	}
	in.set = exp.clusterSettings()
	book, err := readPrices()
	if err != nil {
		return in, err
	}
	in.book = book
	if !slices.ContainsFunc(rows, func(row settleRow) bool { return row.Event == "segment_started" }) {
		return in, nil // no contract rows: no cluster to settle
	}
	var coverage stepCoverage
	in.steps, coverage = readStepsWith(transcriptRoot(), time.Time{}, time.Unix(int64(now)+1, 0), book)
	in.coverage = &coverage
	return in, nil
}

// settle checks acceptance for open tasks of unsettled clusters and writes the
// outcomes whose windows have ended, each once under the current settlement logic,
// and the proofs of unanswered ones.
func (a app) settle(opts settleOptions, out io.Writer) (settleRun, error) {
	var run settleRun
	rows, err := a.settleLedger()
	if err != nil {
		return run, err
	}
	now := roundSeconds(a.clock())
	in, err := a.settleInput(rows, now)
	if err != nil {
		return run, err
	}
	x := newSettleIndex(in)
	x.in.pending = a.pendingSpend(x)
	// 1. Acceptance for open branch tasks of clusters not yet settled.
	// Each check is a call to the host. A task is asked again only after a
	// wait that doubles with every check, from acceptanceRetry up to a day,
	// except when an acceptance outcome of its cluster is ready to be written
	// and needs the answer now.
	checked := map[string]bool{}
	attempts := map[string]acceptanceAttempt{}
	attemptsPath := filepath.Join(a.state, "acceptance-checks.json")
	_ = readJSONOptional(attemptsPath, &attempts)
	asked := false
	for _, c := range x.clusters {
		if x.settledCluster(c) {
			continue
		}
		due := slices.ContainsFunc(x.outcomes(c), func(o pendingOutcome) bool {
			return o.ended && !x.written[o.key] && strings.Contains(o.key, "_acceptance\x00")
		})
		for _, member := range c.Tasks {
			if checked[member.Task] {
				continue
			}
			last := attempts[member.Task]
			if !due && now < last.At+last.wait() {
				continue
			}
			checked[member.Task] = true
			row, called := x.acceptanceCheck(opts.runner, member.Task, now)
			if called {
				attempts[member.Task] = acceptanceAttempt{At: now, Tries: last.Tries + 1}
				asked = true
			}
			if row != nil {
				run.rows = append(run.rows, row)
			}
		}
	}
	if asked && !opts.dryRun {
		_ = writeJSONAtomic(attemptsPath, attempts)
	}
	if len(run.rows) > 0 {
		for _, row := range run.rows {
			raw, err := json.Marshal(row)
			if err != nil {
				return run, err
			}
			parsed, _ := parseSettleRow(len(in.rows), raw)
			in.rows = append(in.rows, parsed)
		}
		x = newSettleIndex(in)
		x.in.pending = a.pendingSpend(x)
	}
	// 2. Outcomes whose windows have ended.
	run.collect(x)
	if opts.dryRun {
		for _, row := range append(slices.Clone(run.rows), run.waiting...) {
			if err := encodeJSON(out, row); err != nil {
				return run, err
			}
		}
		return run, nil
	}
	run.input = x.in
	return run, a.publishSettlement(&run)
}

func (run *settleRun) collect(x *settleIndex) {
	run.waiting, run.settled = nil, nil
	priced := map[string]bool{}
	if len(x.unpriced) > 0 {
		for _, st := range x.in.steps {
			priced[st.id] = priced[st.id] || st.cost.known
		}
	}
	for _, c := range x.clusters {
		for _, o := range x.outcomes(c) {
			// The step that lacked a price must still be there, and no other may
			// be lost: the window would settle too low. Rows from before
			// window_steps, such as the 47 of 2026-12-22 and 2026-12-23 checked
			// in a dry run, have only the named step to go by.
			old := x.unpriced[o.key]
			late := x.written[o.key] && priced[old.step]
			switch {
			case !o.ended || x.written[o.key] && (!late || o.waiting != ""):
			case o.waiting != "":
				parts := strings.Split(o.key, "\x00") // kind, cluster, agent, stimulus
				run.waiting = append(run.waiting, map[string]any{"waiting": o.waiting, "kind": parts[0],
					"cluster": parts[1], "agent": parts[2], "stimulus": parts[3]})
			default:
				row := o.row()
				if late && (row["status"] == statusMissing || old.steps != nil && row["window_steps"].(int) < *old.steps) {
					break // something else in the window is still unknown, or lost
				}
				run.rows = append(run.rows, row)
				x.written[o.key] = true
				delete(x.unpriced, o.key)
				if row["usd"] == 0.0 && row["status"] == statusComplete {
					x.free[o.key] = row["window"].([]float64)[1]
				}
			}
			if to, ok := x.free[o.key]; ok {
				if row := x.unanswered(c, o.key, to); row != nil {
					run.rows = append(run.rows, row)
					delete(x.free, o.key)
				}
			}
		}
		if x.settledCluster(c) {
			run.settled = append(run.settled, c.ID)
		}
	}
}

func (x *settleIndex) settledCluster(c *settleCluster) bool {
	if !x.closed(c) {
		return false
	}
	for _, o := range x.outcomes(c) {
		if !x.written[o.key] {
			return false
		}
	}
	return true
}

func (a app) pendingSpend(x *settleIndex) map[string]string {
	learning := a.learningEnabled()
	session, agent, done := map[string]string{}, map[string]string{}, map[string]bool{}
	terminal := map[string]bool{}
	for _, id := range x.jobOrder {
		j := x.jobs[id]
		session[id] = j.session
		agent[id], _, _ = strings.Cut(j.rule, "\x00")
	}
	var delivered []string
	for _, row := range x.in.rows {
		switch row.Event {
		case "delivered":
			delivered = append(delivered, row.Job)
			agent[row.Job] = row.Agent
			terminal[row.Job] = true
		case "withheld", "merged", "expired":
			terminal[row.Job] = true
			done[row.Job] = true
		case "reviewed", "checked", "followup_expired":
			done[row.Job] = true
		}
	}
	quiet := map[string]bool{}
	pending := map[string]string{}
	notes := map[string]map[string]bool{}
	unreadable := map[string]bool{}
	for _, job := range x.jobOrder {
		j := x.jobs[job]
		s := safeSession(j.session)
		if s == "" || job != safeSession(job) {
			continue
		}
		path := filepath.Join(a.state, "running", agentLock(s, agent[job]))
		lock, err := readRunningLock(path)
		info, statErr := os.Stat(path)
		if !j.finished && err == nil && statErr == nil && !a.slotExpired(time.Since(info.ModTime()), lock.Job) && (lock.Job == "" || lock.Job == job) && (lock.PID <= 0 || !processGone(lock.PID)) {
			pending[job] = "research"
		}
		if !terminal[job] {
			queue, seen := notes[s]
			if !seen {
				var err error
				queue, err = a.pendingDelivery(s)
				notes[s], unreadable[s] = queue, err != nil
			}
			if unreadable[s] || queue[job] {
				pending[job] = "delivery"
			}
		}
		if j.group != "" {
			binding, err := a.readBinding(s, j.group)
			if err != nil || binding.PID > 0 && !processGone(binding.PID) {
				pending[job] = "binding"
			}
		}
	}
	queues := map[string][]followup{}
	for _, job := range delivered {
		s := safeSession(session[job])
		if s == "" {
			continue
		}
		if (learning || slices.ContainsFunc(x.attempts, func(at settleAttempt) bool { return at.job == job && at.phase == "judge" && !at.finished })) && a.reviewInProgress(job) {
			pending[job] = "judging"
			continue
		}
		if a.runningFollowup(s, agent[job], job) {
			if learning {
				pending[job] = "judging"
			}
			continue
		}
		if done[job] {
			continue
		}
		queue, ok := queues[s]
		if !ok {
			var err error
			queue, err = a.readFollowups(s)
			if err != nil {
				if learning {
					pending[job] = "judging"
				}
				continue
			}
			queues[s] = queue
			if state, err := a.readSession(s); err == nil {
				quiet[s] = state.quiet(x.in.now, queue)
			}
		}
		if slices.ContainsFunc(queue, func(f followup) bool { return f.Job == job }) {
			if learning && !quiet[s] {
				pending[job] = "judging"
			}
		}
	}
	return pending
}

func (a app) pendingDelivery(session string) (map[string]bool, error) {
	path := filepath.Join(a.state, "notes", session)
	entries, err := os.ReadDir(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	pending := map[string]bool{}
	for _, entry := range entries {
		job, pid, claimed := noteFileIdentity(entry.Name())
		if !entry.Type().IsRegular() || job == "" || a.noteTerminal(job) || claimed && pid <= 0 {
			continue
		}
		if claimed && !processGone(pid) {
			pending[job] = true
			continue
		}
		var note noteRecord
		if readJSON(filepath.Join(path, entry.Name()), &note) == nil && note.Job == job && nowSeconds()-note.Created <= noteTTL.Seconds() {
			pending[job] = true
		}
	}
	return pending, nil
}

// acceptanceRetry is the wait after a task's first acceptance check.
const acceptanceRetry = 15 * time.Minute

// acceptanceAttempt is when a task's acceptance was last asked of the host,
// answered or not, and how many times it has been asked.
type acceptanceAttempt struct {
	At    float64 `json:"at"`
	Tries int     `json:"tries"`
}

func (t acceptanceAttempt) wait() float64 {
	if t.Tries == 0 {
		return 0
	}
	return min(acceptanceRetry.Seconds()*math.Pow(2, float64(min(t.Tries-1, 10))), (24 * time.Hour).Seconds())
}

// acceptanceCheck returns the acceptance_checked row for an open branch task,
// or nil, and whether it asked the host.
func (x *settleIndex) acceptanceCheck(r commandRunner, task string, now float64) (map[string]any, bool) {
	start, ok := x.started[task]
	if !ok || start.Kind != "branch" || start.Repo == "" || r == nil {
		return nil, false
	}
	from := start.At
	for _, check := range x.accepts[task] {
		if check.acceptedFlag() {
			return nil, false
		}
		if to := check.extra.CoveredTo; to != nil && *to > from {
			from = *to
		}
	}
	result, err := checkAcceptance(r, start.Repo, start.Branch, start.Base, start.Head, start.At)
	if err != nil {
		return nil, true // a failed check writes no coverage row
	}
	row := map[string]any{"event": "acceptance_checked", "task": task, "accepted": result.accepted,
		"covered_from": from, "covered_to": now, "source": "gh", "at": now}
	if result.at != nil {
		row["accepted_at"] = *result.at
	}
	return row, true
}

// publishSettlement appends the rows not already in the ledger and marks the
// settled clusters' state files, under the state lock.
func (a app) publishSettlement(run *settleRun) error {
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := a.recoverContract(); err != nil {
		return err
	}
	current, err := a.settleLedger()
	if err != nil {
		return err
	}
	var fresh []map[string]any
	for _, row := range run.rows {
		if row["event"] == "acceptance_checked" {
			fresh = append(fresh, row)
			raw, err := json.Marshal(row)
			if err != nil {
				return err
			}
			parsed, _ := parseSettleRow(len(current), raw)
			current = append(current, parsed)
		}
	}
	in := run.input
	in.rows = current
	x := newSettleIndex(in)
	x.in.pending = a.pendingSpend(x)
	run.rows = fresh
	run.collect(x)
	publication := contractPublication{Rows: run.rows}
	for task, checks := range x.accepts {
		if !slices.ContainsFunc(checks, func(row settleRow) bool { return row.acceptedFlag() }) {
			continue
		}
		var state taskState
		if err := readJSON(a.taskPath(task), &state); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if !state.Accepted {
			state.Accepted = true
			raw, err := json.Marshal(state)
			if err != nil {
				return err
			}
			publication.States = append(publication.States, stateWrite{Path: filepath.Join("tasks", task+".json"), Value: raw})
		}
	}
	for _, id := range run.settled {
		var c cluster
		if err := readJSON(a.clusterPath(id), &c); err != nil || c.Settled && c.SettleLogic >= settleLogic {
			continue
		}
		c.Settled = true
		c.SettleLogic = settleLogic
		raw, err := json.Marshal(c)
		if err != nil {
			return err
		}
		publication.States = append(publication.States, stateWrite{Path: filepath.Join("clusters", id+".json"), Value: raw})
	}
	if len(publication.Rows) == 0 && len(publication.States) == 0 {
		return nil
	}
	return a.publishContract(publication)
}

// ---- the hook side ----

const settleLock = ".settle" // not *.lock, so it takes no research slot

// spawnSettle starts `subconscious settle STATE` detached. A test binary must
// never start itself, so tests replace this.
var spawnSettle = func(a app, dir string) (int, error) {
	if testing.Testing() {
		return 0, errors.New("settlement is not spawned from tests")
	}
	return a.spawnDetached("settle", dir)
}

// settleScanEvery is the least time between background settlements. Each reads
// every transcript several times, and outcome windows last days.
const settleScanEvery = 3 * time.Hour

// scheduleSettle starts settlement detached when a cluster state file shows
// windows ended and no current settled marker. It reads only small state files, never
// the ledger, takes no lock and never waits.
func (a app) scheduleSettle() {
	if a.disabled() {
		return
	}
	running := filepath.Join(a.state, "running")
	lock := filepath.Join(running, settleLock)
	if pid, err := lockPID(lock); err == nil && pid > 0 && !processGone(pid) {
		return
	}
	stamp := filepath.Join(running, ".settle-scan")
	if info, err := os.Stat(stamp); err == nil && time.Since(info.ModTime()) < settleScanEvery {
		return
	}
	if os.MkdirAll(running, 0o777) != nil || os.WriteFile(stamp, nil, 0o666) != nil {
		return
	}
	paths, _ := filepath.Glob(filepath.Join(a.state, "clusters", "*.json"))
	now := a.clock()
	for _, path := range paths {
		var c cluster
		if readJSON(path, &c) != nil || c.Settled && c.SettleLogic >= settleLogic || (c.Closed == "" && !c.due(now)) {
			continue
		}
		_ = os.Remove(lock)
		_, _ = a.startDetached("settle", a.state, settleLock, func(dir string) (int, error) { return spawnSettle(a, dir) })
		return
	}
}

// ---- reconciliation ----

type reconcileBucket struct {
	Steps        int     `json:"steps"`
	UnknownSteps int     `json:"unknown_steps"`
	USD          float64 `json:"priced_usd"`
	// MaxUSD is the largest priced step, kept on the total only.
	MaxUSD float64 `json:"-"`
}

type spendBucket struct {
	Calls        int     `json:"rows"`
	UnknownCalls int     `json:"unknown_rows"`
	USD          float64 `json:"priced_usd"`
}

type reconcileReport struct {
	From, To     float64                     `json:"-"`
	Window       [2]string                   `json:"window"`
	Steps        map[string]*reconcileBucket `json:"steps"`
	StepTotal    reconcileBucket             `json:"step_total"`
	Spend        map[string]*spendBucket     `json:"sub_mind_spend"`
	SpendTotal   spendBucket                 `json:"sub_mind_total"`
	Settled      int                         `json:"closed_clusters_settled"`
	Unsettled    []string                    `json:"closed_clusters_not_settled"`
	OpenClusters int                         `json:"open_clusters"`
}

const (
	bucketMeasured   = "in a measured cluster window"
	bucketOutside    = "in a cluster, outside every window"
	bucketUnmeasured = "collided, after-window or before a task step"
	bucketNoSegment  = "session with no segment_started"
	bucketBefore     = "before the first contract row"
)

// reconcile accounts for every main-agent step and every sub-mind ledger row
// with a cost in [from, to), and checks that the buckets sum to the totals.
func reconcile(x *settleIndex, from, to float64) (reconcileReport, error) {
	r := reconcileReport{From: from, To: to, Steps: map[string]*reconcileBucket{}, Spend: map[string]*spendBucket{}}
	for _, name := range []string{bucketMeasured, bucketOutside, bucketUnmeasured, bucketNoSegment, bucketBefore} {
		r.Steps[name] = &reconcileBucket{}
	}
	add := func(b *reconcileBucket, c apiCost) {
		b.Steps++
		if c.known {
			b.USD += c.usd
		} else {
			b.UnknownSteps++
		}
	}
	for _, st := range x.in.steps {
		at := seconds(st.at)
		if st.boundary || at < from || at >= to {
			continue
		}
		add(&r.StepTotal, st.cost)
		if st.cost.known {
			r.StepTotal.MaxUSD = max(r.StepTotal.MaxUSD, st.cost.usd)
		}
		add(r.Steps[x.stepBucket(st.session, at)], st.cost)
	}
	steps, usd, unknown := 0, 0.0, 0
	for _, b := range r.Steps {
		steps, usd, unknown = steps+b.Steps, usd+b.USD, unknown+b.UnknownSteps
	}
	if steps != r.StepTotal.Steps || unknown != r.StepTotal.UnknownSteps || !closeTo(usd, r.StepTotal.USD) {
		return r, fmt.Errorf("step buckets %d steps $%.6f do not sum to the total %d steps $%.6f", steps, usd, r.StepTotal.Steps, r.StepTotal.USD)
	}
	for _, item := range x.spendRows(from, to) {
		b := r.Spend[item.bucket]
		if b == nil {
			b = &spendBucket{}
			r.Spend[item.bucket] = b
		}
		for _, target := range []*spendBucket{b, &r.SpendTotal} {
			target.Calls++
			if item.cost.known {
				target.USD += item.cost.usd
			} else {
				target.UnknownCalls++
			}
		}
	}
	calls, usd, unknown := 0, 0.0, 0
	for _, b := range r.Spend {
		calls, usd, unknown = calls+b.Calls, usd+b.USD, unknown+b.UnknownCalls
	}
	if calls != r.SpendTotal.Calls || unknown != r.SpendTotal.UnknownCalls || !closeTo(usd, r.SpendTotal.USD) {
		return r, fmt.Errorf("spend buckets %d rows $%.6f do not sum to the total %d rows $%.6f", calls, usd, r.SpendTotal.Calls, r.SpendTotal.USD)
	}
	r.Unsettled = []string{}
	for _, c := range x.clusters {
		switch {
		case !x.closed(c):
			r.OpenClusters++
		case x.settledCluster(c):
			r.Settled++
		default:
			r.Unsettled = append(r.Unsettled, c.ID)
		}
	}
	r.Window = [2]string{time.Unix(int64(from), 0).UTC().Format(time.RFC3339), time.Unix(int64(to), 0).UTC().Format(time.RFC3339)}
	return r, nil
}

func closeTo(a, b float64) bool { return math.Abs(a-b) <= 1e-9*max(1, math.Abs(a), math.Abs(b)) }

func (x *settleIndex) stepBucket(session string, at float64) string {
	starts := x.segStarts[session]
	switch {
	case len(starts) == 0:
		return bucketNoSegment
	case at < starts[0].At:
		return bucketBefore
	}
	c := x.byID[x.clusterAt(session, at)]
	if c == nil {
		return bucketUnmeasured
	}
	if x.inWindow(c, at) {
		return bucketMeasured
	}
	return bucketOutside
}

// inWindow reports whether at falls in a measured window of c.
func (x *settleIndex) inWindow(c *settleCluster, at float64) bool {
	if !x.measured(c) {
		return false
	}
	if to, _ := x.window(c, c.Started); at >= c.Started && at < to {
		return true
	}
	for _, rule := range c.rules {
		if to, _ := x.window(c, rule.At); at >= rule.At && at < to {
			return true
		}
	}
	return false
}

type spendItem struct {
	bucket string
	cost   apiCost
}

// spendRows classifies every ledger row carrying a sub-mind cost in [from, to):
// research and binding are operating cost, or learning cost in a withheld arm;
// judging is learning cost; the rest is attributed to no cluster, by cause.
func (x *settleIndex) spendRows(from, to float64) []spendItem {
	var items []spendItem
	addCalls := func(bucket string, calls []pricedCall, at time.Time, log string) {
		if len(calls) == 0 {
			items = append(items, spendItem{bucket, apiCost{}})
			return
		}
		for _, call := range calls {
			items = append(items, spendItem{bucket, known([]pricedCall{call}, x.in.book, at, log)})
		}
	}
	for _, id := range x.jobOrder {
		j := x.jobs[id]
		if !j.finished && j.at >= from && j.at < to {
			items = append(items, spendItem{x.jobBucket(j, "research", j.at), apiCost{}})
		}
	}
	for _, at := range x.attempts {
		row := x.in.rows[at.line]
		if row.At < from || row.At >= to {
			continue
		}
		bucket := "no cluster: " + strings.TrimPrefix(row.Event, "utility_attempt_")
		if at.phase != "" {
			bucket = "no cluster: " + at.phase
		}
		if j := x.jobs[at.job]; j != nil && (at.phase == "binding" || at.phase == "judge") {
			if len(at.parts) > 0 {
				for _, part := range at.parts {
					items = append(items, spendItem{x.jobBucket(j, at.phase, part.at), part.cost})
				}
				continue
			}
			bucket = x.jobBucket(j, at.phase, at.at)
		}
		if !at.finished {
			items = append(items, spendItem{bucket, apiCost{}})
			continue
		}
		stamp := time.Time{}
		if at.priceAt > 0 {
			stamp = dashboardTime(at.priceAt)
		}
		log := ""
		if at.phase == "binding" && at.job != "" && at.job == safeSession(at.job) {
			log = filepath.Join(x.in.state, "runs", at.job, "binding", "codex.log")
		}
		addCalls(bucket, at.calls, stamp, log)
	}
	reserved := map[string]settleRow{}
	for _, row := range x.in.rows {
		switch row.Event {
		case "inventor_call_started":
			reserved[row.Attempt] = row
		case "inventor_call_finished":
			delete(reserved, row.Attempt)
		}
		if row.At < from || row.At >= to {
			continue
		}
		switch row.Event {
		case "finished":
			j := x.jobs[row.Job]
			if row.launchFailed() {
				continue
			}
			log := ""
			if row.Job != "" && row.Job == safeSession(row.Job) {
				log = filepath.Join(x.in.state, "runs", row.Job, "codex.log")
			}
			if j == nil {
				addCalls("no cluster: research of an unknown job", row.Calls, time.Time{}, log)
				continue
			}
			bucket := x.jobBucket(j, "research", j.at)
			if len(row.Calls) == 0 {
				items = append(items, spendItem{bucket, x.researchCost(row, j)})
				continue
			}
			addCalls(bucket, row.Calls, dashboardTime(j.at), log)
			continue
		case "inventor_call_finished":
		default:
			continue
		}
		bucket := "no cluster: " + strings.TrimPrefix(row.Event, "utility_attempt_")
		if row.Stage != "" {
			bucket = "no cluster: " + row.Stage
		} else if row.Phase != "" {
			bucket = "no cluster: " + row.Phase
		}
		addCalls(bucket, row.Calls, dashboardTime(row.At), "")
	}
	for _, row := range reserved {
		if row.At < from || row.At >= to {
			continue
		}
		bucket := "no cluster: inventor_call_started"
		if row.Phase != "" {
			bucket = "no cluster: " + row.Phase
		}
		items = append(items, spendItem{bucket, apiCost{}})
	}
	return items
}

func (x *settleIndex) jobBucket(j *settleJob, phase string, at float64) string {
	c := x.byID[j.cluster]
	switch {
	case c == nil:
		return "no cluster: " + phase + " outside a cluster"
	case !x.inWindow(c, j.at):
		return "no cluster: " + phase + " after the windows"
	case phase == "judge":
		return "learning"
	}
	from := c.Started
	for _, rule := range c.rules {
		if rule.Agent+"\x00"+rule.Stimulus == j.rule && rule.At <= j.at {
			if rule.withheld() {
				return "learning"
			}
			from = rule.At
		}
	}
	if to, _ := x.window(c, from); phase == "binding" && at >= to {
		return "learning"
	}
	return "operating"
}

// ---- command line ----

func (a app) settleCLI(args []string, out io.Writer) error {
	switch {
	case len(args) == 0:
		_, err := a.settle(settleOptions{runner: execRunner{}}, io.Discard)
		return err
	case len(args) == 1 && args[0] == "--dry-run":
		_, err := a.settle(settleOptions{dryRun: true, runner: execRunner{}}, out)
		return err
	case len(args) == 1 && args[0] == a.state: // the detached run a hook started
		defer os.Remove(filepath.Join(a.state, "running", settleLock))
		// Nobody waits for this run, so it stays behind the user's own work.
		runtime.GOMAXPROCS(min(2, runtime.GOMAXPROCS(0)))
		run, err := a.settle(settleOptions{runner: execRunner{}}, io.Discard)
		if err != nil {
			return err
		}
		// Only now: hooks wait on the state lock that settle takes, and Unix cannot undo this.
		lowerPriority()
		return a.refreshAfterSettle(run, defaultReportOptions())
	case len(args) == 2 && args[0] == "--reconcile":
		days, err := strconv.Atoi(args[1])
		if err != nil || days < 1 {
			return fmt.Errorf("usage: subconscious settle --reconcile DAYS")
		}
		report, err := a.reconcileDays(days)
		if err != nil {
			return err
		}
		return printJSON(out, report, "  ")
	}
	return fmt.Errorf("usage: subconscious settle [--dry-run | --reconcile DAYS]")
}

// refreshAfterSettle rewrites the estimate cache when settlement wrote an
// outcome or an unanswered proof. It runs in the detached settle process, never in a hook.
func (a app) refreshAfterSettle(run settleRun, opts reportOptions) error {
	for _, row := range run.rows {
		if row["event"] == "outcome_settled" || row["event"] == unansweredEvent {
			_, err := a.refreshEstimate(opts)
			return err
		}
	}
	return nil
}

func (a app) reconcileDays(days int) (reconcileReport, error) {
	report, _, err := a.reconcileDaysCoverage(days)
	return report, err
}

// contractSpend reconciles every step since recording began, independently of
// the report's rolling display window. Each session's pre-contract gaps are
// excluded from the coverage needed for the unmeasured-spend guard.
func (a app) contractSpend(in settleInput, readSteps func(string, time.Time, time.Time, priceBook) ([]mainStep, stepCoverage)) (reconcileReport, stepCoverage, error) {
	from := min(newSettleIndex(in).contractStart(), in.now)
	var coverage stepCoverage
	in.steps, coverage = readSteps(transcriptRoot(), dashboardTime(from), time.Unix(int64(in.now)+1, 0), in.book)
	in.coverage = &coverage
	x := newSettleIndex(in)
	report, err := reconcile(x, from, in.now)
	return report, x.coverageSinceContract(coverage), err
}

// reconcileDaysCoverage reconciles the last days days.
func (a app) reconcileDaysCoverage(days int) (reconcileReport, stepCoverage, error) {
	rows, err := a.settleLedger()
	if err != nil {
		return reconcileReport{}, stepCoverage{}, err
	}
	now := a.clock()
	from := now - float64(days)*24*3600
	exp, err := a.readExperiment()
	if err != nil {
		return reconcileReport{}, stepCoverage{}, err
	}
	in := settleInput{rows: rows, set: exp.clusterSettings(), now: now, state: a.state}
	if in.book, err = readPrices(); err != nil {
		return reconcileReport{}, stepCoverage{}, err
	}
	var coverage stepCoverage
	in.steps, coverage = readStepsWith(transcriptRoot(), time.Unix(int64(from), 0), time.Unix(int64(now)+1, 0), in.book)
	in.coverage = &coverage
	x := newSettleIndex(in)
	report, err := reconcile(x, from, now)
	return report, coverage, err
}

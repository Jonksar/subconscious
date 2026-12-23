package subconscious

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// Outcomes of the design's "Outcome" section, computed from ledger rows and
// main-agent steps, persisted jobs and codex logs. Nothing here writes;
// settle.go does the publication.

// segKey names one segment of one context.
type segKey struct {
	session string
	segment int
}

// settleRow is one ledger line: the shared row, the fields settlement reads
// that ledgerRow lacks or types differently, and the raw bytes for hashing.
type settleRow struct {
	ledgerRow
	extra settleExtra
	line  int
	raw   []byte
}

type settleExtra struct {
	Accepted     json.RawMessage `json:"accepted"` // acceptance_checked: bool; outcome_settled: count
	AcceptedAt   *float64        `json:"accepted_at"`
	CoveredFrom  *float64        `json:"covered_from"`
	CoveredTo    *float64        `json:"covered_to"`
	Status       string          `json:"status"`
	Reason       string          `json:"reason"`
	Window       []float64       `json:"window"`
	USD          *float64        `json:"usd"`
	SpendUSD     *float64        `json:"spend_usd"`
	OperatingUSD *float64        `json:"operating_usd"`
	LearningUSD  *float64        `json:"learning_usd"`
	WatchingUSD  *float64        `json:"watching_usd"`
	MissingTasks int             `json:"missing_tasks"`
	WindowSteps  *int            `json:"window_steps"` // a cost row: the steps it was built from
	Logic        int             `json:"logic"`        // outcome_settled: the settleLogic that wrote it
	Step         string          `json:"step"`         // task_started, task_seen: the tool_use id of the sighting's step
	Features     json.RawMessage `json:"features"`
}

func parseSettleRow(line int, raw []byte) (settleRow, bool) {
	row := settleRow{line: line, raw: raw}
	if json.Unmarshal(raw, &row.ledgerRow) != nil || row.Event == "" {
		return row, false
	}
	if row.Event != "outcome_settled" && row.Event != unansweredEvent { // a system outcome has no agent
		row.Agent = agentName(row.Agent)
	}
	_ = json.Unmarshal(raw, &row.extra) // best effort: a mistyped field stays empty
	return row, true
}

// cohort and withheld read the fields ledgerRow.UnmarshalJSON normalises.
func (r settleRow) cohort() []string { return r.CohortTasks }

func (r settleRow) withheld() bool { return r.Arm != nil && *r.Arm }

// free reports a complete cost outcome of zero.
func (r settleRow) free() bool {
	return (r.Kind == "system_cost" || r.Kind == "rule_cost") && r.extra.Status == statusComplete && r.extra.USD != nil && *r.extra.USD == 0 &&
		len(r.extra.Window) == 2
}

// end is the end of the row's window, or 0 without one.
func (r settleRow) end() float64 {
	if len(r.extra.Window) != 2 {
		return 0
	}
	return r.extra.Window[1]
}

func (r settleRow) acceptedFlag() bool {
	var flag bool
	return json.Unmarshal(r.extra.Accepted, &flag) == nil && flag
}

func (r settleRow) count(raw json.RawMessage) int {
	var n int
	_ = json.Unmarshal(raw, &n)
	return n
}

func outcomeKey(kind, cluster, agent, stimulus string) string {
	return kind + "\x00" + cluster + "\x00" + agent + "\x00" + stimulus
}

type settleInput struct {
	rows     []settleRow
	steps    []mainStep
	set      clusterSettings
	now      float64
	book     priceBook
	state    string
	coverage *stepCoverage
	pending  map[string]string
}

// settleCluster is a replayed cluster with what the ledger adds to it.
type settleCluster struct {
	cluster
	holdout     bool
	period      int
	workspace   string
	unmeasured  bool    // started while learning was off
	assigned    bool    // has a cluster_started row, so a draw put it in an arm
	censorAt    float64 // first collision or switch after its start; 0 for none
	rules       []settleRow
	lines       []int // contract rows about the cluster, for the inputs hash
	createdLine int
}

// settleJob is one research job and the spend it caused.
type settleJob struct {
	id, session, rule, group, cluster string
	at                                float64
	research                          []apiCost
	note, withheld                    bool
	finished                          bool
	launchFailed, pausedJudge         bool
	binding, judging                  []apiCost
	lines                             []int
}

type stepTask struct {
	task string // empty when unattributed
}

type settleIndex struct {
	in             settleInput
	clusters       []*settleCluster
	byID           map[string]*settleCluster
	owner          map[segKey]string
	transitions    map[segKey]segmentTransition
	segStarts      map[string][]settleRow // segment_started per session, in ledger order
	started        map[string]settleRow   // first task_started per task
	seen           map[string][]settleRow // task_seen rows per session
	jobs           map[string]*settleJob
	jobOrder       []string
	stepTask       []stepTask // parallel to in.steps
	written        map[string]bool
	free           map[string]float64     // window end of each zero-cost outcome not proven unanswered
	unpriced       map[string]unpricedRow // the cost outcomes a missing price left missing
	accepts        map[string][]settleRow // acceptance_checked per task
	switches       []settleRow
	bindings       []settleBinding
	attempts       []settleAttempt
	orphanJobs     []settleRow
	hasAssignments bool
}

type settleBinding struct {
	waker string // the job whose worker ran the binder
	cost  apiCost
	at    float64
	parts []timedCost // when set, the cost split by call time (see readAttempts)
	rules []string
	line  int
}

func newSettleIndex(in settleInput) *settleIndex {
	in.book = in.book.withProofs(in.state)
	x := &settleIndex{in: in, byID: map[string]*settleCluster{}, segStarts: map[string][]settleRow{},
		started: map[string]settleRow{}, jobs: map[string]*settleJob{}, written: map[string]bool{}, free: map[string]float64{}, unpriced: map[string]unpricedRow{},
		accepts: map[string][]settleRow{}, seen: map[string][]settleRow{}}
	ledger := make([]ledgerRow, len(in.rows))
	for i, row := range in.rows {
		ledger[i] = row.ledgerRow
	}
	replay := replayClusters(ledger, in.set)
	x.owner = replay.store.owners
	for _, id := range replay.store.order {
		c := &settleCluster{cluster: replay.store.clusters[id], createdLine: -1}
		x.clusters = append(x.clusters, c)
		x.byID[id] = c
	}
	for _, row := range replay.rows {
		if row["event"] != "cluster_collided" {
			continue
		}
		at, _ := row["at"].(float64)
		for _, id := range row["clusters"].([]string) {
			if c := x.byID[id]; c != nil && (c.censorAt == 0 || at < c.censorAt) {
				c.censorAt = at
			}
		}
	}
	for _, row := range in.rows {
		switch row.Event {
		case "segment_started":
			x.segStarts[row.Session] = append(x.segStarts[row.Session], row)
		case "task_started":
			if _, ok := x.started[row.Task]; !ok {
				x.started[row.Task] = row
			}
		case "task_seen":
			x.seen[row.Session] = append(x.seen[row.Session], row)
			if c := x.byID[clusterID(row.Session, row.Segment, row.At)]; c != nil && c.createdLine < 0 {
				c.createdLine = row.line
			}
		case "cluster_started":
			x.hasAssignments = true
			if c := x.byID[row.Cluster]; c != nil {
				c.holdout = row.Holdout != nil && *row.Holdout
				c.unmeasured = row.Learning != nil && !*row.Learning
				c.period, c.workspace, c.assigned = row.Period, row.Workspace, true
				c.createdLine = row.line
				c.lines = append(c.lines, row.line)
			}
		case "cluster_joined", "task_admitted", "cluster_closed":
			if c := x.byID[row.Cluster]; c != nil {
				c.lines = append(c.lines, row.line)
			}
		case "cluster_collided":
			for _, id := range row.Clusters {
				if c := x.byID[id]; c != nil {
					c.lines = append(c.lines, row.line)
				}
			}
		case "rule_eligible":
			if c := x.byID[row.Cluster]; c != nil {
				c.rules = append(c.rules, row)
			}
		case "learning_switched":
			x.switches = append(x.switches, row)
		case "acceptance_checked":
			x.accepts[row.Task] = append(x.accepts[row.Task], row)
		case "outcome_settled":
			// An outcome that does not stand under the current logic is settled again.
			key := outcomeKey(row.Kind, row.Cluster, row.Agent, row.Stimulus)
			x.written[key] = row.extra.stands(row.Kind)
			delete(x.unpriced, key)
			if step, ok := strings.CutPrefix(row.extra.Reason, unpricedStep+" "); ok && row.extra.Status == statusMissing {
				x.unpriced[key] = unpricedRow{step, row.extra.WindowSteps}
			}
			if row.free() {
				x.free[key] = row.end()
			}
		}
	}
	for key := range unansweredOutcomes(in.rows) {
		delete(x.free, key)
	}
	for _, c := range x.clusters {
		for _, sw := range x.switches {
			if sw.line > c.createdLine && sw.At >= c.Started && (c.censorAt == 0 || sw.At < c.censorAt) {
				c.censorAt = sw.At
			}
		}
		if c.censorAt > 0 {
			for _, sw := range x.switches {
				if sw.At == c.censorAt {
					c.lines = append(c.lines, sw.line)
				}
			}
		}
		for _, session := range c.Sessions {
			for _, seg := range x.segStarts[session] {
				c.lines = append(c.lines, seg.line)
			}
		}
		for _, member := range c.Tasks {
			if row, ok := x.started[member.Task]; ok {
				c.lines = append(c.lines, row.line)
			}
		}
	}
	// The first real assignment can occur in an already recorded segment.
	// Steps before that sighting still belong to its pre-experiment owner.
	for _, r := range in.rows {
		if r.Event != "cluster_started" && r.Event != "cluster_joined" {
			continue
		}
		key := segKey{r.Session, r.Segment}
		prev, current := x.byID[x.owner[key]], x.byID[r.Cluster]
		if prev == nil || prev.assigned || current == nil || !current.assigned || prev.Started >= r.At {
			continue
		}
		if x.transitions == nil {
			x.transitions = map[segKey]segmentTransition{}
		}
		if _, ok := x.transitions[key]; !ok {
			x.transitions[key] = segmentTransition{r.At, r.Cluster}
		}
	}
	x.readJobs()
	x.attributeSteps()
	return x
}

// segmentAt is the segment of session running at time at, 0 before the first.
func (x *settleIndex) segmentAt(session string, at float64) int {
	segment := 0
	for _, row := range x.segStarts[session] {
		if row.At <= at {
			segment = row.Segment
		}
	}
	return segment
}

type segmentTransition struct {
	at      float64
	cluster string
}

func (x *settleIndex) clusterAt(session string, at float64) string {
	key := segKey{session, x.segmentAt(session, at)}
	if split, ok := x.transitions[key]; ok && at >= split.at {
		return split.cluster
	}
	return x.owner[key]
}

// attempt is one metered sub-mind call; the first finished row settles it.
type settleAttempt struct {
	phase, job string
	calls      []pricedCall
	cost       apiCost
	parts      []timedCost // per call, for an attempt with no start row
	finished   bool
	started    bool // a start row recorded when the attempt began
	at         float64
	priceAt    float64
	line       int
}

// timedCost is the cost of one call and when it was made.
type timedCost struct {
	cost apiCost
	at   float64
}

func (x *settleIndex) readJobs() {
	sessions := map[string]string{}
	for _, row := range x.in.rows {
		if row.Job != "" && row.Session != "" {
			sessions[row.Job] = row.Session
		}
		if row.Event != "started" || row.Job == "" || x.jobs[row.Job] != nil {
			continue
		}
		cluster := row.Cluster
		if cluster == "" {
			cluster = x.clusterAt(row.Session, row.At)
		}
		x.jobs[row.Job] = &settleJob{id: row.Job, session: row.Session, at: row.At, group: row.Group, cluster: cluster,
			rule: row.Agent + "\x00" + ruleStimulus(row.Stimulus, row.Word), lines: []int{row.line}}
		x.jobOrder = append(x.jobOrder, row.Job)
	}
	for _, row := range x.in.rows {
		if row.Event != "finished" && !((row.Event == "utility_attempt_started" || row.Event == "utility_attempt_finished") &&
			(row.Phase == "binding" || row.Phase == "judge")) {
			continue
		}
		j := x.jobs[row.Job]
		if j == nil {
			j = x.savedJob(row.Job, sessions[row.Job])
			if j != nil {
				x.jobs[j.id] = j
				x.jobOrder = append(x.jobOrder, j.id)
			}
		}
		if j == nil {
			if row.launchFailed() {
				continue
			}
			if row.Session == "" {
				row.Session = sessions[row.Job]
			}
			x.orphanJobs = append(x.orphanJobs, row)
			continue
		}
		if row.Event == "finished" {
			j.finished = true
			j.launchFailed = row.launchFailed()
			j.research = append(j.research, x.researchCost(row, j))
			j.note = j.note || strings.TrimSpace(row.Note) != ""
			j.lines = append(j.lines, row.line)
		}
	}
	for _, row := range x.in.rows {
		if j := x.jobs[row.Job]; j != nil && row.Event == "withheld" {
			j.withheld = true
		}
	}
	for _, j := range x.jobs {
		if !j.finished {
			j.research = append(j.research, apiCost{})
		}
	}
	x.readAttempts()
	for _, at := range x.attempts {
		j := x.jobs[at.job]
		if j == nil || at.phase != "binding" && at.phase != "judge" {
			continue
		}
		j.lines = append(j.lines, at.line)
		if at.phase == "judge" {
			j.judging = append(j.judging, at.cost)
		} else {
			j.binding = append(j.binding, at.cost)
			x.bindings = append(x.bindings, settleBinding{waker: at.job, cost: at.cost, at: at.at, parts: at.parts, line: at.line})
		}
	}
	a := app{state: x.in.state}
	if !a.learningEnabled() {
		for _, row := range x.in.rows {
			if j := x.jobs[row.Job]; j != nil {
				switch row.Event {
				case "delivered":
					j.pausedJudge = true
					j.lines = append(j.lines, row.line)
				case "reviewed", "checked", "withheld", "merged", "expired", "followup_expired":
					j.pausedJudge = false
					j.lines = append(j.lines, row.line)
				}
			}
		}
		queues := map[string][]followup{}
		queueErrors := map[string]error{}
		for _, j := range x.jobs {
			if !j.pausedJudge || j.id != safeSession(j.id) || j.session == "" || j.session != safeSession(j.session) {
				continue
			}
			queue, seen := queues[j.session]
			if !seen {
				var err error
				queue, err = a.readFollowups(j.session)
				queues[j.session], queueErrors[j.session] = queue, err
			}
			j.pausedJudge = queueErrors[j.session] != nil || slices.ContainsFunc(queue, func(f followup) bool { return f.Job == j.id })
			if !j.pausedJudge {
				_, err := os.Stat(filepath.Join(x.in.state, "runs", j.id, "followup.json"))
				j.pausedJudge = !errors.Is(err, os.ErrNotExist)
			}
		}
	}
	// The binder handled the notes of the waker's group that were not withheld.
	for i, b := range x.bindings {
		waker := x.jobs[b.waker]
		rules := map[string]bool{}
		for _, id := range x.jobOrder {
			if j := x.jobs[id]; j.session == waker.session && j.group != "" && j.group == waker.group && j.note && !j.withheld {
				rules[j.rule] = true
			}
		}
		if len(rules) == 0 {
			rules[waker.rule] = true
		}
		x.bindings[i].rules = slices.Sorted(maps.Keys(rules))
	}
}

func (x *settleIndex) savedJob(id, session string) *settleJob {
	if x.in.state == "" || id == "" || id != safeSession(id) {
		return nil
	}
	var saved job
	if readJSON(filepath.Join(x.in.state, "runs", id, "job.json"), &saved) != nil ||
		saved.ID != id || saved.Session == "" || saved.Session != safeSession(saved.Session) ||
		!validAgent.MatchString(saved.Agent) || !slices.Contains([]string{"prompt", "turns", "word"}, saved.Stimulus) ||
		saved.Stimulus == "word" && saved.Word == "" || !(saved.Created > 0) || math.IsInf(saved.Created, 0) ||
		session != "" && saved.Session != session {
		return nil
	}
	for _, row := range x.in.rows {
		if row.Job == id && row.At > 0 && saved.Created > row.At {
			return nil
		}
	}
	cluster := saved.Cluster
	if cluster == "" {
		cluster = x.clusterAt(saved.Session, saved.Created)
	} else if c := x.byID[cluster]; c == nil || !slices.Contains(c.Sessions, saved.Session) {
		return nil
	}
	return &settleJob{id: saved.ID, session: saved.Session, at: saved.Created, group: saved.Group, cluster: cluster,
		rule: saved.Agent + "\x00" + ruleStimulus(saved.Stimulus, saved.Word), withheld: saved.Arm != nil && *saved.Arm}
}

func (x *settleIndex) readAttempts() {
	attempts := map[string]*settleAttempt{}
	for _, row := range x.in.rows {
		if row.Event != "utility_attempt_started" && row.Event != "utility_attempt_finished" {
			continue
		}
		id := row.Attempt
		if id == "" {
			id = fmt.Sprintf("legacy:%d", row.line)
		}
		key := row.Phase + "\x00" + row.Job + "\x00" + id
		at := attempts[key]
		if at == nil {
			at = &settleAttempt{phase: row.Phase, job: row.Job, at: row.At, line: row.line}
			if j := x.jobs[row.Job]; j != nil {
				at.priceAt = j.at
				if at.at <= 0 {
					at.at = j.at
				}
			}
			attempts[key] = at
		}
		if !at.finished {
			if row.Event == "utility_attempt_started" && row.At > 0 {
				at.at, at.priceAt, at.started = row.At, row.At, true
			}
			at.calls, at.finished, at.line = row.Calls, row.Event == "utility_attempt_finished", row.line
		}
	}
	for _, key := range slices.Sorted(maps.Keys(attempts)) {
		at := attempts[key]
		if at.finished {
			log := ""
			if at.phase == "binding" && at.job != "" && at.job == safeSession(at.job) {
				log = filepath.Join(x.in.state, "runs", at.job, "binding", "codex.log")
			}
			stamp := time.Time{}
			if at.priceAt > 0 {
				stamp = dashboardTime(at.priceAt)
			}
			at.cost = known(at.calls, x.in.book, stamp, log)
			// Without a start row, at.at is when the attempt finished, which
			// may lie after a window cut its earlier calls fall before. Each
			// call is then placed at its recorded time, priced as the whole
			// attempt is; a call without one falls back to at.at.
			if !at.started && at.phase == "binding" {
				for _, call := range at.calls {
					when := at.at
					if !call.PricedAt.IsZero() {
						when = float64(call.PricedAt.UnixNano()) / 1e9
					}
					at.parts = append(at.parts, timedCost{known([]pricedCall{call}, x.in.book, stamp, log), when})
				}
			}
		}
		x.attempts = append(x.attempts, *at)
	}
}

func (x *settleIndex) researchCost(row settleRow, j *settleJob) apiCost {
	if row.launchFailed() {
		return sumCosts()
	}
	calls := row.Calls
	if len(calls) == 0 && row.InputTokens != nil && row.CachedTokens != nil && row.OutputTokens != nil &&
		*row.CachedTokens >= 0 && *row.InputTokens >= *row.CachedTokens && *row.OutputTokens >= 0 {
		// Runs logged before per-call bills carry their usage on the row.
		calls = []pricedCall{{Requested: row.Model, Usage: &tokenUsage{Input: *row.InputTokens - *row.CachedTokens,
			CacheRead: *row.CachedTokens, Output: *row.OutputTokens}}}
	}
	log := ""
	if j.id == safeSession(j.id) {
		log = filepath.Join(x.in.state, "runs", j.id, "codex.log")
	}
	return known(calls, x.in.book, dashboardTime(j.at), log)
}

// taskOfBranch is taskOf for a step whose branch the transcript recorded:
// it reads no git files. repo is the git common directory, base its default branch.
func taskOfBranch(session, repo, branch, base string) task {
	t := task{Repo: repo, Base: base, Workspace: repo}
	if repo != "" && branch != "" && branch != "HEAD" && branch != base {
		t.Kind, t.Branch, t.Key = "branch", branch, repo+"\x00"+branch
		return t
	}
	t.Kind, t.Key = "context", "session\x00"+session
	return t
}

// attributeSteps starts from each step's cwd and branch, then applies recorded
// context sightings. The repo comes from the cwd's git files while they exist,
// else from the one repo whose task_started rows name the branch; the base
// comes from task_started rows.
func (x *settleIndex) attributeSteps() {
	bases, byBranch := map[string]string{}, map[string]map[string]bool{}
	knownBase := map[string]bool{}
	for _, id := range slices.Sorted(maps.Keys(x.started)) {
		row := x.started[id]
		if row.Repo == "" {
			continue
		}
		if row.Base != "" {
			bases[row.Repo] = row.Base
			knownBase[row.Base] = true
		}
		if row.Kind == "branch" && row.Branch != "" {
			if byBranch[row.Branch] == nil {
				byBranch[row.Branch] = map[string]bool{}
			}
			byBranch[row.Branch][row.Repo] = true
		}
	}
	repoOf := map[string]string{}
	x.stepTask = make([]stepTask, len(x.in.steps))
	for i, st := range x.in.steps {
		if st.boundary {
			continue
		}
		branch := st.branch
		if branch == "" || branch == "HEAD" {
			x.stepTask[i] = x.attributed(taskOfBranch(st.session, "", "", ""))
			continue
		}
		repo, seen := repoOf[st.cwd]
		if !seen {
			if common, _, _, ok := gitHead(st.cwd); ok {
				repo = common
			}
			repoOf[st.cwd] = repo
		}
		if repo == "" {
			if repos := byBranch[branch]; len(repos) == 1 {
				repo = slices.Collect(maps.Keys(repos))[0]
			} else if len(repos) == 0 && knownBase[branch] {
				x.stepTask[i] = x.attributed(taskOfBranch(st.session, "", "", ""))
				continue
			} else {
				continue // no task can be named: unattributed
			}
		}
		base, ok := bases[repo]
		if !ok {
			base = defaultBranch(repo)
			bases[repo] = base
		}
		x.stepTask[i] = x.attributed(taskOfBranch(st.session, repo, branch, base))
	}
	for i, st := range x.in.steps {
		id := x.stepTask[i].task
		if row, ok := x.started[id]; !ok || row.Kind != "branch" || row.At > seconds(st.at) && row.Session == st.session {
			continue
		}
		context, branchSeen := "", false
		segment := x.segmentAt(st.session, seconds(st.at))
		for _, row := range x.seen[st.session] {
			if row.Segment != segment || row.At > seconds(st.at) && !slices.Contains(st.toolUses, row.extra.Step) {
				continue
			}
			if row.Task == id {
				branchSeen = true
			}
			if x.started[row.Task].Kind == "context" {
				context = row.Task
			}
		}
		if context != "" && !branchSeen {
			x.stepTask[i] = stepTask{task: context}
		}
	}
	x.dropBeforeTaskStart()
}

func (x *settleIndex) attributed(t task) stepTask { return stepTask{task: t.id()} }

func (x *settleIndex) dropBeforeTaskStart() {
	type pair struct{ session, tool string }
	byTool := map[pair]int{}
	for i, st := range x.in.steps {
		for _, id := range st.toolUses {
			byTool[pair{st.session, id}] = i
		}
	}
	first := map[string]float64{}
	for id, row := range x.started {
		first[id] = row.At
		if i, ok := byTool[pair{row.Session, row.extra.Step}]; row.extra.Step != "" && ok && x.stepTask[i].task == id {
			first[id] = seconds(x.in.steps[i].at)
		}
	}
	// The contract's task rows say which tasks exist and when each started. A
	// step's own branch label is weaker evidence: a transcript can carry the
	// branch of a checkout another context switched. So a step that names a
	// task with no start row, or predates its established start, is assigned to no
	// task. It still counts in its cluster's cost, never in a cohort's.
	for i, st := range x.in.steps {
		id := x.stepTask[i].task
		if id == "" || st.boundary {
			continue
		}
		if start, known := first[id]; !known || seconds(st.at) < start {
			x.stepTask[i] = stepTask{}
		}
	}
}

func seconds(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

// contractStart is the time of the contract's first row, +Inf with none.
func (x *settleIndex) contractStart() float64 {
	contract := math.Inf(1)
	for _, starts := range x.segStarts {
		if len(starts) > 0 {
			contract = min(contract, starts[0].At)
		}
	}
	return contract
}

// windowCost sums the cluster's steps in [from, to). With any step unpriced or
// unread it reports why and no cost. cohort, when not nil, also sums the steps
// of those tasks; a step assigned to no task leaves only that sum unknown,
// with unassigned saying which step.
type windowCost struct {
	work          workBill
	total, cohort apiCost
	reason        string
	unassigned    string
	steps         []string
	byTask        map[string]bool
}

// coverageGap says what is missing from the cluster's transcripts in [from, to).
func (x *settleIndex) coverageGap(c *settleCluster, from, to float64) string {
	coverage := x.in.coverage
	if coverage == nil {
		return ""
	}
	for _, session := range c.Sessions {
		if !slices.ContainsFunc(coverage.mainPaths, func(path string) bool { return strings.TrimSuffix(filepath.Base(path), ".jsonl") == session }) {
			return "missing session transcript"
		}
	}
	for _, gap := range coverage.gaps {
		if slices.Contains(c.Sessions, gap.session) && (gap.at.IsZero() || seconds(gap.at) >= from && seconds(gap.at) < to && x.clusterAt(gap.session, seconds(gap.at)) == c.ID) {
			return gap.reason
		}
	}
	return ""
}

func (x *settleIndex) windowCost(c *settleCluster, from, to float64, cohort []string) windowCost {
	w := windowCost{total: sumCosts(), cohort: sumCosts(), steps: []string{}, byTask: map[string]bool{}, reason: x.coverageGap(c, from, to)}
	for i, st := range x.in.steps {
		at := seconds(st.at)
		if st.boundary || at < from || at >= to || x.clusterAt(st.session, at) != c.ID {
			continue
		}
		w.steps = append(w.steps, fmt.Sprintf("%s\x00%s\x00%s\x00%t\x00%v", st.session, st.agentID, st.id, st.cost.known, st.cost.usd))
		task := x.stepTask[i].task
		if !st.cost.known && w.reason == "" {
			w.reason = unpricedStep + " " + st.id
		}
		if task == "" && w.unassigned == "" {
			w.unassigned = "unattributed step " + st.id
		}
		w.work.add(st.work, st.cost.usd)
		w.total = sumCosts(w.total, st.cost)
		if task != "" {
			w.byTask[task] = true
		}
		if slices.Contains(cohort, task) {
			w.cohort = sumCosts(w.cohort, st.cost)
		}
	}
	if w.reason != "" {
		w.total = apiCost{}
	}
	if w.reason != "" || w.unassigned != "" {
		w.cohort = apiCost{}
	}
	return w
}

// unpricedStep starts the reason of a cost outcome that a step without a price
// left missing. It is settled again once every step has a price.
const unpricedStep = "unpriced step"

// unpricedRow is the step such an outcome names and how many it was built from.
type unpricedRow struct {
	step  string
	steps *int
}

func taskCoverageKnown(reason string) bool {
	return reason == "" || strings.HasPrefix(reason, unpricedStep)
}

// laterTasks counts the cluster's tasks outside cohort whose start falls in [from, to).
func (x *settleIndex) laterTasks(c *settleCluster, cohort []string, from, to float64, reason string) *float64 {
	if !taskCoverageKnown(reason) {
		return nil
	}
	for _, task := range cohort {
		if _, ok := x.started[task]; !ok {
			return nil
		}
	}
	for i, st := range x.in.steps {
		at := seconds(st.at)
		if st.boundary || at < from || at >= to || x.clusterAt(st.session, at) != c.ID {
			continue
		}
		if x.stepTask[i].task == "" {
			return nil
		}
	}
	n := 0.0
	for _, member := range c.Tasks {
		row, ok := x.started[member.Task]
		if !ok {
			return nil
		}
		if !slices.Contains(cohort, member.Task) && row.At >= from && row.At < to {
			n++
		}
	}
	return &n
}

// spend is the sub-mind spend of the cluster's jobs started in [from, to):
// research and binding, and judging whenever it happened. With rule set, only
// that rule's jobs and its share of each binding.
type spendSplit struct {
	research, binding, learning apiCost
	lines                       []int
}

func (x *settleIndex) spend(c *settleCluster, rule string, from, to float64) spendSplit {
	s := spendSplit{research: sumCosts(), binding: sumCosts(), learning: sumCosts()}
	for _, row := range x.orphanJobs {
		if (row.Session == "" || slices.Contains(c.Sessions, row.Session)) && (row.At <= 0 || row.At >= from) {
			s.research, s.binding, s.learning = apiCost{}, apiCost{}, apiCost{}
			s.lines = append(s.lines, row.line)
		}
	}
	in := map[string]bool{}
	for _, id := range x.jobOrder {
		j := x.jobs[id]
		if j.cluster != c.ID || j.at < from || j.at >= to {
			continue
		}
		in[id] = true
		if rule == "" || j.rule == rule {
			s.lines = append(s.lines, j.lines...)
			s.research = sumSpend(append([]apiCost{s.research}, j.research...)...)
			s.learning = sumSpend(append([]apiCost{s.learning}, j.judging...)...)
			if j.pausedJudge {
				s.learning.known = false
			}
		}
	}
	for _, b := range x.bindings {
		if !in[b.waker] {
			continue
		}
		share := 1.0
		if rule != "" {
			if !slices.Contains(b.rules, rule) {
				continue
			}
			share = 1 / float64(len(b.rules))
			s.lines = append(s.lines, b.line)
		}
		parts := b.parts
		if len(parts) == 0 {
			parts = []timedCost{{b.cost, b.at}}
		}
		for _, part := range parts {
			cost := part.cost
			cost.usd *= share
			if part.at >= to {
				s.learning = sumSpend(s.learning, cost)
			} else {
				s.binding = sumSpend(s.binding, cost)
			}
		}
	}
	return s
}

// acceptance counts the cohort's tasks accepted before to. A task whose
// checks leave part of the window unreported is missing, as is every
// unaccepted task of a truncated window. A context task has no acceptance
// event of its own: it is accepted when a branch task sighted in its session
// within the window is, and not accepted when every such task is fully
// reported and none is, or when none was sighted.
func (x *settleIndex) acceptance(cohort []string, from, to float64, censored bool) (accepted, missing int, lines []int) {
	for _, id := range cohort {
		row, ok := x.started[id]
		if !ok {
			missing++
			continue
		}
		done, complete := false, true
		if row.Kind == "branch" {
			var used []int
			var at *float64
			at, complete, used = x.branchAccepted(id, from, to)
			done = at != nil
			lines = append(lines, used...)
		} else {
			checked := map[string]bool{}
			for _, seen := range x.seen[row.Session] {
				other, ok := x.started[seen.Task]
				if !ok || other.Kind != "branch" || seen.At < from || seen.At >= to || checked[seen.Task] {
					continue
				}
				checked[seen.Task] = true
				lines = append(lines, seen.line)
				at, c, used := x.branchAccepted(seen.Task, max(from, seen.At), to)
				lines = append(lines, used...)
				done = done || at != nil && *at >= from
				complete = complete && c
			}
		}
		switch {
		case done:
			accepted++
		case censored || !complete:
			missing++
		}
	}
	return accepted, missing, lines
}

// branchAccepted reports when a branch task was accepted before to, and
// whether its acceptance checks report the whole of [from, to).
func (x *settleIndex) branchAccepted(id string, from, to float64) (at *float64, complete bool, lines []int) {
	var covered [][2]float64
	for _, check := range x.accepts[id] {
		lines = append(lines, check.line)
		cf, ct := check.extra.CoveredFrom, check.extra.CoveredTo
		if cf == nil || ct == nil {
			continue
		}
		switch {
		case !check.acceptedFlag():
			covered = append(covered, [2]float64{*cf, *ct})
		case check.extra.AcceptedAt != nil && *check.extra.AcceptedAt < to:
			if at == nil || *check.extra.AcceptedAt < *at {
				at = check.extra.AcceptedAt
			}
		case check.extra.AcceptedAt != nil:
			covered = append(covered, [2]float64{*cf, min(*ct, *check.extra.AcceptedAt)})
		}
	}
	return at, at != nil || coversWindow(covered, from, to), lines
}

func coversWindow(spans [][2]float64, from, to float64) bool {
	sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })
	reach := from
	for _, s := range spans {
		if s[0] > reach {
			return false
		}
		reach = max(reach, s[1])
	}
	return reach >= to
}

// pendingOutcome is one outcome a cluster has, ready or not.
type pendingOutcome struct {
	key     string
	ended   bool
	waiting string // why an ended outcome is not written yet
	row     func() map[string]any
}

func (x *settleIndex) waitingFor(c *settleCluster) string {
	for _, id := range x.jobOrder {
		if j := x.jobs[id]; j.cluster == c.ID && x.in.pending[id] != "" {
			return x.in.pending[id]
		}
	}
	return ""
}

func (x *settleIndex) systemCohort(c *settleCluster) []string {
	var tasks []string
	for _, member := range c.Tasks {
		if member.Group == "open" {
			tasks = append(tasks, member.Task)
		}
	}
	return tasks
}

// window is [from, to) cut at the cluster's censoring.
func (x *settleIndex) window(c *settleCluster, from float64) (float64, string) {
	to := from + x.in.set.Horizon
	if c.censorAt > 0 && c.censorAt < to {
		return max(from, c.censorAt), statusCensored
	}
	return to, statusComplete
}

func (x *settleIndex) measured(c *settleCluster) bool {
	return !c.unmeasured && (c.assigned || !x.hasAssignments)
}

func (x *settleIndex) outcomes(c *settleCluster) []pendingOutcome {
	if !x.measured(c) {
		return nil
	}
	var out []pendingOutcome
	from := c.Started
	to, status := x.window(c, from)
	ended := x.in.now >= to
	cohort := x.systemCohort(c)
	waiting := x.waitingFor(c)
	out = append(out, pendingOutcome{outcomeKey("system_cost", c.ID, "", ""), ended, waiting, func() map[string]any {
		w := x.windowCost(c, from, to, cohort)
		row := x.outcomeRow("system_cost", c, "", "", from, to, status, w.reason)
		if w.total.known && status == statusComplete {
			row["work_v1"] = w.work
		}
		row["usd"], row["cohort_usd"] = w.total.pointer(), w.cohort.pointer()
		row["later_tasks"] = x.laterTasks(c, cohort, from, to, w.reason)
		lines := slices.Clone(c.lines)
		if c.holdout {
			row["spend_usd"] = 0.0
		} else {
			s := x.spend(c, "", from, to)
			spend := sumSpend(s.research, s.binding, s.learning)
			row["spend_usd"] = spend.pointer()
			if !spend.known {
				row["known_spend_usd"] = spend.usd
			}
			lines = append(lines, s.lines...)
		}
		return x.finish(row, lines, w.steps)
	}})
	out = append(out, pendingOutcome{outcomeKey("system_acceptance", c.ID, "", ""), ended, "", func() map[string]any {
		accepted, missing, lines := x.acceptance(cohort, from, to, status == statusCensored)
		return x.acceptanceRow("system_acceptance", c, "", "", from, to, status, cohort, accepted, missing, lines)
	}})
	for _, rule := range c.rules {
		agent, stimulus, te := rule.Agent, rule.Stimulus, rule.At
		to, status := x.window(c, te)
		ended := x.in.now >= to
		cohort := rule.cohort()
		key := agent + "\x00" + stimulus
		out = append(out, pendingOutcome{outcomeKey("rule_cost", c.ID, agent, stimulus), ended, waiting, func() map[string]any {
			w := x.windowCost(c, te, to, cohort)
			row := x.outcomeRow("rule_cost", c, agent, stimulus, te, to, status, w.reason)
			row["period"] = rule.Period
			row["arm"] = armDelivered
			if rule.withheld() {
				row["arm"] = armWithheld
			}
			row["usd"], row["cohort_usd"] = w.total.pointer(), w.cohort.pointer()
			pre := x.windowCost(c, c.Started, te, cohort)
			row["pre_usd"] = pre.total.pointer()
			row["later_tasks"] = x.laterTasks(c, cohort, te, to, w.reason)
			s := x.spend(c, key, te, to)
			evaluation := apiCost{known: true} // stimuli are string and counter checks: watching costs nothing
			row["watching_usd"] = 0.0
			if rule.withheld() {
				row["operating_usd"] = evaluation.pointer()
				row["learning_usd"] = sumCosts(s.learning, s.research, s.binding).pointer()
			} else {
				row["operating_usd"] = sumCosts(evaluation, s.research, s.binding).pointer()
				row["learning_usd"] = s.learning.pointer()
			}
			lines := append(append(slices.Clone(c.lines), rule.line), s.lines...)
			return x.finish(row, lines, append(w.steps, pre.steps...))
		}})
		out = append(out, pendingOutcome{outcomeKey("rule_acceptance", c.ID, agent, stimulus), ended, "", func() map[string]any {
			accepted, missing, lines := x.acceptance(cohort, te, to, status == statusCensored)
			row := x.acceptanceRow("rule_acceptance", c, agent, stimulus, te, to, status, cohort, accepted, missing, append(lines, rule.line))
			row["period"] = rule.Period
			return row
		}})
	}
	return out
}

// closed reports whether no outcome can still be added to the cluster or end later.
func (x *settleIndex) closed(c *settleCluster) bool {
	if c.censorAt == 0 && x.in.now < c.AdmissionEnds {
		return false
	}
	for _, o := range x.outcomes(c) {
		if !o.ended {
			return false
		}
	}
	return true
}

// settleLogic numbers the rules outcomes are settled by. It rises when a
// change would settle an already written outcome differently. The ledger is
// append-only, so the outcome is written again and the later row stands.
// Optional dashboard subtotals must not reopen v4 outcomes: their original
// transcripts may no longer be available.
// Logic 5 matches pull requests whose commits were rewritten after the task was
// first seen, so it reopens only v4 acceptance outcomes with unreported tasks.
const settleLogic = 5

// stands reports whether an outcome needs no settling under the current logic.
func (e settleExtra) stands(kind string) bool {
	return e.Logic >= settleLogic || e.Logic == 4 && !(strings.HasSuffix(kind, "_acceptance") && e.MissingTasks > 0)
}

// supersededEvent replaces the event of an outcome row a later row replaced.
const supersededEvent = "outcome_superseded"

func (x *settleIndex) outcomeRow(kind string, c *settleCluster, agent, stimulus string, from, to float64, status, reason string) map[string]any {
	row := map[string]any{"event": "outcome_settled", "kind": kind, "cluster": c.ID, "window": []float64{from, to},
		"status": status, "holdout": c.holdout, "period": c.period, "workspace": c.workspace, "at": to, "logic": settleLogic}
	if agent != "" {
		row["agent"], row["stimulus"] = agent, stimulus
	}
	if reason != "" {
		row["status"], row["reason"] = statusMissing, reason
	}
	return row
}

func (x *settleIndex) acceptanceRow(kind string, c *settleCluster, agent, stimulus string, from, to float64, status string,
	cohort []string, accepted, missing int, lines []int) map[string]any {
	reason := ""
	if missing == len(cohort) {
		reason = "acceptance unreported"
	}
	row := x.outcomeRow(kind, c, agent, stimulus, from, to, status, reason)
	row["accepted"], row["tasks"], row["missing_tasks"] = accepted, len(cohort), missing
	return x.finish(row, append(slices.Clone(c.lines), lines...), nil)
}

// finish drops unknown amounts, so unknown is never written as zero, and
// records the inputs hash over the ledger lines and steps the row rests on,
// and for a cost row how many steps those are.
func (x *settleIndex) finish(row map[string]any, lines []int, steps []string) map[string]any {
	for key, value := range row {
		if p, ok := value.(*float64); ok {
			if p == nil {
				delete(row, key)
			} else {
				row[key] = *p
			}
		}
	}
	if row["status"] == statusMissing {
		delete(row, "usd")
		delete(row, "cohort_usd")
	}
	if steps != nil {
		row["window_steps"] = len(steps)
	}
	h := sha256.New()
	slices.Sort(lines)
	for _, i := range slices.Compact(lines) {
		h.Write(x.in.rows[i].raw)
		h.Write([]byte{'\n'})
	}
	h.Write([]byte("steps\n"))
	steps = slices.Clone(steps)
	slices.Sort(steps)
	for _, s := range steps {
		h.Write([]byte(s + "\n"))
	}
	row["inputs"] = hex.EncodeToString(h.Sum(nil))
	return row
}

// unansweredEvent proves that no model answered in the outcome's cluster from
// the cluster's start to the outcome's end. The outcome row stays as written.
const unansweredEvent = "outcome_unanswered"

// unanswered is that proof for a zero-cost outcome ending at to, or nil when a
// call was answered or the transcripts leave it open.
func (x *settleIndex) unanswered(c *settleCluster, key string, to float64) map[string]any {
	if x.in.coverage == nil || len(c.Sessions) == 0 || x.coverageGap(c, c.Started, to) != "" ||
		slices.ContainsFunc(x.in.coverage.gaps, func(gap stepGap) bool { return gap.session == "" }) { // it could hide any session
		return nil
	}
	for _, st := range x.in.steps {
		if at := seconds(st.at); !st.boundary && at >= c.Started && at < to && x.clusterAt(st.session, at) == c.ID {
			return nil
		}
	}
	parts := strings.Split(key, "\x00") // kind, cluster, agent, stimulus
	row := map[string]any{"event": unansweredEvent, "kind": parts[0], "cluster": c.ID, "window": []float64{c.Started, to}, "at": x.in.now}
	if parts[2] != "" {
		row["agent"], row["stimulus"] = parts[2], parts[3]
	}
	return row
}

// unansweredOutcomes are the keys of the zero-cost outcomes proven unanswered
// up to their own end.
func unansweredOutcomes(rows []settleRow) map[string]bool {
	ends, out := map[string]float64{}, map[string]bool{}
	for _, r := range rows {
		if r.Event == "outcome_settled" && r.free() {
			ends[outcomeKey(r.Kind, r.Cluster, r.Agent, r.Stimulus)] = r.end()
		}
	}
	for _, r := range rows {
		key := outcomeKey(r.Kind, r.Cluster, r.Agent, r.Stimulus)
		if end, ok := ends[key]; ok && r.Event == unansweredEvent && r.end() == end {
			out[key] = true
		}
	}
	return out
}

// settledOutcomes are the outcomes the model and its checks estimate from.
func settledOutcomes(rows []settleRow) []clusterOutcome {
	kept, _ := splitOutcomes(rows)
	return kept
}

// splitOutcomes maps outcome_settled rows to the model's input rows: one per
// system or rule outcome, cost and acceptance joined. Acceptance counts only
// the tasks whose acceptance was observed; Tasks 0 means it is missing. The
// unanswered outcomes are returned apart.
func splitOutcomes(rows []settleRow) (kept, unanswered []clusterOutcome) {
	index := map[string]int{}
	var out []clusterOutcome
	features := clusterCovariates(rows)
	get := func(r settleRow) *clusterOutcome {
		key := r.Cluster + "\x00" + r.Agent + "\x00" + r.Stimulus
		if i, ok := index[key]; ok {
			return &out[i]
		}
		index[key] = len(out)
		out = append(out, clusterOutcome{Cluster: r.Cluster, Workspace: r.Workspace, Period: r.Period,
			Holdout: r.Holdout != nil && *r.Holdout, Agent: r.Agent, Stimulus: r.Stimulus, Status: statusMissing, Features: features[r.Cluster]})
		return &out[len(out)-1]
	}
	cost := func(p *float64) apiCost {
		if p == nil {
			return apiCost{}
		}
		return apiCost{usd: *p, known: true}
	}
	for _, r := range rows {
		if r.Event != "outcome_settled" {
			continue
		}
		switch r.Kind {
		case "system_cost", "rule_cost":
			o := get(r)
			o.Status = r.extra.Status
			if r.extra.USD != nil && o.Status != statusMissing {
				o.USD = *r.extra.USD
			}
			if r.Kind == "system_cost" {
				o.Spend = cost(r.extra.SpendUSD)
			} else {
				o.Operating, o.Learning = cost(r.extra.OperatingUSD), cost(r.extra.LearningUSD)
				if r.extra.WatchingUSD != nil {
					watching := cost(r.extra.WatchingUSD)
					o.Watching = &watching
				}
				o.Arm = armDelivered
				if r.withheld() {
					o.Arm = armWithheld
				}
			}
		case "system_acceptance", "rule_acceptance":
			o := get(r)
			o.Accepted = r.count(r.extra.Accepted)
			o.Tasks = max(0, r.TaskCount-r.extra.MissingTasks)
		}
	}
	// A rule's acceptance can settle while its cost still waits. Until the
	// cost row is written the outcome has no arm and is not settled.
	out = slices.DeleteFunc(out, func(o clusterOutcome) bool { return !o.system() && o.Arm == "" })
	proven := unansweredOutcomes(rows)
	for _, o := range out {
		kind := "rule_cost"
		if o.system() {
			kind = "system_cost"
		}
		if proven[outcomeKey(kind, o.Cluster, o.Agent, o.Stimulus)] {
			unanswered = append(unanswered, o)
		} else {
			kept = append(kept, o)
		}
	}
	return kept, unanswered
}

func clusterCovariates(rows []settleRow) map[string][]float64 {
	type baseline struct {
		model, kind string
		tasks       *float64
	}
	starts := map[string]bool{}
	population := map[string]baseline{}
	for _, row := range rows {
		if row.Event == "outcome_settled" {
			if _, ok := population[row.Cluster]; !ok {
				population[row.Cluster] = baseline{}
			}
		}
		if row.Event != "cluster_started" || starts[row.Cluster] {
			continue
		}
		starts[row.Cluster] = true
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(row.extra.Features, &fields)
		var b baseline
		_ = json.Unmarshal(fields["model"], &b.model)
		_ = json.Unmarshal(fields["kind"], &b.kind)
		if b.kind != "branch" && b.kind != "context" {
			b.kind = ""
		}
		if json.Unmarshal(fields["open_tasks"], &b.tasks) != nil || b.tasks != nil && (!(*b.tasks >= 0) || math.IsInf(*b.tasks, 0)) {
			b.tasks = nil
		}
		population[row.Cluster] = b
	}
	models, kinds := map[string]bool{}, map[string]bool{}
	for _, b := range population {
		models[b.model], kinds[b.kind] = true, true
	}
	unknownModel := models[""]
	delete(models, "")
	modelColumns := slices.Sorted(maps.Keys(models))
	if len(modelColumns) > 0 {
		modelColumns = modelColumns[1:]
		if unknownModel {
			modelColumns = append(modelColumns, "")
		}
	}
	var kindColumns []string
	for _, kind := range []string{"branch", "context", ""} {
		if kinds[kind] {
			kindColumns = append(kindColumns, kind)
		}
	}
	if len(kindColumns) > 0 {
		kindColumns = kindColumns[1:]
	}
	encoded := map[string][]float64{}
	clusters := slices.Sorted(maps.Keys(population))
	numeric := len(modelColumns) + len(kindColumns)
	var varied [2]bool
	for _, cluster := range clusters {
		b := population[cluster]
		vector := make([]float64, numeric+2)
		for i, model := range modelColumns {
			if b.model == model {
				vector[i] = 1
			}
		}
		for i, kind := range kindColumns {
			if b.kind == kind {
				vector[len(modelColumns)+i] = 1
			}
		}
		if b.tasks != nil {
			vector[numeric] = math.Log1p(*b.tasks)
		} else {
			vector[numeric+1] = 1
		}
		encoded[cluster] = vector
		first := encoded[clusters[0]]
		for i := range varied {
			varied[i] = varied[i] || vector[numeric+i] != first[numeric+i]
		}
	}
	for _, cluster := range clusters {
		full := encoded[cluster]
		var vector []float64
		vector = append(vector, full[:numeric]...)
		for i, keep := range varied {
			if keep {
				vector = append(vector, full[numeric+i])
			}
		}
		encoded[cluster] = vector
	}
	return encoded
}

package subconscious

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Clusters: the tasks that share a context. This slice only observes. The rules
// live in clusterSegment and clusterSighting, which work on a clusterStore: the
// hook backs it with the small state files, clusterReplay with ledger rows.

type clusterSettings struct {
	Watch     map[string]float64
	Admission float64 // seconds from a cluster's start in which started tasks are admitted
	Horizon   float64 // H in seconds: the outcome window from the cluster's start
	// The assignment in force: a cluster started while Learning is on draws its
	// holdout from Seed with probability HoldoutP and records Period.
	Learning bool
	Period   int
	Seed     []byte
	HoldoutP float64
}

var defaultClusterSettings = clusterSettings{Admission: (24 * time.Hour).Seconds(), Horizon: (7 * 24 * time.Hour).Seconds()}

type clusterTask struct {
	Task  string `json:"task"`
	Group string `json:"group"` // open, started or late
}

type cluster struct {
	Watches       map[string]watchDraw `json:"watch_draws,omitempty"`
	ID            string               `json:"id"`
	Started       float64              `json:"started"`
	Period        int                  `json:"period"`
	AdmissionEnds float64              `json:"admission_ends"`
	WindowEnds    float64              `json:"window_ends"`
	Sessions      []string             `json:"sessions"`
	Tasks         []clusterTask        `json:"tasks"`
	Closed        string               `json:"closed,omitempty"` // complete or collision
	Measured      bool                 `json:"measured"`         // started while learning was on
	Holdout       bool                 `json:"holdout"`
	Settled       bool                 `json:"settled,omitempty"` // every outcome written by settlement
	SettleLogic   int                  `json:"settle_logic,omitempty"`
	Arms          map[string]ruleArm   `json:"arms,omitempty"` // by agent/stimulus
}

// ruleArm is a rule's assignment in a cluster, drawn when it became eligible.
type ruleArm struct {
	Withheld   bool    `json:"withheld"`
	EligibleAt float64 `json:"eligible_at"`
	Period     int     `json:"period"`
	WithholdP  float64 `json:"withhold_p"`
	Draw       float64 `json:"draw"`
}

func ruleKey(agent, stimulus string) string { return agent + "/" + stimulus }

// eligible records rule (agent, stimulus) becoming eligible in c at at: its arm
// and the outcome window it opens, which the cluster's window then covers.
func (c *cluster) eligible(agent, stimulus string, arm ruleArm, horizon float64) {
	if c.Arms == nil {
		c.Arms = map[string]ruleArm{}
	}
	c.Arms[ruleKey(agent, stimulus)] = arm
	c.WindowEnds = max(c.WindowEnds, arm.EligibleAt+horizon)
}

// due reports an open cluster whose admission and window have both ended.
func (c cluster) due(now float64) bool {
	return c.Closed == "" && now >= c.AdmissionEnds && now >= c.WindowEnds
}

type clusterStore interface {
	context(session string) contextState
	putContext(session string, ctx contextState)
	task(id string) taskState
	putTask(id string, t taskState)
	cluster(id string) (cluster, bool)
	putCluster(c cluster)
	openTasks() int
}

// sighting is the first step of a task in a segment (First), or a later step.
type sighting struct {
	Session   string
	Segment   int
	Task      string
	Kind      string
	Workspace string
	First     bool
	At        float64
}

func clusterID(session string, segment int, at float64) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%.1f", session, segment, at))
	return hex.EncodeToString(sum[:8])
}

func closeCluster(s clusterStore, c cluster, reason string, at float64) map[string]any {
	c.Closed = reason
	s.putCluster(c)
	for _, member := range c.Tasks {
		if t := s.task(member.Task); t.Cluster == c.ID {
			t.Cluster = ""
			s.putTask(member.Task, t)
		}
	}
	unmeasured := "after-window"
	if reason == "collision" {
		unmeasured = "collision"
	}
	for _, session := range c.Sessions {
		if ctx := s.context(session); ctx.Cluster == c.ID {
			ctx.Cluster, ctx.Unmeasured = "", unmeasured
			s.putContext(session, ctx)
		}
	}
	return map[string]any{"event": "cluster_closed", "cluster": c.ID, "reason": reason, "at": at}
}

// liveCluster closes id when it is due and reports whether it is still open.
func liveCluster(s clusterStore, id string, at float64) (cluster, []map[string]any, bool) {
	c, ok := s.cluster(id)
	if !ok {
		return c, nil, false
	}
	if c.due(at) {
		return c, []map[string]any{closeCluster(s, c, "complete", at)}, false
	}
	return c, nil, c.Closed == ""
}

// releaseContext clears a context pointing at a closed or unknown cluster.
func releaseContext(s clusterStore, session string, at float64) []map[string]any {
	ctx := s.context(session)
	if ctx.Cluster == "" {
		return nil
	}
	_, rows, open := liveCluster(s, ctx.Cluster, at)
	if ctx = s.context(session); !open && ctx.Cluster != "" {
		ctx.Cluster, ctx.Unmeasured = "", "after-window"
		s.putContext(session, ctx)
	}
	return rows
}

// clusterSegment applies the rules at a segment start and returns the cluster
// the new segment continues in, empty when the next task step decides.
func clusterSegment(s clusterStore, session string, at float64) (string, []map[string]any) {
	rows := releaseContext(s, session, at)
	ctx := s.context(session)
	if ctx.Unmeasured != "" {
		return "", rows
	}
	return ctx.Cluster, rows
}

// clusterSighting applies the rules at a task step and returns the ledger rows,
// task_seen included for a first step.
func clusterSighting(s clusterStore, set clusterSettings, v sighting) []map[string]any {
	rows := releaseContext(s, v.Session, v.At)
	if !v.First {
		return rows
	}
	owner := s.task(v.Task).Cluster
	if owner != "" {
		_, closed, open := liveCluster(s, owner, v.At)
		rows = append(rows, closed...)
		if !open {
			owner = ""
			if t := s.task(v.Task); t.Cluster != "" {
				t.Cluster = ""
				s.putTask(v.Task, t)
			}
		}
	}
	ctx := s.context(v.Session)
	switch {
	case ctx.Unmeasured != "":
	case ctx.Cluster == "" && owner != "":
		c, _ := s.cluster(owner)
		if !slices.Contains(c.Sessions, v.Session) {
			c.Sessions = append(c.Sessions, v.Session)
			s.putCluster(c)
		}
		ctx.Cluster = owner
		s.putContext(v.Session, ctx)
		rows = append(rows, map[string]any{"event": "cluster_joined", "cluster": owner, "session": v.Session, "segment": v.Segment, "at": v.At})
	case ctx.Cluster == "":
		rows = append(rows, startCluster(s, set, v, ctx)...)
	case owner == ctx.Cluster:
	case owner == "":
		c, _ := s.cluster(ctx.Cluster)
		group := "started"
		if v.At >= c.AdmissionEnds {
			group = "late"
		}
		c.Tasks = append(c.Tasks, clusterTask{Task: v.Task, Group: group})
		s.putCluster(c)
		t := s.task(v.Task)
		t.Cluster = c.ID
		s.putTask(v.Task, t)
		rows = append(rows, map[string]any{"event": "task_admitted", "cluster": c.ID, "task": v.Task, "group": group, "at": v.At})
	default:
		mine, other := ctx.Cluster, owner
		rows = append(rows, map[string]any{"event": "cluster_collided", "clusters": []string{mine, other}, "session": v.Session, "segment": v.Segment, "at": v.At})
		for _, id := range []string{mine, other} {
			c, _ := s.cluster(id)
			rows = append(rows, closeCluster(s, c, "collision", v.At))
		}
	}
	return append(rows, map[string]any{"event": "task_seen", "task": v.Task, "session": v.Session, "segment": v.Segment,
		"cluster": s.context(v.Session).Cluster, "at": v.At})
}

func startCluster(s clusterStore, set clusterSettings, v sighting, ctx contextState) []map[string]any {
	c := cluster{ID: clusterID(v.Session, v.Segment, v.At), Started: v.At, Period: set.Period, AdmissionEnds: v.At + set.Admission,
		WindowEnds: v.At + set.Horizon, Sessions: []string{v.Session}, Tasks: []clusterTask{{Task: v.Task, Group: "open"}}}
	started := map[string]any{"event": "cluster_started", "cluster": c.ID, "session": v.Session, "segment": v.Segment, "period": set.Period,
		"holdout": false, "tasks": []string{v.Task}, "workspace": v.Workspace, "at": v.At}
	if set.Learning {
		var u float64
		c.Measured = true
		c.Holdout, u = assign(set.Seed, c.ID, "holdout", set.HoldoutP)
		started["holdout"], started["holdout_p"], started["draw"] = c.Holdout, set.HoldoutP, u
		if !c.Holdout && len(set.Watch) > 0 {
			c.Watches = watchDraws(set.Seed, c.ID, set.Watch)
			started["watch_draws"] = c.Watches
		}
	} else {
		started["learning"] = false // started while learning is off: never measured
	}
	s.putCluster(c)
	t := s.task(v.Task)
	t.Cluster = c.ID
	s.putTask(v.Task, t)
	ctx.Cluster = c.ID
	s.putContext(v.Session, ctx)
	started["features"] = map[string]any{"model": ctx.Model, "workspace": v.Workspace, "kind": v.Kind, "open_tasks": s.openTasks()}
	return []map[string]any{started, {"event": "task_admitted", "cluster": c.ID, "task": v.Task, "group": "open", "at": v.At}}
}

// settings turns an experiment's settings and period into cluster settings.
func (e experiment) clusterSettings() clusterSettings {
	set := defaultClusterSettings
	set.Watch = e.Watch
	if e.Settings.AdmissionHours > 0 {
		set.Admission = e.Settings.AdmissionHours * time.Hour.Seconds()
	}
	if e.Settings.HorizonDays > 0 {
		set.Horizon = e.Settings.HorizonDays * 24 * time.Hour.Seconds()
	}
	set.Learning, set.Period, set.Seed, set.HoldoutP = e.Learning && e.Period > 0, e.Period, e.seed(), e.Settings.HoldoutP
	return set
}

// fileClusters is the hook's store: state files read on first use, written by flush.
type fileClusters struct {
	a        app
	contexts map[string]contextState
	tasks    map[string]taskState
	clusters map[string]cluster
	dirty    map[string]any
	err      error
}

func (a app) clusterFiles() *fileClusters {
	return &fileClusters{a: a, contexts: map[string]contextState{}, tasks: map[string]taskState{},
		clusters: map[string]cluster{}, dirty: map[string]any{}}
}

func (a app) clusterPath(id string) string { return filepath.Join(a.state, "clusters", id+".json") }

func (f *fileClusters) load(path string, value any) bool {
	err := readJSON(path, value)
	if err != nil && !errors.Is(err, os.ErrNotExist) && f.err == nil {
		f.err = err
	}
	return err == nil
}

func (f *fileClusters) context(session string) contextState {
	if ctx, ok := f.contexts[session]; ok {
		return ctx
	}
	var ctx contextState
	f.load(f.a.contextPath(session), &ctx)
	f.contexts[session] = ctx
	return ctx
}

func (f *fileClusters) putContext(session string, ctx contextState) {
	f.contexts[session] = ctx
	f.dirty[f.a.contextPath(session)] = ctx
}

func (f *fileClusters) task(id string) taskState {
	if t, ok := f.tasks[id]; ok {
		return t
	}
	var t taskState
	f.load(f.a.taskPath(id), &t)
	f.tasks[id] = t
	return t
}

func (f *fileClusters) putTask(id string, t taskState) {
	f.tasks[id] = t
	f.dirty[f.a.taskPath(id)] = t
}

func (f *fileClusters) cluster(id string) (cluster, bool) {
	if c, ok := f.clusters[id]; ok {
		return c, true
	}
	var c cluster
	if !f.load(f.a.clusterPath(id), &c) {
		return c, false
	}
	f.clusters[id] = c
	return c, true
}

func (f *fileClusters) putCluster(c cluster) {
	f.clusters[c.ID] = c
	f.dirty[f.a.clusterPath(c.ID)] = c
}

func (f *fileClusters) openTasks() int {
	entries, err := os.ReadDir(filepath.Join(f.a.state, "tasks"))
	if err != nil && !errors.Is(err, os.ErrNotExist) && f.err == nil {
		f.err = err
	}
	for _, entry := range entries {
		if name := entry.Name(); strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, ".") {
			f.task(strings.TrimSuffix(name, ".json"))
		}
	}
	count := 0
	for _, task := range f.tasks {
		if !task.Accepted {
			count++
		}
	}
	return count
}

// publish logs rows and writes the changed state files through one contract
// publication, so an interrupted hook leaves neither a row twice nor a state
// file ahead of or behind the ledger. With no rows and no changes it writes nothing.
func (f *fileClusters) publish(rows []map[string]any, session string) error {
	if f.err != nil {
		return f.err
	}
	if len(rows) == 0 && len(f.dirty) == 0 {
		return nil
	}
	publication := contractPublication{Rows: rows, Session: session, Context: f.context(session)}
	own := f.a.contextPath(session)
	paths := make([]string, 0, len(f.dirty))
	for path := range f.dirty {
		if path != own {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	for _, path := range paths {
		rel, err := filepath.Rel(f.a.state, path)
		if err != nil {
			return err
		}
		value, err := json.Marshal(f.dirty[path])
		if err != nil {
			return err
		}
		publication.States = append(publication.States, stateWrite{Path: rel, Value: value})
	}
	return f.a.publishContract(publication)
}

// memClusters is the replay's store, built from ledger rows alone.
type memClusters struct {
	contexts map[string]contextState
	tasks    map[string]taskState
	clusters map[string]cluster
	order    []string
	segments map[[2]string]string // (session, segment) → coverage bucket
	owners   map[segKey]string    // (session, segment) → the cluster it ran in, for settlement
}

func (m *memClusters) context(session string) contextState { return m.contexts[session] }
func (m *memClusters) task(id string) taskState            { return m.tasks[id] }
func (m *memClusters) putTask(id string, t taskState)      { m.tasks[id] = t }
func (m *memClusters) openTasks() int {
	count := 0
	for _, task := range m.tasks {
		if !task.Accepted {
			count++
		}
	}
	return count
}

func (m *memClusters) putContext(session string, ctx contextState) {
	m.contexts[session] = ctx
	m.cover(session, ctx)
}

func (m *memClusters) cover(session string, ctx contextState) {
	key := [2]string{session, fmt.Sprint(ctx.Segment)}
	rank := map[string]int{"": 0, coverNone: 0, coverCluster: 1, coverAfter: 2, coverCollided: 3}
	bucket := coverNone
	switch {
	case ctx.Unmeasured == "collision":
		bucket = coverCollided
	case ctx.Unmeasured != "":
		bucket = coverAfter
	case ctx.Cluster != "":
		bucket = coverCluster
	}
	if current := m.segments[key]; current == "" || rank[bucket] > rank[current] {
		m.segments[key] = bucket
	}
	if own := (segKey{session, ctx.Segment}); ctx.Cluster != "" && m.owners[own] == "" {
		m.owners[own] = ctx.Cluster
	}
}

func (m *memClusters) cluster(id string) (cluster, bool) {
	c, ok := m.clusters[id]
	return c, ok
}

func (m *memClusters) putCluster(c cluster) {
	if _, ok := m.clusters[c.ID]; !ok {
		m.order = append(m.order, c.ID)
	}
	m.clusters[c.ID] = c
}

const (
	coverCluster  = "in a cluster"
	coverCollided = "collided segment"
	coverAfter    = "after the last window"
	coverNone     = "no segment yet"
)

// replayed holds what clusterReplay derives: clusters, the rows the hook should
// have logged, rows only a lazy hook may lack, and coverage per segment.
type replayed struct {
	store   *memClusters
	rows    []map[string]any
	lenient []map[string]any
}

func replayClusters(rows []ledgerRow, set clusterSettings) replayed {
	m := &memClusters{contexts: map[string]contextState{}, tasks: map[string]taskState{},
		clusters: map[string]cluster{}, segments: map[[2]string]string{}, owners: map[segKey]string{}}
	out := replayed{store: m}
	type info struct{ kind, workspace string }
	tasks := map[string]info{}
	last := 0.0
	// The assignment follows the ledger: a first period starts learning unless a
	// learning_switched row says otherwise; seeds come from period_started rows.
	set.Watch = nil
	set.Learning, set.Period, set.Seed = false, 0, nil
	learningKnown := false
	seeds := map[int][]byte{}
	for _, row := range rows {
		last = max(last, row.At)
		switch row.Event {
		case "period_started":
			// Before the first assignment period, replay invents clusters
			// only for coverage. Preserve their segment history, but never
			// let them claim a task or context in the real experiment.
			if len(seeds) == 0 && row.Period == 1 {
				for id, t := range m.tasks {
					t.Cluster = ""
					m.tasks[id] = t
				}
				for id, ctx := range m.contexts {
					ctx.Cluster = ""
					ctx.Unmeasured = ""
					m.contexts[id] = ctx
				}
			}
			set.Watch = row.Watch
			seed, _ := hex.DecodeString(row.Seed)
			set.Period, set.Seed, seeds[row.Period] = row.Period, seed, seed
			if row.Settings != nil {
				set.HoldoutP = row.Settings.HoldoutP
			}
			if !learningKnown {
				set.Learning, learningKnown = true, true
			}
		case "learning_switched":
			if row.On != nil {
				set.Learning, learningKnown = *row.On, true
			}
		case "rule_eligible":
			c, ok := m.cluster(row.Cluster)
			if !ok {
				continue
			}
			arm := ruleArm{EligibleAt: row.At, Period: row.Period, WithholdP: row.WithholdP, Draw: row.Draw}
			if row.Arm != nil {
				arm.Withheld = *row.Arm
			}
			if seed, known := seeds[row.Period]; known { // the same seed and ledger give the same draw
				arm.Withheld, arm.Draw = assign(seed, row.Cluster, row.Agent+"\x00"+row.Stimulus, row.WithholdP)
			}
			c.eligible(row.Agent, row.Stimulus, arm, set.Horizon)
			m.putCluster(c)
		case "task_started":
			t := m.task(row.Task)
			t.Kind, t.FirstSeen = row.Kind, row.At
			m.putTask(row.Task, t)
			tasks[row.Task] = info{row.Kind, row.Workspace}
		case "acceptance_checked":
			var accepted bool
			if json.Unmarshal(row.Accepted, &accepted) == nil && accepted {
				t := m.task(row.Task)
				t.Accepted = true
				m.putTask(row.Task, t)
			}
		case "segment_started":
			keep, closed := clusterSegment(m, row.Session, row.At)
			out.rows = append(out.rows, closed...)
			m.putContext(row.Session, contextState{Segment: row.Segment, Model: row.Model, Cluster: keep})
		case "task_seen":
			t := tasks[row.Task]
			out.rows = append(out.rows, clusterSighting(m, set, sighting{Session: row.Session, Segment: row.Segment,
				Task: row.Task, Kind: t.kind, Workspace: t.workspace, First: true, At: row.At})...)
		}
	}
	// A due cluster closes when a hook next touches it, possibly on a step the
	// ledger does not show, so the last row's time closes what is due.
	for _, id := range m.order {
		if c := m.clusters[id]; c.due(last) {
			out.lenient = append(out.lenient, closeCluster(m, c, "complete", last))
		}
	}
	return out
}

// clusterReplay rebuilds clusters from segment_started, task_started and
// task_seen rows with the hook's own rules.
func clusterReplay(rows []ledgerRow, set clusterSettings) []cluster {
	r := replayClusters(rows, set)
	result := make([]cluster, 0, len(r.store.order))
	for _, id := range r.store.order {
		result = append(result, r.store.clusters[id])
	}
	return result
}

type clusterCoverage struct {
	Bucket   string
	Sessions int
	Segments int
}

func auditKey(event string, fields ...any) string {
	return strings.TrimSpace(fmt.Sprintln(append([]any{event}, fields...)...))
}

func expectedKey(row map[string]any) string {
	switch row["event"] {
	case "cluster_started":
		watches, _ := row["watch_draws"].(map[string]watchDraw)
		return auditKey("cluster_started", row["cluster"], "session", row["session"], "segment", row["segment"], "features", row["features"], "watch", watches)
	case "cluster_joined":
		return auditKey(row["event"].(string), row["cluster"], "session", row["session"], "segment", row["segment"])
	case "task_admitted":
		return auditKey("task_admitted", row["cluster"], "task", row["task"], "group", row["group"])
	case "cluster_collided":
		return auditKey("cluster_collided", strings.Join(row["clusters"].([]string), ","), "session", row["session"], "segment", row["segment"])
	case "cluster_closed":
		return auditKey("cluster_closed", row["cluster"], "reason", row["reason"])
	}
	return ""
}

func loggedKey(row ledgerRow) string {
	switch row.Event {
	case "cluster_started":
		var features any
		_ = json.Unmarshal(row.Features, &features)
		return auditKey("cluster_started", row.Cluster, "session", row.Session, "segment", row.Segment, "features", features, "watch", row.Watches)
	case "cluster_joined":
		return auditKey(row.Event, row.Cluster, "session", row.Session, "segment", row.Segment)
	case "task_admitted":
		return auditKey("task_admitted", row.Cluster, "task", row.Task, "group", row.Group)
	case "cluster_collided":
		return auditKey("cluster_collided", strings.Join(row.Clusters, ","), "session", row.Session, "segment", row.Segment)
	case "cluster_closed":
		return auditKey("cluster_closed", row.Cluster, "reason", row.Reason)
	}
	return ""
}

// clusterAudit compares the replayed cluster rows with the logged ones and
// counts sessions and segments per coverage bucket.
func clusterAudit(rows []ledgerRow, set clusterSettings) ([]string, []clusterCoverage) {
	r := replayClusters(rows, set)
	counts := map[string]int{}
	var keys []string
	for _, row := range r.rows {
		if key := expectedKey(row); key != "" {
			if counts[key] == 0 {
				keys = append(keys, key)
			}
			counts[key]++
		}
	}
	lenient := map[string]bool{}
	for _, row := range r.lenient {
		lenient[expectedKey(row)] = true
	}
	for _, row := range rows {
		if key := loggedKey(row); key != "" {
			if counts[key] == 0 && !lenient[key] {
				keys = append(keys, key)
			}
			counts[key]--
		}
	}
	var diffs []string
	for _, key := range keys {
		switch n := counts[key]; {
		case n > 0:
			diffs = append(diffs, "missing from ledger: "+key)
		case n < 0 && !lenient[key]:
			diffs = append(diffs, "not replayed: "+key)
		}
	}
	var coverage []clusterCoverage
	for _, bucket := range []string{coverCluster, coverCollided, coverAfter, coverNone} {
		item := clusterCoverage{Bucket: bucket}
		sessions := map[string]bool{}
		for key, got := range r.store.segments {
			if got == bucket {
				item.Segments++
				sessions[key[0]] = true
			}
		}
		item.Sessions = len(sessions)
		coverage = append(coverage, item)
	}
	return diffs, coverage
}

func (a app) experimentAudit(out io.Writer) error {
	exp, err := a.readExperiment()
	if err != nil {
		return err
	}
	rows, err := a.readLedger()
	if err != nil {
		return err
	}
	diffs, coverage := clusterAudit(rows, exp.clusterSettings())
	fmt.Fprintf(out, "%-24s %8s %8s\n", "coverage", "sessions", "segments")
	for _, item := range coverage {
		fmt.Fprintf(out, "%-24s %8d %8d\n", item.Bucket, item.Sessions, item.Segments)
	}
	if len(diffs) == 0 {
		fmt.Fprintln(out, "no differences between the ledger and the replayed clusters")
		return nil
	}
	for _, diff := range diffs {
		fmt.Fprintln(out, diff)
	}
	noun := "differences"
	if len(diffs) == 1 {
		noun = "difference"
	}
	return fmt.Errorf("%d %s between the ledger and the replayed clusters", len(diffs), noun)
}

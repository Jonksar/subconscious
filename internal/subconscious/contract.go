package subconscious

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The host contract: which task and context each hook event belongs to. It is
// read from files only, so the hook never starts a process or reads the ledger.

type task struct {
	Key       string
	Kind      string // "branch" or "context"
	Workspace string
	Repo      string // realpath of the git common directory, empty outside git
	Branch    string
	Base      string
	Head      string
}

func (t task) id() string {
	sum := sha256.Sum256([]byte(t.Key))
	return hex.EncodeToString(sum[:])
}

func readLine(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(data), "\n")
	return strings.TrimSpace(line)
}

// gitHead walks up from cwd to a .git entry and reads HEAD, following a linked
// worktree's gitdir and commondir files.
func gitHead(cwd string) (commonDir, branch, head string, ok bool) {
	commonDir, branch, head, _, ok = gitCheckout(cwd)
	return commonDir, branch, head, ok
}

// gitCheckout is gitHead plus whether cwd is in a linked worktree. A linked
// worktree has its branch to itself. The main working tree does not: any
// context working in the repository can switch it.
func gitCheckout(cwd string) (commonDir, branch, head string, linked, ok bool) {
	if cwd == "" {
		return "", "", "", false, false
	}
	dir, err := filepath.Abs(cwd)
	if err != nil {
		return "", "", "", false, false
	}
	for {
		dotGit := filepath.Join(dir, ".git")
		if info, err := os.Stat(dotGit); err == nil {
			gitDir := dotGit
			if !info.IsDir() {
				target, found := strings.CutPrefix(readLine(dotGit), "gitdir:")
				if !found {
					return "", "", "", false, false
				}
				gitDir = filepath.FromSlash(strings.TrimSpace(target))
				if !filepath.IsAbs(gitDir) {
					gitDir = filepath.Join(dir, gitDir)
				}
			}
			commonDir, branch, head, ok = readHead(gitDir)
			return commonDir, branch, head, readLine(filepath.Join(gitDir, "commondir")) != "", ok
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", "", "", false, false
		}
		dir = parent
	}
}

func readHead(gitDir string) (commonDir, branch, head string, ok bool) {
	content := readLine(filepath.Join(gitDir, "HEAD"))
	if content == "" {
		return "", "", "", false
	}
	commonDir = gitDir
	if common := readLine(filepath.Join(gitDir, "commondir")); common != "" {
		commonDir = filepath.FromSlash(common)
		if !filepath.IsAbs(commonDir) {
			commonDir = filepath.Join(gitDir, commonDir)
		}
	}
	if real, err := filepath.EvalSymlinks(commonDir); err == nil {
		commonDir = real
	} else if abs, err := filepath.Abs(commonDir); err == nil {
		commonDir = abs
	}
	ref, symbolic := strings.CutPrefix(content, "ref:")
	if !symbolic {
		return commonDir, "", content, true
	}
	ref = strings.TrimSpace(ref)
	branch = strings.TrimPrefix(ref, "refs/heads/")
	return commonDir, branch, resolveRef(commonDir, ref), true
}

// resolveRef reads a ref as a loose file, else from packed-refs.
func resolveRef(commonDir, ref string) string {
	if value := readLine(filepath.Join(commonDir, filepath.FromSlash(ref))); value != "" {
		return value
	}
	file, err := os.Open(filepath.Join(commonDir, "packed-refs"))
	if err != nil {
		return ""
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		sha, name, found := strings.Cut(strings.TrimSpace(scanner.Text()), " ")
		if found && name == ref {
			return sha
		}
	}
	return ""
}

// defaultBranch is origin's HEAD, else main or master when that branch exists.
// packed-refs holds no symbolic refs, so origin/HEAD is read as a loose file.
func defaultBranch(commonDir string) string {
	if target, ok := strings.CutPrefix(readLine(filepath.Join(commonDir, "refs", "remotes", "origin", "HEAD")), "ref:"); ok {
		if branch, ok := strings.CutPrefix(strings.TrimSpace(target), "refs/remotes/origin/"); ok && branch != "" {
			return branch
		}
	}
	for _, branch := range []string{"main", "master"} {
		if resolveRef(commonDir, "refs/heads/"+branch) != "" {
			return branch
		}
	}
	return ""
}

func workspaceFor(commonDir, cwd string) string {
	if group := os.Getenv("SUBCONSCIOUS_WORKSPACE_GROUP"); group != "" {
		return group
	}
	if commonDir != "" {
		return commonDir
	}
	if cwd == "" {
		return ""
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		return abs
	}
	return cwd
}

// taskOf is the task a step in cwd belongs to: its branch, or on the default
// branch, a detached HEAD or outside git, the session's context.
func taskOf(session, cwd string) task {
	common, branch, head, ok := gitHead(cwd)
	t := task{Workspace: workspaceFor(common, cwd), Repo: common, Head: head}
	if ok {
		t.Base = defaultBranch(common)
	}
	if ok && branch != "" && branch != t.Base {
		t.Kind, t.Branch, t.Key = "branch", branch, common+"\x00"+branch
		return t
	}
	t.Kind, t.Key = "context", "session\x00"+session
	return t
}

func (a app) effectiveTask(store *fileClusters, session, cwd string, now float64) task {
	t := taskOf(session, cwd)
	if t.Kind != "branch" {
		return t
	}
	_, _, _, linked, ok := gitCheckout(cwd)
	if !ok {
		return t
	}
	owner := store.task(t.id()).Cluster
	if owner == "" {
		return t
	}
	// In a linked worktree a context with no cluster of its own takes the
	// task up and joins its cluster. One that already has a cluster is
	// visiting, as an orchestrator does to review: closing both clusters
	// would cut two observations short over a step that changes neither.
	if mine := store.context(session).Cluster; linked && (mine == "" || mine == owner) {
		return t
	}
	c, found := store.cluster(owner)
	if found && c.Closed == "" && !c.due(now) && !slices.Contains(c.Sessions, session) {
		t.Kind, t.Branch, t.Key = "context", "", "session\x00"+session
	}
	return t
}

type contextState struct {
	Segment    int      `json:"segment"`
	Tasks      []string `json:"tasks"`
	Model      string   `json:"model,omitempty"`
	Cluster    string   `json:"cluster"`              // empty while the segment is unmeasured or has no task step yet
	Unmeasured string   `json:"unmeasured,omitempty"` // collision or after-window, until the next segment
}

type taskState struct {
	Key       string  `json:"key"`
	Kind      string  `json:"kind"`
	FirstSeen float64 `json:"first_seen"`
	Cluster   string  `json:"cluster"`  // the open cluster owning the task
	Accepted  bool    `json:"accepted"` // always false until settlement checks acceptance
}

// contractPublication is a hook's ledger rows and the state files that go with
// them. It is saved before the append; recovery rewrites the rows at Offset and
// then the state files, so an interrupted hook neither duplicates nor loses them.
type contractPublication struct {
	Offset  int64            `json:"offset"`
	Rows    []map[string]any `json:"rows"`
	Session string           `json:"session"`
	Context contextState     `json:"context"`
	TaskID  string           `json:"task_id,omitempty"`
	Task    *taskState       `json:"task,omitempty"`
	States  []stateWrite     `json:"states,omitempty"` // further state files, such as tasks, clusters and other contexts
}

// stateWrite is one state file of a publication, its path relative to the state directory.
type stateWrite struct {
	Path  string          `json:"path"`
	Value json.RawMessage `json:"value"`
}

func (a app) publishContract(publication contractPublication) error {
	if err := a.recoverContract(); err != nil {
		return err
	}
	for _, row := range publication.Rows {
		if _, ok := row["at"]; !ok {
			row["at"] = roundSeconds(a.clock())
		}
	}
	info, err := os.Stat(filepath.Join(a.state, "ledger.jsonl"))
	if err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a file", filepath.Join(a.state, "ledger.jsonl"))
	}
	if err == nil {
		publication.Offset = info.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := a.writeState(filepath.Join(a.state, "contract-pending.json"), publication); err != nil {
		return err
	}
	return a.recoverContract()
}

func (a app) recoverContract() error {
	publication, err := a.recoverContractRows()
	if err != nil || publication == nil {
		return err
	}
	if publication.Task != nil {
		if err := a.writeState(a.taskPath(publication.TaskID), publication.Task); err != nil {
			return err
		}
	}
	for _, write := range publication.States {
		if !filepath.IsLocal(write.Path) {
			return fmt.Errorf("contract publication: state path %q is outside the state directory", write.Path)
		}
		if err := a.writeState(filepath.Join(a.state, write.Path), write.Value); err != nil {
			return err
		}
	}
	if publication.Session != "" { // a publication with no session writes no context, as for experiment.json
		if err := a.writeState(a.contextPath(publication.Session), publication.Context); err != nil {
			return err
		}
	}
	return os.Remove(filepath.Join(a.state, "contract-pending.json"))
}

func (a app) recoverContractRows() (*contractPublication, error) {
	var publication contractPublication
	if err := readJSON(filepath.Join(a.state, "contract-pending.json"), &publication); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var data bytes.Buffer
	for _, row := range publication.Rows {
		if err := encodeJSON(&data, row); err != nil {
			return nil, err
		}
	}
	file, err := os.OpenFile(filepath.Join(a.state, "ledger.jsonl"), os.O_WRONLY|os.O_CREATE, 0o666)
	if err != nil {
		return nil, err
	}
	_, err = file.WriteAt(data.Bytes(), publication.Offset)
	return &publication, errors.Join(err, file.Close())
}

func (a app) contextPath(session string) string {
	return filepath.Join(a.state, "contexts", session+".json")
}

func (a app) taskPath(id string) string { return filepath.Join(a.state, "tasks", id+".json") }

func (a app) writeState(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeJSONAtomic(path, value)
}

func (a app) observing(event hookEvent) bool { return !a.disabled() && !gateWorktree(event) }

// openSegment starts segment 1 for a context seen for the first time. The caller holds the state lock.
func (a app) openSegment(session, cause, model string, at float64) (contextState, []map[string]any, error) {
	var ctx contextState
	err := readJSON(a.contextPath(session), &ctx)
	if err == nil && ctx.Segment > 0 {
		return ctx, nil, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return ctx, nil, err
	}
	return a.nextSegment(contextState{}, session, cause, model, "", at)
}

// nextSegment opens the segment after ctx's, continuing in cluster when it is not empty.
func (a app) nextSegment(ctx contextState, session, cause, model, cluster string, at float64) (contextState, []map[string]any, error) {
	ctx = contextState{Segment: ctx.Segment + 1, Model: model, Cluster: cluster}
	row := map[string]any{"event": "segment_started", "session": session, "segment": ctx.Segment, "cause": cause, "at": at}
	if model != "" {
		row["model"] = model
	}
	if cluster != "" {
		row["cluster"] = cluster
	}
	return ctx, []map[string]any{row}, nil
}

// recordSegment handles SessionStart: every source opens a new segment.
func (a app) recordSegment(event hookEvent) error {
	if !a.observing(event) {
		return nil
	}
	lock, err := a.lockState()
	if err != nil {
		return nil
	}
	defer lock.Close()
	if err := a.recoverContract(); err != nil {
		return err
	}
	session := safeSession(event.Session)
	cause := event.Source
	if cause == "" {
		cause = "startup"
	}
	var ctx contextState
	if err := readJSON(a.contextPath(session), &ctx); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	now := roundSeconds(a.clock())
	store := a.clusterFiles()
	_, rows, err := a.syncExperiment(store, now)
	if err != nil {
		return err
	}
	keep, closed := clusterSegment(store, session, now)
	ctx, segment, _ := a.nextSegment(store.context(session), session, cause, rawString(event.Model), keep, now)
	store.putContext(session, ctx)
	return store.publish(append(append(rows, closed...), segment...), session)
}

// recordSighting resolves the event's task and writes the first sightings.
// An event without a cwd has no task to resolve and records nothing.
// The caller holds the state lock.
func (a app) recordSighting(event hookEvent) (string, error) {
	if event.Cwd == nil || *event.Cwd == "" || !a.observing(event) {
		return "", nil
	}
	if err := a.recoverContract(); err != nil {
		return "", err
	}
	session, cwd := safeSession(event.Session), *event.Cwd
	now := roundSeconds(a.clock())
	store := a.clusterFiles()
	exp, rows, err := a.syncExperiment(store, now)
	if err != nil {
		return "", err
	}
	ctx, segment, err := a.openSegment(session, "first-seen", "", now)
	if err != nil {
		return "", err
	}
	t := a.effectiveTask(store, session, cwd, now)
	id := t.id()
	first := !slices.Contains(ctx.Tasks, id)
	rows = append(rows, segment...)
	if len(segment) > 0 {
		store.putContext(session, ctx)
	} else {
		store.contexts[session] = ctx
	}
	if first {
		var known taskState
		if err := readJSON(a.taskPath(id), &known); errors.Is(err, os.ErrNotExist) {
			rows = append(rows, map[string]any{"event": "task_started", "task": id, "kind": t.Kind, "workspace": t.Workspace,
				"repo": t.Repo, "branch": t.Branch, "base": t.Base, "head": t.Head, "session": session, "at": now})
			store.putTask(id, taskState{Key: t.Key, Kind: t.Kind, FirstSeen: now})
		} else if err != nil {
			return id, err
		}
	}
	rows = append(rows, clusterSighting(store, exp.clusterSettings(), sighting{Session: session, Segment: ctx.Segment,
		Task: id, Kind: t.Kind, Workspace: t.Workspace, First: first, At: now})...)
	if first {
		ctx = store.context(session)
		ctx.Tasks = append(ctx.Tasks, id)
		store.putContext(session, ctx)
	}
	for _, row := range rows { // the step that made the sighting, so settlement can find it
		if event.ToolUseID != "" && (row["event"] == "task_started" || row["event"] == "task_seen") {
			row["step"] = event.ToolUseID
		}
	}
	return id, store.publish(rows, session)
}

func (a app) recordSubagentSighting(event hookEvent) error {
	if !a.observing(event) {
		return nil
	}
	lock, err := a.lockState()
	if err != nil {
		return nil
	}
	defer lock.Close()
	_, err = a.recordSighting(event)
	return err
}

func rawString(data json.RawMessage) string {
	var text string
	if json.Unmarshal(data, &text) == nil {
		return text
	}
	return ""
}

// experimentCLI prints segments and tasks from the ledger, or changes the holdout.
func (a app) experimentCLI(args []string, out io.Writer) error {
	if len(args) == 2 && args[0] == "holdout" {
		p, err := strconv.ParseFloat(args[1], 64)
		if err != nil {
			return fmt.Errorf("holdout probability %q is not a number", args[1])
		}
		e, err := a.setHoldout(p)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "period %d started with holdout probability %g\n", e.Period, e.Settings.HoldoutP)
		return nil
	}
	if len(args) == 0 || args[0] != "show" || len(args) > 2 {
		return fmt.Errorf("usage: subconscious experiment {show [SESSION|--audit],holdout PROBABILITY}")
	}
	if len(args) == 2 && args[1] == "--audit" {
		return a.experimentAudit(out)
	}
	rows, err := a.readLedger()
	if err != nil {
		return err
	}
	var sessions []string
	started := map[string]ledgerRow{}
	clusterSessions := map[string][]string{}
	for _, row := range rows {
		switch row.Event {
		case "period_started":
			fmt.Fprintf(out, "period %d  seed %s  started %s\n", row.Period, row.Seed, time.Unix(int64(row.At), 0).Format("2006-01-02 15:04:05"))
			continue
		case "learning_switched":
			if row.On != nil {
				fmt.Fprintf(out, "learning %s  %s\n", map[bool]string{true: "on", false: "off"}[*row.On], time.Unix(int64(row.At), 0).Format("2006-01-02 15:04:05"))
			}
			continue
		case "cluster_started", "cluster_joined":
			clusterSessions[row.Cluster] = append(clusterSessions[row.Cluster], row.Session)
			continue
		case "task_started":
			started[row.Task] = row
		case "segment_started", "task_seen":
		default:
			continue
		}
		sessions = slices.DeleteFunc(sessions, func(s string) bool { return s == row.Session })
		sessions = append(sessions, row.Session)
	}
	if len(args) == 2 {
		sessions = []string{safeSession(args[1])}
	} else {
		sessions = sessions[max(0, len(sessions)-10):]
	}
	when := func(at float64) string { return time.Unix(int64(at), 0).Format("2006-01-02 15:04:05") }
	for i, session := range sessions {
		if i > 0 {
			fmt.Fprintln(out)
		}
		fmt.Fprintf(out, "session %s\n", session)
		shown := map[string]bool{}
		for _, row := range rows {
			if row.Session != session {
				continue
			}
			switch row.Event {
			case "segment_started":
				fmt.Fprintf(out, "  segment %d  %s  %s\n", row.Segment, row.Cause, when(row.At))
			case "task_seen":
				if shown[row.Task] {
					continue
				}
				shown[row.Task] = true
				info, ok := started[row.Task]
				if !ok {
					fmt.Fprintf(out, "  task %s  start unknown\n", row.Task)
					continue
				}
				branch := info.Branch
				if branch == "" {
					branch = "-"
				}
				fmt.Fprintf(out, "  %-8s %s  workspace %s  first seen %s\n", info.Kind, branch, info.Workspace, when(info.At))
			case "cluster_started":
				if row.Period == 0 || row.Learning != nil && !*row.Learning {
					fmt.Fprintf(out, "  cluster %s  period %d  unmeasured\n", row.Cluster, row.Period)
				} else {
					fmt.Fprintf(out, "  cluster %s  period %d  holdout %t  p %.2f  draw %.6f\n", row.Cluster, row.Period, row.Holdout != nil && *row.Holdout, row.HoldoutP, row.Draw)
				}
			}
		}
		for _, row := range rows {
			if row.Event != "rule_eligible" || !slices.Contains(clusterSessions[row.Cluster], session) {
				continue
			}
			arm := "delivered"
			if row.Arm != nil && *row.Arm {
				arm = "withheld"
			}
			fmt.Fprintf(out, "  rule %s/%s  cluster %s  period %d  %s  p %.2f  draw %.6f\n", row.Agent, row.Stimulus, row.Cluster, row.Period, arm, row.WithholdP, row.Draw)
		}
	}
	if len(sessions) == 0 {
		fmt.Fprintln(out, "no sessions yet")
	}
	return nil
}

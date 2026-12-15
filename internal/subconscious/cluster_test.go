package subconscious

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// clusterClock is a fake clock for the hook; advance moves it forward.
type clusterClock struct{ at float64 }

func (c *clusterClock) advance(d time.Duration) { c.at += d.Seconds() }

func clusterHarness(t *testing.T) (*hookHarness, *clusterClock) {
	t.Helper()
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_WORKSPACE_GROUP", "")
	clock := &clusterClock{at: 1_800_000_000}
	h.a.now = func() float64 { return clock.at }
	return h, clock
}

// clusterWorktree adds a linked worktree of repo on branch under its own name.
func clusterWorktree(t *testing.T, repo, name, branch string) string {
	t.Helper()
	gitDir := filepath.Join(repo, ".git", "worktrees", name)
	contractFile(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/"+branch+"\n")
	contractFile(t, filepath.Join(gitDir, "commondir"), "../..\n")
	checkout := filepath.Join(t.TempDir(), name)
	contractFile(t, filepath.Join(checkout, ".git"), "gitdir: "+gitDir+"\n")
	return checkout
}

func clusterStep(t *testing.T, h *hookHarness, session, cwd string) {
	t.Helper()
	hookRun(t, h.a, []string{"hook", "tool"}, contractEvent(session, cwd))
}

func clusterSession(t *testing.T, h *hookHarness, session, source string) {
	t.Helper()
	hookRun(t, h.a, []string{"hook", "session"}, map[string]any{"session_id": session, "source": source})
}

func clusterFiles(t *testing.T, state string) map[string]cluster {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(state, "clusters", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	result := map[string]cluster{}
	for _, path := range paths {
		var c cluster
		if err := readJSON(path, &c); err != nil {
			t.Fatal(err)
		}
		result[c.ID] = c
	}
	return result
}

func clusterContext(t *testing.T, a app, session string) contextState {
	t.Helper()
	var ctx contextState
	if err := readJSON(a.contextPath(session), &ctx); err != nil {
		t.Fatal(err)
	}
	return ctx
}

// clusterAgree checks that replaying the ledger rebuilds the hook's cluster files
// and that the audit finds no difference. It returns the clusters.
func clusterAgree(t *testing.T, a app) []cluster {
	t.Helper()
	rows, err := a.readLedger()
	if err != nil {
		t.Fatal(err)
	}
	exp, err := a.readExperiment()
	if err != nil {
		t.Fatal(err)
	}
	replayed := clusterReplay(rows, exp.clusterSettings())
	files := clusterFiles(t, a.state)
	if len(replayed) != len(files) {
		t.Fatalf("replay has %d clusters, hook wrote %d: %+v vs %+v", len(replayed), len(files), replayed, files)
	}
	for _, c := range replayed {
		if got, ok := files[c.ID]; !ok || !reflect.DeepEqual(got, c) {
			t.Fatalf("cluster %s: replay %+v, hook %+v", c.ID, c, got)
		}
	}
	if diffs, _ := clusterAudit(rows, exp.clusterSettings()); len(diffs) != 0 {
		t.Fatalf("audit differences: %v", diffs)
	}
	return replayed
}

func TestClusterSecondSessionOnBranchJoins(t *testing.T) {
	h, _ := clusterHarness(t)
	repo := contractRepo(t, "main")
	x1 := clusterWorktree(t, repo, "x1", "feat/x")
	x2 := clusterWorktree(t, repo, "x2", "feat/x")
	clusterStep(t, h, "s1", x1)
	clusterStep(t, h, "s1", x1)
	clusterStep(t, h, "s2", x2)
	started := hookEvents(t, h.a.state, "cluster_started")
	joined := hookEvents(t, h.a.state, "cluster_joined")
	admitted := hookEvents(t, h.a.state, "task_admitted")
	if len(started) != 1 || started[0]["holdout"] != false || started[0]["session"] != "s1" {
		t.Fatalf("started = %v", started)
	}
	id := started[0]["cluster"]
	if len(joined) != 1 || joined[0]["cluster"] != id || joined[0]["session"] != "s2" || joined[0]["segment"] != 1.0 {
		t.Fatalf("joined = %v", joined)
	}
	if len(admitted) != 1 || admitted[0]["group"] != "open" || admitted[0]["cluster"] != id {
		t.Fatalf("admitted = %v", admitted)
	}
	features, _ := started[0]["features"].(map[string]any)
	if features["kind"] != "branch" || features["open_tasks"] != 1.0 || features["workspace"] == "" {
		t.Fatalf("features = %v", features)
	}
	for _, seen := range hookEvents(t, h.a.state, "task_seen") {
		if seen["cluster"] != id {
			t.Fatalf("task_seen without cluster: %v", seen)
		}
	}
	clusters := clusterAgree(t, h.a)
	if len(clusters) != 1 || !slices.Equal(clusters[0].Sessions, []string{"s1", "s2"}) || clusters[0].Closed != "" {
		t.Fatalf("clusters = %+v", clusters)
	}
	if clusters[0].AdmissionEnds-clusters[0].Started != (24*time.Hour).Seconds() ||
		clusters[0].WindowEnds-clusters[0].Started != (7*24*time.Hour).Seconds() {
		t.Fatalf("ends = %+v", clusters[0])
	}
}

func TestClusterCompactionKeepsCluster(t *testing.T) {
	h, clock := clusterHarness(t)
	x := clusterWorktree(t, contractRepo(t, "main"), "x", "feat/x")
	clusterStep(t, h, "s1", x)
	clock.advance(time.Hour)
	clusterSession(t, h, "s1", "compact")
	clusterStep(t, h, "s1", x)
	if got := hookEvents(t, h.a.state, "cluster_started"); len(got) != 1 {
		t.Fatalf("started = %v", got)
	}
	id := hookEvents(t, h.a.state, "cluster_started")[0]["cluster"]
	seen := hookEvents(t, h.a.state, "task_seen")
	if len(seen) != 2 || seen[1]["segment"] != 2.0 || seen[1]["cluster"] != id {
		t.Fatalf("seen = %v", seen)
	}
	if segments := hookEvents(t, h.a.state, "segment_started"); segments[1]["cluster"] != id {
		t.Fatalf("segments = %v", segments)
	}
	clusterAgree(t, h.a)
}

func TestClusterAdmitsStartedThenLate(t *testing.T) {
	h, clock := clusterHarness(t)
	repo := contractRepo(t, "main")
	clusterStep(t, h, "s1", clusterWorktree(t, repo, "x", "feat/x"))
	clock.advance(time.Hour)
	clusterStep(t, h, "s1", clusterWorktree(t, repo, "y", "feat/y"))
	clock.advance(24 * time.Hour)
	clusterStep(t, h, "s1", clusterWorktree(t, repo, "z", "feat/z"))
	var groups []any
	for _, row := range hookEvents(t, h.a.state, "task_admitted") {
		groups = append(groups, row["group"])
	}
	if !reflect.DeepEqual(groups, []any{"open", "started", "late"}) {
		t.Fatalf("groups = %v", groups)
	}
	clusters := clusterAgree(t, h.a)
	if len(clusters) != 1 || len(clusters[0].Tasks) != 3 || clusters[0].Tasks[2].Group != "late" {
		t.Fatalf("clusters = %+v", clusters)
	}
}

// A context that has its own cluster and steps into another cluster's worktree
// is visiting, as an orchestrator does to review. Neither observation is cut
// short: the step counts as the visitor's own work.
func TestClusterVisitToAnotherClustersWorktreeCutsNothingShort(t *testing.T) {
	h, clock := clusterHarness(t)
	repo := contractRepo(t, "main")
	x := clusterWorktree(t, repo, "x", "feat/x")
	clusterStep(t, h, "a", x)
	clusterStep(t, h, "b", clusterWorktree(t, repo, "y", "feat/y"))
	clock.advance(time.Minute)
	clusterStep(t, h, "b", x)
	if collided, closed := hookEvents(t, h.a.state, "cluster_collided"), hookEvents(t, h.a.state, "cluster_closed"); len(collided) != 0 || len(closed) != 0 {
		t.Fatalf("a visit cut observations short: collided %v, closed %v", collided, closed)
	}
	a, b := clusterContext(t, h.a, "a"), clusterContext(t, h.a, "b")
	if a.Cluster == "" || b.Cluster == "" || a.Cluster == b.Cluster || a.Unmeasured != "" || b.Unmeasured != "" {
		t.Fatalf("contexts = %+v, %+v, want both still measured in their own clusters", a, b)
	}
	// A context with no cluster of its own takes the task up and joins.
	clusterStep(t, h, "c", x)
	if joined := hookEvents(t, h.a.state, "cluster_joined"); len(joined) != 1 || joined[0]["session"] != "c" || joined[0]["cluster"] != a.Cluster {
		t.Fatalf("joined = %v", joined)
	}
	clusterAgree(t, h.a)
}

// The rule for two clusters meeting in one segment still stands for a ledger
// that records it: both close and the segment is unmeasured.
func TestClusterSightingOfAnotherClustersTaskClosesBoth(t *testing.T) {
	m := &memClusters{contexts: map[string]contextState{}, tasks: map[string]taskState{},
		clusters: map[string]cluster{}, segments: map[[2]string]string{}, owners: map[segKey]string{}}
	set := clusterSettings{Admission: 3600, Horizon: 7 * 24 * 3600}
	see := func(session, task string, at float64) []map[string]any {
		return clusterSighting(m, set, sighting{Session: session, Segment: 1, Task: task, Kind: "branch", First: true, At: at})
	}
	see("a", "tx", 10)
	see("b", "ty", 20)
	rows := see("b", "tx", 30)
	closed := 0
	for _, row := range rows {
		if row["event"] == "cluster_closed" && row["reason"] == "collision" {
			closed++
		}
	}
	if closed != 2 || m.contexts["a"].Unmeasured != "collision" || m.contexts["b"].Unmeasured != "collision" {
		t.Fatalf("rows = %v, contexts = %+v", rows, m.contexts)
	}
}

func TestClusterClosesAfterWindow(t *testing.T) {
	h, clock := clusterHarness(t)
	repo := contractRepo(t, "main")
	x := clusterWorktree(t, repo, "x", "feat/x")
	clusterStep(t, h, "s1", x)
	clock.advance(8 * 24 * time.Hour)
	clusterStep(t, h, "s1", x)
	closed := hookEvents(t, h.a.state, "cluster_closed")
	if len(closed) != 1 || closed[0]["reason"] != "complete" {
		t.Fatalf("closed = %v", closed)
	}
	if ctx := clusterContext(t, h.a, "s1"); ctx.Cluster != "" || ctx.Unmeasured != "after-window" {
		t.Fatalf("context = %+v", ctx)
	}
	clusterStep(t, h, "s1", clusterWorktree(t, repo, "y", "feat/y"))
	if seen := hookEvents(t, h.a.state, "task_seen"); seen[len(seen)-1]["cluster"] != "" {
		t.Fatalf("after-window step joined a cluster: %v", seen)
	}
	clusterSession(t, h, "s1", "compact")
	clusterStep(t, h, "s1", x)
	started := hookEvents(t, h.a.state, "cluster_started")
	if len(started) != 2 || !reflect.DeepEqual(started[1]["tasks"], started[0]["tasks"]) {
		t.Fatalf("started = %v", started)
	}
	clusters := clusterAgree(t, h.a)
	if len(clusters) != 2 || clusters[0].Closed != "complete" || clusters[1].Tasks[0].Group != "open" {
		t.Fatalf("clusters = %+v", clusters)
	}
}

func TestClusterHookPathDoesNotReadLedger(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a write-only file")
	}
	h, clock := clusterHarness(t)
	repo := contractRepo(t, "main")
	x := clusterWorktree(t, repo, "x", "feat/x")
	ledger := filepath.Join(h.a.state, "ledger.jsonl")
	contractFile(t, ledger, "")
	if err := os.Chmod(ledger, 0o200); err != nil {
		t.Fatal(err)
	}
	clusterStep(t, h, "a", x)
	clusterStep(t, h, "b", clusterWorktree(t, repo, "y", "feat/y"))
	clusterStep(t, h, "b", x)
	clusterSession(t, h, "a", "clear")
	clusterStep(t, h, "a", x)
	clock.advance(8 * 24 * time.Hour)
	clusterStep(t, h, "a", x)
	if err := os.Chmod(ledger, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := len(hookEvents(t, h.a.state, "cluster_closed")); got != 1 {
		t.Fatalf("closed %d clusters, want 1", got)
	}
	if len(h.calls) != 0 {
		t.Fatalf("spawned %d workers", len(h.calls))
	}
}

func TestExperimentAuditReplaysClusters(t *testing.T) {
	h, clock := clusterHarness(t)
	repo := contractRepo(t, "main")
	x := clusterWorktree(t, repo, "x", "feat/x")
	clusterStep(t, h, "a", x)
	clusterStep(t, h, "b", clusterWorktree(t, repo, "x2", "feat/x"))
	clusterStep(t, h, "c", clusterWorktree(t, repo, "y", "feat/y"))
	clusterStep(t, h, "c", x)
	clusterStep(t, h, "d", t.TempDir())
	clusterSession(t, h, "e", "startup")
	clock.advance(8 * 24 * time.Hour)
	clusterStep(t, h, "d", t.TempDir())
	audit := func() (string, int) {
		var out, stderr bytes.Buffer
		code := h.a.run([]string{"experiment", "show", "--audit"}, nil, &out, &stderr)
		return out.String() + stderr.String(), code
	}
	text, code := audit()
	if code != 0 || !strings.Contains(text, "no differences") {
		t.Fatalf("audit exited %d:\n%s", code, text)
	}
	for _, want := range []string{"in a cluster", "collided segment", "after the last window", "no segment yet"} {
		if !strings.Contains(text, want) {
			t.Fatalf("audit lacks %q:\n%s", want, text)
		}
	}
	ledger := filepath.Join(h.a.state, "ledger.jsonl")
	data, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	removed := false
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if !removed && strings.Contains(line, `"cluster_started"`) {
			removed = true
			continue
		}
		kept = append(kept, line)
	}
	contractFile(t, ledger, strings.Join(kept, "\n")+"\n")
	text, code = audit()
	if code == 0 || !strings.Contains(text, "1 difference") || !strings.Contains(text, "cluster_started") {
		t.Fatalf("audit after removal exited %d:\n%s", code, text)
	}
}

// A hook interrupted between the ledger append and the state writes of a
// cluster-starting sighting is finished by the next hook: the cluster rows are
// logged once and the cluster, task and context files match the ledger.
func TestClusterInterruptedPublicationRecovers(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs directory write permissions")
	}
	for _, phase := range []string{"after-append", "partial-append", "before-append"} {
		t.Run(phase, func(t *testing.T) {
			h, clock := clusterHarness(t)
			x := clusterWorktree(t, contractRepo(t, "main"), "x", "feat/x")
			ledger := filepath.Join(h.a.state, "ledger.jsonl")
			prefix := "{\"event\":\"existing\"}\n"
			contractFile(t, ledger, prefix)
			blocked := filepath.Join(h.a.state, "clusters")
			if err := os.MkdirAll(blocked, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(blocked, 0o700) })
			if err := os.Chmod(blocked, 0o500); err != nil {
				t.Fatal(err)
			}
			clusterStep(t, h, "s1", x)
			pending := filepath.Join(h.a.state, "contract-pending.json")
			if _, err := os.Stat(pending); err != nil {
				t.Fatalf("interrupted publication left no pending record: %v", err)
			}
			if started := hookEvents(t, h.a.state, "cluster_started"); len(started) != 1 {
				t.Fatalf("rows were not appended before the state write: %v", started)
			}
			if len(clusterFiles(t, h.a.state)) != 0 {
				t.Fatal("cluster file written ahead of a failed publication")
			}
			if _, err := os.Stat(filepath.Join(h.a.state, "contexts", "s1.json")); !os.IsNotExist(err) {
				t.Fatalf("context written ahead of the cluster file: %v", err)
			}
			appended, err := os.ReadFile(ledger)
			if err != nil {
				t.Fatal(err)
			}
			switch phase {
			case "partial-append":
				contractFile(t, ledger, string(appended[:len(appended)-10]))
			case "before-append":
				contractFile(t, ledger, prefix)
			}
			if err := os.Chmod(blocked, 0o700); err != nil {
				t.Fatal(err)
			}
			clock.advance(time.Minute)
			clusterStep(t, h, "s1", x)
			got, err := os.ReadFile(ledger)
			if err != nil || !bytes.HasPrefix(got, appended) {
				t.Fatalf("recovery did not restore the published rows: %q, %v", got, err)
			}
			if _, err := os.Stat(pending); !os.IsNotExist(err) {
				t.Fatalf("pending publication remains: %v", err)
			}
			started := hookEvents(t, h.a.state, "cluster_started")
			if len(started) != 1 || len(hookEvents(t, h.a.state, "task_started")) != 1 ||
				len(hookEvents(t, h.a.state, "task_admitted")) != 1 || len(hookEvents(t, h.a.state, "task_seen")) != 1 {
				t.Fatalf("cluster rows duplicated or lost: %s", got)
			}
			clusters := clusterAgree(t, h.a)
			id := started[0]["cluster"]
			if len(clusters) != 1 || clusters[0].ID != id {
				t.Fatalf("clusters = %+v, started %v", clusters, started)
			}
			if ctx := clusterContext(t, h.a, "s1"); ctx.Cluster != id || len(ctx.Tasks) != 1 || ctx.Segment != 1 {
				t.Fatalf("context = %+v", ctx)
			}
			var task taskState
			if err := readJSON(h.a.taskPath(clusters[0].Tasks[0].Task), &task); err != nil || task.Cluster != id {
				t.Fatalf("task = %+v, %v", task, err)
			}
		})
	}
}

// A branch checked out in the main working tree shows in every context that
// runs a step there, whoever switched to it. Only the context that took it up
// has it as a task; for the others the step is their own context's work.
func TestClusterBranchSwitchedInTheMainWorkingTreeDoesNotCollide(t *testing.T) {
	h, clock := clusterHarness(t)
	repo := contractRepo(t, "main")
	clusterStep(t, h, "a", repo)
	clusterStep(t, h, "b", repo)
	clusterStep(t, h, "c", repo)
	clock.advance(time.Minute)
	contractFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/feat/x\n")
	for _, session := range []string{"a", "b", "c"} {
		clusterStep(t, h, session, repo)
		clock.advance(time.Minute)
	}
	if got := hookEvents(t, h.a.state, "cluster_collided"); len(got) != 0 {
		t.Fatalf("a branch switch in the shared tree collided clusters: %v", got)
	}
	started := 0
	for _, row := range hookEvents(t, h.a.state, "task_started") {
		if row["kind"] == "branch" {
			started++
			if row["session"] != "a" {
				t.Fatalf("branch task started by %v, want the first context to see it", row["session"])
			}
		}
	}
	if started != 1 {
		t.Fatalf("%d branch tasks started, want 1", started)
	}
	for _, session := range []string{"a", "b", "c"} {
		if ctx := clusterContext(t, h.a, session); ctx.Cluster == "" || ctx.Unmeasured != "" {
			t.Fatalf("%s context = %+v, want it still measured", session, ctx)
		}
	}
	clusterAgree(t, h.a)
}

func TestClusterExpiredMainWorkingTreeOwnerReleasesBranch(t *testing.T) {
	h, clock := clusterHarness(t)
	repo := contractRepo(t, "feat/x")
	clusterStep(t, h, "a", repo)
	first := hookEvents(t, h.a.state, "cluster_started")[0]["cluster"]
	clock.advance(8 * 24 * time.Hour)
	clusterStep(t, h, "b", repo)
	started := hookEvents(t, h.a.state, "cluster_started")
	if len(started) != 2 || started[1]["session"] != "b" {
		t.Fatalf("fresh owner did not start a cluster: %v", started)
	}
	closed := hookEvents(t, h.a.state, "cluster_closed")
	if len(closed) != 1 || closed[0]["cluster"] != first || closed[0]["reason"] != "complete" {
		t.Fatalf("expired owner was not closed: %v", closed)
	}
	seen := hookEvents(t, h.a.state, "task_seen")
	if len(seen) != 2 || seen[0]["task"] != seen[1]["task"] || seen[1]["cluster"] != started[1]["cluster"] {
		t.Fatalf("fresh owner did not acquire the branch task: %v", seen)
	}
	if got := hookEvents(t, h.a.state, "task_started"); len(got) != 1 || got[0]["kind"] != "branch" {
		t.Fatalf("expired branch was substituted with a context task: %v", got)
	}
	if got := hookEvents(t, h.a.state, "cluster_collided"); len(got) != 0 {
		t.Fatalf("expired owner collided: %v", got)
	}
	clusterAgree(t, h.a)
}

func TestClusterGitdirFilesKeepSharedCheckoutContexts(t *testing.T) {
	for _, layout := range []string{"absolute", "relative", "submodule"} {
		t.Run(layout, func(t *testing.T) {
			h, _ := clusterHarness(t)
			repo := contractRepo(t, "main")
			gitDir := filepath.Join(t.TempDir(), "git")
			if layout == "relative" {
				gitDir = filepath.Join(repo, "metadata")
			} else if layout == "submodule" {
				gitDir = filepath.Join(t.TempDir(), ".git", "modules", "module")
			}
			if err := os.MkdirAll(filepath.Dir(gitDir), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(repo, ".git"), gitDir); err != nil {
				t.Fatal(err)
			}
			target := gitDir
			if layout == "relative" {
				target = "metadata"
			}
			contractFile(t, filepath.Join(repo, ".git"), "gitdir: "+target+"\n")
			clusterStep(t, h, "a", repo)
			clusterStep(t, h, "b", repo)
			before := clusterContext(t, h.a, "b").Cluster
			contractFile(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/feat/x\n")
			clusterStep(t, h, "a", repo)
			clusterStep(t, h, "b", repo)
			if got := hookEvents(t, h.a.state, "cluster_collided"); len(got) != 0 {
				t.Fatalf("shared gitdir-file checkout collided: %v", got)
			}
			if ctx := clusterContext(t, h.a, "b"); ctx.Cluster != before || ctx.Unmeasured != "" || len(ctx.Tasks) != 1 {
				t.Fatalf("borrower lost its context task: %+v", ctx)
			}
			clusterAgree(t, h.a)
		})
	}
}

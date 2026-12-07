package subconscious

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	contractCommit = "1111111111111111111111111111111111111111"
	contractOther  = "2222222222222222222222222222222222222222"
)

func contractFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestContractPublicationPreservesPendingState(t *testing.T) {
	for _, phase := range []string{"task", "state", "context"} {
		t.Run(phase, func(t *testing.T) {
			h := newHookHarness(t)
			first := contractPublication{Rows: []map[string]any{{"event": "first"}}, Session: "first",
				Context: contextState{Segment: 1, Tasks: []string{"task"}}, TaskID: "task", Task: &taskState{Key: "original"},
				States: []stateWrite{{Path: "clusters/original.json", Value: json.RawMessage(`{"id":"original"}`)}}}
			blocked := map[string]string{"task": h.a.taskPath("task"), "state": h.a.clusterPath("original"), "context": h.a.contextPath("first")}[phase]
			if err := os.MkdirAll(blocked, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := h.a.publishContract(first); err == nil {
				t.Fatal("publication succeeded with blocked state")
			}
			pendingPath := filepath.Join(h.a.state, "contract-pending.json")
			pending, err := os.ReadFile(pendingPath)
			if err != nil {
				t.Fatal(err)
			}
			next := contractPublication{Rows: []map[string]any{{"event": "second"}}, Session: "second", Context: contextState{Segment: 2}}
			if err := h.a.publishContract(next); err == nil {
				t.Fatal("new publication replaced blocked pending state")
			}
			if got, err := os.ReadFile(pendingPath); err != nil || !bytes.Equal(got, pending) {
				t.Fatalf("pending publication changed: %s, %v", got, err)
			}
			if err := os.Remove(blocked); err != nil {
				t.Fatal(err)
			}
			if err := h.a.publishContract(next); err != nil {
				t.Fatal(err)
			}
			var task taskState
			var context contextState
			var c cluster
			if err := readJSON(h.a.taskPath("task"), &task); err != nil || task.Key != "original" {
				t.Fatalf("original task lost: %+v, %v", task, err)
			}
			if err := readJSON(h.a.contextPath("first"), &context); err != nil || context.Segment != 1 || len(context.Tasks) != 1 || context.Tasks[0] != "task" {
				t.Fatalf("original context lost: %+v, %v", context, err)
			}
			if err := readJSON(h.a.clusterPath("original"), &c); err != nil || c.ID != "original" {
				t.Fatalf("original state lost: %+v, %v", c, err)
			}
			if len(hookEvents(t, h.a.state, "first")) != 1 || len(hookEvents(t, h.a.state, "second")) != 1 {
				t.Fatal("publications lost or duplicated ledger rows")
			}
			if _, err := os.Stat(pendingPath); !os.IsNotExist(err) {
				t.Fatalf("pending publication remains: %v", err)
			}
		})
	}
}

// contractRepo builds a repository's .git directory by hand: HEAD on branch,
// a loose main branch, a packed feature branch and origin/HEAD pointing at main.
func contractRepo(t *testing.T, branch string) string {
	t.Helper()
	root := t.TempDir()
	git := filepath.Join(root, ".git")
	head := "ref: refs/heads/" + branch + "\n"
	if branch == "" {
		head = contractOther + "\n"
	}
	contractFile(t, filepath.Join(git, "HEAD"), head)
	contractFile(t, filepath.Join(git, "refs", "heads", "main"), contractCommit+"\n")
	contractFile(t, filepath.Join(git, "packed-refs"), "# pack-refs with: peeled fully-peeled sorted\n"+contractOther+" refs/heads/feat/x\n")
	contractFile(t, filepath.Join(git, "refs", "remotes", "origin", "HEAD"), "ref: refs/remotes/origin/main\n")
	return root
}

// contractWorktree adds a linked worktree of repo on branch, the way git lays it out.
func contractWorktree(t *testing.T, repo, branch string) string {
	t.Helper()
	gitDir := filepath.Join(repo, ".git", "worktrees", "wt")
	contractFile(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/"+branch+"\n")
	contractFile(t, filepath.Join(gitDir, "commondir"), "../..\n")
	checkout := filepath.Join(t.TempDir(), "wt")
	contractFile(t, filepath.Join(checkout, ".git"), "gitdir: "+gitDir+"\n")
	return checkout
}

func realDir(t *testing.T, path string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func TestGitHeadReadsRepositoryWorktreeDetachedAndOutside(t *testing.T) {
	repo := contractRepo(t, "main")
	sub := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	common := realDir(t, filepath.Join(repo, ".git"))
	if dir, branch, head, ok := gitHead(sub); !ok || dir != common || branch != "main" || head != contractCommit {
		t.Fatalf("normal = %q %q %q %v", dir, branch, head, ok)
	}

	worktree := contractWorktree(t, repo, "feat/x")
	if dir, branch, head, ok := gitHead(worktree); !ok || dir != common || branch != "feat/x" || head != contractOther {
		t.Fatalf("worktree = %q %q %q %v", dir, branch, head, ok)
	}

	detached := contractRepo(t, "")
	if _, branch, head, ok := gitHead(detached); !ok || branch != "" || head != contractOther {
		t.Fatalf("detached = %q %q %v", branch, head, ok)
	}

	if _, _, _, ok := gitHead(t.TempDir()); ok {
		t.Fatal("outside git reported a repository")
	}
}

func TestDefaultBranchFallsBackToMainOrMaster(t *testing.T) {
	repo := contractRepo(t, "main")
	if got := defaultBranch(filepath.Join(repo, ".git")); got != "main" {
		t.Fatalf("origin HEAD = %q", got)
	}
	bare := t.TempDir()
	contractFile(t, filepath.Join(bare, "packed-refs"), contractCommit+" refs/heads/master\n")
	if got := defaultBranch(bare); got != "master" {
		t.Fatalf("packed master = %q", got)
	}
	if got := defaultBranch(t.TempDir()); got != "" {
		t.Fatalf("empty = %q", got)
	}
}

func TestTaskOfMapsBranchesAndContexts(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_WORKSPACE_GROUP", "")
	main := contractRepo(t, "main")
	feature := contractRepo(t, "feat/x")
	worktree := contractWorktree(t, main, "feat/x")
	outside := t.TempDir()
	for name, cwd := range map[string]string{"default": main, "detached": contractRepo(t, ""), "outside": outside} {
		task := taskOf("s1", cwd)
		if task.Kind != "context" || task.Key != "session\x00s1" {
			t.Fatalf("%s task = %#v", name, task)
		}
	}
	if task := taskOf("s1", outside); task.Workspace != outside {
		t.Fatalf("outside workspace = %q", task.Workspace)
	}
	// The worktree's main checkout is on main; a checkout of the same repository on feat/x
	// shares its key, built here by switching the main checkout's HEAD.
	fromWorktree := taskOf("s1", worktree)
	contractFile(t, filepath.Join(main, ".git", "HEAD"), "ref: refs/heads/feat/x\n")
	fromMain := taskOf("s2", main)
	common := realDir(t, filepath.Join(main, ".git"))
	if fromWorktree.Kind != "branch" || fromWorktree.Key != common+"\x00feat/x" || fromMain.Key != fromWorktree.Key ||
		fromWorktree.Base != "main" || fromWorktree.Head != contractOther || fromWorktree.Workspace != common {
		t.Fatalf("worktree = %#v, main = %#v", fromWorktree, fromMain)
	}
	if other := taskOf("s1", feature); other.Key == fromWorktree.Key {
		t.Fatal("another repository shares the task key")
	}
	t.Setenv("SUBCONSCIOUS_WORKSPACE_GROUP", "shared")
	if task := taskOf("s1", worktree); task.Workspace != "shared" || task.Key != fromWorktree.Key {
		t.Fatalf("grouped = %#v", task)
	}
}

func contractEvent(session, cwd string) map[string]any {
	event := hookTestEvent(session)
	event["cwd"] = cwd
	return event
}

func TestHookSessionCompactOpensSecondSegment(t *testing.T) {
	h := newHookHarness(t)
	cwd := contractWorktree(t, contractRepo(t, "main"), "feat/x")
	hookRun(t, h.a, []string{"hook", "tool"}, contractEvent("s1", cwd))
	hookRun(t, h.a, []string{"hook", "session"}, map[string]any{
		"session_id": "s1", "cwd": cwd, "source": "compact", "model": "claude-opus-5-5", "hook_event_name": "SessionStart"})
	segments := hookEvents(t, h.a.state, "segment_started")
	if len(segments) != 2 || segments[0]["segment"] != 1.0 || segments[0]["cause"] != "first-seen" ||
		segments[1]["segment"] != 2.0 || segments[1]["cause"] != "compact" || segments[1]["model"] != "claude-opus-5-5" {
		t.Fatalf("segments = %v", segments)
	}
	hookRun(t, h.a, []string{"hook", "tool"}, contractEvent("s1", cwd))
	seen := hookEvents(t, h.a.state, "task_seen")
	if len(seen) != 2 || seen[0]["segment"] != 1.0 || seen[1]["segment"] != 2.0 || seen[0]["task"] != seen[1]["task"] {
		t.Fatalf("seen = %v", seen)
	}
	if len(h.calls) != 0 {
		t.Fatalf("spawned %d workers", len(h.calls))
	}
}

func contractExecutable(t *testing.T) string {
	t.Helper()
	executable := filepath.Join(t.TempDir(), "subconscious.exe")
	build := exec.Command("go", "build", "-o", executable, "-ldflags=-X github.com/Jonksar/subconscious/internal/subconscious.version=v0.1.0", "./cmd/subconscious")
	build.Dir = "../.."
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build release binary: %v: %s", err, output)
	}
	return executable
}

func TestHookSessionNeverSchedulesUpdate(t *testing.T) {
	h := newHookHarness(t)
	executable := contractExecutable(t)
	for _, source := range []string{"startup", "resume", "clear", "compact"} {
		command := updateCommand(t, executable, h.a.state, "http://127.0.0.1:1", "hook", "session")
		command.Stdin = strings.NewReader(`{"session_id":"s1","source":"` + source + `"}`)
		if output, err := command.CombinedOutput(); err != nil || len(output) != 0 {
			t.Fatalf("session %s: %v: %s", source, err, output)
		}
	}
	if _, err := os.Stat(filepath.Join(h.a.state, "update-check")); !os.IsNotExist(err) {
		t.Fatalf("session scheduled an update: %v", err)
	}
	if segments := hookEvents(t, h.a.state, "segment_started"); len(segments) != 4 {
		t.Fatalf("segments = %v", segments)
	}
}

func TestHookContractRecoversInterruptedPublication(t *testing.T) {
	executable := contractExecutable(t)
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	t.Setenv("SUBCONSCIOUS_UPDATE_URL", server.URL)
	t.Setenv("SUBCONSCIOUS_AUTO_UPDATE", "off")
	for _, phase := range []string{"before-append", "partial-append", "after-append", "after-task", "after-context", "task-write-failure", "context-write-failure"} {
		for _, via := range []string{"prompt", "tool", "subagent", "session", "updater"} {
			t.Run(phase+"/"+via, func(t *testing.T) {
				if strings.HasSuffix(phase, "write-failure") && (runtime.GOOS == "windows" || os.Geteuid() == 0) {
					t.Skip("needs directory write permissions")
				}
				h := newHookHarness(t)
				cwd := contractWorktree(t, contractRepo(t, "main"), "feat/x")
				ledger := filepath.Join(h.a.state, "ledger.jsonl")
				prefix := "{\"event\":\"existing\"}\n"
				contractFile(t, ledger, prefix)
				hookRun(t, h.a, []string{"hook", "tool"}, contractEvent("s1", cwd))
				original, err := os.ReadFile(ledger)
				if err != nil {
					t.Fatal(err)
				}
				var rows []json.RawMessage
				for _, row := range bytes.Split(bytes.TrimSpace(original[len(prefix):]), []byte("\n")) {
					rows = append(rows, json.RawMessage(row))
				}
				started := hookEvents(t, h.a.state, "task_started")
				id := started[0]["task"].(string)
				contextPath := filepath.Join(h.a.state, "contexts", "s1.json")
				taskPath := filepath.Join(h.a.state, "tasks", id+".json")
				context, err := os.ReadFile(contextPath)
				if err != nil {
					t.Fatal(err)
				}
				task, err := os.ReadFile(taskPath)
				if err != nil {
					t.Fatal(err)
				}
				pending, err := json.Marshal(map[string]any{"offset": len(prefix), "rows": rows, "session": "s1",
					"context": json.RawMessage(context), "task_id": id, "task": json.RawMessage(task)})
				if err != nil {
					t.Fatal(err)
				}
				contractFile(t, filepath.Join(h.a.state, "contract-pending.json"), string(pending))
				if phase != "after-context" {
					if err := os.Remove(contextPath); err != nil {
						t.Fatal(err)
					}
				}
				if phase != "after-task" && phase != "after-context" {
					if err := os.Remove(taskPath); err != nil {
						t.Fatal(err)
					}
				}
				switch phase {
				case "before-append":
					contractFile(t, ledger, prefix)
				case "partial-append":
					contractFile(t, ledger, string(original[:len(original)-10]))
				}
				update := func() {
					command := updateCommand(t, executable, h.a.state, server.URL, "update")
					output, err := command.CombinedOutput()
					if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
						t.Fatalf("missing-release update: %v: %s", err, output)
					}
				}
				blocked := ""
				wantUpdates := 1
				switch phase {
				case "task-write-failure":
					blocked = taskPath
				case "context-write-failure":
					blocked = contextPath
				}
				if blocked != "" {
					if err := os.Remove(filepath.Join(h.a.state, "contract-pending.json")); err != nil {
						t.Fatal(err)
					}
					contractFile(t, ledger, prefix)
					blocked = filepath.Dir(blocked)
					t.Cleanup(func() { _ = os.Chmod(blocked, 0o700) })
					if err := os.Chmod(blocked, 0o500); err != nil {
						t.Fatal(err)
					}
					hookRun(t, h.a, []string{"hook", "tool"}, contractEvent("s1", cwd))
					if _, err := os.Stat(filepath.Join(h.a.state, "contract-pending.json")); err != nil {
						t.Fatalf("failed publication did not save pending recovery: %v", err)
					}
					original, err = os.ReadFile(ledger)
					if err != nil || len(hookEvents(t, h.a.state, "task_seen")) != 1 {
						t.Fatalf("publication did not append before state failure: %q, %v", original, err)
					}
					update()
					wantUpdates++
					if len(hookEvents(t, h.a.state, "update-failed")) != 1 {
						t.Fatal("observation metadata failure blocked updater logging")
					}
					if err := os.Chmod(blocked, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				if via == "updater" {
					update()
				}
				event := contractEvent("s1", cwd)
				mode := via
				if via == "updater" {
					mode = "tool"
				}
				if via == "subagent" {
					mode, event["agent_id"] = "tool", "a1"
				}
				if via == "session" {
					event["source"] = "resume"
				}
				hookRun(t, h.a, []string{"hook", mode}, event)
				if via != "updater" {
					update()
				}
				hookRun(t, h.a, []string{"hook", "tool"}, contractEvent("s1", cwd))
				wantSegments := 1
				if via == "session" {
					wantSegments = 2
				}
				segments := hookEvents(t, h.a.state, "segment_started")
				seen := hookEvents(t, h.a.state, "task_seen")
				if len(hookEvents(t, h.a.state, "task_started")) != 1 || len(segments) != wantSegments || len(seen) != wantSegments {
					t.Fatalf("started/segments/seen = %v / %v / %v", hookEvents(t, h.a.state, "task_started"), segments, seen)
				}
				for i := range segments {
					if segments[i]["segment"] != float64(i+1) || seen[i]["segment"] != float64(i+1) {
						t.Fatalf("segments/seen = %v / %v", segments, seen)
					}
				}
				got, err := os.ReadFile(ledger)
				if err != nil || !bytes.HasPrefix(got, original) || len(hookEvents(t, h.a.state, "update-failed")) != wantUpdates {
					t.Fatalf("publication or subsequent updater row changed: %q, %v", got, err)
				}
				if _, err := os.Stat(filepath.Join(h.a.state, "contract-pending.json")); !os.IsNotExist(err) {
					t.Fatalf("pending publication remains: %v", err)
				}
			})
		}
	}
}

func TestHookObservationStateFailurePreservesNormalWork(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs directory write permissions")
	}
	for _, directory := range []string{"tasks", "contexts"} {
		for _, outcome := range []string{"delivered", "withheld"} {
			scopes := []string{"same-session", "other-session", "off"}
			if directory == "contexts" {
				scopes = append(scopes, "session-start")
			}
			for _, scope := range scopes {
				t.Run(directory+"/"+outcome+"/"+scope, func(t *testing.T) {
					h := newHookHarness(t)
					t.Setenv("SUBCONSCIOUS_WITHHOLD", "1")
					if err := writeJSON(filepath.Join(h.a.state, experimentOverride), map[string]any{"settings": map[string]float64{"holdout_p": 0}}); err != nil {
						t.Fatal(err)
					}
					writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
					cwd := contractWorktree(t, contractRepo(t, "main"), "feat/x")
					blocked := filepath.Join(h.a.state, directory)
					if err := os.MkdirAll(blocked, 0o700); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(blocked, 0o700) })
					if err := os.Chmod(blocked, 0o500); err != nil {
						t.Fatal(err)
					}
					mode := "tool"
					if scope == "session-start" {
						mode = "session"
					}
					hookRun(t, h.a, []string{"hook", mode}, contractEvent("s1", cwd))
					pending := filepath.Join(h.a.state, "contract-pending.json")
					if _, err := os.Stat(pending); err != nil {
						t.Fatalf("no failed observation publication: %v", err)
					}
					session := "s1"
					if scope == "other-session" {
						session = "s2"
					}
					if scope == "off" {
						hookRun(t, h.a, []string{"off"}, nil)
					}
					planted := hookPlant(t, h.a.state, session, "hello", 0)
					if outcome == "withheld" { // the note's rule drew the withheld arm of its cluster
						var note noteRecord
						withheld := true
						if err := readJSON(planted, &note); err != nil {
							t.Fatal(err)
						}
						note.Cluster, note.Arm = "c1", &withheld
						if err := writeJSON(planted, note); err != nil {
							t.Fatal(err)
						}
					}
					output := hookRun(t, h.a, []string{"hook", "prompt"}, contractEvent(session, cwd))
					if output != "" {
						t.Fatalf("note delivered before assignment recovery: %q", output)
					}
					if rows := hookEvents(t, h.a.state, outcome); len(rows) != 0 {
						t.Fatalf("%s rows = %v", outcome, rows)
					}
					wantStarted := 1
					if scope == "off" {
						wantStarted = 0
					}
					if rows := hookEvents(t, h.a.state, "started"); len(rows) != wantStarted {
						t.Fatalf("research started rows = %v", rows)
					}
					if output := hookRun(t, h.a, []string{"hook", "tool"}, contractEvent(session, cwd)); output != "" {
						t.Fatalf("note repeated: %q", output)
					}
					if _, err := os.Stat(pending); err != nil {
						t.Fatalf("metadata failure was not retained: %v", err)
					}
					ledger := filepath.Join(h.a.state, "ledger.jsonl")
					beforeRecovery, err := os.ReadFile(ledger)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.Chmod(blocked, 0o700); err != nil {
						t.Fatal(err)
					}
					hookRun(t, h.a, []string{"on"}, nil)
					output = hookRun(t, h.a, []string{"hook", "tool"}, contractEvent(session, cwd))
					if strings.Contains(output, hookNote) != (outcome == "delivered") {
						t.Fatalf("%s after recovery = %q", outcome, output)
					}
					got, err := os.ReadFile(ledger)
					if err != nil || !bytes.HasPrefix(got, beforeRecovery) {
						t.Fatalf("metadata recovery changed ordinary rows: %q, %v", got, err)
					}
					wantSeen := 1
					if scope == "other-session" {
						wantSeen = 2
					}
					if len(hookEvents(t, h.a.state, "task_started")) != 1 || len(hookEvents(t, h.a.state, "task_seen")) != wantSeen || len(hookEvents(t, h.a.state, outcome)) != 1 {
						t.Fatalf("recovery duplicated or lost task/note events: %s", got)
					}
					if _, err := os.Stat(pending); !os.IsNotExist(err) {
						t.Fatalf("pending publication remains after recovery: %v", err)
					}
				})
			}
		}
	}
}

func TestHookTaskSeenInTwoSessionsStartsOnce(t *testing.T) {
	h := newHookHarness(t)
	repo := contractRepo(t, "main")
	worktree := contractWorktree(t, repo, "feat/x")
	contractFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/feat/x\n")
	hookRun(t, h.a, []string{"hook", "prompt"}, contractEvent("s1", worktree))
	hookRun(t, h.a, []string{"hook", "tool"}, contractEvent("s1", worktree))
	hookRun(t, h.a, []string{"hook", "tool"}, contractEvent("s2", repo))
	started := hookEvents(t, h.a.state, "task_started")
	seen := hookEvents(t, h.a.state, "task_seen")
	if len(started) != 1 || started[0]["kind"] != "branch" || started[0]["branch"] != "feat/x" ||
		started[0]["base"] != "main" || started[0]["session"] != "s1" {
		t.Fatalf("started = %v", started)
	}
	if len(seen) != 2 || seen[0]["session"] != "s1" || seen[1]["session"] != "s2" ||
		seen[0]["task"] != started[0]["task"] || seen[1]["task"] != started[0]["task"] {
		t.Fatalf("seen = %v", seen)
	}
}

func TestHookSubagentToolRecordsParentSighting(t *testing.T) {
	h := newHookHarness(t)
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
	cwd := contractWorktree(t, contractRepo(t, "main"), "feat/x")
	event := contractEvent("parent", cwd)
	event["agent_id"] = "a1"
	event["agent_type"] = "scout"
	if output := hookRun(t, h.a, []string{"hook", "tool"}, event); output != "" {
		t.Fatalf("subagent output = %q", output)
	}
	seen := hookEvents(t, h.a.state, "task_seen")
	if len(seen) != 1 || seen[0]["session"] != "parent" {
		t.Fatalf("seen = %v", seen)
	}
	if len(h.calls) != 0 || len(hookEvents(t, h.a.state, "started")) != 0 {
		t.Fatalf("subagent started research: %v", h.calls)
	}
	if _, err := os.Stat(h.a.sessionPath("parent")); !os.IsNotExist(err) {
		t.Fatalf("subagent counted turns: %v", err)
	}
}

func TestHookPathDoesNotReadLedger(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a write-only file")
	}
	h := newHookHarness(t)
	cwd := contractWorktree(t, contractRepo(t, "main"), "feat/x")
	ledger := filepath.Join(h.a.state, "ledger.jsonl")
	contractFile(t, ledger, "")
	if err := os.Chmod(ledger, 0o200); err != nil {
		t.Fatal(err)
	}
	hookRun(t, h.a, []string{"hook", "tool"}, contractEvent("s1", cwd))
	hookRun(t, h.a, []string{"hook", "session"}, map[string]any{"session_id": "s1", "cwd": cwd, "source": "clear"})
	hookRun(t, h.a, []string{"hook", "prompt"}, contractEvent("s1", cwd))
	if err := os.Chmod(ledger, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := len(hookEvents(t, h.a.state, "segment_started")) + len(hookEvents(t, h.a.state, "task_seen")); got != 4 {
		t.Fatalf("appended %d contract rows, want 4", got)
	}
}

func TestHookOffRecordsNoContractRows(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS", "off")
	cwd := contractWorktree(t, contractRepo(t, "main"), "feat/x")
	hookRun(t, h.a, []string{"hook", "tool"}, contractEvent("s1", cwd))
	hookRun(t, h.a, []string{"hook", "prompt"}, contractEvent("s1", cwd))
	hookRun(t, h.a, []string{"hook", "session"}, map[string]any{"session_id": "s1", "cwd": cwd, "source": "startup"})
	sub := contractEvent("s1", cwd)
	sub["agent_id"] = "a1"
	hookRun(t, h.a, []string{"hook", "tool"}, sub)
	for _, kind := range []string{"segment_started", "task_started", "task_seen"} {
		if rows := hookEvents(t, h.a.state, kind); len(rows) != 0 {
			t.Fatalf("%s written while off: %v", kind, rows)
		}
	}
	for _, dir := range []string{"contexts", "tasks"} {
		if _, err := os.Stat(filepath.Join(h.a.state, dir)); !os.IsNotExist(err) {
			t.Fatalf("%s written while off: %v", dir, err)
		}
	}
}

func TestExperimentShowListsSegmentsAndTasks(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_WORKSPACE_GROUP", "")
	cwd := contractWorktree(t, contractRepo(t, "main"), "feat/x")
	hookRun(t, h.a, []string{"hook", "session"}, map[string]any{"session_id": "s1", "cwd": cwd, "source": "startup"})
	hookRun(t, h.a, []string{"hook", "tool"}, contractEvent("s1", cwd))
	hookRun(t, h.a, []string{"hook", "session"}, map[string]any{"session_id": "s1", "cwd": cwd, "source": "compact"})
	hookRun(t, h.a, []string{"hook", "tool"}, contractEvent("s2", t.TempDir()))
	for _, args := range [][]string{{"experiment", "show", "s1"}, {"experiment", "show"}} {
		var out, stderr bytes.Buffer
		if code := h.a.run(args, nil, &out, &stderr); code != 0 {
			t.Fatalf("%v exited %d: %s", args, code, &stderr)
		}
		text := out.String()
		for _, want := range []string{"session s1", "segment 1  startup", "segment 2  compact", "branch   feat/x"} {
			if !strings.Contains(text, want) {
				t.Fatalf("%v output lacks %q:\n%s", args, want, text)
			}
		}
		if strings.Contains(text, "session s2") != (len(args) == 2) {
			t.Fatalf("%v session filter:\n%s", args, text)
		}
	}
}

package subconscious

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const assignSeed = "0f1e2d3c4b5a69788796a5b4c3d2e1f000112233445566778899aabbccddeeff"

// assignmentHarness is a cluster harness with learning on and experiment.json
// written for period 1 with a fixed seed and the given settings.
func assignmentHarness(t *testing.T, settings experimentSettings) (*hookHarness, *clusterClock, string) {
	t.Helper()
	h, clock := clusterHarness(t)
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_HS_BIN", "/usr/bin/false")
	e := experiment{Period: 1, Started: clock.at, Seed: assignSeed, Series: 1, Learning: true, Switched: clock.at - 1, Settings: settings}
	if err := writeJSON(filepath.Join(h.a.state, experimentFile), e); err != nil {
		t.Fatal(err)
	}
	if err := h.a.ledger(map[string]any{"event": "period_started", "period": 1, "seed": assignSeed, "series": 1, "settings": settings, "at": clock.at}); err != nil {
		t.Fatal(err)
	}
	return h, clock, clusterWorktree(t, contractRepo(t, "main"), "x", "feat/x")
}

func assignSettings(holdout, withhold float64) experimentSettings {
	s := defaultExperimentSettings
	s.HoldoutP, s.WithholdP = holdout, withhold
	return s
}

func assignPrompt(t *testing.T, h *hookHarness, session, cwd string) string {
	t.Helper()
	output := hookRun(t, h.a, []string{"hook", "prompt"}, contractEvent(session, cwd))
	locks, _ := filepath.Glob(filepath.Join(h.a.state, "running", "*.lock")) // the research slots, as if the workers finished
	for _, lock := range locks {
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}
	}
	return output
}

// assignNotes saves a useful note for every job started since from, as the worker would.
func assignNotes(t *testing.T, h *hookHarness, from int) []job {
	t.Helper()
	var jobs []job
	for _, runDir := range h.calls[from:] {
		var j job
		if err := readJSON(filepath.Join(runDir, "job.json"), &j); err != nil {
			t.Fatal(err)
		}
		if err := h.a.saveNote(j, outcome{Useful: true, Note: "Fact from " + j.Agent + " " + j.ID + ".", Sources: []string{}}); err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, j)
	}
	return jobs
}

func assignArms(t *testing.T, a app, id string) map[string]ruleArm {
	t.Helper()
	var c cluster
	if err := readJSON(a.clusterPath(id), &c); err != nil {
		t.Fatal(err)
	}
	return c.Arms
}

// assignMinds picks two sub-mind names whose prompt rules draw the withheld and
// the delivered arm in the cluster the first prompt at clock starts.
func assignMinds(clock *clusterClock, p float64) (withheld, delivered, id string) {
	seed, _ := hex.DecodeString(assignSeed)
	id = clusterID("s1", 1, clock.at)
	for i := 0; withheld == "" || delivered == ""; i++ {
		name := fmt.Sprintf("mind%d", i)
		if arm, _ := assign(seed, id, name+"\x00prompt", p); arm && withheld == "" {
			withheld = name
		} else if !arm && delivered == "" {
			delivered = name
		}
	}
	return withheld, delivered, id
}

func TestAssignmentDrawsArmsOncePerClusterAndWithholdsOneRule(t *testing.T) {
	h, clock, cwd := assignmentHarness(t, assignSettings(0, 0.30))
	withheld, delivered, id := assignMinds(clock, 0.30)
	dir := os.Getenv("SUBCONSCIOUS_AGENTS")
	writeAgentFile(t, dir, withheld+".md", "Find a fact.")
	writeAgentFile(t, dir, delivered+".md", "Find a fact.")

	assignPrompt(t, h, "s1", cwd)
	eligible := hookEvents(t, h.a.state, "rule_eligible")
	if len(eligible) != 2 || len(h.calls) != 2 {
		t.Fatalf("first prompt: eligible %v, workers %d", eligible, len(h.calls))
	}
	started := hookEvents(t, h.a.state, "cluster_started")
	if len(started) != 1 || started[0]["cluster"] != id || started[0]["holdout"] != false || started[0]["holdout_p"] != 0.0 || started[0]["period"] != 1.0 {
		t.Fatalf("cluster_started = %v", started)
	}
	for _, row := range eligible {
		want := row["agent"] == withheld
		if row["cluster"] != id || row["arm"] != want || row["withhold_p"] != 0.30 || row["period"] != 1.0 || row["level"] != "full" ||
			row["watched"] != true || row["stimulus"] != "prompt" || row["task"] == "" || len(row["cohort"].([]any)) != 1 {
			t.Fatalf("rule_eligible = %v", row)
		}
	}
	assignNotes(t, h, 0)
	clock.advance(time.Minute)
	output := assignPrompt(t, h, "s1", cwd) // delivers the first notes
	if got := hookEvents(t, h.a.state, "rule_eligible"); len(got) != 2 || len(h.calls) != 4 {
		t.Fatalf("second prompt drew again: %v, workers %d", got, len(h.calls))
	}
	for _, row := range hookEvents(t, h.a.state, "started") {
		if row["cluster"] != id || row["arm"] != (row["agent"] == withheld) {
			t.Fatalf("job lacks its arm: %v", row)
		}
		if row["agent"] == withheld && row["group"] != "" {
			t.Fatalf("withheld job joined a binding group: %v", row)
		}
	}
	assignNotes(t, h, 2)
	output += hookRun(t, h.a, []string{"hook", "tool"}, contractEvent("s1", cwd))
	if strings.Count(output, "Fact from "+delivered) != 2 || strings.Contains(output, "Fact from "+withheld) {
		t.Fatalf("output = %q", output)
	}
	held := hookEvents(t, h.a.state, "withheld")
	if len(held) != 2 || held[0]["cluster"] != id || held[1]["cluster"] != id || held[0]["agent"] != withheld || held[1]["agent"] != withheld {
		t.Fatalf("withheld rows = %v", held)
	}
	if got := hookEvents(t, h.a.state, "delivered"); len(got) != 2 || got[0]["agent"] != delivered || got[1]["agent"] != delivered {
		t.Fatalf("delivered rows = %v", got)
	}
	groups, _ := filepath.Glob(filepath.Join(h.a.state, "groups", "*", "*.json"))
	for _, path := range groups {
		if text := workerRead(t, path); strings.Contains(text, withheld) {
			t.Fatalf("a withheld note entered a binding group: %s", text)
		}
	}
	if pending, err := h.a.readFollowups("s1"); err != nil || len(pending) != 2 || pending[0].Agent != delivered || pending[1].Agent != delivered {
		t.Fatalf("follow-ups = %v, %v", pending, err)
	}
	arms := assignArms(t, h.a, id)
	if len(arms) != 2 || !arms[withheld+"/prompt"].Withheld || arms[delivered+"/prompt"].Withheld {
		t.Fatalf("cluster arms = %+v", arms)
	}
	clusters := clusterAgree(t, h.a)
	if want := arms[withheld+"/prompt"].EligibleAt + 7*24*3600; clusters[0].WindowEnds != want {
		t.Fatalf("window ends %v, want %v", clusters[0].WindowEnds, want)
	}
	rows, err := h.a.readLedgerStrict()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Event == "rule_eligible" && (len(row.CohortTasks) != 1 || row.Cohort != "") {
			t.Fatalf("rule_eligible cohort decoded as %q / %v", row.Cohort, row.CohortTasks)
		}
	}
	var out bytes.Buffer
	if err := h.a.experimentCLI([]string{"show", "s1"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"period 1  seed " + assignSeed, "cluster " + id + "  period 1  holdout false",
		"rule " + withheld + "/prompt  cluster " + id + "  period 1  withheld  p 0.30", "rule " + delivered + "/prompt  cluster " + id + "  period 1  delivered"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("experiment show lacks %q:\n%s", want, &out)
		}
	}
}

func TestAssignmentHoldoutClusterStartsNothing(t *testing.T) {
	h, _, cwd := assignmentHarness(t, assignSettings(1, 0.30))
	t.Setenv("SUBCONSCIOUS_EVERY", "25")
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "---\nwords: deadlock\n---\nFind a fact.")
	if output := assignPrompt(t, h, "s1", cwd); output != "" {
		t.Fatalf("holdout output = %q", output)
	}
	for range 30 {
		event := contractEvent("s1", cwd)
		event["tool_response"] = "deadlock"
		if output := hookRun(t, h.a, []string{"hook", "tool"}, event); output != "" {
			t.Fatalf("holdout tool output = %q", output)
		}
	}
	started := hookEvents(t, h.a.state, "cluster_started")
	if len(started) != 1 || started[0]["holdout"] != true || started[0]["holdout_p"] != 1.0 {
		t.Fatalf("cluster_started = %v", started)
	}
	if rows := hookEvents(t, h.a.state, "started"); len(rows) != 0 || len(h.calls) != 0 || len(hookEvents(t, h.a.state, "rule_eligible")) != 0 {
		t.Fatalf("holdout started research: %v, workers %d", rows, len(h.calls))
	}
	if state, err := h.a.readSession("s1"); err != nil || state.Turns["research"] != 0 || len(state.Words) != 0 {
		t.Fatalf("holdout advanced counters: %+v, %v", state, err)
	}
	clusterAgree(t, h.a)
}

func TestAssignmentBorrowedBranchUsesContextForEveryStimulus(t *testing.T) {
	for _, stimulus := range []string{"prompt", "turns", "word:deadlock"} {
		for _, crossExpiry := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/cross-expiry=%v", stimulus, crossExpiry), func(t *testing.T) {
				h, clock, _ := assignmentHarness(t, assignSettings(0, 1))
				repo := contractRepo(t, "feat/x")
				deadline := clock.at + 7*day
				clusterStep(t, h, "owner", repo)
				if crossExpiry {
					clock.advance(7*24*time.Hour - time.Minute)
				} else {
					clock.advance(time.Minute)
				}
				contractFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
				clusterStep(t, h, "borrower", repo)
				ctx := hookEvents(t, h.a.state, "task_started")[1]["task"]
				c := hookEvents(t, h.a.state, "cluster_started")[1]["cluster"]
				contractFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/feat/x\n")
				writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "---\nwords: deadlock\n---\nFind a fact.")
				t.Setenv("SUBCONSCIOUS_EVERY", "25")
				event := contractEvent("borrower", repo)
				if stimulus == "turns" {
					for range 24 {
						hookRun(t, h.a, []string{"hook", "tool"}, event)
					}
				} else if stimulus == "word:deadlock" {
					event["tool_response"] = "deadlock"
				}
				if crossExpiry {
					first := true
					h.a.now = func() float64 {
						if first {
							first = false
							return deadline - .1
						}
						return deadline
					}
				}
				if stimulus == "prompt" {
					assignPrompt(t, h, "borrower", repo)
				} else {
					hookRun(t, h.a, []string{"hook", "tool"}, event)
				}
				eligible := hookEvents(t, h.a.state, "rule_eligible")
				if len(eligible) != 1 || eligible[0]["cluster"] != c || eligible[0]["task"] != ctx || eligible[0]["stimulus"] != stimulus || eligible[0]["arm"] != true {
					t.Fatalf("borrowed-branch eligibility = %v", eligible)
				}
				cohort, _ := eligible[0]["cohort"].([]any)
				if len(cohort) != 1 || cohort[0] != ctx {
					t.Fatalf("borrowed-branch cohort = %v, want the borrower's context", cohort)
				}
				started := hookEvents(t, h.a.state, "started")
				if len(started) != 1 || started[0]["cluster"] != c || started[0]["arm"] != true {
					t.Fatalf("borrowed-branch job = %v", started)
				}
				jobID, _ := started[0]["job"].(string)
				var j job
				if err := readJSON(filepath.Join(h.a.state, "runs", jobID, "job.json"), &j); err != nil || j.Cluster != c || j.Arm == nil || !*j.Arm {
					t.Fatalf("serialized borrowed-branch job = %+v, %v", j, err)
				}
				if got := hookEvents(t, h.a.state, "cluster_collided"); len(got) != 0 {
					t.Fatalf("borrowed branch collided: %v", got)
				}
			})
		}
	}
}

func TestAssignmentInvalidTaskObservationDefersResearchUntilRestored(t *testing.T) {
	h, _, _ := assignmentHarness(t, assignSettings(0, 1))
	repo := contractRepo(t, "feat/x")
	clusterStep(t, h, "s1", repo)
	taskID := hookEvents(t, h.a.state, "task_started")[0]["task"].(string)
	c := hookEvents(t, h.a.state, "cluster_started")[0]["cluster"]
	path := h.a.taskPath(taskID)
	valid, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	contractFile(t, path, "invalid JSON")
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
	assignPrompt(t, h, "s1", repo)
	if rows := hookEvents(t, h.a.state, "rule_eligible"); len(rows) != 0 {
		t.Fatalf("invalid observation assigned a rule: %v", rows)
	}
	if rows := hookEvents(t, h.a.state, "started"); len(rows) != 0 {
		t.Fatalf("invalid observation started research: %v", rows)
	}
	if err := os.WriteFile(path, valid, 0o600); err != nil {
		t.Fatal(err)
	}
	assignPrompt(t, h, "s1", repo)
	eligible := hookEvents(t, h.a.state, "rule_eligible")
	if len(eligible) != 1 || eligible[0]["task"] != taskID || eligible[0]["cluster"] != c || eligible[0]["arm"] != true {
		t.Fatalf("restored observation eligibility = %v", eligible)
	}
	started := hookEvents(t, h.a.state, "started")
	if len(started) != 1 || started[0]["cluster"] != c || started[0]["arm"] != true {
		t.Fatalf("restored observation job = %v", started)
	}
}

func TestAssignmentDrawsNothingOutsideAdmission(t *testing.T) {
	for _, tc := range []string{"after admission", "late task"} {
		t.Run(tc, func(t *testing.T) {
			h, clock, cwd := assignmentHarness(t, assignSettings(0, 1))
			clusterStep(t, h, "s1", cwd) // the cluster starts with the first task
			clock.advance(25 * time.Hour)
			if tc == "late task" {
				cwd = clusterWorktree(t, contractRepo(t, "main"), "y", "feat/y")
				clusterStep(t, h, "s1", cwd)
				if admitted := hookEvents(t, h.a.state, "task_admitted"); admitted[len(admitted)-1]["group"] != "late" {
					t.Fatalf("admitted = %v", admitted)
				}
			}
			writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
			assignPrompt(t, h, "s1", cwd)
			if rows := hookEvents(t, h.a.state, "rule_eligible"); len(rows) != 0 || len(h.calls) != 1 {
				t.Fatalf("drew outside admission: %v, workers %d", rows, len(h.calls))
			}
			started := hookEvents(t, h.a.state, "started")
			if _, armed := started[0]["arm"]; armed || started[0]["cluster"] == nil {
				t.Fatalf("started = %v", started)
			}
			assignNotes(t, h, 0)
			if output := hookRun(t, h.a, []string{"hook", "tool"}, contractEvent("s1", cwd)); !strings.Contains(output, "Fact from research") {
				t.Fatalf("an unassigned note was not delivered: %q", output)
			}
		})
	}
}

func TestAssignmentPeriodRollsOverWithoutWaiting(t *testing.T) {
	settings := assignSettings(0, 0.5)
	settings.PeriodDays, settings.AdmissionHours = 1, 72
	h, clock, cwd := assignmentHarness(t, settings)
	dir := os.Getenv("SUBCONSCIOUS_AGENTS")
	writeAgentFile(t, dir, "first.md", "Find a fact.")
	assignPrompt(t, h, "s1", cwd)
	id := hookEvents(t, h.a.state, "cluster_started")[0]["cluster"].(string)
	before := assignArms(t, h.a, id)["first/prompt"]
	clock.advance(25 * time.Hour)
	assignPrompt(t, h, "s1", cwd)
	assignPrompt(t, h, "s1", cwd)
	if len(h.periods) != 1 || h.periods[0] != h.a.state {
		t.Fatalf("period command started %v", h.periods)
	}
	if e, _ := h.a.readExperiment(); e.Period != 1 {
		t.Fatalf("the hook rolled the period itself: %+v", e)
	}
	hookRun(t, h.a, []string{"period", h.a.state}, nil)
	e, err := h.a.readExperiment()
	periods := hookEvents(t, h.a.state, "period_started")
	if err != nil || e.Period != 2 || e.Seed == assignSeed || len(periods) != 2 || periods[1]["seed"] != e.Seed || periods[1]["period"] != 2.0 {
		t.Fatalf("period 2 = %+v, rows %v, %v", e, periods, err)
	}
	writeAgentFile(t, dir, "second.md", "Find a fact.")
	assignPrompt(t, h, "s1", cwd)
	eligible := hookEvents(t, h.a.state, "rule_eligible")
	if len(eligible) != 2 || eligible[1]["agent"] != "second" || eligible[1]["period"] != 2.0 {
		t.Fatalf("eligible = %v", eligible)
	}
	seed, _ := hex.DecodeString(e.Seed)
	arm, u := assign(seed, id, "second\x00prompt", 0.5)
	if eligible[1]["draw"] != u || eligible[1]["arm"] != arm {
		t.Fatalf("period 2 draw = %v, want %v %v", eligible[1], u, arm)
	}
	if after := assignArms(t, h.a, id)["first/prompt"]; after != before || after.Period != 1 {
		t.Fatalf("an arm drawn in period 1 changed: %+v -> %+v", before, after)
	}
	clusterAgree(t, h.a)
}

func TestAssignmentSwitchOffDeliversAndOnStartsAPeriod(t *testing.T) {
	for _, variable := range []string{"SUBCONSCIOUS_LEARNING", "SUBCONSCIOUS_WITHHOLD"} {
		t.Run(variable, func(t *testing.T) {
			h, clock, cwd := assignmentHarness(t, assignSettings(0, 1))
			dir := os.Getenv("SUBCONSCIOUS_AGENTS")
			writeAgentFile(t, dir, "first.md", "Find a fact.")
			assignPrompt(t, h, "s1", cwd)
			id := hookEvents(t, h.a.state, "cluster_started")[0]["cluster"].(string)
			assignNotes(t, h, 0)
			clock.advance(time.Minute)
			t.Setenv(variable, "0")
			writeAgentFile(t, dir, "second.md", "Find a fact.")
			var stdout, stderr bytes.Buffer
			input := fmt.Sprintf(`{"session_id":"s1","cwd":%q,"prompt":%q}`, cwd, hookPrompt)
			if code := h.a.run([]string{"hook", "prompt"}, strings.NewReader(input), &stdout, &stderr); code != 0 || stderr.Len() != 0 {
				t.Fatalf("switched hook exited %d: %s", code, &stderr)
			}
			if !strings.Contains(stdout.String(), "Fact from first") {
				t.Fatalf("a withheld note stayed hidden after the switch: %q", &stdout)
			}
			switched := hookEvents(t, h.a.state, "learning_switched")
			if len(switched) != 1 || switched[0]["on"] != false || len(hookEvents(t, h.a.state, "withheld")) != 0 {
				t.Fatalf("switch rows = %v", switched)
			}
			if rows := hookEvents(t, h.a.state, "rule_eligible"); len(rows) != 1 || len(hookEvents(t, h.a.state, "started")) != 3 {
				t.Fatalf("drew while off, or research did not run: %v", rows)
			}
			if err := os.RemoveAll(filepath.Join(h.a.state, "running")); err != nil {
				t.Fatal(err)
			}
			clock.advance(time.Minute)
			t.Setenv(variable, "")
			writeAgentFile(t, dir, "third.md", "Find a fact.")
			assignPrompt(t, h, "s1", cwd)
			switched = hookEvents(t, h.a.state, "learning_switched")
			periods := hookEvents(t, h.a.state, "period_started")
			if len(switched) != 2 || switched[1]["on"] != true || len(periods) != 2 || periods[1]["period"] != 2.0 {
				t.Fatalf("switch back = %v, periods %v", switched, periods)
			}
			if rows := hookEvents(t, h.a.state, "rule_eligible"); len(rows) != 1 {
				t.Fatalf("a cluster open at the switch drew again: %v", rows)
			}
			if arms := assignArms(t, h.a, id); len(arms) != 1 {
				t.Fatalf("arms = %v", arms)
			}
			// A cluster that started while learning was off is never measured.
			t.Setenv(variable, "0")
			other := clusterWorktree(t, contractRepo(t, "main"), "z", "feat/z")
			clusterStep(t, h, "s2", other)
			t.Setenv(variable, "")
			assignPrompt(t, h, "s2", other)
			started := hookEvents(t, h.a.state, "cluster_started")
			if len(started) != 2 || started[1]["learning"] != false || len(hookEvents(t, h.a.state, "rule_eligible")) != 1 {
				t.Fatalf("unmeasured cluster = %v", started)
			}
			clusterAgree(t, h.a)
		})
	}
}

// treeState lists every file and directory under root with its size and modification time.
func treeState(t *testing.T, root string) map[string]string {
	t.Helper()
	state := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		state[path] = fmt.Sprintf("%v %d %d", info.Mode(), info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestAssignmentWithheldResearchWritesOnlyState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script for the research command")
	}
	h, _, cwd := assignmentHarness(t, assignSettings(0, 1))
	workerEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
cat >/dev/null
printf '%s' '{"repeats":false,"useful":true,"kind":"premise","claim":"A withheld fact (2026-01-01).","action":"check the source.","sources":[]}' > "$2"`))
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
	assignPrompt(t, h, "s1", cwd)
	if len(h.calls) != 1 {
		t.Fatalf("workers = %d", len(h.calls))
	}
	homeBefore, cwdBefore := treeState(t, home), treeState(t, cwd)
	hookRun(t, h.a, []string{"worker", h.calls[0]}, nil)
	for root, before := range map[string]map[string]string{home: homeBefore, cwd: cwdBefore} {
		after := treeState(t, root)
		for path, info := range after {
			if before[path] != info {
				t.Errorf("withheld research changed %s outside the state directory", path)
			}
		}
		for path := range before {
			if _, ok := after[path]; !ok {
				t.Errorf("withheld research removed %s", path)
			}
		}
	}
	if finished := hookEvents(t, h.a.state, "finished"); len(finished) != 1 || finished[0]["useful"] != true {
		t.Fatalf("finished = %v", finished)
	}
	notes, _ := filepath.Glob(filepath.Join(h.a.state, "notes", "s1", "*.json"))
	var note noteRecord
	if len(notes) != 1 || readJSON(notes[0], &note) != nil || note.Arm == nil || !*note.Arm || note.Group != "" {
		t.Fatalf("withheld note = %+v", note)
	}
	if output := hookRun(t, h.a, []string{"hook", "tool"}, contractEvent("s1", cwd)); output != "" {
		t.Fatalf("withheld note shown: %q", output)
	}
	if rows := hookEvents(t, h.a.state, "withheld"); len(rows) != 1 {
		t.Fatalf("withheld rows = %v", rows)
	}
}

// The hook path never reads the ledger while it draws, rolls a period over or
// follows the switch, and it never waits for the period command.
func TestAssignmentHookPathDoesNotReadLedger(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a write-only file")
	}
	settings := assignSettings(0, 0.5)
	settings.PeriodDays = 1
	h, clock, cwd := assignmentHarness(t, settings)
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
	ledger := filepath.Join(h.a.state, "ledger.jsonl")
	contractFile(t, ledger, "")
	if err := os.Chmod(ledger, 0o200); err != nil {
		t.Fatal(err)
	}
	assignPrompt(t, h, "s1", cwd)
	assignNotes(t, h, 0)
	hookRun(t, h.a, []string{"hook", "tool"}, contractEvent("s1", cwd))
	clock.advance(25 * time.Hour)
	assignPrompt(t, h, "s1", cwd)
	t.Setenv("SUBCONSCIOUS_LEARNING", "0")
	assignPrompt(t, h, "s1", cwd)
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	assignPrompt(t, h, "s1", cwd)
	if err := os.Chmod(ledger, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"rule_eligible", "learning_switched", "period_started", "started"} {
		if len(hookEvents(t, h.a.state, event)) == 0 {
			t.Fatalf("no %s row was written", event)
		}
	}
	if len(h.periods) != 1 {
		t.Fatalf("period spawns = %v", h.periods)
	}
}

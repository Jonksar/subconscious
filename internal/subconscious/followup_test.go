package subconscious

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFollowupQueueLivesOutsideSessionState(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	h := newHookHarness(t)
	hookPlant(t, h.a.state, "session", "job", 0)
	hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("session"))
	var queued []followup
	if err := readJSON(filepath.Join(h.a.state, "followups", "session.json"), &queued); err != nil || len(queued) != 1 {
		t.Fatalf("separate follow-up queue = %+v, error %v", queued, err)
	}
	var state map[string]json.RawMessage
	if err := readJSON(h.a.sessionPath("session"), &state); err != nil {
		t.Fatal(err)
	}
	if _, ok := state["followups"]; ok {
		t.Fatalf("session still contains follow-ups: %s", state["followups"])
	}
}

func TestFollowupExpiresBeforeResumedHookActivity(t *testing.T) {
	for _, mode := range []struct {
		name, hook, learning, turns string
	}{
		{"tool", "tool", "", "3"},
		{"prompt", "prompt", "", "3"},
		{"learning off", "tool", "0", "3"},
		{"followups disabled", "tool", "", "0"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_LEARNING", mode.learning)
			t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
			t.Setenv("SUBCONSCIOUS_FOLLOWUP", mode.turns)
			now := nowSeconds()
			h.a.now = func() float64 { return now }
			if err := h.a.writeSession("session", sessionState{LastStep: now - 86401}); err != nil {
				t.Fatal(err)
			}
			if err := h.a.writeFollowups("session", []followup{{Job: "old", Agent: "research", TurnsLeft: 1, Tries: 1}}); err != nil {
				t.Fatal(err)
			}
			hookPlant(t, h.a.state, "session", "fresh", 0)
			output := hookRun(t, h.a, []string{"hook", mode.hook}, hookTestEvent("session"))
			if !strings.Contains(output, hookNote) {
				t.Fatalf("resumed delivery = %q", output)
			}
			rows := hookEvents(t, h.a.state, "followup_expired")
			if len(rows) != 1 || rows[0]["job"] != "old" || rows[0]["agent"] != "research" || rows[0]["session"] != "session" {
				t.Fatalf("expiry = %v", rows)
			}
			pending, err := h.a.readFollowups("session")
			if err != nil {
				t.Fatal(err)
			}
			if mode.learning == "" && mode.turns == "3" {
				if len(pending) != 1 || pending[0].Job != "fresh" || pending[0].TurnsLeft != 3 || pending[0].Tries != 0 {
					t.Fatalf("new delivery queue = %+v", pending)
				}
			} else if len(pending) != 0 {
				t.Fatalf("disabled followups retained work: %+v", pending)
			}
			if state, err := h.a.readSession("session"); err != nil || state.LastStep != roundSeconds(now) {
				t.Fatalf("resumed activity = %+v, %v", state, err)
			}
			if _, err := os.Stat(filepath.Join(h.a.state, "runs", "old", "followup.json")); !os.IsNotExist(err) {
				t.Fatalf("expired work launched: %v", err)
			}
		})
	}
}

func TestFollowupExpiredNotesCannotBeJudged(t *testing.T) {
	h := newHookHarness(t)
	checkinJudge(t, `{"verdict":"used","evidence":"Applied the finding.","reason":"used"}`)
	now := nowSeconds()
	h.a.now = func() float64 { return now }
	at := time.Now().Add(-25 * time.Hour).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, at.Add(time.Second), "one", "Applied the finding.")
	checkinDelivered(t, h.a, "job", at, transcript)
	work := followupWork{followup{Job: "job", Agent: "research", Delivered: float64(at.Unix()), TurnsLeft: 1}, "session"}
	dir := filepath.Join(h.a.state, "runs", "job")
	if err := h.a.writeState(filepath.Join(dir, "followup.json"), work); err != nil {
		t.Fatal(err)
	}
	if err := h.a.writeFollowups("session", []followup{work.followup}); err != nil {
		t.Fatal(err)
	}
	if err := h.a.writeSession("session", sessionState{LastStep: now - 86401}); err != nil {
		t.Fatal(err)
	}
	review, err := h.a.lockReview("job")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = review.Close() })
	hookRun(t, h.a, []string{"hook", "prompt"}, map[string]any{"session_id": "session", "prompt": "/clear"})
	if rows := hookEvents(t, h.a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "job" {
		t.Fatalf("resuming hook skipped expiry during review startup: %v", rows)
	}
	if err := review.Close(); err != nil {
		t.Fatal(err)
	}
	hookRun(t, h.a, []string{"review"}, nil)
	hookRun(t, h.a, []string{"followup", dir}, nil)
	for _, event := range []string{"reviewed", "utility_attempt_started"} {
		if rows := hookEvents(t, h.a.state, event); len(rows) != 0 {
			t.Fatalf("expired note produced %s: %v", event, rows)
		}
	}
}

func TestFollowupExpiryPreservesLaunchedWorker(t *testing.T) {
	h := newHookHarness(t)
	checkinJudge(t, `{"verdict":"used","effect":"rework","evidence":"Applied the finding.","reason":"used"}`)
	now := nowSeconds()
	h.a.now = func() float64 { return now }
	at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, at.Add(time.Second), "one", "Applied the finding.")
	checkinDelivered(t, h.a, "active", at, transcript)
	work := followupWork{followup{Job: "active", Agent: "research", Delivered: float64(at.Unix()), TurnsLeft: 0}, "session"}
	dir := filepath.Join(h.a.state, "runs", "active")
	if err := h.a.writeState(filepath.Join(dir, "followup.json"), work); err != nil {
		t.Fatal(err)
	}
	if err := h.a.writeState(filepath.Join(h.a.state, "running", followupLock("session", "research")), runningLock{PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if err := h.a.writeFollowups("session", []followup{work.followup, {Job: "stale", Agent: "research", TurnsLeft: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := h.a.writeSession("session", sessionState{LastStep: now - 86401}); err != nil {
		t.Fatal(err)
	}
	hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("session"))
	if rows := hookEvents(t, h.a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "stale" {
		t.Fatalf("active worker expired: %v", rows)
	}
	hookRun(t, h.a, []string{"followup", dir}, nil)
	if rows := hookEvents(t, h.a.state, "reviewed"); len(rows) != 1 || rows[0]["job"] != "active" || rows[0]["verdict"] != "used" {
		t.Fatalf("launched worker lost its verdict: %v", rows)
	}
	if p := dashboardJSON(t, h.a, "").Effects; p.Assessed != 1 || p.Historical != 0 || p.Signals["rework"] != 1 {
		t.Fatalf("automatic review missing from dashboard: %+v", p)
	}
}

func TestFollowupExpiryFailuresPreservePriorActivity(t *testing.T) {
	for _, failure := range []string{"unreadable queue", "queue write", "ledger write"} {
		t.Run(failure, func(t *testing.T) {
			if failure != "unreadable queue" && (runtime.GOOS == "windows" || os.Geteuid() == 0) {
				t.Skip("requires file write permissions")
			}
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_LEARNING", "")
			t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
			now := nowSeconds()
			h.a.now = func() float64 { return now }
			prior := now - 86401
			if err := h.a.writeSession("session", sessionState{LastStep: prior}); err != nil {
				t.Fatal(err)
			}
			pending := []followup{{Job: "old", Agent: "research", TurnsLeft: 1}}
			if err := h.a.writeFollowups("session", pending); err != nil {
				t.Fatal(err)
			}
			ledger := filepath.Join(h.a.state, "ledger.jsonl")
			contractFile(t, ledger, "")
			queueDir := filepath.Join(h.a.state, "followups")
			switch failure {
			case "unreadable queue":
				contractFile(t, filepath.Join(queueDir, "session.json"), "{")
			case "queue write":
				if err := os.Chmod(queueDir, 0500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(queueDir, 0700) })
			case "ledger write":
				if err := os.Chmod(ledger, 0400); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(ledger, 0600) })
			}
			hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("session"))
			if state, err := h.a.readSession("session"); err != nil || state.LastStep != prior {
				t.Fatalf("failed expiry revived activity: %+v, %v", state, err)
			}
			if err := os.Chmod(queueDir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(ledger, 0600); err != nil {
				t.Fatal(err)
			}
			if failure == "unreadable queue" {
				if err := h.a.writeFollowups("session", pending); err != nil {
					t.Fatal(err)
				}
			}
			hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("session"))
			if pending, err := h.a.readFollowups("session"); err != nil || len(pending) != 0 {
				t.Fatalf("recovered queue survived expiry: %+v, %v", pending, err)
			}
			if rows := hookEvents(t, h.a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "old" {
				t.Fatalf("recovered expiry = %v", rows)
			}
			if _, err := os.Stat(filepath.Join(h.a.state, "runs", "old", "followup.json")); !os.IsNotExist(err) {
				t.Fatalf("recovered stale work launched: %v", err)
			}
		})
	}
}

func TestFollowupUsesSeparateSlotFromResearch(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "2")
	research := hookWriteLock(t, h.a.state, "session", os.Getpid(), 0)
	h.a.spawnFollowup = func(string) (int, error) { return os.Getpid(), nil }
	live := h.a.liveLocks()
	if !h.a.startFollowup("session", followup{Job: "job", Agent: "research"}, func() map[string]bool { return live }) {
		t.Fatal("research slot blocked its follow-up")
	}
	if _, err := os.Stat(filepath.Join(h.a.state, "running", "session+.followup.lock")); err != nil {
		t.Fatalf("follow-up slot missing: %v", err)
	}
	if _, err := os.Stat(research); err != nil {
		t.Fatal(err)
	}
	if got := len(h.a.liveLocks()); got != 2 {
		t.Fatalf("follow-up did not count toward cap: %d slots", got)
	}
	if h.a.startFollowup("other", followup{Job: "other-job", Agent: "research"}, func() map[string]bool { return live }) {
		t.Fatal("follow-up exceeded the cap")
	}
	if err := h.a.runFollowup(filepath.Join(h.a.state, "runs", "job")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h.a.state, "running", "session+.followup.lock")); !os.IsNotExist(err) {
		t.Fatalf("follow-up did not release its own slot: %v", err)
	}
	if _, err := os.Stat(research); err != nil {
		t.Fatalf("follow-up removed research slot: %v", err)
	}
}

func TestFollowupSlotAllowsNextNormalWake(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	for _, cap := range []int{1, 2} {
		t.Run(fmt.Sprint(cap), func(t *testing.T) {
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", fmt.Sprint(cap))
			h.a.spawnFollowup = func(string) (int, error) { return os.Getpid(), nil }
			if !h.a.startFollowup("session", followup{Job: "job", Agent: "existing-work"}, h.a.liveLocks) {
				t.Fatal("follow-up was not started")
			}
			hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("session"))
			if len(h.calls) != cap-1 {
				t.Fatalf("normal wakes = %d, want %d", len(h.calls), cap-1)
			}
			if cap == 2 {
				var j job
				if err := readJSON(filepath.Join(h.calls[0], "job.json"), &j); err != nil || j.Agent != "existing-work" {
					t.Fatalf("follow-up blocked same sub-mind wake: %+v, error %v", j, err)
				}
			}
		})
	}
}

func TestFollowupSlotCannotCollideWithResearchSession(t *testing.T) {
	if followupLock("session", "research") == agentLock("session.followup", "research") {
		t.Fatal("follow-up slot collided with a valid session's research slot")
	}
}

func TestFollowupJudgeFailureRetriesOnce(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	for _, timeout := range []bool{false, true} {
		t.Run(fmt.Sprint("timeout=", timeout), func(t *testing.T) {
			h := newHookHarness(t)
			workerEnv(t)
			body := "exit 7"
			if timeout {
				body = "sleep 5"
				t.Setenv("SUBCONSCIOUS_TIMEOUT", "0.01")
			}
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, body))
			at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
			transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
			checkinTranscript(t, transcript, at.Add(time.Second), "one", "Continued work.")
			checkinDelivered(t, h.a, "job", at, transcript)
			dir := filepath.Join(h.a.state, "runs", "job")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			for tries := range 2 {
				if err := h.a.writeFollowups("session", nil); err != nil {
					t.Fatal(err)
				}
				work := followupWork{followup{Job: "job", Agent: "research", Delivered: float64(at.Unix()), Tries: tries}, "session"}
				if err := writeJSON(filepath.Join(dir, "followup.json"), work); err != nil {
					t.Fatal(err)
				}
				if err := h.a.runFollowup(dir); err != nil {
					t.Fatalf("judge failure escaped: %v", err)
				}
				pending, err := h.a.readFollowups("session")
				if err != nil || (tries == 0 && (len(pending) != 1 || pending[0].Tries != 1)) ||
					(tries == 1 && len(pending) != 0) {
					t.Fatalf("retry queue = %+v, error %v", pending, err)
				}
			}
			if rows := hookEvents(t, h.a.state, "reviewed"); len(rows) != 0 {
				t.Fatalf("failed judge wrote verdict: %v", rows)
			}
		})
	}
}

func TestFollowupSchedulesAfterLaterToolCalls(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_FOLLOWUP", "2")
	t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "1")
	var started []string
	h.a.spawnFollowup = func(path string) (int, error) {
		started = append(started, filepath.Base(path))
		return os.Getpid(), nil
	}
	hookPlant(t, h.a.state, "s1", "job", 0)
	call := func() { hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")) }
	queued := func() []followup {
		t.Helper()
		pending, err := h.a.readFollowups("s1")
		if err != nil {
			t.Fatal(err)
		}
		return pending
	}
	call()
	if got := queued(); len(got) != 1 || got[0].TurnsLeft != 2 || got[0].Tries != 0 {
		t.Fatalf("delivery queue = %+v", got)
	}
	call()
	if got := queued(); len(got) != 1 || got[0].TurnsLeft != 1 || len(started) != 0 {
		t.Fatalf("queue after one call = %+v, started = %v", got, started)
	}
	lock := hookWriteLock(t, h.a.state, "another-session", os.Getpid(), 0)
	call()
	if got := queued(); len(got) != 1 || got[0].TurnsLeft != 0 || len(started) != 0 {
		t.Fatalf("queue at cap = %+v, started = %v", got, started)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	call()
	if got := queued(); len(got) != 0 || len(started) != 1 || started[0] != "job" {
		t.Fatalf("queue after spawn = %+v, started = %v", got, started)
	}
}

func TestFollowupWaitsForDeliverySessionToolCalls(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	h := newHookHarness(t)
	var started []string
	h.a.spawnFollowup = func(path string) (int, error) {
		started = append(started, filepath.Base(path))
		return os.Getpid(), nil
	}
	pending := []followup{{Job: "job", Agent: "research", Delivered: nowSeconds() - (3 * time.Hour).Seconds(), TurnsLeft: 10}}
	if err := h.a.writeFollowups("quiet", pending); err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct{ session, kind string }{{"busy", "prompt"}, {"busy", "tool"}, {"quiet", "prompt"}} {
		hookRun(t, h.a, []string{"hook", call.kind}, map[string]string{"session_id": call.session, "prompt": "/clear"})
	}
	if queued, err := h.a.readFollowups("quiet"); err != nil || len(queued) != 1 || queued[0].TurnsLeft != 10 || len(started) != 0 {
		t.Fatalf("quiet queue = %+v, started = %v, error %v", queued, started, err)
	}
	for i := 1; i <= 10; i++ {
		hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("quiet"))
		want := 0
		if i == 10 {
			want = 1
		}
		if len(started) != want {
			t.Fatalf("tool call %d started %v, want %d follow-ups", i, started, want)
		}
	}
}

func TestWriteFollowupsRemovesEmptyQueue(t *testing.T) {
	h := newHookHarness(t)
	pending := []followup{{Job: "job", Agent: "research", Delivered: nowSeconds()}}
	if err := h.a.writeFollowups("session", pending); err != nil {
		t.Fatal(err)
	}
	queue := filepath.Join(h.a.state, "followups", "session.json")
	if err := h.a.writeFollowups("session", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(queue); !os.IsNotExist(err) {
		t.Fatalf("empty queue still exists: %v", err)
	}
}

func TestFollowupWorkerDequeuesAfterExpiryRecovery(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	h := newHookHarness(t)
	workerEnv(t)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, "exit 7"))
	at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, at.Add(time.Second), "one", "Continued work.")
	checkinDelivered(t, h.a, "job", at, transcript)
	work := followupWork{followup{Job: "job", Agent: "research", Delivered: float64(at.Unix()), Tries: 1}, "session"}
	if err := h.a.writeFollowups("session", []followup{work.followup, {Job: "idle", Agent: "specialist"}}); err != nil {
		t.Fatal(err)
	}
	ledger, err := os.Stat(filepath.Join(h.a.state, "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	queue, err := json.Marshal([]followup{work.followup})
	if err != nil {
		t.Fatal(err)
	}
	journal := contractPublication{Offset: ledger.Size(), Rows: []map[string]any{{"event": "followup_expired", "job": "idle"}},
		States: []stateWrite{{Path: "followups/session.json", Value: queue}}}
	if err := h.a.writeState(filepath.Join(h.a.state, "contract-pending.json"), journal); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(h.a.state, "runs", "job")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "followup.json"), work); err != nil {
		t.Fatal(err)
	}
	hookRun(t, h.a, []string{"followup", dir}, nil)
	pending, err := h.a.readFollowups("session")
	if err != nil || len(pending) != 0 {
		t.Fatalf("expiry recovery restored a dequeued follow-up: %+v, error %v", pending, err)
	}
}

func TestFollowupWorkerRequeuesWhileUnrelatedExpiryIsBlocked(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	a := app{state: t.TempDir()}
	old := time.Now().Add(-runTTL - time.Hour).Truncate(time.Second)
	checkinDelivered(t, a, "job", old, "")
	session := a.sessionPath("session")
	contractFile(t, session, fmt.Sprintf(`{"last_step":%d}`, old.Unix()))
	if err := os.Chtimes(session, old, old); err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(a.state, "runs", "job")
	contractFile(t, filepath.Join(run, "followup.json"), fmt.Sprintf(`{"job":"job","agent":"research","session":"session","delivered":%d}`, old.Unix()))
	contractFile(t, filepath.Join(a.state, "running", "session+.followup.lock"), fmt.Sprint(os.Getpid()))
	blocked := filepath.Join(a.state, "followups", "other.json")
	if err := os.MkdirAll(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	ledger, err := os.Stat(filepath.Join(a.state, "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(a.state, "contract-pending.json")
	contractFile(t, journal, fmt.Sprintf(`{"offset":%d,"rows":[{"event":"followup_expired","job":"idle","session":"other"}],"states":[{"path":"followups/other.json","value":null}]}`, ledger.Size()))
	hookRun(t, a, []string{"followup", run}, nil)
	if queue, err := a.readFollowups("session"); err != nil || len(queue) != 1 || queue[0].Job != "job" || queue[0].Tries != 0 {
		t.Fatalf("blocked expiry lost the unjudged follow-up: %v, %v", queue, err)
	}
	if _, err := os.Stat(journal); err != nil {
		t.Fatalf("unrelated expiry journal did not remain pending: %v", err)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	hookRun(t, a, []string{"worker", filepath.Join(a.state, "runs", "worker")}, nil)
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 2 || rows[0]["job"] != "idle" || rows[1]["job"] != "job" {
		t.Fatalf("expected one expiry per job after recovery: %v", rows)
	}
}

func TestPruneRunsAlsoPrunesStaleSessions(t *testing.T) {
	h := newHookHarness(t)
	stale := h.a.sessionPath("stale")
	if err := h.a.writeSession("stale", sessionState{}); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-runTTL - time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if err := h.a.writeSession("fresh", sessionState{}); err != nil {
		t.Fatal(err)
	}
	malformed := h.a.sessionPath("malformed")
	if err := os.WriteFile(malformed, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(malformed, old, old); err != nil {
		t.Fatal(err)
	}
	h.a.pruneRuns()
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale session remains: %v", err)
	}
	if _, err := os.Stat(h.a.sessionPath("fresh")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(malformed); !os.IsNotExist(err) {
		t.Fatalf("malformed stale session remains: %v", err)
	}
}

func TestPruneKeepsActivityUntilFollowupQueueDrains(t *testing.T) {
	a := app{state: t.TempDir()}
	if err := a.writeSession("s", sessionState{}); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-runTTL - time.Hour).Truncate(time.Second)
	if err := os.Chtimes(a.sessionPath("s"), old, old); err != nil {
		t.Fatal(err)
	}
	if err := a.writeFollowups("s", []followup{{Job: "pending"}}); err != nil {
		t.Fatal(err)
	}
	a.now = func() float64 { return seconds(old) + 60 }
	worker := []string{"worker", filepath.Join(a.state, "runs", "worker")}
	hookRun(t, a, worker, nil)
	if state, err := a.readSession("s"); err != nil || state.LastStep != seconds(old) {
		t.Fatalf("lost legacy activity: %v, %v", state.LastStep, err)
	}
	if queue, err := a.readFollowups("s"); err != nil || len(queue) != 1 || queue[0].Job != "pending" {
		t.Fatalf("still-pending queue changed: %v, %v", queue, err)
	}
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 0 {
		t.Fatalf("still-pending follow-up expired: %v", rows)
	}
	if err := a.writeFollowups("s", nil); err != nil {
		t.Fatal(err)
	}
	hookRun(t, a, worker, nil)
	if _, err := os.Stat(a.sessionPath("s")); !os.IsNotExist(err) {
		t.Fatalf("stale session not pruned after drain: %v", err)
	}
}

func TestWorkerKeepsUnreadableFollowupState(t *testing.T) {
	for _, tc := range []struct {
		name    string
		session string
		queue   string
	}{
		{"queue", `{"last_step":1}`, `[{"job":"j1","agent":"research","turns_left":"invalid"}]`},
		{"session", `{"last_step":1,"words":5}`, `[{"job":"j1","agent":"research"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := app{state: t.TempDir()}
			session := a.sessionPath("s")
			queue := filepath.Join(a.state, "followups", "s.json")
			contractFile(t, session, tc.session)
			contractFile(t, queue, tc.queue)
			old := time.Now().Add(-runTTL - time.Hour)
			if err := os.Chtimes(session, old, old); err != nil {
				t.Fatal(err)
			}
			hookRun(t, a, []string{"worker", filepath.Join(a.state, "runs", "worker")}, nil)
			if got := workerRead(t, session); got != tc.session {
				t.Fatalf("session changed: %q", got)
			}
			if got := workerRead(t, queue); got != tc.queue {
				t.Fatalf("queue changed: %q", got)
			}
			if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 0 {
				t.Fatalf("expiry with unreadable %s: %v", tc.name, rows)
			}
		})
	}
}

func TestWorkerRecoversFollowupExpiryBeforePruning(t *testing.T) {
	a := app{state: t.TempDir()}
	session := a.sessionPath("s")
	queue := filepath.Join(a.state, "followups", "s.json")
	contractFile(t, session, `{"last_step":1}`)
	contractFile(t, queue, `[{"job":"j1","agent":"research"}]`)
	old := time.Now().Add(-runTTL - time.Hour)
	if err := os.Chtimes(session, old, old); err != nil {
		t.Fatal(err)
	}
	const expiry = `{"agent":"research","at":86402,"event":"followup_expired","job":"j1","session":"s"}`
	journal := filepath.Join(a.state, "contract-pending.json")
	contractFile(t, filepath.Join(a.state, "ledger.jsonl"), expiry+"\n")
	contractFile(t, journal, `{"offset":0,"rows":[`+expiry+`],"states":[{"path":"followups/s.json","value":null}]}`)
	for range 2 {
		hookRun(t, a, []string{"worker", filepath.Join(a.state, "runs", "worker")}, nil)
	}
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "j1" {
		t.Fatalf("expected one expiry after recovery: %v", rows)
	}
	for _, path := range []string{journal, queue, session} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected cleanup to remove %s: %v", path, err)
		}
	}
}

func TestWorkerKeepsFollowupStateWhenExpiryWriteFails(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires file write permissions")
	}
	a := app{state: t.TempDir()}
	session := a.sessionPath("s")
	queueDir := filepath.Join(a.state, "followups")
	queue := filepath.Join(queueDir, "s.json")
	const sessionData = `{"last_step":1}`
	const queueData = `[{"job":"j1","agent":"research"}]`
	contractFile(t, session, sessionData)
	contractFile(t, queue, queueData)
	old := time.Now().Add(-runTTL - time.Hour)
	if err := os.Chtimes(session, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(queueDir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(queueDir, 0700) })
	worker := []string{"worker", filepath.Join(a.state, "runs", "worker")}
	hookRun(t, a, worker, nil)
	if got := workerRead(t, session); got != sessionData {
		t.Fatalf("session changed after failed expiry: %q", got)
	}
	if got := workerRead(t, queue); got != queueData {
		t.Fatalf("queue changed after failed expiry: %q", got)
	}
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "j1" {
		t.Fatalf("expiry did not reach the ledger before the failed queue write: %v", rows)
	}
	if err := os.Chmod(queueDir, 0700); err != nil {
		t.Fatal(err)
	}
	hookRun(t, a, worker, nil)
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "j1" {
		t.Fatalf("expected one expiry after write recovery: %v", rows)
	}
	for _, path := range []string{queue, session} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected cleanup to remove %s: %v", path, err)
		}
	}
}

func TestWorkerRetainsDequeuedFollowupUntilRetry(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	t.Setenv("SUBCONSCIOUS_FOLLOWUP", "1")
	t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "1")
	a := h.a
	old := time.Now().Add(-runTTL - time.Hour)
	checkinDelivered(t, a, "j1", old, "")
	session := a.sessionPath("session")
	contractFile(t, session, `{"last_step":1}`)
	queuePath := filepath.Join(a.state, "followups", "session.json")
	const idleQueue = `[{"job":"idle","agent":"research"}]`
	contractFile(t, queuePath, idleQueue)
	run := filepath.Join(a.state, "runs", "j1")
	work := filepath.Join(run, "followup.json")
	contractFile(t, work, `{"job":"j1","agent":"specialist","session":"session","delivered":1}`)
	lock := filepath.Join(a.state, "running", "session+specialist.followup.lock")
	contractFile(t, lock, fmt.Sprint(os.Getpid()))
	for _, path := range []string{session, run, lock} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("other"))
	if len(h.calls) == 0 {
		t.Fatalf("expected the unrelated hook to start research: %v", h.calls)
	}
	if got := workerRead(t, lock); got != fmt.Sprint(os.Getpid()) {
		t.Fatalf("hook changed the live follow-up lock: %q", got)
	}
	worker := []string{"worker", filepath.Join(a.state, "runs", "worker")}
	hookRun(t, a, worker, nil)
	for _, path := range []string{work, session} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("live follow-up lost %s: %v", path, err)
		}
	}
	if got := workerRead(t, queuePath); got != idleQueue {
		t.Fatalf("worker changed the active session's queue: %q", got)
	}
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 0 {
		t.Fatalf("worker expired a follow-up in an active session: %v", rows)
	}
	if _, err := os.Stat(filepath.Join(a.state, "contract-pending.json")); !os.IsNotExist(err) {
		t.Fatalf("worker left a pending publication for an active session: %v", err)
	}
	hookRun(t, a, []string{"followup", run}, nil)
	if queue, err := a.readFollowups("session"); err != nil || len(queue) != 2 || queue[0].Job != "idle" || queue[1].Job != "j1" || queue[1].Tries != 1 {
		t.Fatalf("follow-up did not retry: %v, %v", queue, err)
	}
	for range 2 {
		hookRun(t, a, worker, nil)
	}
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 2 || rows[0]["job"] != "idle" || rows[1]["job"] != "j1" {
		t.Fatalf("expected one expiry per job after the retry: %v", rows)
	}
	for _, path := range []string{run, session, queuePath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected cleanup to remove %s: %v", path, err)
		}
	}
}

func TestFollowupRetrySurvivesInterruptedExpiry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires shell fixture")
	}
	for _, tc := range []struct {
		name, target, journalPath string
		blocked                   bool
		wantExit                  int
	}{
		{"same queue recovers", "session", "followups/session.json", false, 0},
		{"unrelated queue blocked", "other", "followups/other.json", true, 0},
		{"same queue blocked", "session", "followups/../followups/session.json", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.blocked && os.Geteuid() == 0 {
				t.Skip("requires file write permissions")
			}
			t.Setenv("SUBCONSCIOUS_LEARNING", "")
			t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
			t.Setenv("SUBCONSCIOUS_FOLLOWUP", "1")
			workerEnv(t)
			a := app{state: t.TempDir()}
			t.Setenv("FOLLOWUP_TEST_STATE", a.state)
			t.Setenv("FOLLOWUP_TEST_TARGET", tc.journalPath)
			t.Setenv("FOLLOWUP_TEST_BLOCKED", fmt.Sprint(tc.blocked))
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `set -eu
ledger="$FOLLOWUP_TEST_STATE/ledger.jsonl"
offset=$(wc -c < "$ledger")
printf '{"offset":%d,"rows":[{"event":"followup_expired","job":"idle"}],"states":[{"path":"%s","value":null}]}' "$offset" "$FOLLOWUP_TEST_TARGET" > "$FOLLOWUP_TEST_STATE/contract-pending.json"
if [ "$FOLLOWUP_TEST_BLOCKED" = true ]; then chmod 400 "$ledger"; fi
exit 7`))
			old := time.Now().Add(-runTTL - time.Hour).Truncate(time.Second)
			transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
			checkinTranscript(t, transcript, old.Add(time.Second), "after", "Continued work.")
			checkinDelivered(t, a, "retry", old, transcript)
			session := a.sessionPath("session")
			contractFile(t, session, `{"last_step":1}`)
			if err := os.Chtimes(session, old, old); err != nil {
				t.Fatal(err)
			}
			queuePath := filepath.Join(a.state, "followups", tc.target+".json")
			const idleQueue = `[{"job":"idle","agent":"specialist"}]`
			contractFile(t, queuePath, idleQueue)
			run := filepath.Join(a.state, "runs", "retry")
			contractFile(t, filepath.Join(run, "followup.json"), fmt.Sprintf(`{"job":"retry","agent":"research","session":"session","delivered":%d}`, old.Unix()))
			var stderr strings.Builder
			if code := a.run([]string{"followup", run}, strings.NewReader(""), io.Discard, &stderr); code != tc.wantExit {
				t.Fatalf("follow-up exit = %d, want %d: %s", code, tc.wantExit, &stderr)
			}
			wantExpired := []string{"idle"}
			if tc.wantExit == 0 {
				if queue, err := a.readFollowups("session"); err != nil || len(queue) != 1 || queue[0].Job != "retry" || queue[0].Tries != 1 {
					t.Fatalf("expiry recovery lost or contaminated the retry: %v, %v", queue, err)
				}
				wantExpired = append(wantExpired, "retry")
			}
			if tc.blocked {
				if got := workerRead(t, queuePath); got != idleQueue {
					t.Fatalf("queue waiting for journal recovery changed: %q", got)
				}
				if _, err := os.Stat(filepath.Join(a.state, "contract-pending.json")); err != nil {
					t.Fatalf("blocked expiry recovered before retry: %v", err)
				}
				if err := os.Chmod(filepath.Join(a.state, "ledger.jsonl"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			hookRun(t, a, []string{"worker", filepath.Join(a.state, "runs", "worker")}, nil)
			var expired []string
			for _, row := range hookEvents(t, a.state, "followup_expired") {
				expired = append(expired, fmt.Sprint(row["job"]))
			}
			if !slices.Equal(expired, wantExpired) {
				t.Fatalf("expired jobs = %v, want %v", expired, wantExpired)
			}
		})
	}
}

func TestWorkerRetainsFollowupWithUncertainLiveness(t *testing.T) {
	for _, scenario := range []string{"lock directory", "work record", "lock record", "active review"} {
		t.Run(scenario, func(t *testing.T) {
			h := newHookHarness(t)
			a := h.a
			session := a.sessionPath("s")
			queue := filepath.Join(a.state, "followups", "s.json")
			run := filepath.Join(a.state, "runs", "j1")
			work := filepath.Join(run, "followup.json")
			lock := filepath.Join(a.state, "running", "s+.followup.lock")
			const queueData = `[{"job":"j1","agent":"research"}]`
			const workData = `{"job":"j1","agent":"research","session":"s"}`
			contractFile(t, session, `{"last_step":1}`)
			contractFile(t, queue, queueData)
			contractFile(t, work, workData)
			switch scenario {
			case "lock directory":
				contractFile(t, filepath.Dir(lock), "unreadable directory")
			case "work record":
				contractFile(t, lock, fmt.Sprint(os.Getpid()))
				contractFile(t, work, "{")
			case "lock record":
				contractFile(t, lock, "{")
			case "active review":
				review, err := a.lockReview("j1")
				if err != nil {
					t.Fatal(err)
				}
				defer review.Close()
			}
			old := time.Now().Add(-runTTL - time.Hour)
			for _, path := range []string{session, run} {
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
			}
			worker := []string{"worker", filepath.Join(a.state, "runs", "worker")}
			hookRun(t, a, worker, nil)
			if _, err := os.Stat(session); err != nil {
				t.Fatalf("lost session: %v", err)
			}
			if scenario == "active review" {
				if _, err := os.Stat(run); !os.IsNotExist(err) {
					t.Fatalf("manual review extended run retention: %v", err)
				}
			} else if _, err := os.Stat(work); err != nil {
				t.Fatalf("lost follow-up work: %v", err)
			}
			if got := workerRead(t, queue); got != queueData {
				t.Fatalf("queue changed: %q", got)
			}
			if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 0 {
				t.Fatalf("follow-up expired despite %s: %v", scenario, rows)
			}
			if scenario == "work record" {
				if err := os.Remove(lock); err != nil {
					t.Fatal(err)
				}
				hookRun(t, a, worker, nil)
				for _, path := range []string{run, session, queue} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatalf("cleanup kept %s after the slot cleared: %v", path, err)
					}
				}
				if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "j1" {
					t.Fatalf("expected one expiry after the slot cleared: %v", rows)
				}
			}
			if scenario == "lock record" {
				if err := os.Chtimes(lock, old, old); err != nil {
					t.Fatal(err)
				}
				t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "1")
				hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("other"))
				if len(h.calls) != 1 || workerRead(t, lock) != "{" {
					t.Fatalf("unreadable follow-up lock blocked unrelated research or was discarded: %v", h.calls)
				}
				t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "4")
				t.Setenv("SUBCONSCIOUS_LEARNING", "")
				t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
				hookRun(t, a, []string{"hook", "tool"}, hookTestEvent("s"))
				if got := workerRead(t, work); got != workData {
					t.Fatalf("same-slot dispatch rewrote protected work: %q", got)
				}
			}
		})
	}
}

func TestCorruptFollowupQueueKeepsResearchAndDelivery(t *testing.T) {
	h := newHookHarness(t)
	path := filepath.Join(h.a.state, "followups", "session.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	note := hookPlant(t, h.a.state, "session", "job", 0)
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("session"))
	if len(h.calls) == 0 {
		t.Fatal("corrupt follow-up queue blocked research")
	}
	if got := workerRead(t, path); got != "{" {
		t.Fatalf("corrupt queue overwritten: %q", got)
	}
	if _, err := os.Stat(note); !os.IsNotExist(err) || len(hookEvents(t, h.a.state, "delivered")) != 1 {
		t.Fatalf("corrupt follow-up queue blocked delivery: %v", err)
	}
}

func TestUnchangedFollowupQueueIsNotWrittenByHook(t *testing.T) {
	h := newHookHarness(t)
	pending := []followup{{Job: "job", Agent: "research", Delivered: nowSeconds(), TurnsLeft: 10}}
	if err := h.a.writeFollowups("session", pending); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(h.a.state, "followups", "session.json")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	hookRun(t, h.a, []string{"hook", "prompt"}, map[string]string{"session_id": "session", "prompt": "/clear"})
	after, err := os.Stat(path)
	if err != nil || !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("unchanged queue was rewritten, error %v", err)
	}
}

func TestFollowupRetriesAtMostOnceAndWritesVerdict(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	for _, tc := range []struct {
		name     string
		messages int
		age      time.Duration
		answer   string
		requeue  bool
	}{
		{"few recent messages", 1, time.Minute, `{"verdict":"used","evidence":"Applied the fix.","reason":"acted on the note"}`, true},
		{"unclear verdict", 3, time.Minute, `{"verdict":"unclear","reason":"too little evidence"}`, true},
		{"quiet note can be judged", 1, 3 * time.Hour, `{"verdict":"used","evidence":"Applied the fix.","reason":"acted on the note"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_FOLLOWUP", "1")
			checkinJudge(t, tc.answer)
			var runDir string
			h.a.spawnFollowup = func(path string) (int, error) {
				runDir = path
				return os.Getpid(), nil
			}
			at := time.Now().Add(-tc.age).Truncate(time.Second)
			transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
			for i := range tc.messages {
				checkinTranscript(t, transcript, at.Add(time.Duration(i+1)*time.Second), fmt.Sprint(i), "Applied the fix.")
			}
			checkinDelivered(t, h.a, "job", at, transcript)
			pending := []followup{{Job: "job", Agent: "research", Delivered: float64(at.Unix()), TurnsLeft: 1}}
			if err := h.a.writeFollowups("session", pending); err != nil {
				t.Fatal(err)
			}
			run := func() {
				t.Helper()
				hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("session"))
				if runDir == "" {
					t.Fatal("no follow-up spawned")
				}
				hookRun(t, h.a, []string{"followup", runDir}, nil)
				runDir = ""
			}
			run()
			if tc.requeue {
				pending, err := h.a.readFollowups("session")
				if err != nil || len(pending) != 1 || pending[0].Tries != 1 || pending[0].TurnsLeft != 1 ||
					len(hookEvents(t, h.a.state, "reviewed")) != 0 {
					t.Fatalf("retry queue = %+v, error %v", pending, err)
				}
				run()
			}
			rows := hookEvents(t, h.a.state, "reviewed")
			if len(rows) != 1 || rows[0]["by"] != "followup" {
				t.Fatalf("review rows = %v", rows)
			}
		})
	}
}

func TestVerdictGuards(t *testing.T) {
	for _, tc := range []struct {
		given, evidence, cause, want, wantCause string
	}{
		{"used", "  ", "", "ignored", "unseen"},
		{"used", "invented quote", "", "unclear", ""},
		{"ignored", "irrelevant quote", "other", "ignored", "unseen"},
		{"ignored", "", "late", "ignored", "late"},
		{"used", "USED\t the fix", "", "unclear", ""},
		{"used", "used\t the fix", "", "used", ""},
	} {
		t.Run(tc.given+"/"+tc.evidence+"/"+tc.cause, func(t *testing.T) {
			got := guardVerdict(verdict{Verdict: tc.given, Evidence: tc.evidence, Cause: tc.cause}, "I used\n the fix today.")
			if got.Verdict != tc.want || got.Cause != tc.wantCause || (got.Verdict != "used" && got.Evidence != "") {
				t.Fatalf("guarded verdict = %+v", got)
			}
		})
	}
}

func TestFollowupAndReviewPublishOneVerdict(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	h := newHookHarness(t)
	at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, at.Add(time.Second), "one", "Applied the finding.")
	checkinDelivered(t, h.a, "job", at, transcript)
	checkinJudge(t, `{"verdict":"used","cause":"","evidence":"Applied the finding.","reason":"acted on the note"}`)

	var runDir string
	h.a.spawnFollowup = func(path string) (int, error) {
		runDir = path
		return os.Getpid(), nil
	}
	pending := []followup{{Job: "job", Agent: "research", Delivered: float64(at.Unix()), TurnsLeft: 10}}
	if err := h.a.writeFollowups("session", pending); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("session"))
	}
	if runDir == "" {
		t.Fatal("follow-up was not scheduled after ten tool calls")
	}
	results := make(chan error, 2)
	go func() { results <- h.a.reviewNotes(io.Discard) }()
	go func() { results <- h.a.runFollowup(runDir) }()
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	rows := hookEvents(t, h.a.state, "reviewed")
	if len(rows) != 1 || rows[0]["evidence"] != "Applied the finding." {
		t.Fatalf("review rows = %v", rows)
	}
}

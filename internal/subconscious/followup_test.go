package subconscious

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func reserveFollowup(t *testing.T, a app, session, agent, job string) {
	t.Helper()
	path := filepath.Join(a.state, "running", followupLock(session, agent))
	if err := a.writeState(path, runningLock{PID: os.Getpid(), Job: job}); err != nil {
		t.Fatal(err)
	}
}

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
	reserveFollowup(t, h.a, "session", "research", "job")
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
	if err := h.a.writeState(filepath.Join(h.a.state, "running", followupLock("session", "research")), runningLock{PID: os.Getpid(), Job: "active"}); err != nil {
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
				work := followupWork{followup{Job: "job", Agent: "research", Delivered: float64(at.Unix()), Tries: tries}, "session"}
				if err := h.a.writeFollowups("session", []followup{work.followup}); err != nil {
					t.Fatal(err)
				}
				if err := writeJSON(filepath.Join(dir, "followup.json"), work); err != nil {
					t.Fatal(err)
				}
				reserveFollowup(t, h.a, "session", "research", "job")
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
	if got := queued(); len(got) != 1 || got[0].Job != "job" || got[0].TurnsLeft != 0 || len(started) != 1 || started[0] != "job" {
		t.Fatalf("queue after the first eligible call = %+v, started = %v", got, started)
	}
	call()
	if len(started) != 1 {
		t.Fatalf("next tool call duplicated the follow-up: %v", started)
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

func TestFollowupWorkerRemovesQueueLeftByInterruptedHook(t *testing.T) {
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
	if err := h.a.writeFollowups("session", []followup{work.followup}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(h.a.state, "runs", "job")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "followup.json"), work); err != nil {
		t.Fatal(err)
	}
	reserveFollowup(t, h.a, "session", "research", "job")
	if err := h.a.runFollowup(dir); err != nil {
		t.Fatal(err)
	}
	pending, err := h.a.readFollowups("session")
	if err != nil || len(pending) != 0 {
		t.Fatalf("interrupted hook left a duplicate queue entry: %+v, error %v", pending, err)
	}
}

func TestFollowupReservationFailureLeavesWorkQueued(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	a := h.a
	var run string
	a.spawnFollowup = func(dir string) (int, error) {
		run = dir
		return os.Getpid(), nil
	}
	entry := followup{Job: "j1", Agent: "research", TurnsLeft: 1, Delivered: nowSeconds(), Tries: 1}
	if err := a.writeFollowups("s", []followup{entry}); err != nil {
		t.Fatal(err)
	}
	hookRun(t, a, []string{"hook", "tool"}, hookTestEvent("s"))
	path := filepath.Join(a.state, "running", followupLock("s", "research"))
	if record, err := readRunningLock(path); err != nil || record.Job != "j1" || record.PID != os.Getpid() {
		t.Fatalf("launch did not publish its owner: %+v, %v", record, err)
	}
	entry.TurnsLeft = 0
	contractFile(t, path, "")
	refused := func() {
		t.Helper()
		var stderr strings.Builder
		if code := a.run([]string{"followup", run}, nil, io.Discard, &stderr); code != 1 {
			t.Fatalf("detached worker accepted an unowned slot: %d, %s", code, &stderr)
		}
		if queue, err := a.readFollowups("s"); err != nil || len(queue) != 1 || queue[0] != entry {
			t.Fatalf("refused worker changed queued work: %v, %v", queue, err)
		}
	}
	refused()
	old := time.Now().Add(-runTTL - time.Hour)
	reserveFollowup(t, a, "s", "research", "j1")
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	refused()
	hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("other"))
	refused()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("delayed worker recreated its swept reservation: %v", err)
	}
	a.now = func() float64 { return nowSeconds() + (48 * time.Hour).Seconds() }
	hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("s"))
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "j1" {
		t.Fatalf("unclaimed follow-up did not expire: %v", rows)
	}
	if rows := hookEvents(t, a.state, "utility_attempt_started"); len(rows) != 0 {
		t.Fatalf("delayed follow-up incurred judge spend: %v", rows)
	}
}

func TestFollowupClaimRecoversQueueAndDrainsMissingNote(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	a := newHookHarness(t).a
	t.Setenv("SUBCONSCIOUS_FOLLOWUP", "1")
	var launches int
	a.spawnFollowup = func(string) (int, error) {
		launches++
		return os.Getpid(), nil
	}
	run := filepath.Join(a.state, "runs", "job")
	contractFile(t, filepath.Join(run, "followup.json"), `{"job":"job","agent":"research","session":"s"}`)
	if err := a.writeState(filepath.Join(a.state, "running", "s+.followup.lock"), runningLock{PID: os.Getpid(), Job: "job"}); err != nil {
		t.Fatal(err)
	}
	queue := filepath.Join(a.state, "followups", "s.json")
	contractFile(t, queue, `[{"job":"job","agent":"research"},{"job":"idle","agent":"specialist"}]`)
	contractFile(t, filepath.Join(a.state, "contract-pending.json"), `{"offset":0,"rows":[{"event":"started","job":"job","session":"s"},{"event":"delivered","job":"job","session":"s"},{"event":"followup_expired","job":"idle"}],"states":[{"path":"followups/s.json","value":[{"job":"job","agent":"research"}]}]}`)
	hookRun(t, a, []string{"followup", run}, nil)
	if pending, err := a.readFollowups("s"); err != nil || len(pending) != 0 {
		t.Fatalf("claim left work without a finished note: %v, %v", pending, err)
	}
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "idle" {
		t.Fatalf("pending expiry was not recovered exactly once: %v", rows)
	}
	hookRun(t, a, []string{"hook", "tool"}, hookTestEvent("s"))
	if rows := hookEvents(t, a.state, "utility_attempt_started"); launches != 0 || len(rows) != 0 {
		t.Fatalf("missing note triggered %d launches and %d judge attempts", launches, len(rows))
	}
}

func TestFollowupStaysQueuedWhenPreflightRecoveryFails(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires a shell fixture and file write permissions")
	}
	a := newHookHarness(t).a
	checkinJudge(t, `{"verdict":"used","evidence":"Applied the finding.","reason":"used"}`)
	t.Setenv("SUBCONSCIOUS_FOLLOWUP", "1")
	at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, at.Add(time.Second), "after", "Applied the finding.")
	checkinDelivered(t, a, "job", at, transcript)
	entry := followup{Job: "job", Agent: "research", Delivered: float64(at.Unix())}
	if err := a.writeFollowups("session", []followup{entry}); err != nil {
		t.Fatal(err)
	}
	if err := a.writeSession("session", sessionState{LastStep: nowSeconds()}); err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(a.state, "runs", entry.Job)
	if err := a.writeState(filepath.Join(run, "followup.json"), followupWork{entry, "session"}); err != nil {
		t.Fatal(err)
	}
	slot := filepath.Join(a.state, "running", followupLock("session", entry.Agent))
	contractFile(t, slot, fmt.Sprint(os.Getpid()))
	if err := a.writeFollowups("quiet", []followup{{Job: "idle", Agent: "research"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.writeSession("quiet", sessionState{LastStep: 1}); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-runTTL - time.Hour)
	if err := os.Chtimes(a.sessionPath("quiet"), old, old); err != nil {
		t.Fatal(err)
	}
	queueDir := filepath.Join(a.state, "followups")
	t.Cleanup(func() { _ = os.Chmod(queueDir, 0700) })
	review, err := a.lockReview(entry.Job)
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	var exit int
	var stderr strings.Builder
	go func() {
		defer close(finished)
		exit = a.run([]string{"followup", run}, nil, io.Discard, &stderr)
	}()
	t.Cleanup(func() {
		_ = review.Close()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Error("follow-up did not stop after the review lock was released")
		}
	})
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(5 * time.Second)
	for {
		if record, err := readRunningLock(slot); err == nil && record.Job == entry.Job {
			break
		}
		select {
		case <-finished:
			t.Fatalf("follow-up exited before leasing its slot: %d, %s", exit, &stderr)
		case <-deadline:
			t.Fatal("follow-up did not lease its slot")
		case <-ticker.C:
		}
	}
	stateLock, err := a.lockState()
	if err != nil {
		t.Fatal(err)
	}
	err = os.Chmod(queueDir, 0500)
	stateLock.Close()
	if err != nil {
		t.Fatal(err)
	}
	hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("quiet"))
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "idle" {
		t.Fatalf("hook did not publish expiry for the unrelated queue: %v", rows)
	}
	if err := review.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
		if exit != 1 || !strings.Contains(stderr.String(), queueDir) {
			t.Fatalf("expected preflight recovery failure, got %d: %s", exit, &stderr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("follow-up did not return after preflight")
	}
	if pending, err := a.readFollowups("session"); err != nil || len(pending) != 1 || pending[0] != entry {
		t.Fatalf("failed preflight lost queued work: %v, %v", pending, err)
	}
	if rows := hookEvents(t, a.state, "utility_attempt_started"); len(rows) != 0 {
		t.Fatalf("failed preflight charged for judgment: %v", rows)
	}
	if err := os.Chmod(queueDir, 0700); err != nil {
		t.Fatal(err)
	}
	var launched string
	a.spawnFollowup = func(dir string) (int, error) {
		launched = dir
		return os.Getpid(), nil
	}
	hookRun(t, a, []string{"hook", "tool"}, hookTestEvent("session"))
	if launched != run {
		t.Fatalf("recovered hook launched %q, want %q", launched, run)
	}
	hookRun(t, a, []string{"followup", launched}, nil)
	if rows := hookEvents(t, a.state, "reviewed"); len(rows) != 1 || rows[0]["job"] != entry.Job {
		t.Fatalf("expected one verdict for the recovered job: %v", rows)
	}
	if rows := hookEvents(t, a.state, "utility_attempt_started"); len(rows) != 1 || rows[0]["job"] != entry.Job {
		t.Fatalf("expected one judge attempt after recovery: %v", rows)
	}
	if pending, err := a.readFollowups("session"); err != nil || len(pending) != 0 {
		t.Fatalf("successful preflight left the job queued: %v, %v", pending, err)
	}
}

func TestFollowupRetrySurvivesInterruptedExpiry(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires a shell fixture and file write permissions")
	}
	for _, tc := range []struct {
		name, expirySession string
		blockQueueDir       bool
	}{
		{"same session", "session", true},
		{"shared queue directory", "other", true},
		{"unrelated blocked queue", "other", false},
		{"unrelated publication", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			a := h.a
			workerEnv(t)
			t.Setenv("SUBCONSCIOUS_LEARNING", "")
			t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
			t.Setenv("SUBCONSCIOUS_FOLLOWUP", "2")
			gate := t.TempDir()
			ready, release := filepath.Join(gate, "ready"), filepath.Join(gate, "release")
			t.Setenv("RETRY_TEST_GATE", gate)
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `set -eu
while [ "$#" -gt 0 ]; do
  case "$1" in -o) output=$2; shift;; esac
  shift
done
cat >/dev/null
touch "$RETRY_TEST_GATE/ready"
until [ -f "$RETRY_TEST_GATE/release" ]; do sleep 0.02; done
printf '%s' '{"verdict":"unclear","reason":"No usable evidence."}' > "$output"`))
			at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
			transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
			checkinTranscript(t, transcript, at.Add(time.Second), "after", "Continued work.")
			checkinDelivered(t, a, "job", at, transcript)
			entry := followup{Job: "job", Agent: "research", Delivered: float64(at.Unix())}
			if err := a.writeFollowups("session", []followup{entry}); err != nil {
				t.Fatal(err)
			}
			run := filepath.Join(a.state, "runs", entry.Job)
			if err := a.writeState(filepath.Join(run, "followup.json"), followupWork{entry, "session"}); err != nil {
				t.Fatal(err)
			}
			reserveFollowup(t, a, "session", entry.Agent, entry.Job)
			finished := make(chan struct{})
			var exit int
			var stderr strings.Builder
			go func() {
				defer close(finished)
				exit = a.run([]string{"followup", run}, nil, io.Discard, &stderr)
			}()
			queueDir := filepath.Join(a.state, "followups")
			t.Cleanup(func() {
				_ = os.Chmod(queueDir, 0700)
				_ = os.WriteFile(release, nil, 0600)
				select {
				case <-finished:
				case <-time.After(5 * time.Second):
					t.Error("follow-up did not stop after release")
				}
			})
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			deadline := time.After(5 * time.Second)
			for {
				if _, err := os.Stat(ready); err == nil {
					break
				}
				select {
				case <-finished:
					t.Fatalf("follow-up exited before judging: %d, %s", exit, &stderr)
				case <-deadline:
					t.Fatal("follow-up did not reach judgment")
				case <-ticker.C:
				}
			}
			if tc.expirySession != "" {
				if err := a.writeSession(tc.expirySession, sessionState{LastStep: 1}); err != nil {
					t.Fatal(err)
				}
				if err := a.writeFollowups(tc.expirySession, []followup{{Job: "idle", Agent: "research"}}); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(queueDir, 0500); err != nil {
				t.Fatal(err)
			}
			journal := filepath.Join(a.state, "contract-pending.json")
			const contextPath = "contexts/published.json"
			if tc.expirySession == "" {
				info, err := os.Stat(filepath.Join(a.state, "ledger.jsonl"))
				if err != nil {
					t.Fatal(err)
				}
				publication := contractPublication{Offset: info.Size(), States: []stateWrite{
					{Path: contextPath, Value: json.RawMessage(`{"segment":1}`)},
				}}
				if err := a.writeState(journal, publication); err != nil {
					t.Fatal(err)
				}
			} else {
				hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent(tc.expirySession))
			}
			if _, err := os.Stat(journal); err != nil {
				t.Fatalf("expected a pending publication: %v", err)
			}
			blocked := filepath.Join(queueDir, tc.expirySession+".json")
			if !tc.blockQueueDir {
				if err := os.Chmod(queueDir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(blocked); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(blocked, 0700); err != nil {
					t.Fatal(err)
				}
			}
			contractFile(t, release, "")
			select {
			case <-finished:
				if tc.blockQueueDir {
					if exit != 1 || !strings.Contains(stderr.String(), queueDir) {
						t.Fatalf("expected blocked queue write, got %d: %s", exit, &stderr)
					}
				} else if exit != 0 {
					t.Fatalf("follow-up exited %d: %s", exit, &stderr)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("follow-up did not return after judgment")
			}
			if _, err := os.Stat(journal); err != nil {
				t.Fatalf("retry removed the blocked publication: %v", err)
			}
			if tc.expirySession == "" {
				writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
				hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("unrelated"))
				if len(h.calls) != 1 {
					t.Fatalf("expected unrelated research to start during the queue outage, got %v", h.calls)
				}
				var context contextState
				if err := readJSON(filepath.Join(a.state, contextPath), &context); err != nil || context.Segment != 1 {
					t.Fatalf("prompt did not replay the unrelated publication: %+v, %v", context, err)
				}
				if _, err := os.Stat(journal); !os.IsNotExist(err) {
					t.Fatalf("prompt left the unrelated publication pending: %v", err)
				}
				return
			}
			if tc.blockQueueDir {
				if err := os.Chmod(queueDir, 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Remove(blocked); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				hookRun(t, a, []string{"worker", filepath.Join(a.state, "runs", "cleanup")}, nil)
			}
			if _, err := os.Stat(journal); !os.IsNotExist(err) {
				t.Fatalf("cleanup did not finish replaying the publication: %v", err)
			}
			if queue, err := a.readFollowups("session"); err != nil || len(queue) != 1 || queue[0].Job != entry.Job || queue[0].Tries != 1 || queue[0].TurnsLeft != 2 {
				t.Fatalf("retry did not survive expiry recovery: %v, %v", queue, err)
			}
			if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "idle" || rows[0]["session"] != tc.expirySession {
				t.Fatalf("expected one expiry for the idle sibling: %v", rows)
			}
		})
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

// Without an activity file, cleanup may only expire a queue it can read, whose
// newest delivery is over a day old and whose reviews are not running. A hook
// that cannot read the file must not take the session for a quiet one.
func TestLostSessionActivityKeepsUncertainFollowups(t *testing.T) {
	old, fresh := nowSeconds()-(48*time.Hour).Seconds(), nowSeconds()-3600
	for _, tc := range []struct {
		name  string
		queue string
		setup func(t *testing.T, a app)
		hook  bool
	}{
		{name: "recent delivery", queue: fmt.Sprintf(`[{"job":"j1","agent":"research","delivered":%f},{"job":"j2","agent":"other","delivered":%f}]`, old, fresh)},
		{name: "unreadable queue", queue: `[{"job":"j1","agent":"research","delivered":"invalid"}]`},
		{name: "running follow-up", queue: fmt.Sprintf(`[{"job":"j1","agent":"research","delivered":%f}]`, old), setup: func(t *testing.T, a app) {
			reserveFollowup(t, a, "s", "research", "j1")
		}},
		{name: "unreadable activity", queue: fmt.Sprintf(`[{"job":"j1","agent":"research","delivered":%f}]`, old), hook: true, setup: func(t *testing.T, a app) {
			contractFile(t, a.sessionPath("s"), "{")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newHookHarness(t).a
			t.Setenv("SUBCONSCIOUS_FOLLOWUP", "0")
			queue := filepath.Join(a.state, "followups", "s.json")
			contractFile(t, queue, tc.queue)
			if tc.setup != nil {
				tc.setup(t, a)
			}
			if tc.hook {
				_ = a.run([]string{"hook", "prompt"}, strings.NewReader(`{"session_id":"s","prompt":"go on"}`), io.Discard, io.Discard)
			}
			hookRun(t, a, []string{"worker", filepath.Join(a.state, "runs", "worker")}, nil)
			if got := workerRead(t, queue); got != tc.queue {
				t.Fatalf("queue changed: %q", got)
			}
			if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 0 {
				t.Fatalf("expired a follow-up that may still run: %v", rows)
			}
		})
	}
}

// A resumed session's hook that cannot read the experiment expires nothing. If
// it created the activity file, the session would look active and the note could
// be judged after its cluster settled without that cost.
func TestFailedHookDoesNotReviveLostFollowup(t *testing.T) {
	a := newHookHarness(t).a
	t.Setenv("SUBCONSCIOUS_FOLLOWUP", "1")
	a.spawnFollowup = func(string) (int, error) {
		t.Error("launched a follow-up given up on")
		return os.Getpid(), nil
	}
	if err := a.writeFollowups("s", []followup{{Job: "j1", Agent: "research", Delivered: nowSeconds() - (48 * time.Hour).Seconds(), TurnsLeft: 1}}); err != nil {
		t.Fatal(err)
	}
	exp := filepath.Join(a.state, experimentFile)
	contractFile(t, exp, "{")
	_ = a.run([]string{"hook", "prompt"}, strings.NewReader(`{"session_id":"s","prompt":"go on"}`), io.Discard, io.Discard)
	if err := os.Remove(exp); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		hookRun(t, a, []string{"hook", "tool"}, hookTestEvent("s"))
	}
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "j1" {
		t.Fatalf("resumed session's expiry = %v", rows)
	}
}

// A hook that cannot read the session's context records activity only in a file
// that already exists.
func TestFailedSightingDoesNotCreateActivity(t *testing.T) {
	for _, exists := range []bool{false, true} {
		t.Run(fmt.Sprintf("exists=%t", exists), func(t *testing.T) {
			a := newHookHarness(t).a
			old := nowSeconds() - 3600
			if exists {
				if err := a.writeSession("s", sessionState{LastStep: old}); err != nil {
					t.Fatal(err)
				}
			}
			contractFile(t, filepath.Join(a.state, "contexts", "s.json"), "{")
			event, err := json.Marshal(contractEvent("s", t.TempDir()))
			if err != nil {
				t.Fatal(err)
			}
			var stderr strings.Builder
			_ = a.run([]string{"hook", "tool"}, strings.NewReader(string(event)), io.Discard, &stderr)
			if stderr.Len() == 0 {
				t.Fatal("the hook read a corrupt context")
			}
			if !exists {
				if _, err := os.Stat(a.sessionPath("s")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("activity file after a failed sighting: %v", err)
				}
				return
			}
			state, err := a.readSession("s")
			if err != nil || state.LastStep <= old {
				t.Fatalf("activity after a failed sighting: %+v, %v", state, err)
			}
		})
	}
}

// The first stimulus of a rule reads the cluster's other tasks. A hook that
// cannot read one starts no research, but it has checked the queue for expiry,
// so it keeps its counters and records activity.
func TestFailedStartKeepsActivity(t *testing.T) {
	h, clock, cwd := assignmentHarness(t, assignSettings(0, 0))
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
	assignPrompt(t, h, "s", cwd)
	assignPrompt(t, h, "s", clusterWorktree(t, contractRepo(t, "main"), "y", "feat/y"))
	var ctx contextState
	if err := readJSON(h.a.contextPath("s"), &ctx); err != nil || len(ctx.Tasks) != 2 {
		t.Fatalf("context %+v, %v", ctx, err)
	}
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "second.md", "---\nwords: deadlock\n---\nFind another fact.")
	contractFile(t, h.a.taskPath(ctx.Tasks[1]), "{")
	if err := os.Remove(h.a.sessionPath("s")); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Minute)
	event := contractEvent("s", cwd)
	event["tool_name"], event["tool_input"] = "Bash", map[string]any{"command": "echo deadlock"}
	input, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	starts := len(h.calls)
	var stderr strings.Builder
	_ = h.a.run([]string{"hook", "tool"}, strings.NewReader(string(input)), io.Discard, &stderr)
	if stderr.Len() == 0 || len(h.calls) != starts {
		t.Fatalf("start did not fail: %q, %d starts", stderr.String(), len(h.calls)-starts)
	}
	if _, err := os.Stat(h.a.sessionPath("s")); err != nil {
		t.Fatal(err)
	}
	state, err := h.a.readSession("s")
	if err != nil || state.LastStep != clock.at || state.Turns["research"] != 1 || state.Turns["second"] != 1 {
		t.Fatalf("activity after a failed start: %+v, %v", state, err)
	}
}

// A hook that cannot read the queue still counts turns, but it must not make a
// lost session look active: the note would be judged after its cluster settled.
// A note delivered within the day is still reviewed.
func TestUnreadableQueueDoesNotReviveLostFollowup(t *testing.T) {
	for _, tc := range []struct {
		name              string
		age               time.Duration
		expired, launches int
	}{
		{"old delivery", 48 * time.Hour, 1, 0},
		{"recent delivery", time.Hour, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newHookHarness(t).a
			t.Setenv("SUBCONSCIOUS_LEARNING", "")
			t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
			t.Setenv("SUBCONSCIOUS_FOLLOWUP", "1")
			launches := 0
			a.spawnFollowup = func(string) (int, error) {
				launches++
				return os.Getpid(), nil
			}
			pending := []followup{{Job: "j1", Agent: "research", Delivered: nowSeconds() - tc.age.Seconds(), TurnsLeft: 1}}
			contractFile(t, filepath.Join(a.state, "followups", "s.json"), "{")
			for range 2 {
				hookRun(t, a, []string{"hook", "tool"}, hookTestEvent("s"))
			}
			state, err := a.readSession("s")
			if err != nil || state.Turns["premise"] != 2 {
				t.Fatalf("turns were not kept: %+v, %v", state, err)
			}
			if err := a.writeFollowups("s", pending); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				hookRun(t, a, []string{"hook", "tool"}, hookTestEvent("s"))
			}
			if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != tc.expired || launches != tc.launches {
				t.Fatalf("expired %v, launched %d", rows, launches)
			}
		})
	}
}

// A hook that cannot read the activity file cannot tell whether the note was
// given up on, so it must not launch the review. It keeps a new note for a later
// hook, which can also queue its review. A corrupt file stays corrupt, so there
// the review must still run and the note is shown.
func TestActivityReadFailureDefersFollowupLaunch(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		t.Run(fmt.Sprintf("corrupt=%t", corrupt), func(t *testing.T) {
			a := newHookHarness(t).a
			t.Setenv("SUBCONSCIOUS_LEARNING", "")
			t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
			t.Setenv("SUBCONSCIOUS_FOLLOWUP", "1")
			launches := 0
			a.spawnFollowup = func(string) (int, error) {
				launches++
				return os.Getpid(), nil
			}
			if err := a.writeFollowups("s", []followup{{Job: "j1", Agent: "research", Delivered: nowSeconds() - (48 * time.Hour).Seconds(), TurnsLeft: 1}}); err != nil {
				t.Fatal(err)
			}
			path := a.sessionPath("s")
			if corrupt {
				contractFile(t, path, "{")
			} else if err := os.MkdirAll(path, 0700); err != nil { // reading a directory fails
				t.Fatal(err)
			}
			note := hookPlant(t, a.state, "s", "j2", 0)
			var shown strings.Builder
			_ = a.run([]string{"hook", "tool"}, strings.NewReader(`{"session_id":"s","tool_name":"Bash"}`), &shown, io.Discard)
			if strings.Contains(shown.String(), hookNote) != corrupt {
				t.Fatalf("corrupt=%t: hook showed %q", corrupt, shown.String())
			}
			if corrupt {
				if launches != 1 {
					t.Fatalf("corrupt activity: launched %d reviews, want 1", launches)
				}
				return
			}
			if _, err := os.Stat(note); err != nil || len(hookEvents(t, a.state, "delivered")) != 0 {
				t.Fatalf("the note was not kept for a later hook: %v", err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if output := hookRun(t, a, []string{"hook", "tool"}, hookTestEvent("s")); !strings.Contains(output, hookNote) {
				t.Fatalf("the kept note was not shown: %q", output)
			}
			if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || launches != 0 {
				t.Fatalf("expired %v, launched %d", rows, launches)
			}
			if pending, err := a.readFollowups("s"); err != nil || len(pending) != 1 || pending[0].Job != "j2" {
				t.Fatalf("queue after recovery: %+v, %v", pending, err)
			}
		})
	}
}

// With learning or follow-ups off no review can be queued, so an unreadable
// activity file does not hold the note back.
func TestActivityReadFailureShowsNoteWithoutReviews(t *testing.T) {
	for _, tc := range []struct{ name, learning, followup string }{
		{"learning off", "0", "1"},
		{"follow-ups off", "", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newHookHarness(t).a
			t.Setenv("SUBCONSCIOUS_LEARNING", tc.learning)
			t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
			t.Setenv("SUBCONSCIOUS_FOLLOWUP", tc.followup)
			if err := os.MkdirAll(a.sessionPath("s"), 0700); err != nil { // reading a directory fails
				t.Fatal(err)
			}
			hookPlant(t, a.state, "s", "j1", 0)
			var shown strings.Builder
			_ = a.run([]string{"hook", "tool"}, strings.NewReader(`{"session_id":"s","tool_name":"Bash"}`), &shown, io.Discard)
			if !strings.Contains(shown.String(), hookNote) {
				t.Fatalf("hook showed %q", shown.String())
			}
		})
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

func TestWorkerDefersExpiryWhenQueueCannotBeReplaced(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires directory write permissions")
	}
	h := newHookHarness(t)
	a := h.a
	t.Setenv("SUBCONSCIOUS_EVERY", "25")
	t.Setenv("SUBCONSCIOUS_FOLLOWUP", "0")
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
	hookPlant(t, a.state, "unrelated", "ready", 0)
	if err := a.writeSession("unrelated", sessionState{Turns: map[string]int{"research": 24}}); err != nil {
		t.Fatal(err)
	}
	const quiet = "quiet"
	entry := followup{Job: "idle", Agent: "research"}
	if err := a.writeFollowups(quiet, []followup{entry}); err != nil {
		t.Fatal(err)
	}
	session := a.sessionPath(quiet)
	contractFile(t, session, `{"last_step":1}`)
	old := time.Now().Add(-runTTL - time.Hour).Truncate(time.Second)
	if err := os.Chtimes(session, old, old); err != nil {
		t.Fatal(err)
	}
	queueDir := filepath.Join(a.state, "followups")
	if err := os.Chmod(queueDir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(queueDir, 0700) })
	worker := []string{"worker", filepath.Join(a.state, "runs", "cleanup")}
	hookRun(t, a, worker, nil)
	if info, err := os.Stat(session); err != nil || !info.ModTime().Equal(old) {
		t.Fatalf("cleanup changed activity for the unwritable queue: %v, %v", info, err)
	}
	if pending, err := a.readFollowups(quiet); err != nil || len(pending) != 1 || pending[0] != entry {
		t.Fatalf("cleanup changed the unwritable queue: %+v, %v", pending, err)
	}
	if _, err := os.Stat(filepath.Join(a.state, "contract-pending.json")); !os.IsNotExist(err) {
		t.Fatalf("cleanup left a pending publication for the unwritable queue: %v", err)
	}
	output := hookRun(t, a, []string{"hook", "tool"}, hookTestEvent("unrelated"))
	if output == "" || !strings.Contains(hookToolText(t, output), hookNote) || len(h.calls) != 1 {
		t.Fatalf("unrelated hook delivery = %q, research starts = %v", output, h.calls)
	}
	if err := os.Chmod(queueDir, 0700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		hookRun(t, a, worker, nil)
	}
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != entry.Job {
		t.Fatalf("expected one expiry after queue access returned: %v", rows)
	}
	if _, err := os.Stat(session); !os.IsNotExist(err) {
		t.Fatalf("cleanup kept activity after expiry: %v", err)
	}
	if files, err := os.ReadDir(queueDir); err != nil || len(files) != 0 {
		t.Fatalf("cleanup left queue files after expiry: %v, %v", files, err)
	}
}

func TestWorkerRecoversFollowupExpiryBeforePruning(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprint("blocked queue=", blocked), func(t *testing.T) {
			if blocked && (runtime.GOOS == "windows" || os.Geteuid() == 0) {
				t.Skip("requires file write permissions")
			}
			a := newHookHarness(t).a
			session := a.sessionPath("s")
			queueDir := filepath.Join(a.state, "followups")
			queue := filepath.Join(queueDir, "s.json")
			journal := filepath.Join(a.state, "contract-pending.json")
			retrySession := a.sessionPath("retry")
			contractFile(t, session, `{"last_step":1}`)
			contractFile(t, queue, `[{"job":"j1","agent":"research"}]`)
			old := time.Now().Add(-runTTL - time.Hour).Truncate(time.Second)
			if err := os.Chtimes(session, old, old); err != nil {
				t.Fatal(err)
			}
			worker := []string{"worker", filepath.Join(a.state, "runs", "worker")}
			if blocked {
				if err := os.Chmod(queueDir, 0500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(queueDir, 0700) })
				hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("s"))
				if _, err := os.Stat(journal); err != nil {
					t.Fatalf("expected a pending expiry publication: %v", err)
				}
				staleRun := filepath.Join(a.state, "runs", "unrelated")
				drainedSession := a.sessionPath("drained")
				contractFile(t, filepath.Join(staleRun, "job.json"), `{"job":"unrelated"}`)
				contractFile(t, drainedSession, `{"last_step":1}`)
				if err := a.writeSession("retry", sessionState{LastStep: nowSeconds()}); err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{staleRun, drainedSession, retrySession} {
					if err := os.Chtimes(path, old, old); err != nil {
						t.Fatal(err)
					}
				}
				var publication contractPublication
				if err := readJSON(journal, &publication); err != nil {
					t.Fatal(err)
				}
				publication.States = append(publication.States, stateWrite{
					Path:  filepath.Join("followups", "retry.json"),
					Value: json.RawMessage(`[{"job":"j2","agent":"research","tries":1}]`),
				})
				if err := a.writeState(journal, publication); err != nil {
					t.Fatal(err)
				}
				hookRun(t, a, worker, nil)
				for _, path := range []string{staleRun, drainedSession} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatalf("blocked expiry prevented unrelated cleanup of %s: %v", path, err)
					}
				}
				for _, path := range []string{session, retrySession} {
					if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(old) {
						t.Fatalf("blocked publication changed session activity at %s: %v, %v", path, info, err)
					}
				}
				if pending, err := a.readFollowups("s"); err != nil || len(pending) != 1 || pending[0].Job != "j1" {
					t.Fatalf("failed expiry lost queued work: %v, %v", pending, err)
				}
				if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "j1" {
					t.Fatalf("expected one expiry with an interrupted queue write: %v", rows)
				}
				if _, err := os.Stat(journal); err != nil {
					t.Fatalf("expected a pending expiry publication: %v", err)
				}
				if err := os.Chmod(queueDir, 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				const expiry = `{"agent":"research","at":86402,"event":"followup_expired","job":"j1","session":"s"}`
				contractFile(t, filepath.Join(a.state, "ledger.jsonl"), expiry+"\n")
				contractFile(t, journal, `{"offset":0,"rows":[`+expiry+`],"states":[{"path":"followups/s.json","value":null}]}`)
			}
			for range 2 {
				hookRun(t, a, worker, nil)
			}
			if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "j1" {
				t.Fatalf("expected one expiry after worker recovery: %v", rows)
			}
			for _, path := range []string{journal, queue, session} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("cleanup kept %s after the queue drained: %v", path, err)
				}
			}
			if blocked {
				if pending, err := a.readFollowups("retry"); err != nil || len(pending) != 1 || pending[0].Job != "j2" || pending[0].Tries != 1 {
					t.Fatalf("cleanup lost the replayed retry: %+v, %v", pending, err)
				}
				if _, err := os.Stat(retrySession); err != nil {
					t.Fatalf("cleanup lost activity for the replayed retry: %v", err)
				}
			}
		})
	}
}

func TestWorkerKeepsSessionWhenPendingPublicationIsUnreadable(t *testing.T) {
	a := newHookHarness(t).a
	session := a.sessionPath("s")
	journal := filepath.Join(a.state, "contract-pending.json")
	run := filepath.Join(a.state, "runs", "worker")
	contractFile(t, session, `{"last_step":1}`)
	contractFile(t, journal, "{")
	contractFile(t, filepath.Join(run, "job.json"), "{}")
	old := time.Now().Add(-runTTL - time.Hour)
	for _, path := range []string{session, run} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	var stderr strings.Builder
	if code := a.run([]string{"worker", run}, nil, io.Discard, &stderr); code != 1 {
		t.Fatalf("worker with an unreadable publication exited %d: %s", code, &stderr)
	}
	if _, err := os.Stat(run); !os.IsNotExist(err) {
		t.Fatalf("worker did not prune the stale run: %v", err)
	}
	if _, err := os.Stat(session); err != nil {
		t.Fatalf("cleanup lost activity with unknown pending writes: %v", err)
	}
}

func TestWorkerDefersFollowupExpiryDuringManualReview(t *testing.T) {
	a := newHookHarness(t).a
	session := a.sessionPath("s")
	contractFile(t, session, `{"last_step":1}`)
	if err := a.writeFollowups("s", []followup{{Job: "j1", Agent: "research"}}); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-runTTL - time.Hour).Truncate(time.Second)
	if err := os.Chtimes(session, old, old); err != nil {
		t.Fatal(err)
	}
	review, err := a.lockReview("j1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = review.Close() })
	worker := []string{"worker", filepath.Join(a.state, "runs", "worker")}
	hookRun(t, a, worker, nil)
	if info, err := os.Stat(session); err != nil || !info.ModTime().Equal(old) {
		t.Fatalf("cleanup changed session activity during review: %v, %v", info, err)
	}
	if pending, err := a.readFollowups("s"); err != nil || len(pending) != 1 || pending[0].Job != "j1" {
		t.Fatalf("cleanup changed queued work during review: %v, %v", pending, err)
	}
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 0 {
		t.Fatalf("cleanup expired work during manual review: %v", rows)
	}
	if err := review.Close(); err != nil {
		t.Fatal(err)
	}
	hookRun(t, a, worker, nil)
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "j1" {
		t.Fatalf("expected expiry after review ended: %v", rows)
	}
}

func TestWorkerRetainsAgedLegacyFollowupDuringReview(t *testing.T) {
	h := newHookHarness(t)
	a := h.a
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	t.Setenv("SUBCONSCIOUS_FOLLOWUP", "1")
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
	work := followupWork{followup{Job: "legacy", Agent: "research"}, "s"}
	run := filepath.Join(a.state, "runs", work.Job)
	session := a.sessionPath(work.Session)
	slot := filepath.Join(a.state, "running", followupLock(work.Session, work.Agent))
	if err := a.writeState(filepath.Join(run, "followup.json"), work); err != nil {
		t.Fatal(err)
	}
	contractFile(t, session, `{"last_step":1}`)
	contractFile(t, slot, fmt.Sprint(os.Getpid()))
	old := time.Now().Add(-runTTL - runningLockTTL() - time.Hour).Truncate(time.Second)
	for _, path := range []string{run, session, slot} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	review, err := a.lockReview(work.Job)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = review.Close() })
	cleanup := []string{"worker", filepath.Join(a.state, "runs", "cleanup")}
	assertRetained := func() {
		t.Helper()
		hookRun(t, a, cleanup, nil)
		for _, path := range []string{run, session} {
			if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(old) {
				t.Fatalf("cleanup changed %s during legacy review: %v, %v", path, info, err)
			}
		}
	}
	assertRetained()
	hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("unrelated"))
	if _, err := os.Stat(slot); !os.IsNotExist(err) {
		t.Fatalf("prompt hook did not sweep the aged PID-only slot: %v", err)
	}
	assertRetained()
	if err := a.retryFollowup(work); err != nil {
		t.Fatal(err)
	}
	if queue, err := a.readFollowups(work.Session); err != nil || len(queue) != 1 || queue[0].Job != work.Job || queue[0].Tries != 1 {
		t.Fatalf("legacy review did not queue its retry: %+v, %v", queue, err)
	}
	if err := review.Close(); err != nil {
		t.Fatal(err)
	}
	hookRun(t, a, cleanup, nil)
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != work.Job {
		t.Fatalf("cleanup did not expire the idle retry after review: %v", rows)
	}
	for _, path := range []string{run, session} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("cleanup kept %s after legacy review finished: %v", path, err)
		}
	}
}

func TestWorkerRetainsAgedFollowupWithFailedReviewProbe(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires file permission checks")
	}
	for _, file := range []string{"review lock", "work record"} {
		t.Run(file, func(t *testing.T) {
			a := newHookHarness(t).a
			run := filepath.Join(a.state, "runs", "legacy")
			work := filepath.Join(run, "followup.json")
			session := a.sessionPath("s")
			otherRun := filepath.Join(a.state, "runs", "other")
			otherSession := a.sessionPath("other")
			contractFile(t, work, `{"job":"legacy","agent":"research","session":"s"}`)
			contractFile(t, session, `{"last_step":1}`)
			contractFile(t, filepath.Join(otherRun, "job.json"), "{}")
			contractFile(t, otherSession, `{"last_step":1}`)
			old := time.Now().Add(-runTTL - time.Hour).Truncate(time.Second)
			for _, path := range []string{run, session, otherRun, otherSession} {
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
			}
			review, err := a.lockReview("legacy")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = review.Close() })
			blocked := review.Name()
			if file == "work record" {
				blocked = work
			}
			if err := os.Chmod(blocked, 0000); err != nil {
				t.Fatal(err)
			}
			cleanup := []string{"worker", filepath.Join(a.state, "runs", "cleanup")}
			hookRun(t, a, cleanup, nil)
			for _, path := range []string{run, session} {
				if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(old) {
					t.Fatalf("cleanup changed %s with an unreadable %s: %v, %v", path, file, info, err)
				}
			}
			if _, err := os.Stat(otherRun); !os.IsNotExist(err) {
				t.Fatalf("cleanup kept an unrelated run: %v", err)
			}
			if _, err := os.Stat(otherSession); file == "work record" && err != nil {
				t.Fatalf("cleanup pruned activity without knowing the review's session: %v", err)
			} else if file == "review lock" && !os.IsNotExist(err) {
				t.Fatalf("cleanup kept unrelated activity with a known review session: %v", err)
			}
			if err := os.Chmod(blocked, 0600); err != nil {
				t.Fatal(err)
			}
			if err := review.Close(); err != nil {
				t.Fatal(err)
			}
			hookRun(t, a, cleanup, nil)
			for _, path := range []string{run, session, otherSession} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("cleanup kept %s after the review ended: %v", path, err)
				}
			}
		})
	}
}

func TestHookKeepsUnreadableAgedFollowupReservation(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires file permission checks")
	}
	h := newHookHarness(t)
	a := h.a
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	t.Setenv("SUBCONSCIOUS_FOLLOWUP", "1")
	var launches []string
	a.spawnFollowup = func(dir string) (int, error) {
		launches = append(launches, filepath.Base(dir))
		return os.Getpid(), nil
	}
	const session = "s"
	run := filepath.Join(a.state, "runs", "leased")
	work := followupWork{followup{Job: "leased", Agent: "research"}, session}
	if err := a.writeState(filepath.Join(run, "followup.json"), work); err != nil {
		t.Fatal(err)
	}
	name := followupLock(session, work.Agent)
	slot := filepath.Join(a.state, "running", name)
	reserveFollowup(t, a, session, work.Agent, work.Job)
	lease, err := a.leaseFollowupSlot(run, name, work.Job)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Close() })
	old := time.Now().Add(-runTTL - runningLockTTL() - time.Hour).Truncate(time.Second)
	if err := a.writeSession(session, sessionState{LastStep: nowSeconds()}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{run, slot, a.sessionPath(session)} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	due := followup{Job: "due", Agent: work.Agent}
	if err := a.writeFollowups(session, []followup{due}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(slot, 0000); err != nil {
		t.Fatal(err)
	}
	hookRun(t, a, []string{"hook", "tool"}, hookTestEvent(session))
	if info, err := os.Stat(slot); err != nil || !info.ModTime().Equal(old) || len(launches) != 0 {
		t.Fatalf("hook replaced an unreadable reservation: %v, %v, launches %v", info, err, launches)
	}
	if pending, err := a.readFollowups(session); err != nil || len(pending) != 1 || pending[0] != due {
		t.Fatalf("hook changed queued work while the reservation was unreadable: %+v, %v", pending, err)
	}
	worker := []string{"worker", filepath.Join(a.state, "runs", "cleanup")}
	hookRun(t, a, worker, nil)
	if _, err := os.Stat(run); err != nil {
		t.Fatalf("cleanup lost the run with a held lease: %v", err)
	}
	if err := os.Chmod(slot, 0600); err != nil {
		t.Fatal(err)
	}
	hookRun(t, a, []string{"hook", "tool"}, hookTestEvent(session))
	if record, err := readRunningLock(slot); err != nil || record.Job != work.Job || len(launches) != 0 {
		t.Fatalf("hook changed the recovered reservation while leased: %+v, %v, launches %v", record, err, launches)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	hookRun(t, a, []string{"hook", "tool"}, hookTestEvent(session))
	if len(launches) != 1 || launches[0] != due.Job {
		t.Fatalf("expected the due follow-up after the lease ended, got %v", launches)
	}
	hookRun(t, a, worker, nil)
	if _, err := os.Stat(run); !os.IsNotExist(err) {
		t.Fatalf("cleanup kept the old run after the lease ended: %v", err)
	}
}

func TestWorkerRetainsDequeuedFollowupUntilRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires shell fixture")
	}
	t.Run("held lease", func(t *testing.T) { testWorkerRetainsDequeuedFollowup(t, false) })
	t.Run("failed lease probe", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("requires file write permissions")
		}
		testWorkerRetainsDequeuedFollowup(t, true)
	})
}

func testWorkerRetainsDequeuedFollowup(t *testing.T, unreadable bool) {
	t.Helper()
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	t.Setenv("SUBCONSCIOUS_FOLLOWUP", "1")
	t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "1")
	workerEnv(t)
	gate := t.TempDir()
	ready, release := filepath.Join(gate, "ready"), filepath.Join(gate, "release")
	t.Setenv("FOLLOWUP_TEST_GATE", gate)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `set -eu
touch "$FOLLOWUP_TEST_GATE/ready"
until [ -f "$FOLLOWUP_TEST_GATE/release" ]; do sleep 0.02; done
exit 7`))
	a := h.a
	old := time.Now().Add(-runTTL - time.Hour).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, old.Add(time.Second), "after", "Continued work.")
	checkinDelivered(t, a, "j1", old, transcript)
	session := a.sessionPath("session")
	contractFile(t, session, `{"last_step":1}`)
	queuePath := filepath.Join(a.state, "followups", "session.json")
	if err := a.writeFollowups("session", []followup{{Job: "j1", Agent: "specialist"}}); err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(a.state, "runs", "j1")
	work := filepath.Join(run, "followup.json")
	contractFile(t, work, fmt.Sprintf(`{"job":"j1","agent":"specialist","session":"session","delivered":%d}`, old.Unix()))
	lock := filepath.Join(a.state, "running", "session+specialist.followup.lock")
	if err := a.writeState(lock, runningLock{PID: os.Getpid(), Job: "j1"}); err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	var exit int
	var stderr strings.Builder
	go func() {
		defer close(finished)
		exit = a.run([]string{"followup", run}, nil, io.Discard, &stderr)
	}()
	t.Cleanup(func() {
		_ = os.WriteFile(release, nil, 0600)
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Error("follow-up did not stop after release")
		}
	})
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case <-finished:
			t.Fatalf("follow-up exited before judging: %d, %s", exit, &stderr)
		case <-deadline:
			t.Fatal("follow-up did not reach judgment")
		case <-ticker.C:
		}
	}
	for _, path := range []string{session, run, lock} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if unreadable {
		if err := os.Chmod(work, 0400); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(work, 0600) })
	}
	hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("other"))
	if len(h.calls) == 0 {
		t.Fatalf("expected the unrelated hook to start research: %v", h.calls)
	}
	if record, err := readRunningLock(lock); err != nil || record.PID != os.Getpid() || record.Job != "j1" {
		t.Fatalf("hook changed the live follow-up lock: %+v, %v", record, err)
	}
	worker := []string{"worker", filepath.Join(a.state, "runs", "worker")}
	hookRun(t, a, worker, nil)
	for _, path := range []string{work, session} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("live follow-up lost %s: %v", path, err)
		}
	}
	if queue, err := a.readFollowups("session"); err != nil || len(queue) != 0 {
		t.Fatalf("running worker left its job queued: %v, %v", queue, err)
	}
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 0 {
		t.Fatalf("worker expired a follow-up in an active session: %v", rows)
	}
	if _, err := os.Stat(filepath.Join(a.state, "contract-pending.json")); !os.IsNotExist(err) {
		t.Fatalf("worker left a pending publication for an active session: %v", err)
	}
	if unreadable {
		if err := os.Chmod(work, 0600); err != nil {
			t.Fatal(err)
		}
	}
	contractFile(t, release, "")
	select {
	case <-finished:
		if exit != 0 {
			t.Fatalf("follow-up exited %d: %s", exit, &stderr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("follow-up did not return after judgment")
	}
	if queue, err := a.readFollowups("session"); err != nil || len(queue) != 1 || queue[0].Job != "j1" || queue[0].Tries != 1 {
		t.Fatalf("follow-up did not retry: %v, %v", queue, err)
	}
	for range 2 {
		hookRun(t, a, worker, nil)
	}
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "j1" {
		t.Fatalf("expected one expiry for the idle retry: %v", rows)
	}
	for _, path := range []string{run, session, lock, queuePath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected cleanup to remove %s: %v", path, err)
		}
	}
}

func TestWorkerRetainsFollowupWithUncertainLiveness(t *testing.T) {
	for _, scenario := range []string{"lock directory", "work record", "lock record"} {
		t.Run(scenario, func(t *testing.T) {
			h := newHookHarness(t)
			a := h.a
			session := a.sessionPath("s")
			queue := filepath.Join(a.state, "followups", "s.json")
			run := filepath.Join(a.state, "runs", "j1")
			work := filepath.Join(run, "followup.json")
			lock := filepath.Join(a.state, "running", "s+.followup.lock")
			const queueData = `[{"job":"j1","agent":"research"}]`
			contractFile(t, session, `{"last_step":1}`)
			contractFile(t, queue, queueData)
			contractFile(t, work, `{"job":"j1","agent":"research","session":"s"}`)
			switch scenario {
			case "lock directory":
				contractFile(t, filepath.Dir(lock), "unreadable directory")
			case "work record":
				if err := a.writeState(lock, runningLock{PID: os.Getpid(), Job: "sibling"}); err != nil {
					t.Fatal(err)
				}
				contractFile(t, work, "{")
			case "lock record":
				contractFile(t, lock, "{")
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
			if scenario == "work record" {
				if _, err := os.Stat(run); !os.IsNotExist(err) {
					t.Fatalf("unowned run survived cleanup: %v", err)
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
			if scenario == "lock record" {
				hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("s"))
				if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 0 {
					t.Fatalf("hook expired work with an unknown slot owner: %v", rows)
				}
				if rows := hookEvents(t, a.state, "utility_attempt_started"); len(rows) != 0 {
					t.Fatalf("unknown slot incurred judge spend: %v", rows)
				}
			}
			if scenario == "work record" || scenario == "lock record" {
				if err := os.Chtimes(lock, old, old); err != nil {
					t.Fatal(err)
				}
				if scenario == "lock record" {
					t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "1")
					hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("other"))
				}
				hookRun(t, a, worker, nil)
				if _, err := os.Stat(run); !os.IsNotExist(err) {
					t.Fatalf("cleanup kept the run after the slot aged out: %v", err)
				}
				if scenario == "lock record" {
					if _, err := os.Stat(session); err != nil {
						t.Fatalf("cleanup lost activity for the recently resumed session: %v", err)
					}
				} else if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "j1" {
					t.Fatalf("expected expiry after the stale slot aged out: %v", rows)
				}
			}
		})
	}
}

func TestWorkerReclaimsDeadFollowupWithUnreadableLease(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires file write permissions")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(executable, "-test.run=^$")
	if err := child.Run(); err != nil {
		t.Fatal(err)
	}
	a := newHookHarness(t).a
	session := a.sessionPath("s")
	queue := filepath.Join(a.state, "followups", "s.json")
	run := filepath.Join(a.state, "runs", "j1")
	work := filepath.Join(run, "followup.json")
	slot := filepath.Join(a.state, "running", followupLock("s", "research"))
	contractFile(t, session, `{"last_step":1}`)
	contractFile(t, queue, `[{"job":"j1","agent":"research"}]`)
	contractFile(t, work, `{"job":"j1","agent":"research","session":"s"}`)
	if err := a.writeState(slot, runningLock{PID: child.Process.Pid, Job: "j1"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(work, 0400); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-runTTL - runningLockTTL() - time.Hour)
	for _, path := range []string{session, run, slot} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		hookRun(t, a, []string{"worker", filepath.Join(a.state, "runs", "cleanup")}, nil)
	}
	for _, path := range []string{run, session, queue} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("dead worker pinned %s: %v", path, err)
		}
	}
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "j1" {
		t.Fatalf("expected one expiry after the worker died: %v", rows)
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
			if pending, err := h.a.readFollowups("session"); err != nil || len(pending) != 0 {
				t.Fatalf("verdict left work queued: %v, %v", pending, err)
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
	if pending, err := h.a.readFollowups("session"); err != nil || len(pending) != 0 {
		t.Fatalf("completed review left work queued: %v, %v", pending, err)
	}
}

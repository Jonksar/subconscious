package subconscious

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"testing"
	"time"
)

func assertLearnedInterval(t *testing.T, a app, event, agent string, want int) {
	t.Helper()
	rows := hookEvents(t, a.state, event)
	if len(rows) != 1 {
		t.Fatalf("%s rows = %v", event, rows)
	}
	var learned map[string]int
	err := readJSON(filepath.Join(a.state, "intervals.json"), &learned)
	if want == 0 {
		if !os.IsNotExist(err) || rows[0]["interval"] != nil {
			t.Fatalf("unexpected interval update: %v, %v, %v", learned, rows, err)
		}
	} else if err != nil || learned[agent] != want || rows[0]["interval"] != float64(want) {
		t.Fatalf("learned = %v, rows = %v, error %v, want %d", learned, rows, err, want)
	}
}

func TestWorkerLearnsFromTurnsOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, stimulus, script, every string
		want                          int
	}{
		{"declined rounds up", "turns", `printf '%s' '{"woke":false,"repeats":false,"useful":false,"kind":"","claim":"","action":"","sources":[]}' > "$2"`, "51", 77},
		{"silent clamps high", "turns", `printf '%s' '{"woke":true,"repeats":false,"useful":false,"kind":"","claim":"","action":"","sources":[]}' > "$2"`, "800", 1000},
		{"failed", "turns", "exit 1", "50", 0},
		{"invalid answer", "turns", `printf 'not json' > "$2"`, "50", 0},
		{"timed out", "turns", "while :; do :; done", "50", 0},
		{"note awaits verdict", "turns", `printf '%s' '{"woke":true,"repeats":false,"useful":true,"kind":"premise","claim":"Found evidence.","action":"check the source.","sources":[]}' > "$2"`, "50", 0},
		{"word wake", "word", `printf '%s' '{"woke":false,"repeats":false,"useful":false,"kind":"","claim":"","action":"","sources":[]}' > "$2"`, "50", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workerEnv(t)
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_EVERY", tc.every)
			if tc.name == "timed out" {
				t.Setenv("SUBCONSCIOUS_TIMEOUT", "0.01")
			}
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, "while [ \"$1\" != \"-o\" ]; do shift; done\n"+tc.script))
			runDir := filepath.Join(h.a.state, "runs", "job")
			if err := os.MkdirAll(runDir, 0700); err != nil {
				t.Fatal(err)
			}
			j := job{ID: "job", Session: "s", Agent: "history", Stimulus: tc.stimulus, When: "Check prior work."}
			if err := writeJSON(filepath.Join(runDir, "job.json"), j); err != nil {
				t.Fatal(err)
			}
			hookRun(t, h.a, []string{"worker", runDir}, nil)
			assertLearnedInterval(t, h.a, "finished", "history", tc.want)
		})
	}
}

func TestRecordRecoversInterruptedIntervalUpdate(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprint(committed), func(t *testing.T) {
			h := newHookHarness(t)
			path := filepath.Join(h.a.state, "intervals.json")
			pending := filepath.Join(h.a.state, "intervals.pending.json")
			if err := writeJSON(path, map[string]int{"history": 50, "other": 70}); err != nil {
				t.Fatal(err)
			}
			if err := writeJSON(pending, map[string]any{"job": "job", "agent": "history", "interval": 75}); err != nil {
				t.Fatal(err)
			}
			want := 50
			if committed {
				checkinRows(t, filepath.Join(h.a.state, "ledger.jsonl"),
					map[string]any{"event": "finished", "job": "job", "agent": "history", "interval": 75})
				want = 75
			}
			var out bytes.Buffer
			if err := h.a.showRecord(&out, "history"); err != nil || !strings.Contains(out.String(), fmt.Sprintf("interval %d steps", want)) {
				t.Fatalf("record = %q, error %v, want interval %d", &out, err, want)
			}
			var learned map[string]int
			if err := readJSON(path, &learned); err != nil || learned["history"] != want || learned["other"] != 70 {
				t.Fatalf("learned = %v, error %v, want history=%d, other=70", learned, err, want)
			}
			if _, err := os.Stat(pending); !os.IsNotExist(err) {
				t.Fatalf("pending interval update remains: %v", err)
			}
		})
	}
}

func TestLedgerIntervalReadsRecoveryLedgerOnce(t *testing.T) {
	a := app{state: t.TempDir()}
	pending := intervalUpdate{Job: "job", Agent: "history", Interval: 75}
	if err := writeJSON(filepath.Join(a.state, "intervals.pending.json"), pending); err != nil {
		t.Fatal(err)
	}
	ledger := filepath.Join(a.state, "ledger.jsonl")
	mkfifo(t, ledger)
	done := make(chan error, 1)
	go func() {
		// Only the first read gets the snapshot. Later reads fail without blocking.
		writer, err := os.OpenFile(ledger, os.O_WRONLY, 0)
		if err != nil {
			done <- err
			return
		}
		defer writer.Close()
		if err := os.Remove(ledger); err != nil {
			done <- err
			return
		}
		if err := os.Mkdir(ledger, 0o700); err != nil {
			done <- err
			return
		}
		_, err = fmt.Fprintln(writer, `{"event":"reviewed","job":"job","agent":"history","interval":75}`)
		done <- err
	}()
	err := a.ledgerInterval(map[string]any{"event": "reviewed", "job": "job", "agent": "history"}, "history", "job", true)
	if writerErr := <-done; writerErr != nil {
		t.Fatal(writerErr)
	}
	if err != nil {
		t.Fatalf("interval recovery reread ledger: %v", err)
	}
	var learned intervals
	if err := readJSON(filepath.Join(a.state, "intervals.json"), &learned); err != nil || learned["history"] != 75 {
		t.Fatalf("recovered intervals = %v, error %v, want history=75", learned, err)
	}
}

func TestReadIntervalsWithoutRecoveryDoesNotReadLedger(t *testing.T) {
	a := app{state: t.TempDir()}
	if err := os.Mkdir(filepath.Join(a.state, "ledger.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := a.readIntervals(a.readLedger); err != nil {
		t.Fatalf("normal interval read opened ledger: %v", err)
	}
}

func TestHookDefersPendingCadenceRecoveryWithoutResettingCounters(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprint(committed), func(t *testing.T) {
			h := newHookHarness(t)
			dir := os.Getenv("SUBCONSCIOUS_AGENTS")
			writeAgentFile(t, dir, "history.md", "Read past decisions.")
			writeAgentFile(t, dir, "other.md", "Read failures.")
			if err := writeJSON(filepath.Join(h.a.state, intervalsFile), intervals{"history": 50, "other": 25}); err != nil {
				t.Fatal(err)
			}
			if err := writeJSON(filepath.Join(h.a.state, pendingIntervalsFile), intervalUpdate{Job: "prior", Agent: "history", Interval: 75}); err != nil {
				t.Fatal(err)
			}
			if committed {
				checkinRows(t, filepath.Join(h.a.state, "ledger.jsonl"), map[string]any{"event": "finished", "job": "prior", "agent": "history", "interval": 75})
			}
			state := sessionState{Turns: map[string]int{"history": 74, "other": 24}, Words: map[string]bool{}}
			if err := h.a.writeSession("s", state); err != nil {
				t.Fatal(err)
			}
			hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s"))
			state, err := h.a.readSession("s")
			if err != nil || state.Turns["history"] != 75 || state.Turns["other"] != 0 {
				t.Fatalf("pending update lost counters or delayed sibling: %#v, %v", state, err)
			}
			starts := hookEvents(t, h.a.state, "started")
			if len(starts) != 1 || starts[0]["agent"] != "other" {
				t.Fatalf("pending cadence starts = %v", starts)
			}
			if _, err := os.Stat(filepath.Join(h.a.state, "running", noteRecoveryLock)); err != nil {
				t.Fatalf("cadence recovery was not scheduled: %v", err)
			}
			hookRun(t, h.a, []string{"recover-notes", h.a.state}, nil)
			hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s"))
			starts = hookEvents(t, h.a.state, "started")
			want := 50.0
			if committed {
				want = 75
			}
			if len(starts) != 2 || starts[1]["agent"] != "history" || starts[1]["steps"] != want {
				t.Fatalf("reconciled cadence starts = %v, want history/%g", starts, want)
			}
			if _, err := os.Stat(filepath.Join(h.a.state, pendingIntervalsFile)); !os.IsNotExist(err) {
				t.Fatalf("pending interval remains after recovery: %v", err)
			}
		})
	}
}

func TestHooksDeferLedgerWorkWithBlockedLedger(t *testing.T) {
	for _, via := range []string{"prompt", "tool"} {
		t.Run(via, func(t *testing.T) {
			h := newHookHarness(t)
			writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "history.md", "Read decisions.")
			if err := writeJSON(filepath.Join(h.a.state, pendingIntervalsFile), intervalUpdate{Job: "prior", Agent: "history", Interval: 75}); err != nil {
				t.Fatal(err)
			}
			path := hookPlant(t, h.a.state, "s", "stale", noteTTL+time.Minute)
			oldPath := hookPlant(t, h.a.state, "old-session", "old", noteTTL+time.Minute)
			old := time.Now().Add(-noteTTL - time.Minute)
			for _, notePath := range []string{path, oldPath} {
				var note noteRecord
				if err := readJSON(notePath, &note); err != nil {
					t.Fatal(err)
				}
				note.Agent, note.Stimulus = "history", "turns"
				if err := writeJSON(notePath, note); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chtimes(oldPath, old, old); err != nil {
				t.Fatal(err)
			}
			ledger := filepath.Join(h.a.state, "ledger.jsonl")
			mkfifo(t, ledger)
			pipe, err := os.OpenFile(ledger, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer pipe.Close()
			done := make(chan string, 1)
			go func() {
				var out, stderr bytes.Buffer
				h.a.runHook(via, strings.NewReader(`{"session_id":"s","prompt":"OK"}`), &out, &stderr)
				done <- out.String() + stderr.String()
			}()
			select {
			case output := <-done:
				if output != "" {
					t.Fatalf("deferred hook output = %q", output)
				}
			case <-time.After(time.Second):
				if err := os.Rename(ledger, ledger+".blocked"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(ledger, nil, 0600); err != nil {
					t.Fatal(err)
				}
				pipe.Close()
				<-done
				t.Fatal("hook read the blocked ledger")
			}
			if _, err := os.Stat(filepath.Join(h.a.state, "running", noteRecoveryLock)); err != nil {
				t.Fatalf("ledger work was not scheduled: %v", err)
			}
			for _, notePath := range []string{path, oldPath} {
				if _, err := os.Stat(notePath); err != nil {
					t.Fatalf("hook removed note before deferred expiration: %v", err)
				}
			}
			if _, err := os.Stat(filepath.Join(h.a.state, pendingIntervalsFile)); err != nil {
				t.Fatalf("hook discarded pending interval: %v", err)
			}
		})
	}
}

func TestExpiredTurnsNoteWidensInterval(t *testing.T) {
	for _, prune := range []bool{false, true} {
		t.Run(fmt.Sprint(prune), func(t *testing.T) {
			h := newHookHarness(t)
			session := "s"
			if prune {
				session = "old-session"
			}
			path := hookPlant(t, h.a.state, session, "job", noteTTL+time.Minute)
			var note noteRecord
			if err := readJSON(path, &note); err != nil {
				t.Fatal(err)
			}
			note.Agent, note.Stimulus, note.Steps = "history", "turns", 50
			if err := writeJSON(path, note); err != nil {
				t.Fatal(err)
			}
			if prune {
				old := time.Now().Add(-noteTTL - time.Minute)
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
			}
			hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s"))
			if events := hookEvents(t, h.a.state, "expired"); len(events) != 0 {
				t.Fatalf("hook expired note synchronously: %v", events)
			}
			hookRun(t, h.a, []string{"recover-notes", h.a.state}, nil)
			hookRun(t, h.a, []string{"recover-notes", h.a.state}, nil)
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("expired note remains after recovery: %v", err)
			}
			assertLearnedInterval(t, h.a, "expired", "history", 75)
		})
	}
}

func TestTurnsVerdictAdjustsIntervalOnce(t *testing.T) {
	for _, tc := range []struct {
		answer verdict
		start  string
		prior  int
		want   int
	}{
		{verdict{Verdict: "used"}, "51", 0, 38},
		{verdict{Verdict: "used"}, "30", 0, 25},
		{verdict{Verdict: "used"}, "10", 0, 25},
		{verdict{Verdict: "used"}, "24", 0, 25},
		{verdict{Verdict: "ignored", Cause: "off-topic"}, "10", 0, 38},
		{verdict{Verdict: "used"}, "50", 75, 56},
		{verdict{Verdict: "used"}, "50", 10, 25},
		{verdict{Verdict: "used"}, "50", 2000, 750},
		{verdict{Verdict: "ignored", Cause: "off-topic"}, "2000", 0, 1000},
		{verdict{Verdict: "ignored", Cause: "off-topic"}, "50", 0, 75},
		{verdict{Verdict: "ignored", Cause: "late"}, "50", 0, 0},
		{verdict{Verdict: "unclear"}, "50", 0, 0},
	} {
		t.Run(fmt.Sprintf("%s/%s/%s/%d", tc.answer.Verdict, tc.answer.Cause, tc.start, tc.prior), func(t *testing.T) {
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_EVERY", tc.start)
			if tc.prior != 0 {
				if err := writeJSON(filepath.Join(h.a.state, "intervals.json"), map[string]int{"history": tc.prior}); err != nil {
					t.Fatal(err)
				}
			}
			start := ledgerRow{Job: "job", Agent: "history", Stimulus: "turns"}
			if err := h.a.saveVerdict(start, "history", "followup", tc.answer); err != nil {
				t.Fatal(err)
			}
			assertLearnedInterval(t, h.a, "reviewed", "history", tc.want)
			if tc.want == 0 {
				return
			}
			if err := h.a.saveVerdict(start, "history", "review", verdict{Verdict: "ignored", Cause: "off-topic"}); err != nil {
				t.Fatal(err)
			}
			rows := hookEvents(t, h.a.state, "reviewed")
			for _, row := range rows[1:] {
				if row["interval"] != nil {
					t.Fatalf("repeated review adjusted interval: %v", rows)
				}
			}
			var learned map[string]int
			if err := readJSON(filepath.Join(h.a.state, "intervals.json"), &learned); err != nil || learned["history"] != tc.want {
				t.Fatalf("after repeated review learned = %v, error %v, want %d", learned, err, tc.want)
			}
		})
	}
}

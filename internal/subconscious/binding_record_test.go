package subconscious

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBindingRecordStatsAndPersistence(t *testing.T) {
	dir := testAgentsDir(t)
	writeAgentFile(t, dir, "history.md", "Look for past work.")
	a := app{state: t.TempDir()}
	recent := nowSeconds() - time.Hour.Seconds()
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"at": recent, "event": "started", "job": "folded", "agent": "history", "group": "group"},
		map[string]any{"at": recent, "event": "finished", "job": "folded", "agent": "history", "useful": true, "note": "The duplicate."},
		map[string]any{"at": recent, "event": "merged", "job": "folded", "agent": "history", "into": "kept"},
		map[string]any{"at": recent, "event": "reviewed", "job": "folded", "agent": "history", "verdict": "used"},
		map[string]any{"at": recent, "event": "bound", "group": "group", "kept": 2, "merged": 1, "conflicts": 1},
		map[string]any{"at": recent, "event": "bind-failed", "group": "failed"},
		map[string]any{"at": recent - 8*86400, "event": "bound", "group": "old", "kept": 2, "merged": 3, "conflicts": 2},
		map[string]any{"at": recent - 8*86400, "event": "bind-failed", "group": "old-failed"},
	)
	record := hookRun(t, a, []string{"record", "history"}, nil)
	if !strings.HasPrefix(record, "history, probation 0/20\n") || !strings.Contains(record, "notes 1, delivered 0, merged 1, used 0") {
		t.Fatalf("record = %q", record)
	}
	stats := hookRun(t, a, []string{"stats"}, nil)
	if !strings.Contains(stats, "Binding: 1 groups bound, 1 notes merged, 1 conflicts, 1 failed\n") {
		t.Fatalf("stats = %q", stats)
	}
}

func TestMergedVerdictDoesNotTriggerRetirement(t *testing.T) {
	rows := make([]ledgerRow, probationVerdicts)
	for i := range rows {
		rows[i] = ledgerRow{Event: "reviewed", Agent: "history", Verdict: "ignored"}
	}
	rows = append(rows, ledgerRow{Event: "merged", Job: "folded"}, ledgerRow{
		Event: "reviewed", Job: "folded", Agent: "history", Verdict: "ignored", RetireCheck: true,
	})
	if status := mindStatuses(rows)["history"]; status.isRetired() || status.settled != probationVerdicts {
		t.Fatalf("merged review changed mind status: %+v", status)
	}
}

// The hook leaves a stale note for the recovery worker, which owns expiry and
// interval widening (TestExpiredTurnsNoteWidensInterval).
func TestHookLeavesExpiredTurnsNoteForRecoveryWithoutReadingLedger(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read the write-only ledger")
	}
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS", "off")
	t.Setenv("SUBCONSCIOUS_EVERY", "50")
	ledger := filepath.Join(h.a.state, "ledger.jsonl")
	if err := os.WriteFile(ledger, nil, 0200); err != nil {
		t.Fatal(err)
	}
	path := hookPlant(t, h.a.state, "session", "expired", noteTTL+time.Minute)
	var note noteRecord
	if err := readJSON(path, &note); err != nil {
		t.Fatal(err)
	}
	note.Stimulus = "turns"
	if err := writeJSON(path, note); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(ledger); !os.IsPermission(err) {
		t.Fatalf("ledger is readable: %v", err)
	}
	if output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("session")); output != "" {
		t.Fatalf("hook delivered expired note: %s", output)
	}
	if err := os.Chmod(ledger, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stale note left for recovery: %v", err)
	}
	if data, err := os.ReadFile(ledger); err != nil || len(data) != 0 {
		t.Fatalf("hook wrote the ledger: %q, %v", data, err)
	}
}

func TestFollowupJudgesOwnNoteInBoundMessage(t *testing.T) {
	dir := checkinJudge(t, `{"verdict":"used","cause":"","evidence":"Applied the fix.","reason":"acted on the note"}`)
	a := app{state: t.TempDir()}
	at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, at.Add(time.Second), "after", "Applied the fix.")
	checkinDelivered(t, a, "kept", at, transcript)
	const message = "Subconscious note (research, premise)\ndelivered research finding\nanother kept finding"
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"at": float64(at.Unix()), "event": "delivered", "job": "kept", "message": message},
		map[string]any{"event": "started", "job": "folded", "agent": "history", "transcript": transcript},
		map[string]any{"event": "finished", "job": "folded", "note": "The duplicate."},
		map[string]any{"event": "merged", "job": "folded", "agent": "history", "into": "kept"},
	)
	for _, id := range []string{"folded", "kept"} {
		runDir := filepath.Join(a.state, "runs", id)
		if err := os.MkdirAll(runDir, 0700); err != nil {
			t.Fatal(err)
		}
		work := followupWork{followup{Job: id, Agent: "research", Delivered: float64(at.Unix())}, "session"}
		if err := writeJSON(filepath.Join(runDir, "followup.json"), work); err != nil {
			t.Fatal(err)
		}
		if err := a.runFollowup(runDir); err != nil {
			t.Fatal(err)
		}
		if id == "folded" {
			if _, err := os.Stat(filepath.Join(dir, "task")); !os.IsNotExist(err) {
				t.Fatalf("merged note reached a judge: %v", err)
			}
		}
	}
	task := workerRead(t, filepath.Join(dir, "task"))
	for _, text := range []string{"## The note\ndelivered research finding\n\n", message} {
		if !strings.Contains(task, text) {
			t.Errorf("judge task missing %q in %q", text, task)
		}
	}
	if err := a.reviewNotes(io.Discard); err != nil {
		t.Fatal(err)
	}
	if rows := hookEvents(t, a.state, "reviewed"); len(rows) != 1 || rows[0]["job"] != "kept" {
		t.Fatalf("reviews = %v", rows)
	}
}

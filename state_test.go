package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStatePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, tc := range []struct{ value, want string }{
		{"", ""},
		{"~", home},
		{"~/state", filepath.Join(home, "state")},
		{"~root", ""},
		{"~root/state", ""},
		{filepath.Join(home, "absolute"), filepath.Join(home, "absolute")},
		{"relative/state", ""},
	} {
		want := tc.want
		if want == "" {
			var err error
			want, err = filepath.Abs(tc.value)
			if err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("SUBCONSCIOUS_STATE", tc.value)
		got, err := statePath()
		if err != nil || got != want {
			t.Fatalf("statePath(%q) = %q, %v, want %q", tc.value, got, err, want)
		}
	}
}

func TestHookDailyCapIncludesStartsBeyondLedgerTail(t *testing.T) {
	for _, reached := range []bool{false, true} {
		h := newHookHarness(t)
		t.Setenv("SUBCONSCIOUS_MAX_PER_DAY", "2")
		yesterday := time.Now().AddDate(0, 0, -1)
		records := []map[string]any{
			{"event": "started", "job": "yesterday", "at": float64(yesterday.Unix())},
			{"event": "started", "job": "earlier"},
			{"event": "finished", "job": "earlier", "note": strings.Repeat("x", 300_000)},
		}
		if reached {
			records = append(records, map[string]any{"event": "started", "job": "later"})
		}
		for _, record := range records {
			if err := h.a.ledger(record); err != nil {
				t.Fatal(err)
			}
		}
		file, err := os.OpenFile(filepath.Join(h.a.state, "ledger.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteString("null\n[]\ninvalid json\n"); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
		runs, err := os.ReadDir(filepath.Join(h.a.state, "runs"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		want := 1
		if reached {
			want = 0
		}
		if len(runs) != want {
			t.Fatalf("daily cap reached %v: persisted %d new runs; want %d", reached, len(runs), want)
		}
	}
}

func TestLogReadsExistingLedgerAndShowsExpiredNotes(t *testing.T) {
	a := app{state: t.TempDir()}
	old := time.Now().Add(-noteTTL - time.Minute)
	records := []map[string]any{
		{"at": float64(old.Unix()), "event": "finished", "job": "old", "useful": true, "seconds": 1.25, "exit": 0, "note": "old note"},
		{"event": "finished", "job": "aged", "session": "s1", "useful": true, "seconds": 1.5, "exit": 0, "note": "aged note"},
		{"event": "finished", "job": "fresh", "useful": true, "seconds": 2.5, "exit": 0, "note": "fresh note"},
		{"event": "finished", "job": "gone", "useful": true, "seconds": 1.5, "exit": 0, "note": "pruned note"},
		{"event": "expired", "job": "gone"},
		{"event": "finished", "job": "sent", "useful": true, "seconds": 2.5, "exit": 0, "note": "delivered note"},
		{"event": "delivered", "job": "sent", "via": "tool"},
		{"event": "finished", "job": "miss", "useful": false, "seconds": 2.5, "exit": 0, "note": "weak hunch"},
		{"event": "finished", "job": "fail", "useful": false, "seconds": 2.5, "exit": "timeout", "note": ""},
	}
	for _, record := range records {
		if err := a.ledger(record); err != nil {
			t.Fatal(err)
		}
	}
	hookPlant(t, a.state, "s1", "aged", noteTTL+time.Minute)
	var out, stderr bytes.Buffer
	if code := a.run([]string{"log"}, strings.NewReader(""), &out, &stderr); code != 0 {
		t.Fatalf("log exit %d: %s", code, &stderr)
	}
	for _, want := range []string{
		"expired          old note", "expired          pruned note", "expired          aged note",
		"note waiting     fresh note", "sent via tool    delivered note",
		"nothing          weak hunch", "failed (timeout)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, &out)
		}
	}
	out.Reset()
	a.run([]string{"log", "-n", "1"}, strings.NewReader(""), &out, &stderr)
	if strings.Count(out.String(), "\n") != 1 || !strings.Contains(out.String(), "failed (timeout)") {
		t.Fatalf("log -n 1 = %q", &out)
	}
	out.Reset()
	if code := a.run([]string{"log", "-n", "0"}, strings.NewReader(""), &out, &stderr); code != 0 || strings.Count(out.String(), "\n") != 7 {
		t.Fatalf("log -n 0 exit %d: %q", code, &out)
	}
}

func TestLogRejectsNegativeCounts(t *testing.T) {
	a := app{state: t.TempDir()}
	for _, args := range [][]string{{"log", "-n", "-1"}, {"log", "-n=-1"}, {"log", "-n-1"}} {
		var out, stderr bytes.Buffer
		if code := a.run(args, strings.NewReader(""), &out, &stderr); code != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), usage) {
			t.Fatalf("%v exited %d, stdout %q, stderr %q", args, code, &out, &stderr)
		}
	}
}

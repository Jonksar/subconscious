package main

import (
	"bytes"
	"fmt"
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

func TestDailyCapReadsOnlyLedgerTail(t *testing.T) {
	a := app{state: t.TempDir()}
	started := fmt.Appendf(nil, "{\"event\":\"started\",\"at\":%f}\n", nowSeconds())
	padding := bytes.Repeat([]byte(" "), ledgerTail)
	data := bytes.Join([][]byte{started, padding, []byte("\nnull\n[]\n"), started}, nil)
	if err := os.WriteFile(filepath.Join(a.state, "ledger.jsonl"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if got := a.startedToday(); got != 1 {
		t.Fatalf("startedToday = %d, want one start from the tail", got)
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
}

package subconscious

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStatePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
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

func TestLogReadsExistingLedgerAndShowsExpiredNotes(t *testing.T) {
	a := app{state: t.TempDir()}
	old := time.Now().Add(-noteTTL - time.Minute)
	records := []map[string]any{
		{"at": float64(old.Unix()), "event": "finished", "job": "old", "useful": true, "seconds": 1.25, "exit": 0, "note": "old note"},
		{"event": "finished", "job": "aged", "session": "s1", "useful": true, "seconds": 1.5, "exit": 0, "note": "aged note"},
		{"event": "finished", "job": "fresh", "useful": true, "seconds": 2.5, "exit": 0, "note": "fresh note"},
		{"event": "finished", "job": "gone", "useful": true, "seconds": 1.5, "exit": 0, "note": "pruned note"},
		{"event": "expired", "job": "gone"},
		{"event": "finished", "job": "sent", "agent": "history", "useful": true, "seconds": 2.5, "exit": 0, "note": "delivered note"},
		{"event": "delivered", "job": "sent", "agent": "history", "via": "tool"},
		{"event": "finished", "job": "miss", "useful": false, "seconds": 2.5, "exit": 0, "note": "weak hunch"},
		{"event": "finished", "job": "fail", "useful": false, "seconds": 2.5, "exit": "timeout", "note": ""},
	}
	for _, record := range records {
		if _, ok := record["at"]; !ok {
			record["at"] = nowSeconds()
		}
	}
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), records...)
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
	for _, unwanted := range []string{"research", "history"} {
		if strings.Contains(out.String(), unwanted) {
			t.Errorf("log contains agent column %q:\n%s", unwanted, &out)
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

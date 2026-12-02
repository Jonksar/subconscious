package subconscious

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResearchCLIPreservesOutputWhenMeteringCannotAppend(t *testing.T) {
	for _, phase := range []string{"start", "finish"} {
		t.Run(phase, func(t *testing.T) {
			workerEnv(t)
			a := app{state: t.TempDir()}
			ledger := filepath.Join(a.state, "ledger.jsonl")
			if err := os.WriteFile(ledger, nil, 0600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(ledger, 0600) })
			t.Setenv("METER_LEDGER", ledger)
			if phase == "start" {
				if err := os.Chmod(ledger, 0400); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$#" -gt 0 ]; do
  case "$1" in -o) output=$2; shift;; esac
  shift
done
cat >/dev/null
chmod 0400 "$METER_LEDGER"
printf '%s' '{"useful":true,"note":"Preserved research finding.","sources":[]}' > "$output"`))
			var out, stderr bytes.Buffer
			if code := a.run([]string{"research", "Investigate cache expiry behavior."}, nil, &out, &stderr); code != 0 {
				t.Fatalf("exit %d: %s", code, &stderr)
			}
			if !strings.Contains(out.String(), "Preserved research finding.") || !strings.Contains(stderr.String(), "metering") {
				t.Fatalf("stdout %q, stderr %q", &out, &stderr)
			}
		})
	}
}

func TestReviewContinuesAfterMeteringStartCannotAppend(t *testing.T) {
	a := app{state: t.TempDir()}
	at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, at.Add(time.Second), "one", "Continued work.")
	checkinDelivered(t, a, "first", at, transcript)
	checkinDelivered(t, a, "second", at, transcript)
	ledger := filepath.Join(a.state, "ledger.jsonl")
	t.Cleanup(func() { _ = os.Chmod(ledger, 0600) })
	workerEnv(t)
	t.Setenv("METER_LEDGER", ledger)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$#" -gt 0 ]; do
  case "$1" in -o) output=$2; shift;; esac
  shift
done
cat >/dev/null
chmod 0600 "$METER_LEDGER"
printf '%s' '{"verdict":"unclear","reason":"Continued without enough evidence."}' > "$output"`))
	if err := os.Chmod(ledger, 0400); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if code := a.run([]string{"review"}, nil, &out, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	if strings.Count(out.String(), "unclear") != 2 || !strings.Contains(stderr.String(), "metering") || len(hookEvents(t, a.state, "reviewed")) != 2 {
		t.Fatalf("review output %q, stderr %q", &out, &stderr)
	}
}

func TestFollowupRetriesWhenJudgeAndMeteringFail(t *testing.T) {
	for _, phase := range []string{"start", "finish"} {
		t.Run(phase, func(t *testing.T) {
			h := newHookHarness(t)
			workerEnv(t)
			at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
			transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
			checkinTranscript(t, transcript, at.Add(time.Second), "one", "Continued work.")
			checkinDelivered(t, h.a, "job", at, transcript)
			dir := filepath.Join(h.a.state, "runs", "job")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			work := followupWork{followup{Job: "job", Agent: "research", Delivered: float64(at.Unix())}, "session"}
			if err := writeJSON(filepath.Join(dir, "followup.json"), work); err != nil {
				t.Fatal(err)
			}
			ledger := filepath.Join(h.a.state, "ledger.jsonl")
			t.Cleanup(func() { _ = os.Chmod(ledger, 0600) })
			t.Setenv("METER_LEDGER", ledger)
			if phase == "start" {
				if err := os.Chmod(ledger, 0400); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, "cat >/dev/null\nchmod 0400 \"$METER_LEDGER\"\nexit 7"))
			var out, stderr bytes.Buffer
			if code := h.a.run([]string{"followup", dir}, nil, &out, &stderr); code != 0 || stderr.Len() != 0 {
				t.Fatalf("exit %d: %s", code, &stderr)
			}
			pending, err := h.a.readFollowups("session")
			if err != nil || len(pending) != 1 || pending[0].Tries != 1 {
				t.Fatalf("retry queue = %+v, error %v", pending, err)
			}
		})
	}
}

func TestReviewContinuesAfterJudgeAndMeteringFinishFail(t *testing.T) {
	a := app{state: t.TempDir()}
	workerEnv(t)
	at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, at.Add(time.Second), "one", "Continued work.")
	checkinDelivered(t, a, "first", at, transcript)
	checkinDelivered(t, a, "second", at, transcript)
	ledger := filepath.Join(a.state, "ledger.jsonl")
	t.Cleanup(func() { _ = os.Chmod(ledger, 0600) })
	t.Setenv("METER_LEDGER", ledger)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, "cat >/dev/null\nchmod 0400 \"$METER_LEDGER\"\nexit 7"))
	var out, stderr bytes.Buffer
	if code := a.run([]string{"review"}, nil, &out, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	if out.String() != "first failed\nsecond failed\n" || !strings.Contains(stderr.String(), "metering") {
		t.Fatalf("review output %q, stderr %q", &out, &stderr)
	}
}

func TestTuneCLIPreservesProposalWhenMeteringCannotAppend(t *testing.T) {
	a, path := tuneFixture(t, 10)
	ledger := filepath.Join(a.state, "ledger.jsonl")
	if err := os.Chmod(ledger, 0400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ledger, 0600) })
	a.tuneCommand = func(_, _ string) ([]byte, error) {
		return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n- Narrowed using row 0.\n"), nil
	}
	var out, stderr bytes.Buffer
	if code := a.run([]string{"tune", "cache"}, nil, &out, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	if !strings.Contains(out.String(), "+words: cache\n") || !strings.Contains(stderr.String(), "metering") || workerRead(t, path) != tuneOriginal {
		t.Fatalf("tune output %q, stderr %q", &out, &stderr)
	}
}

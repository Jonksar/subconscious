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
printf '%s' '{"repeats":false,"useful":true,"kind":"existing-work","claim":"Preserved research finding.","action":"reuse it","sources":[]}' > "$output"`))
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
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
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
	rows, err := a.readLedger()
	if err != nil {
		t.Fatal(err)
	}
	if got := measureUtility(rows, "api").Population; got.Calls != 4 || got.UnknownCalls != 4 || got.Net != nil {
		t.Fatalf("review accounting = %+v", got)
	}
}

func TestMeteringFinishWithoutStartCountsOnce(t *testing.T) {
	a := app{state: t.TempDir()}
	version := agentVersion{Agent: "research", ID: "research-version"}
	finish := map[string]any{"event": "utility_attempt_finished", "attempt_id": "orphan", "agent_version": version,
		"priced_calls": []pricedCall{{USD: usdPtr(.25), Rate: &priceRate{Basis: "api"}}, {}}}
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), finish, finish)
	rows, err := a.readLedger()
	if err != nil {
		t.Fatal(err)
	}
	report := measureUtility(rows, "api")
	for _, got := range []utilityTotals{report.Population, report.Versions[version.ID].utilityTotals, *report.Cohorts["unassigned"]} {
		if got.Calls != 2 || got.UnknownCalls != 1 || !near(got.PricedUSD, .25) || !near(got.KnownNet, -.25) || got.Net != nil {
			t.Fatalf("orphan accounting = %+v", got)
		}
	}
}

func TestFollowupRetriesWhenJudgeAndMeteringFail(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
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
			reserveFollowup(t, h.a, "session", "research", "job")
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
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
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

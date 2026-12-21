package subconscious

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func checkinRows(t *testing.T, path string, rows ...map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, row := range rows {
		if err := json.NewEncoder(file).Encode(row); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStatsReportsWindowedOutcomesAndMeasuredUsage(t *testing.T) {
	testAgentsDir(t)
	a := app{state: t.TempDir()}
	path := filepath.Join(a.state, "ledger.jsonl")
	recent := float64(time.Now().Add(-24 * time.Hour).Unix())
	old := float64(time.Now().Add(-8 * 24 * time.Hour).Unix())
	for i := 0; i < 6; i++ {
		stimulus := []string{"word", "turns", "", "", "", ""}[i]
		checkinRows(t, path, map[string]any{"at": recent, "event": "started", "job": fmt.Sprint(i), "stimulus": stimulus})
	}
	for i, seconds := range []int{10, 20, 30, 40} {
		row := map[string]any{"at": recent, "event": "finished", "job": fmt.Sprint(i), "seconds": seconds}
		if i < 2 {
			row["input_tokens"], row["cached_input_tokens"] = []int{100, 300}[i], []int{25, 175}[i]
		}
		checkinRows(t, path, row)
		via := "tool"
		if i == 3 {
			via = "prompt"
		}
		checkinRows(t, path, map[string]any{"at": recent, "event": "delivered", "job": fmt.Sprint(i), "via": via})
	}
	for i, verdict := range []string{"used", "ignored", "unclear"} {
		by := []string{"followup", "review", ""}[i]
		checkinRows(t, path, map[string]any{"at": recent, "event": "reviewed", "job": fmt.Sprint(i), "verdict": verdict, "by": by})
	}
	checkinRows(t, path,
		map[string]any{"at": recent, "event": "finished", "job": "4", "woke": false},
		map[string]any{"at": recent, "event": "expired", "job": "expired"},
		map[string]any{"at": old, "event": "started", "job": "old"},
		map[string]any{"at": old, "event": "finished", "job": "old", "seconds": 100, "input_tokens": 1000},
		map[string]any{"at": old, "event": "delivered", "job": "old", "via": "prompt"},
	)
	want := "Runs: 6\nNotes sent: 4 (66.7%)\nMedian research seconds: 25.0\n" +
		"Input tokens: 400 total, 200.0 per run (50.0% cached; 2 measured runs)\n" +
		"Delivery: 3 tool, 1 prompt\nExpired notes: 1\nReviews: 1 used, 1 ignored, 1 unclear, 1 not reviewed\n" +
		"Wakes: 4 prompt, 1 word, 1 turns\nDeclined: 1 (20.0%)\n" +
		"Verdicts by follow-up: 1 used, 0 ignored, 0 unclear\nVerdicts by review: 0 used, 1 ignored, 1 unclear\n" +
		"Sub-minds: 0 valued, 4 not yet valued, 0 retired\nBinding: 0 groups bound, 0 notes merged, 0 conflicts, 0 failed\n"
	if got := hookRun(t, a, []string{"stats"}, nil); got != want {
		t.Fatalf("stats = %q, want %q", got, want)
	}
}

func TestStatsCountsEventsInTheirOwnWindow(t *testing.T) {
	a := app{state: t.TempDir()}
	old := float64(time.Now().Add(-10 * 24 * time.Hour).Unix())
	recent := float64(time.Now().Add(-time.Hour).Unix())
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"at": old, "event": "started", "job": "crossing"},
		map[string]any{"at": recent, "event": "delivered", "job": "crossing", "via": "prompt"},
	)
	got := hookRun(t, a, []string{"stats"}, nil)
	for _, want := range []string{"Runs: 0\n", "Notes sent: 1 (0.0%)\n", "Median research seconds: 0.0\n", "Input tokens: 0 total, 0.0 per run (0.0% cached; 0 measured runs)\n", "Reviews: 0 used, 0 ignored, 0 unclear, 1 not reviewed\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("stats %q lacks %q", got, want)
		}
	}
}

func TestStatsAggregatesAgentsIncludingLegacyRows(t *testing.T) {
	testAgentsDir(t)
	a := app{state: t.TempDir()}
	recent := float64(time.Now().Add(-time.Hour).Unix())
	old := recent - 8*86400
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"at": recent, "event": "started", "job": "legacy"},
		map[string]any{"at": recent, "event": "delivered", "job": "legacy", "via": "tool"},
		map[string]any{"at": recent, "event": "started", "job": "custom", "agent": "history"},
		map[string]any{"at": old, "event": "started", "job": "crossing", "agent": "history"},
		map[string]any{"at": recent, "event": "delivered", "job": "crossing", "agent": "history", "via": "prompt"},
		map[string]any{"at": old, "event": "started", "job": "outside", "agent": "outside"},
	)
	want := "Runs: 2\nNotes sent: 2 (50.0%)\nMedian research seconds: 0.0\n" +
		"Input tokens: 0 total, 0.0 per run (0.0% cached; 0 measured runs)\n" +
		"Delivery: 1 tool, 1 prompt\nExpired notes: 0\nReviews: 0 used, 0 ignored, 0 unclear, 2 not reviewed\n" +
		"Wakes: 2 prompt, 0 word, 0 turns\nDeclined: 0 (0.0%)\n" +
		"Verdicts by follow-up: 0 used, 0 ignored, 0 unclear\nVerdicts by review: 0 used, 0 ignored, 0 unclear\n" +
		"Sub-minds: 0 valued, 4 not yet valued, 0 retired\nBinding: 0 groups bound, 0 notes merged, 0 conflicts, 0 failed\n"
	got := hookRun(t, a, []string{"stats"}, nil)
	if got != want {
		t.Fatalf("stats = %q, want %q", got, want)
	}
}

func TestStatsRatesOnlyRunsStartedInWindow(t *testing.T) {
	testAgentsDir(t)
	for _, tc := range []struct {
		name            string
		runs, delivered int
		rate            string
	}{
		{"all delivered", 1, 1, "100.0"},
		{"partly delivered", 2, 1, "50.0"},
		{"silent", 1, 0, "0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := app{state: t.TempDir()}
			path := filepath.Join(a.state, "ledger.jsonl")
			cutoff := time.Now().Add(-7 * 24 * time.Hour)
			before := float64(cutoff.Add(-time.Minute).Unix())
			after := float64(cutoff.Add(time.Minute).Unix())
			for i := 0; i < 2; i++ {
				checkinRows(t, path,
					map[string]any{"at": before, "event": "started", "job": fmt.Sprint("old-", i)},
					map[string]any{"at": after, "event": "delivered", "job": fmt.Sprint("old-", i), "via": "prompt"},
				)
			}
			for i := 0; i < tc.runs; i++ {
				checkinRows(t, path, map[string]any{"at": after, "event": "started", "job": fmt.Sprint(i)})
				if i < tc.delivered {
					checkinRows(t, path, map[string]any{"at": after, "event": "delivered", "job": fmt.Sprint(i), "via": "tool"})
				}
			}
			want := fmt.Sprintf("Runs: %d\nNotes sent: %d (%s%%)\nMedian research seconds: 0.0\n"+
				"Input tokens: 0 total, 0.0 per run (0.0%% cached; 0 measured runs)\n"+
				"Delivery: %d tool, 2 prompt\nExpired notes: 0\nReviews: 0 used, 0 ignored, 0 unclear, %d not reviewed\n"+
				"Wakes: %d prompt, 0 word, 0 turns\nDeclined: 0 (0.0%%)\n"+
				"Verdicts by follow-up: 0 used, 0 ignored, 0 unclear\nVerdicts by review: 0 used, 0 ignored, 0 unclear\n"+
				"Sub-minds: 0 valued, 4 not yet valued, 0 retired\nBinding: 0 groups bound, 0 notes merged, 0 conflicts, 0 failed\n",
				tc.runs, 2+tc.delivered, tc.rate, tc.delivered, 2+tc.delivered, tc.runs)
			if got := hookRun(t, a, []string{"stats"}, nil); got != want {
				t.Fatalf("stats = %q, want %q", got, want)
			}
		})
	}
}

func TestStatsIncludesMeasuredZeroTokenRuns(t *testing.T) {
	a := app{state: t.TempDir()}
	at := float64(time.Now().Add(-time.Hour).Unix())
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"at": at, "event": "finished", "job": "legacy", "seconds": 10},
		map[string]any{"at": at, "event": "finished", "job": "measured", "seconds": 30, "input_tokens": 0, "cached_input_tokens": 0},
		map[string]any{"at": at, "event": "finished", "job": "nonzero", "seconds": 90, "input_tokens": 100, "cached_input_tokens": 10},
	)
	got := hookRun(t, a, []string{"stats"}, nil)
	for _, want := range []string{"Median research seconds: 30.0\n", "Input tokens: 100 total, 50.0 per run (10.0% cached; 2 measured runs)\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("stats %q lacks %q", got, want)
		}
	}
}

func TestCheckinCommandsRejectExtraArguments(t *testing.T) {
	workerEnv(t)
	marker := filepath.Join(t.TempDir(), "started")
	t.Setenv("CHECKIN_STARTED", marker)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `touch "$CHECKIN_STARTED"; exit 7`))
	for _, args := range [][]string{
		{"stats", "--days", "7"}, {"stats", "--days=7"}, {"stats", "--days"}, {"stats", "--limit", "1"}, {"stats", "extra"},
		{"review", "--days", "7"}, {"review", "--days=7"}, {"review", "--limit", "20"}, {"review", "--limit=20"},
		{"review", "--limit", "0"}, {"review", "--unknown"}, {"review", "extra"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			a := app{state: t.TempDir()}
			var out, stderr bytes.Buffer
			if code := a.run(args, strings.NewReader(""), &out, &stderr); code != 2 || out.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, &out, &stderr)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("Codex ran for extra arguments: %v", err)
			}
			if entries, err := os.ReadDir(a.state); err != nil || len(entries) != 0 {
				t.Fatalf("checkin wrote state: %v, %v", entries, err)
			}
		})
	}
}

func checkinTranscript(t *testing.T, path string, at time.Time, id string, content any) {
	t.Helper()
	message := map[string]any{"content": content}
	if id != "" {
		message["id"] = id
	}
	checkinRows(t, path, map[string]any{"type": "assistant", "timestamp": at.UTC().Format(time.RFC3339Nano), "message": message})
}

func checkinDelivered(t *testing.T, a app, name string, at time.Time, transcript string) {
	t.Helper()
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"at": float64(at.Add(-time.Minute).Unix()), "event": "started", "job": name, "session": "session", "prompt": "original requested task", "transcript": transcript},
		map[string]any{"at": float64(at.Add(-time.Second).Unix()), "event": "finished", "job": name, "session": "session", "useful": true, "note": "delivered research finding"},
		map[string]any{"at": float64(at.Unix()), "event": "delivered", "job": name, "session": "session", "via": "tool"},
	)
}

func checkinJudge(t *testing.T, answer string) string {
	t.Helper()
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	workerEnv(t)
	dir := t.TempDir()
	t.Setenv("FAKE_RUN_DIR", dir)
	t.Setenv("FAKE_ANSWER", answer)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `set -eu
[ "$SUBCONSCIOUS_CHILD" = 1 ]
printf '%s\n' "$@" > "$FAKE_RUN_DIR/args"
output= schema= cwd= model= effort= sandbox=
for arg do
  case "$arg" in --search) exit 41;; esac
done
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o) output=$2; shift;;
    --output-schema) schema=$2; shift;;
    -C) cwd=$2; shift;;
    -m) model=$2; shift;;
    -c) case "$2" in model_reasoning_effort=*) effort=$2;; esac; shift;;
    -s) sandbox=$2; shift;;
  esac
  shift
done
[ "$model" = "$SUBCONSCIOUS_MODEL" ]
[ "$effort" = "model_reasoning_effort=$SUBCONSCIOUS_EFFORT" ]
[ "$sandbox" = read-only ]
[ -d "$cwd" ] && [ -z "$(ls -A "$cwd")" ]
grep -qx -- --ephemeral "$FAKE_RUN_DIR/args"
cat "$schema" > "$FAKE_RUN_DIR/schema"
cat > "$FAKE_RUN_DIR/task"
printf '%s' "$FAKE_ANSWER" > "$output"`))
	return dir
}

// A withheld note is never judged, by review or by a follow-up queued before
// S4, and hook research stays available afterwards.
func TestWithheldNoteIsNotJudgedAndLeavesHookResearchAvailable(t *testing.T) {
	for _, by := range []string{"review", "followup"} {
		for _, cached := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/cached=%t", by, cached), func(t *testing.T) {
				h := newHookHarness(t)
				checkinJudge(t, `{"verdict":"used","cause":"","evidence":"following response","reason":"supported"}`)
				writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
				if cached {
					if err := writeJSON(filepath.Join(h.a.state, "retired.json"), map[string]bool{}); err != nil {
						t.Fatal(err)
					}
					if err := writeJSON(filepath.Join(h.a.state, ".retired-cache-ready"), true); err != nil {
						t.Fatal(err)
					}
				}
				if err := writeJSON(filepath.Join(h.a.state, "value.json"), valueReport{Generated: time.Now().UTC()}); err != nil {
					t.Fatal(err)
				}
				at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
				transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
				checkinTranscript(t, transcript, at.Add(time.Second), "after", "following response")
				checkinRows(t, filepath.Join(h.a.state, "ledger.jsonl"),
					map[string]any{"at": float64(at.Add(-time.Minute).Unix()), "event": "started", "job": "held", "agent": "research", "session": "s", "prompt": hookPrompt, "transcript": transcript},
					map[string]any{"at": float64(at.Add(-time.Second).Unix()), "event": "finished", "job": "held", "agent": "research", "note": hookNote},
					map[string]any{"at": float64(at.Unix()), "event": "withheld", "job": "held", "agent": "research"},
				)
				if by == "review" {
					hookRun(t, h.a, []string{"review"}, nil)
				} else {
					dir := filepath.Join(h.a.state, "runs", "held")
					if err := os.MkdirAll(dir, 0700); err != nil {
						t.Fatal(err)
					}
					if err := writeJSON(filepath.Join(dir, "followup.json"), followupWork{followup: followup{Job: "held", Agent: "research", Delivered: float64(at.Unix())}, Session: "s"}); err != nil {
						t.Fatal(err)
					}
					reserveFollowup(t, h.a, "s", "research", "held")
					hookRun(t, h.a, []string{"followup", dir}, nil)
				}
				if checked, reviewed := hookEvents(t, h.a.state, "checked"), hookEvents(t, h.a.state, "reviewed"); len(checked) != 0 || len(reviewed) != 0 {
					t.Fatalf("a withheld note was judged: %v %v", checked, reviewed)
				}
				hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s"))
				if started := hookEvents(t, h.a.state, "started"); len(started) != 2 || started[1]["stimulus"] != "prompt" {
					t.Fatalf("hook research unavailable after a withheld note: %v", started)
				}
			})
		}
	}
}

func TestReviewEffectRequiresSupportedUse(t *testing.T) {
	for _, v := range []verdict{
		{Verdict: "used", Evidence: "invented", Effect: "harm"},
		{Verdict: "used", Evidence: "quoted", Effect: "invented"},
		{Verdict: "ignored", Evidence: "quoted", Effect: "research"},
		{Verdict: "unclear", Effect: "rework"},
	} {
		if got := guardVerdict(v, "quoted"); got.Effect != "" {
			t.Fatalf("unsupported effect: %+v", got)
		}
	}
}

func TestReviewJudgesDeliveredEvidenceInAnIsolatedChild(t *testing.T) {
	dir := checkinJudge(t, `{"verdict":"used","effect":"verification","cause":"","evidence":"following assistant response","reason":"applied the finding"}`)
	t.Setenv("SUBCONSCIOUS", "off")
	a := app{state: t.TempDir()}
	at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, at.Add(-time.Second), "before", "EXCLUDE_BEFORE")
	checkinTranscript(t, transcript, at, "equal", "EXCLUDE_EQUAL")
	checkinRows(t, transcript, map[string]any{"type": "assistant", "timestamp": at.Add(time.Second).UTC().Format(time.RFC3339Nano), "isSidechain": true, "message": map[string]any{"id": "sidechain", "content": "EXCLUDE_SIDECHAIN"}})
	checkinTranscript(t, transcript, at.Add(time.Second), "first", []any{map[string]any{"type": "text", "text": "following assistant response"}})
	checkinTranscript(t, transcript, at.Add(2*time.Second), "first", []any{map[string]any{"type": "tool_use", "name": "Bash", "input": map[string]any{"command": "inspected result " + strings.Repeat("õ", 350)}}})
	for i := 2; i <= 15; i++ {
		checkinTranscript(t, transcript, at.Add(time.Duration(i+1)*time.Second), fmt.Sprint(i), fmt.Sprintf("included message %02d", i))
	}
	checkinTranscript(t, transcript, at.Add(20*time.Second), "16", "EXCLUDE_SIXTEENTH")
	checkinDelivered(t, a, "job", at, transcript)
	if got := hookRun(t, a, []string{"review"}, nil); got != "job used applied the finding\n" {
		t.Fatalf("review = %q", got)
	}
	events := hookEvents(t, a.state, "reviewed")
	if len(events) != 1 || events[0]["job"] != "job" || events[0]["agent"] != "research" ||
		events[0]["verdict"] != "used" || events[0]["reason"] != "applied the finding" ||
		events[0]["by"] != "review" || events[0]["evidence"] != "following assistant response" || events[0]["effect"] != "verification" {
		t.Fatalf("reviewed events = %v", events)
	}
	task := workerRead(t, filepath.Join(dir, "task"))
	for _, want := range []string{"original requested task", "delivered research finding", "following assistant response", "Bash", "inspected result", strings.Repeat("õ", 200), "included message 15"} {
		if !strings.Contains(task, want) {
			t.Errorf("judge task lacks %q", want)
		}
	}
	for _, unwanted := range []string{"EXCLUDE_BEFORE", "EXCLUDE_EQUAL", "EXCLUDE_SIDECHAIN", "EXCLUDE_SIXTEENTH", strings.Repeat("õ", 301)} {
		if strings.Contains(task, unwanted) {
			t.Errorf("judge task includes %q", unwanted)
		}
	}
	var schema struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(workerRead(t, filepath.Join(dir, "schema"))), &schema); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(schema.Properties["verdict"].Enum, []string{"used", "ignored", "unclear"}) {
		t.Fatalf("verdict schema = %+v", schema)
	}
	if got := hookRun(t, a, []string{"review"}, nil); got != "" || len(hookEvents(t, a.state, "reviewed")) != 1 {
		t.Fatalf("already reviewed job was repeated: %q", got)
	}
}

func TestReviewKeepsRecentQueuedAndUnqueuedNotes(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(fmt.Sprint("queued=", queued), func(t *testing.T) {
			h := newHookHarness(t)
			checkinJudge(t, `{"verdict":"used","evidence":"Applied the finding.","reason":"used"}`)
			at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
			transcript := filepath.Join(t.TempDir(), "review.jsonl")
			checkinTranscript(t, transcript, at.Add(time.Second), "one", "Applied the finding.")
			checkinDelivered(t, h.a, "job", at, transcript)
			lastStep := nowSeconds() - 90000
			if queued {
				lastStep = nowSeconds() - 60
				if err := h.a.writeFollowups("session", []followup{{Job: "job", Agent: "research", Delivered: float64(at.Unix()), TurnsLeft: 3}}); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.a.writeSession("session", sessionState{LastStep: lastStep}); err != nil {
				t.Fatal(err)
			}
			if output := hookRun(t, h.a, []string{"review"}, nil); !strings.Contains(output, "job used") {
				t.Fatalf("eligible manual review = %q", output)
			}
			if rows := hookEvents(t, h.a.state, "reviewed"); len(rows) != 1 || rows[0]["job"] != "job" || rows[0]["verdict"] != "used" {
				t.Fatalf("eligible verdict = %v", rows)
			}
			if rows := hookEvents(t, h.a.state, "followup_expired"); len(rows) != 0 {
				t.Fatalf("eligible note expired: %v", rows)
			}
		})
	}
}

func TestVerdictPublicationWithBlockedQueue(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a shell fixture")
	}
	for _, tc := range []struct {
		name                     string
		queued, ownQueue, failed bool
	}{
		{name: "unqueued manual verdict"},
		{name: "queued verdict with blocked dequeue", queued: true, ownQueue: true},
		{name: "queued verdict with blocked unrelated publication", queued: true},
		{name: "manual failure with blocked reset", queued: true, failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.ownQueue && os.Geteuid() == 0 {
				t.Skip("requires file write permissions")
			}
			t.Setenv("SUBCONSCIOUS_LEARNING", "")
			t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
			h := newHookHarness(t)
			workerEnv(t)
			a := h.a
			at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
			transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
			checkinTranscript(t, transcript, at.Add(time.Second), "after", "Continued work.")
			checkinDelivered(t, a, "job", at, transcript)
			t.Setenv("VERDICT_TEST_STATE", a.state)
			t.Setenv("VERDICT_TEST_OWN_QUEUE", fmt.Sprint(tc.ownQueue))
			t.Setenv("VERDICT_TEST_FAILED", fmt.Sprint(tc.failed))
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `set -eu
while [ "$#" -gt 0 ]; do
  case "$1" in -o) output=$2; shift;; esac
  shift
done
cat >/dev/null
cd "$VERDICT_TEST_STATE"
if [ "$VERDICT_TEST_OWN_QUEUE" = true ]; then
  chmod 0500 followups
else
  mkdir -p followups/other.json
  printf '{"offset":%s,"rows":[{"event":"followup_expired","job":"idle","session":"other"}],"states":[{"path":"followups/other.json","value":null}]}\n' "$(wc -c < ledger.jsonl)" > contract-pending.json
fi
if [ "$VERDICT_TEST_FAILED" = true ]; then
  exit 7
fi
printf '%s' '{"verdict":"used","evidence":"Continued work.","reason":"Applied the note."}' > "$output"`))
			args, wantCode := []string{"review"}, 0
			queueDir := filepath.Join(a.state, "followups")
			slot := filepath.Join(a.state, "running", followupLock("session", "research"))
			if tc.queued {
				work := followupWork{followup{Job: "job", Agent: "research", Delivered: float64(at.Unix())}, "session"}
				if err := a.writeFollowups("session", []followup{work.followup}); err != nil {
					t.Fatal(err)
				}
				if !tc.failed {
					run := filepath.Join(a.state, "runs", "job")
					if err := a.writeState(filepath.Join(run, "followup.json"), work); err != nil {
						t.Fatal(err)
					}
					if err := a.writeState(slot, runningLock{PID: os.Getpid(), Job: "job"}); err != nil {
						t.Fatal(err)
					}
					args = []string{"followup", run}
				}
				wantCode = 1
			}
			if tc.ownQueue {
				t.Cleanup(func() { _ = os.Chmod(queueDir, 0700) })
				if err := os.Chmod(queueDir, 0500); err != nil {
					t.Fatal(err)
				}
				var stderr bytes.Buffer
				if code := a.run(args, nil, io.Discard, &stderr); code != 1 || len(hookEvents(t, a.state, "utility_attempt_started")) != 0 {
					t.Fatalf("worker charged without a writable queue: exit %d: %s", code, &stderr)
				}
				if err := os.Chmod(queueDir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := a.writeState(slot, runningLock{PID: os.Getpid(), Job: "job"}); err != nil {
					t.Fatal(err)
				}
			}
			var stderr bytes.Buffer
			if code := a.run(args, nil, io.Discard, &stderr); code != wantCode {
				t.Fatalf("exit %d, want %d: %s", code, wantCode, &stderr)
			}
			if rows := hookEvents(t, a.state, "reviewed"); !tc.failed && (len(rows) != 1 || rows[0]["verdict"] != "used") {
				t.Fatalf("paid verdict missing or duplicated: %v", rows)
			}
			if tc.ownQueue {
				if err := os.Chmod(queueDir, 0700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Remove(filepath.Join(queueDir, "other.json")); err != nil {
				t.Fatal(err)
			}
			if tc.queued {
				hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("unrelated"))
				if len(h.calls) == 0 {
					t.Fatal("research did not start after verdict recovery")
				}
				wantJudges := 1
				if tc.failed {
					checkinJudge(t, `{"verdict":"used","evidence":"Continued work.","reason":"Applied the note."}`)
					hookRun(t, a, args, nil)
					wantJudges = 2
				} else {
					if err := a.writeSession("session", sessionState{LastStep: nowSeconds() - followupIdle.Seconds() - 60}); err != nil {
						t.Fatal(err)
					}
					hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("session"))
					for _, row := range hookEvents(t, a.state, "followup_expired") {
						if row["job"] == "job" {
							t.Fatalf("recovered verdict was also expired: %v", row)
						}
					}
				}
				if pending, err := a.readFollowups("session"); err != nil || len(pending) != 0 {
					t.Fatalf("verdict recovery left work queued: %v, %v", pending, err)
				}
				if rows := hookEvents(t, a.state, "utility_attempt_started"); len(rows) != wantJudges {
					t.Fatalf("got %d judge attempts, want %d", len(rows), wantJudges)
				}
				if rows := hookEvents(t, a.state, "reviewed"); len(rows) != 1 || rows[0]["verdict"] != "used" {
					t.Fatalf("recovery lost or duplicated the verdict: %v", rows)
				}
			}
		})
	}
}

func TestManualReviewClaimSurvivesIdleCutoff(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a shell fixture")
	}
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	h := newHookHarness(t)
	workerEnv(t)
	a := h.a
	now := nowSeconds()
	a.now = func() float64 { return now }
	at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, at.Add(time.Second), "after", "Continued work.")
	checkinDelivered(t, a, "job", at, transcript)
	if err := a.writeFollowups("session", []followup{{Job: "job", Agent: "research", Delivered: float64(at.Unix())}}); err != nil {
		t.Fatal(err)
	}
	if err := a.writeSession("session", sessionState{LastStep: now - followupIdle.Seconds() + 60}); err != nil {
		t.Fatal(err)
	}
	gate := t.TempDir()
	t.Setenv("REVIEW_TEST_GATE", gate)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `set -eu
while [ "$#" -gt 0 ]; do
  case "$1" in -o) output=$2; shift;; esac
  shift
done
cat >/dev/null
touch "$REVIEW_TEST_GATE/ready"
until [ -f "$REVIEW_TEST_GATE/release" ]; do sleep 0.02; done
printf '%s' '{"verdict":"used","evidence":"Continued work.","reason":"Applied the note."}' > "$output"`))
	finished := make(chan struct{})
	var exit int
	var stderr bytes.Buffer
	go func() {
		defer close(finished)
		exit = a.run([]string{"review"}, nil, io.Discard, &stderr)
	}()
	release := filepath.Join(gate, "release")
	t.Cleanup(func() {
		_ = os.WriteFile(release, nil, 0600)
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Error("manual review did not stop after release")
		}
	})
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(gate, "ready")); err == nil {
			break
		}
		select {
		case <-finished:
			t.Fatalf("manual review exited before judging: %d, %s", exit, &stderr)
		case <-deadline:
			t.Fatal("manual review did not reach judgment")
		case <-ticker.C:
		}
	}
	resumed := a
	resumed.now = func() float64 { return now + 120 }
	hookRun(t, resumed, []string{"hook", "prompt"}, hookTestEvent("session"))
	if rows := hookEvents(t, a.state, "followup_expired"); len(rows) != 0 {
		t.Fatalf("resumed session expired an in-flight manual judgment: %v", rows)
	}
	contractFile(t, release, "")
	select {
	case <-finished:
		if exit != 0 {
			t.Fatalf("manual review exited %d: %s", exit, &stderr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("manual review did not return after judgment")
	}
	if rows := hookEvents(t, a.state, "reviewed"); len(rows) != 1 || rows[0]["job"] != "job" {
		t.Fatalf("manual judgment lost or duplicated its verdict: %v", rows)
	}
	if pending, err := a.readFollowups("session"); err != nil || len(pending) != 0 {
		t.Fatalf("manual judgment left a queued job: %v, %v", pending, err)
	}
}

func TestReviewBoundsTheDeliveredExcerptInUnicodeCharacters(t *testing.T) {
	dir := checkinJudge(t, `{"verdict":"used","cause":"","evidence":"õõ","reason":"supported"}`)
	a := app{state: t.TempDir()}
	at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, at.Add(time.Second), "1", strings.Repeat("õ", 8500))
	checkinDelivered(t, a, "bounded", at, transcript)
	if got := hookRun(t, a, []string{"review"}, nil); got != "bounded used supported\n" {
		t.Fatalf("review = %q", got)
	}
	task := workerRead(t, filepath.Join(dir, "task"))
	if !strings.Contains(task, strings.Repeat("õ", 7900)) || strings.Contains(task, strings.Repeat("õ", 8001)) {
		t.Fatalf("excerpt was not bounded to 8000 Unicode characters, Unicode count %d", strings.Count(task, "õ"))
	}
}

func TestReviewDefersRecentIncompleteMessagesAndUsesHistoricalJobPath(t *testing.T) {
	checkinJudge(t, `{"verdict":"unclear","reason":"limited evidence"}`)
	a := app{state: t.TempDir()}
	at := time.Now().Add(-time.Minute).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	for i := 0; i < 3; i++ {
		checkinTranscript(t, transcript, at.Add(time.Duration(i+1)*time.Second), "same-id", fmt.Sprintf("fragment %d", i))
	}
	checkinDelivered(t, a, "historical", at, "")
	checkinRows(t, filepath.Join(a.state, "runs", "historical", "job.json"), map[string]any{"id": "historical", "prompt": "original requested task", "transcript_path": transcript})
	if got := hookRun(t, a, []string{"review"}, nil); got != "" || len(hookEvents(t, a.state, "reviewed")) != 0 {
		t.Fatalf("one fragmented message was judged: %q", got)
	}
	checkinTranscript(t, transcript, at.Add(4*time.Second), "", "message without id")
	checkinTranscript(t, transcript, at.Add(5*time.Second), "third", "third independent response")
	if got := hookRun(t, a, []string{"review"}, nil); got != "historical unclear limited evidence\n" {
		t.Fatalf("historical review = %q", got)
	}
}

func TestReviewSkipsUnavailableAndOutsideWindowEvidence(t *testing.T) {
	checkinJudge(t, `{"verdict":"ignored","reason":"unused"}`)
	a := app{state: t.TempDir()}
	at := time.Now().Add(-8 * 24 * time.Hour).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, at.Add(time.Second), "1", "enough old evidence")
	checkinDelivered(t, a, "old", at, transcript)
	checkinDelivered(t, a, "missing", time.Now().Add(-3*time.Hour), filepath.Join(t.TempDir(), "absent"))
	recent := time.Now().Add(-6 * 24 * time.Hour).Truncate(time.Second)
	recentTranscript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, recentTranscript, recent.Add(time.Second), "1", "enough recent evidence")
	checkinDelivered(t, a, "recent", recent, recentTranscript)
	if got := hookRun(t, a, []string{"review"}, nil); got != "recent ignored unused\n" {
		t.Fatalf("review = %q", got)
	}
	if events := hookEvents(t, a.state, "reviewed"); len(events) != 1 || events[0]["job"] != "recent" || events[0]["verdict"] != "ignored" || events[0]["reason"] != "unused" {
		t.Fatalf("reviewed events = %v", events)
	}
}

func TestReviewRejectsInvalidJudgeAnswersAndCanRetry(t *testing.T) {
	for _, answer := range []string{`not json`, `null`, `{"verdict":"other","reason":"x"}`, `{"verdict":"used"}`, `{"verdict":"used","reason":3}`} {
		t.Run(answer, func(t *testing.T) {
			checkinJudge(t, answer)
			a := app{state: t.TempDir()}
			at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
			transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
			checkinTranscript(t, transcript, at.Add(time.Second), "1", "response after finding")
			checkinDelivered(t, a, "retry", at, transcript)
			if got := hookRun(t, a, []string{"review"}, nil); got != "retry failed\n" || len(hookEvents(t, a.state, "reviewed")) != 0 {
				t.Fatalf("invalid judge outcome = %q", got)
			}
			t.Setenv("FAKE_ANSWER", `{"verdict":"ignored","reason":"`+strings.Repeat("õ", 350)+`"}`)
			if got := hookRun(t, a, []string{"review"}, nil); got != "retry ignored "+strings.Repeat("õ", 300)+"\n" {
				t.Fatalf("retry = %q", got)
			}
			events := hookEvents(t, a.state, "reviewed")
			if len(events) != 1 || events[0]["reason"] != strings.Repeat("õ", 300) {
				t.Fatalf("bounded review reason = %v", events)
			}
		})
	}
}

func TestReviewBatchCountsFailedJudges(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	workerEnv(t)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, "exit 9"))
	a := app{state: t.TempDir()}
	at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, at.Add(time.Second), "1", "post-delivery response")
	for i := 0; i < 21; i++ {
		checkinDelivered(t, a, fmt.Sprintf("job-%02d", i), at, transcript)
	}
	got := hookRun(t, a, []string{"review"}, nil)
	if strings.Count(got, " failed\n") != 20 || len(hookEvents(t, a.state, "reviewed")) != 0 {
		t.Fatalf("review = %q", got)
	}
}

func TestConcurrentReviewsJudgeEachNoteOnce(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	workerEnv(t)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
sleep 0.05
printf '%s' '{"verdict":"used","cause":"","evidence":"post-delivery response","reason":"supported"}' > "$2"`))
	a := app{state: t.TempDir()}
	at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, at.Add(time.Second), "1", "post-delivery response")
	checkinDelivered(t, a, "once", at, transcript)

	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 2 {
		wg.Go(func() {
			<-start
			var stderr bytes.Buffer
			if code := a.run([]string{"review"}, strings.NewReader(""), io.Discard, &stderr); code != 0 {
				t.Errorf("review exit %d: %s", code, &stderr)
			}
		})
	}
	close(start)
	wg.Wait()
	if events := hookEvents(t, a.state, "reviewed"); len(events) != 1 {
		t.Fatalf("reviewed events = %v", events)
	}
}

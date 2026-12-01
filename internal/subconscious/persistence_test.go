package subconscious

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func addVerdicts(t *testing.T, a app, name string, used, ignored int) {
	t.Helper()
	for i := range used + ignored {
		verdict := "used"
		if i >= used {
			verdict = "ignored"
		}
		checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
			map[string]any{"event": "reviewed", "agent": name, "verdict": verdict, "by": "review"})
	}
}

func expectRefusal(t *testing.T, a app, want string, args ...string) {
	t.Helper()
	var out, stderr bytes.Buffer
	if code := a.run(args, nil, &out, &stderr); code != 1 || out.Len() != 0 ||
		!strings.Contains(stderr.String(), want) || strings.Count(stderr.String(), "\n") != 1 {
		t.Fatalf("%v exited %d, stdout %q, stderr %q, want one line containing %q", args, code, &out, &stderr, want)
	}
}

func TestPersistenceWindowUsesLastThirtySettledRowsSinceRevival(t *testing.T) {
	dir := testAgentsDir(t)
	writeAgentFile(t, dir, "cache.md", tuneOriginal)
	a := app{state: t.TempDir()}
	ledger := filepath.Join(a.state, "ledger.jsonl")
	addVerdicts(t, a, "cache", 0, 30)
	checkinRows(t, ledger, map[string]any{"event": "reviewed", "agent": "cache", "verdict": "ignored", "retirement_check": true})
	checkinRows(t, ledger, map[string]any{"event": "revived", "agent": "cache"})
	addVerdicts(t, a, "cache", 0, 30)
	checkinRows(t, ledger, map[string]any{"event": "revived", "agent": "cache"})
	addVerdicts(t, a, "cache", 6, 13)
	checkinRows(t, ledger,
		map[string]any{"event": "reviewed", "agent": "cache", "verdict": "ignored", "cause": "late"},
		map[string]any{"event": "reviewed", "agent": "cache", "verdict": "unclear"},
		map[string]any{"event": "reviewed", "agent": "other", "verdict": "ignored"},
	)
	if got := hookRun(t, a, []string{"agents"}, nil); !strings.HasSuffix(got, "\tprobation 19/20\n") {
		t.Fatalf("agents on probation = %q", got)
	}
	addVerdicts(t, a, "cache", 0, 11)
	if got := hookRun(t, a, []string{"agents"}, nil); !strings.HasSuffix(got, "\tpersists 6/30 used\n") {
		t.Fatalf("agents with full window = %q", got)
	}
	addVerdicts(t, a, "cache", 1, 0)
	if got := hookRun(t, a, []string{"agents"}, nil); !strings.HasSuffix(got, "\tpersists 6/30 used\n") {
		t.Fatalf("agents with rolling window = %q", got)
	}
	hookRun(t, a, []string{"review"}, nil)
	if rows := hookEvents(t, a.state, "retired"); len(rows) != 0 {
		t.Fatalf("revival kept an old pending retirement: %v", rows)
	}
	checkinRows(t, ledger, map[string]any{"event": "reviewed", "agent": "cache", "verdict": "ignored", "retirement_check": true})
	for range 10 {
		checkinRows(t, ledger, map[string]any{"event": "reviewed", "agent": "cache", "verdict": "used", "retirement_check": true})
	}
	hookRun(t, a, []string{"review"}, nil)
	hookRun(t, a, []string{"review"}, nil)
	rows := hookEvents(t, a.state, "retired")
	if len(rows) != 1 || rows[0]["used"] != float64(5) || rows[0]["settled"] != float64(30) {
		t.Fatalf("rolling retirement = %v, want first crossing 5/30", rows)
	}
	if got := hookRun(t, a, []string{"agents"}, nil); !strings.HasSuffix(got, "\tretired 11/30 used\n") {
		t.Fatalf("retired rolling current window = %q", got)
	}
}

func TestRetirementAfterReview(t *testing.T) {
	for _, tc := range []struct {
		name, status         string
		used, settled        int
		viaFollowup, retired bool
	}{
		{"zero of nineteen", "probation 19/20", 0, 19, false, false},
		{"three of twenty", "retired 3/20 used", 3, 20, false, true},
		{"four of twenty", "persists 4/20 used", 4, 20, false, false},
		{"four of twenty-one", "retired 4/21 used", 4, 21, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkinJudge(t, `{"verdict":"ignored","cause":"off-topic","reason":"not relevant"}`)
			dir := testAgentsDir(t)
			writeAgentFile(t, dir, "research.md", tuneOriginal)
			a := app{state: t.TempDir()}
			addVerdicts(t, a, "research", tc.used, tc.settled-tc.used-1)
			at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
			transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
			checkinTranscript(t, transcript, at.Add(time.Second), "after", "Looked at other work.")
			checkinDelivered(t, a, "first", at, transcript)
			if tc.viaFollowup {
				runDir := filepath.Join(a.state, "runs", "first")
				checkinRows(t, filepath.Join(runDir, "followup.json"),
					map[string]any{"job": "first", "agent": "research", "session": "session", "delivered": at.Unix()})
				hookRun(t, a, []string{"followup", runDir}, nil)
			} else {
				hookRun(t, a, []string{"review"}, nil)
			}
			if got := hookRun(t, a, []string{"agents"}, nil); !strings.HasSuffix(got, "\t"+tc.status+"\n") {
				t.Fatalf("agents after verdict = %q, want %q", got, tc.status)
			}
			rows := hookEvents(t, a.state, "retired")
			if !tc.retired {
				if len(rows) != 0 {
					t.Fatalf("unexpected retirement: %v", rows)
				}
				return
			}
			if len(rows) != 1 || rows[0]["agent"] != "research" || rows[0]["used"] != float64(tc.used) || rows[0]["settled"] != float64(tc.settled) {
				t.Fatalf("retirement rows = %v", rows)
			}
			cache := filepath.Join(a.state, "retired.json")
			if got := workerRead(t, cache); strings.TrimSpace(got) != `{"research":true}` {
				t.Fatalf("retired cache = %q", got)
			}
			old := time.Unix(1000, 0)
			if err := os.Chtimes(cache, old, old); err != nil {
				t.Fatal(err)
			}
			checkinDelivered(t, a, "second", at, transcript)
			hookRun(t, a, []string{"review"}, nil)
			if rows := hookEvents(t, a.state, "retired"); len(rows) != 1 {
				t.Fatalf("duplicate retirement: %v", rows)
			}
			if info, err := os.Stat(cache); err != nil || !info.ModTime().Equal(old) {
				t.Fatalf("retired cache rewritten without a transition: %v, %v", info, err)
			}
			want := fmt.Sprintf("\tretired %d/%d used\n", tc.used, tc.settled+1)
			if got := hookRun(t, a, []string{"agents"}, nil); !strings.HasSuffix(got, want) {
				t.Fatalf("retired sub-mind's status after another verdict = %q, want %q", got, want)
			}
			if err := os.Remove(cache); err != nil {
				t.Fatal(err)
			}
			hookRun(t, a, []string{"review"}, nil)
			if got := workerRead(t, cache); strings.TrimSpace(got) != `{"research":true}` {
				t.Fatalf("recovered retirement cache = %q", got)
			}
			if rows := hookEvents(t, a.state, "retired"); len(rows) != 1 {
				t.Fatalf("cache recovery wrote a retirement event: %v", rows)
			}
		})
	}
}

func TestRetirementUsesDurableVerdictsWhenPublishingFails(t *testing.T) {
	for _, tc := range []struct {
		name, answer                                     string
		followup, appendFails, retiredFails, markerFails bool
	}{
		{"review used", "used", false, false, false, false},
		{"followup ignored", "ignored", true, false, false, false},
		{"both caches fail", "ignored", false, false, true, false},
		{"append fails", "ignored", false, true, false, false},
		{"marker fails after review verdict", "ignored", false, false, false, true},
		{"marker fails after followup verdict", "ignored", true, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkinJudge(t, fmt.Sprintf(`{"verdict":%q,"cause":"off-topic","evidence":"Looked at other work.","reason":"judged"}`, tc.answer))
			dir := testAgentsDir(t)
			writeAgentFile(t, dir, "research.md", tuneOriginal)
			a := app{state: t.TempDir()}
			initialUsed := 0
			if tc.markerFails {
				initialUsed = 3
			}
			addVerdicts(t, a, "research", initialUsed, 19-initialUsed)
			at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
			transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
			checkinTranscript(t, transcript, at.Add(time.Second), "after", "Looked at other work.")
			checkinDelivered(t, a, "job", at, transcript)
			runDir := filepath.Join(a.state, "runs", "job")
			checkinRows(t, filepath.Join(runDir, "job.json"), map[string]any{"stimulus": "turns"})
			args := []string{"review"}
			if tc.followup {
				checkinRows(t, filepath.Join(runDir, "followup.json"),
					map[string]any{"job": "job", "agent": "research", "session": "session", "delivered": at.Unix()})
				args = []string{"followup", runDir}
			}
			done := make(chan error, 1)
			wantSettled, wantRetired, wantError := 20, 1, "intervals.json"
			if tc.markerFails {
				wantRetired = 0
			}
			if tc.appendFails {
				if os.Geteuid() == 0 {
					t.Skip("read-only files do not reject root appends")
				}
				if err := os.Chmod(filepath.Join(a.state, "ledger.jsonl"), 0400); err != nil {
					t.Fatal(err)
				}
				wantSettled, wantRetired, wantError = 19, 0, "ledger.jsonl"
				done <- nil
			} else {
				path := filepath.Join(a.state, "intervals.json")
				if err := syscall.Mkfifo(path, 0600); err != nil {
					t.Fatal(err)
				}
				go func() {
					file, err := os.OpenFile(path, os.O_WRONLY, 0)
					if err != nil {
						done <- err
						return
					}
					if err = os.Remove(path); err == nil {
						err = os.Mkdir(path, 0700)
					}
					if err == nil && tc.retiredFails {
						cache := filepath.Join(a.state, "retired.json")
						if err = os.Remove(cache); err == nil || errors.Is(err, os.ErrNotExist) {
							err = os.Mkdir(cache, 0700)
						}
					}
					if err == nil && tc.markerFails {
						marker := filepath.Join(a.state, ".retired-cache-ready")
						if err = os.Remove(marker); err == nil || errors.Is(err, os.ErrNotExist) {
							err = os.Mkdir(marker, 0700)
						}
					}
					if err == nil {
						_, err = file.WriteString("{}")
					}
					done <- errors.Join(err, file.Close())
				}()
			}
			var out, stderr bytes.Buffer
			code := a.run(args, nil, &out, &stderr)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if code != 1 || !strings.Contains(stderr.String(), wantError) || out.Len() != 0 {
				t.Fatalf("%v exited %d, stdout %q, stderr %q, want %s error", args, code, &out, &stderr, wantError)
			}
			if tc.retiredFails && !strings.Contains(stderr.String(), "retired.json") {
				t.Fatalf("retirement cache error lost: %q", &stderr)
			}
			if tc.retiredFails {
				a.spawn = func(string) (int, error) {
					t.Fatal("retired sub-mind woke after cache publication failed")
					return 0, nil
				}
				hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("failed-publication"))
				if err := os.Remove(filepath.Join(a.state, "retired.json")); err != nil {
					t.Fatal(err)
				}
				hookRun(t, a, []string{"review"}, nil)
				if got := workerRead(t, filepath.Join(a.state, "retired.json")); strings.TrimSpace(got) != `{"research":true}` {
					t.Fatalf("repaired failed publication = %q", got)
				}
			}
			if rows := hookEvents(t, a.state, "reviewed"); len(rows) != wantSettled {
				t.Fatalf("durable verdicts = %v, want %d", rows, wantSettled)
			}
			if tc.markerFails {
				rows := hookEvents(t, a.state, "reviewed")
				if rows[len(rows)-1]["retirement_check"] != true || !strings.Contains(stderr.String(), ".retired-cache-ready") {
					t.Fatalf("retirement-aware verdict or marker error lost: %v, %q", rows, &stderr)
				}
				if rows := hookEvents(t, a.state, "retired"); len(rows) != 0 {
					t.Fatalf("marker failure appended retirement: %v", rows)
				}
				if got := hookRun(t, a, []string{"agents"}, nil); !strings.HasSuffix(got, "\tretired 3/20 used\n") {
					t.Fatalf("pending retirement window = %q", got)
				}
				if err := os.Remove(filepath.Join(a.state, ".retired-cache-ready")); err != nil {
					t.Fatal(err)
				}
				hookRun(t, a, []string{"review"}, nil)
				hookRun(t, a, []string{"review"}, nil)
				if rows := hookEvents(t, a.state, "reviewed"); len(rows) != 20 {
					t.Fatalf("repair judged another verdict: %v", rows)
				}
				if got := hookRun(t, a, []string{"agents"}, nil); !strings.HasSuffix(got, "\tretired 3/20 used\n") {
					t.Fatalf("retired current window = %q", got)
				}
				wantRetired = 1
			}
			rows := hookEvents(t, a.state, "retired")
			if len(rows) != wantRetired {
				t.Fatalf("retirements = %v, want %d", rows, wantRetired)
			}
			if wantRetired == 1 {
				wantUsed := float64(initialUsed)
				if tc.answer == "used" {
					wantUsed = 1
				}
				if rows[0]["agent"] != "research" || rows[0]["used"] != wantUsed || rows[0]["settled"] != float64(20) {
					t.Fatalf("retirement = %v, want research with %g/20 used", rows[0], wantUsed)
				}
			}
		})
	}
}

func TestReviewRecoversRetirementAfterRetiredRowAppendFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-only files do not reject root appends")
	}
	h := newHookHarness(t)
	dir, _ := agentsPath()
	writeAgentFile(t, dir, "cache.md", tuneOriginal)
	addVerdicts(t, h.a, "cache", 3, 16)
	ledger := filepath.Join(h.a.state, "ledger.jsonl")
	checkinRows(t, ledger, map[string]any{
		"event": "reviewed", "agent": "cache", "job": "settled", "verdict": "ignored", "retirement_check": true,
	})
	later, err := os.OpenFile(ledger, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer later.Close()
	if err := os.Chmod(ledger, 0400); err != nil {
		t.Fatal(err)
	}
	expectRefusal(t, h.a, "ledger.jsonl", "review")
	if rows := hookEvents(t, h.a.state, "retired"); len(rows) != 0 {
		t.Fatalf("failed append published retirement: %v", rows)
	}
	for range 2 {
		if err := encodeJSON(later, map[string]any{"event": "reviewed", "agent": "cache", "verdict": "used", "retirement_check": true}); err != nil {
			t.Fatal(err)
		}
	}
	expectRefusal(t, h.a, "ledger.jsonl", "review")
	if err := os.WriteFile(filepath.Join(h.a.state, "retired.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.a.state, ".retired-cache-ready"), []byte("true"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := hookRun(t, h.a, []string{"agents"}, nil); !strings.HasSuffix(got, "\tretired 5/22 used\n") {
		t.Fatalf("pending retirement status = %q", got)
	}
	if got := hookRun(t, h.a, []string{"record", "cache"}, nil); !strings.HasPrefix(got, "cache, retired 5/22 used\n") {
		t.Fatalf("pending retirement record = %q", got)
	}
	if got := hookRun(t, h.a, []string{"stats"}, nil); !strings.Contains(got, "Sub-minds: 0 active, 0 on probation, 1 retired\n") {
		t.Fatalf("pending retirement stats = %q", got)
	}
	expectRefusal(t, h.a, "retired", "research", "Investigate cache", "--agent", "cache")
	expectRefusal(t, h.a, "retired", "tune", "cache")
	if err := os.Chmod(ledger, 0600); err != nil {
		t.Fatal(err)
	}
	hookRun(t, h.a, []string{"review"}, nil)
	hookRun(t, h.a, []string{"review"}, nil)
	rows := hookEvents(t, h.a.state, "retired")
	if len(rows) != 1 || rows[0]["agent"] != "cache" || rows[0]["used"] != float64(3) || rows[0]["settled"] != float64(20) {
		t.Fatalf("recovered retirement = %v, want cache 3/20 once", rows)
	}
	if rows := hookEvents(t, h.a.state, "reviewed"); len(rows) != 22 {
		t.Fatalf("retirement repair changed verdicts: %v", rows)
	}
	if got := hookRun(t, h.a, []string{"agents"}, nil); !strings.HasSuffix(got, "\tretired 5/22 used\n") {
		t.Fatalf("retired current window = %q", got)
	}
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("retired"))
	if len(h.calls) != 0 {
		t.Fatalf("recovered retired mind woke: %v", h.calls)
	}
	hookRun(t, h.a, []string{"revive", "cache"}, nil)
	hookRun(t, h.a, []string{"review"}, nil)
	hookRun(t, h.a, []string{"review"}, nil)
	if got := hookRun(t, h.a, []string{"agents"}, nil); !strings.HasSuffix(got, "\tprobation 0/20\n") {
		t.Fatalf("revived window inherited retirement eligibility: %q", got)
	}
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("revived"))
	if len(h.calls) != 1 || len(hookEvents(t, h.a.state, "retired")) != 1 {
		t.Fatalf("revival repair started %v or retired again", h.calls)
	}
}

func TestVerdictRequiresInvalidatingReadableRetirementCache(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-only directories do not reject root writes")
	}
	for _, turns := range []bool{false, true} {
		t.Run(fmt.Sprintf("turns=%v", turns), func(t *testing.T) {
			checkinJudge(t, `{"verdict":"ignored","cause":"off-topic","reason":"not used"}`)
			a := app{state: t.TempDir()}
			addVerdicts(t, a, "research", 3, 16)
			hookRun(t, a, []string{"review"}, nil)
			at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
			transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
			checkinTranscript(t, transcript, at.Add(time.Second), "after", "Looked at other work.")
			checkinDelivered(t, a, "job", at, transcript)
			if turns {
				checkinRows(t, filepath.Join(a.state, "runs", "job", "job.json"), map[string]any{"stimulus": "turns"})
			}
			t.Setenv("ORIGINAL_JUDGE", os.Getenv("SUBCONSCIOUS_CODEX_BIN"))
			t.Setenv("BLOCK_STATE", a.state)
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `"$ORIGINAL_JUDGE" "$@"
chmod 0500 "$BLOCK_STATE"`))
			t.Cleanup(func() { _ = os.Chmod(a.state, 0700) })
			expectRefusal(t, a, "permission denied", "review")
			if rows := hookEvents(t, a.state, "reviewed"); len(rows) != 19 {
				t.Fatalf("verdict bypassed invalidation: %v", rows)
			}
			if got := strings.TrimSpace(workerRead(t, filepath.Join(a.state, ".retired-cache-ready"))); got != "true" {
				t.Fatalf("readable old marker = %q", got)
			}
			if got := strings.TrimSpace(workerRead(t, filepath.Join(a.state, "retired.json"))); got != "{}" {
				t.Fatalf("old retirement cache = %q", got)
			}
		})
	}
}

func TestRetirementBatchAppendsEveryEventBeforePublishingCache(t *testing.T) {
	h := newHookHarness(t)
	dir, _ := agentsPath()
	for _, name := range []string{"cache", "other"} {
		writeAgentFile(t, dir, name+".md", tuneOriginal)
		addVerdicts(t, h.a, name, 0, 19)
		checkinRows(t, filepath.Join(h.a.state, "ledger.jsonl"), map[string]any{
			"event": "reviewed", "agent": name, "verdict": "ignored", "retirement_check": true,
		})
	}
	cache := filepath.Join(h.a.state, "retired.json")
	if err := os.Mkdir(cache, 0700); err != nil {
		t.Fatal(err)
	}
	expectRefusal(t, h.a, "retired.json", "review")
	if rows := hookEvents(t, h.a.state, "retired"); len(rows) != 2 {
		t.Fatalf("batch published before all retirement events: %v", rows)
	}
	if got := strings.TrimSpace(workerRead(t, filepath.Join(h.a.state, ".retired-cache-ready"))); got != "false" {
		t.Fatalf("failed batch became ready: %q", got)
	}
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("failed-batch"))
	if err := os.Remove(cache); err != nil {
		t.Fatal(err)
	}
	hookRun(t, h.a, []string{"review"}, nil)
	hookRun(t, h.a, []string{"review"}, nil)
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("repaired-batch"))
	if got := strings.TrimSpace(workerRead(t, cache)); got != `{"cache":true,"other":true}` {
		t.Fatalf("repaired batch cache = %q", got)
	}
	if len(h.calls) != 0 || len(hookEvents(t, h.a.state, "retired")) != 2 {
		t.Fatalf("batch started %v or duplicated retirement events", h.calls)
	}
}

func TestRetiredSubMindDoesNotWakeButStillFollowsUp(t *testing.T) {
	h := newHookHarness(t)
	dir, _ := agentsPath()
	writeAgentFile(t, dir, "cache.md", tuneOriginal)
	t.Setenv("SUBCONSCIOUS_EVERY", "25")
	cache := filepath.Join(h.a.state, "retired.json")
	if err := os.WriteFile(cache, []byte(`{"cache":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	// The cache alone must suppress wakes even with no ledger.
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("prompt"))
	hookRun(t, h.a, []string{"hook", "prompt"}, map[string]any{"session_id": "short", "prompt": "cache"})
	hookRun(t, h.a, []string{"hook", "tool"}, map[string]any{"session_id": "word", "tool_input": "cache"})
	for range 25 {
		hookRun(t, h.a, []string{"hook", "tool"}, map[string]any{"session_id": "tool"})
	}
	if got := hookEvents(t, h.a.state, "started"); len(got) != 0 {
		t.Fatalf("retired sub-mind woke: %v", got)
	}
	h.a.spawnFollowup = func(string) (int, error) { return os.Getpid(), nil }
	if err := os.Mkdir(filepath.Join(h.a.state, "followups"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.a.state, "followups", "tool.json"),
		[]byte(`[{"job":"delivered","agent":"cache","turns_left":1}]`), 0600); err != nil {
		t.Fatal(err)
	}
	hookRun(t, h.a, []string{"hook", "tool"}, map[string]any{"session_id": "tool"})
	if _, err := os.Stat(filepath.Join(h.a.state, "runs", "delivered", "followup.json")); err != nil {
		t.Fatalf("retired sub-mind's pending follow-up did not start: %v", err)
	}
	checkinRows(t, filepath.Join(h.a.state, "ledger.jsonl"),
		map[string]any{"event": "retired", "agent": "cache", "used": 0, "settled": 20})
	hookRun(t, h.a, []string{"review"}, nil)
	if err := os.Remove(cache); err != nil {
		t.Fatal(err)
	}
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("missing-cache"))
	if got := hookEvents(t, h.a.state, "started"); len(got) != 0 {
		t.Fatalf("hook with missing cache started %v", got)
	}
}

func TestRetirementCacheFaultsBlockWakesUntilReview(t *testing.T) {
	for _, tc := range []struct {
		name, cache, marker string
		revived             bool
	}{
		{"interrupted retirement", `{}`, `false`, false},
		{"interrupted revival", `{"cache":true}`, `false`, true},
		{"missing cache", "", `true`, false},
		{"corrupt cache", `{`, `true`, false},
		{"null cache", `null`, `true`, false},
		{"corrupt marker", `{"cache":true}`, `{`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			dir, _ := agentsPath()
			writeAgentFile(t, dir, "cache.md", tuneOriginal)
			t.Setenv("SUBCONSCIOUS_EVERY", "25")
			checkinRows(t, filepath.Join(h.a.state, "ledger.jsonl"),
				map[string]any{"event": "retired", "agent": "cache", "used": 0, "settled": 20})
			hookRun(t, h.a, []string{"review"}, nil)
			if tc.revived {
				hookRun(t, h.a, []string{"revive", "cache"}, nil)
			}
			cache := filepath.Join(h.a.state, "retired.json")
			if tc.cache == "" {
				if err := os.Remove(cache); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(cache, []byte(tc.cache), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(h.a.state, ".retired-cache-ready"), []byte(tc.marker), 0600); err != nil {
				t.Fatal(err)
			}
			for _, stimulus := range []struct {
				via, event string
				repeat     int
			}{
				{"prompt", fmt.Sprintf(`{"session_id":"prompt","prompt":%q}`, hookPrompt), 1},
				{"prompt", `{"session_id":"short","prompt":"cache"}`, 1},
				{"tool", `{"session_id":"word","tool_input":"cache"}`, 1},
				{"tool", `{"session_id":"turns"}`, 25},
			} {
				for range stimulus.repeat {
					var out, stderr bytes.Buffer
					code := h.a.run([]string{"hook", stimulus.via}, strings.NewReader(stimulus.event), &out, &stderr)
					if code != 0 || out.Len() != 0 || !strings.Contains(stderr.String(), "subconscious review") || strings.Count(stderr.String(), "\n") != 1 {
						t.Fatalf("faulted %s hook exited %d, stdout %q, stderr %q", stimulus.via, code, &out, &stderr)
					}
				}
			}
			if len(h.calls) != 0 {
				t.Fatalf("faulted cache started %v", h.calls)
			}
			hookRun(t, h.a, []string{"review"}, nil)
			hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("repaired"))
			wantStarted := 0
			if tc.revived {
				wantStarted = 1
			}
			if len(h.calls) != wantStarted || len(hookEvents(t, h.a.state, "retired")) != 1 || len(hookEvents(t, h.a.state, "revived")) != wantStarted {
				t.Fatalf("repair started %v or changed retirement history", h.calls)
			}
		})
	}
}

func TestLegacyLedgerWithoutRetirementCacheStillWakes(t *testing.T) {
	for _, stimulus := range []struct {
		name, via string
		event     map[string]any
		repeat    int
	}{
		{"prompt", "prompt", hookTestEvent("prompt"), 1},
		{"short prompt word", "prompt", map[string]any{"session_id": "short", "prompt": "cache"}, 1},
		{"tool word", "tool", map[string]any{"session_id": "word", "tool_input": "cache"}, 1},
		{"turns", "tool", map[string]any{"session_id": "turns"}, 25},
	} {
		t.Run(stimulus.name, func(t *testing.T) {
			h := newHookHarness(t)
			dir, _ := agentsPath()
			writeAgentFile(t, dir, "cache.md", tuneOriginal)
			t.Setenv("SUBCONSCIOUS_EVERY", "25")
			addVerdicts(t, h.a, "cache", 0, 20)
			for range stimulus.repeat {
				hookRun(t, h.a, []string{"hook", stimulus.via}, stimulus.event)
			}
			if len(h.calls) != 1 {
				t.Fatalf("legacy %s wake started %v", stimulus.name, h.calls)
			}
			hookRun(t, h.a, []string{"review"}, nil)
			hookRun(t, h.a, []string{"review"}, nil)
			hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("after-review"))
			if len(h.calls) != 2 || len(hookEvents(t, h.a.state, "retired")) != 0 {
				t.Fatalf("legacy history after repair started %v or retired", h.calls)
			}
		})
	}
}

func TestRetirementCacheFailureStillDeliversAndFollowsUp(t *testing.T) {
	h := newHookHarness(t)
	h.a.spawnFollowup = func(string) (int, error) { return os.Getpid(), nil }
	if err := os.WriteFile(filepath.Join(h.a.state, "retired.json"), []byte(`{`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(h.a.state, "followups"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.a.state, "followups", "session.json"),
		[]byte(`[{"job":"delivered","agent":"cache","turns_left":1}]`), 0600); err != nil {
		t.Fatal(err)
	}
	hookPlant(t, h.a.state, "session", "ready", time.Second)
	var out, stderr bytes.Buffer
	code := h.a.run([]string{"hook", "tool"}, strings.NewReader(`{"session_id":"session"}`), &out, &stderr)
	if code != 0 || !strings.Contains(hookToolText(t, out.String()), hookNote) || !strings.Contains(stderr.String(), "retired.json") {
		t.Fatalf("faulted hook exited %d, stdout %q, stderr %q", code, &out, &stderr)
	}
	if _, err := os.Stat(filepath.Join(h.a.state, "runs", "delivered", "followup.json")); err != nil {
		t.Fatalf("cache failure prevented pending follow-up: %v", err)
	}
	if len(h.calls) != 0 {
		t.Fatalf("cache failure started new wakes: %v", h.calls)
	}
}

func TestReviveRepairsCacheBeforeChangingRetirement(t *testing.T) {
	dir := testAgentsDir(t)
	writeAgentFile(t, dir, "cache.md", tuneOriginal)
	a := app{state: t.TempDir()}
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"event": "retired", "agent": "cache", "used": 3, "settled": 20})
	cache := filepath.Join(a.state, "retired.json")
	if err := os.Mkdir(cache, 0700); err != nil {
		t.Fatal(err)
	}
	expectRefusal(t, a, "retired.json", "revive", "cache")
	if rows := hookEvents(t, a.state, "revived"); len(rows) != 0 {
		t.Fatalf("failed reconciliation published revival: %v", rows)
	}
	if err := os.Remove(cache); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cache, []byte(`{"cache":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	hookRun(t, a, []string{"revive", "cache"}, nil)
	expectRefusal(t, a, "not retired", "revive", "cache")
	if got := workerRead(t, cache); strings.TrimSpace(got) != "{}" {
		t.Fatalf("repaired retirement cache = %q", got)
	}
	if rows := hookEvents(t, a.state, "revived"); len(rows) != 1 {
		t.Fatalf("revived rows = %v", rows)
	}
}

func TestReviveReconcilesEveryPendingRetirement(t *testing.T) {
	for _, tc := range []struct {
		name, target, cache string
	}{
		{"pending target", "cache", `{"other":true}`},
		{"other retired target", "other", `{"cache":true}`},
		{"unmarked target", "legacy", `{"cache":true,"other":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			dir, _ := agentsPath()
			for _, name := range []string{"cache", "other", "legacy"} {
				writeAgentFile(t, dir, name+".md", tuneOriginal)
			}
			addVerdicts(t, h.a, "cache", 3, 16)
			addVerdicts(t, h.a, "legacy", 0, 20)
			checkinRows(t, filepath.Join(h.a.state, "ledger.jsonl"),
				map[string]any{"event": "reviewed", "agent": "cache", "verdict": "ignored", "retirement_check": true},
				map[string]any{"event": "retired", "agent": "other", "used": 0, "settled": 20})
			marker := filepath.Join(h.a.state, ".retired-cache-ready")
			if err := os.Mkdir(marker, 0700); err != nil {
				t.Fatal(err)
			}
			expectRefusal(t, h.a, ".retired-cache-ready", "revive", tc.target)
			if len(hookEvents(t, h.a.state, "retired")) != 1 || len(hookEvents(t, h.a.state, "revived")) != 0 {
				t.Fatal("failed reconciliation changed retirement history")
			}
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(marker, []byte("false"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(h.a.state, "retired.json"), []byte(`{"other":true}`), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.target == "legacy" {
				expectRefusal(t, h.a, "not retired", "revive", tc.target)
			} else if got := hookRun(t, h.a, []string{"revive", tc.target}, nil); got != tc.target+", probation 0/20\n" {
				t.Fatalf("revive output = %q", got)
			}
			hookRun(t, h.a, []string{"review"}, nil)
			hookRun(t, h.a, []string{"review"}, nil)
			expectRefusal(t, h.a, "not retired", "revive", tc.target)
			rows := hookEvents(t, h.a.state, "retired")
			if len(rows) != 2 || rows[1]["agent"] != "cache" || rows[1]["used"] != float64(3) || rows[1]["settled"] != float64(20) {
				t.Fatalf("reconciled retirements = %v", rows)
			}
			if got := strings.TrimSpace(workerRead(t, filepath.Join(h.a.state, "retired.json"))); got != tc.cache {
				t.Fatalf("revived cache = %q, want %s", got, tc.cache)
			}
			hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("after-revival"))
			started := map[string]bool{}
			for _, row := range hookEvents(t, h.a.state, "started") {
				started[row["agent"].(string)] = true
			}
			if !started["legacy"] || started["cache"] != (tc.target == "cache") || started["other"] != (tc.target == "other") {
				t.Fatalf("wakes after revival = %v", started)
			}
			wantRevived := 1
			if tc.target == "legacy" {
				wantRevived = 0
			}
			if len(hookEvents(t, h.a.state, "revived")) != wantRevived {
				t.Fatal("revival duplicated or revived an unmarked mind")
			}
		})
	}
}

func TestReviveAndStatusCommands(t *testing.T) {
	dir := testAgentsDir(t)
	for _, name := range []string{"aa", "bb", "cc"} {
		writeAgentFile(t, dir, name+".md", tuneOriginal)
	}
	a := app{state: t.TempDir()}
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", "/usr/bin/false")
	addVerdicts(t, a, "aa", 3, 17)
	addVerdicts(t, a, "cc", 4, 16)
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"event": "retired", "agent": "aa", "used": 3, "settled": 20},
		map[string]any{"event": "retired", "agent": "research", "used": 0, "settled": 20})
	cache := filepath.Join(a.state, "retired.json")
	if err := os.WriteFile(cache, []byte(`{"aa":true,"research":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("bb\t%s/bb.md\tprobation 0/20\ncc\t%s/cc.md\tpersists 4/20 used\naa\t%s/aa.md\tretired 3/20 used\n", dir, dir, dir)
	if got := hookRun(t, a, []string{"agents"}, nil); got != want {
		t.Fatalf("agents = %q, want %q", got, want)
	}
	if got := hookRun(t, a, []string{"record"}, nil); !strings.Contains(got, ", retired 3/20 used\n") || strings.Contains(got, "research:") {
		t.Fatalf("record = %q", got)
	}
	if got := hookRun(t, a, []string{"record", "aa"}, nil); !strings.HasPrefix(got, "aa, retired 3/20 used\n") {
		t.Fatalf("record aa = %q", got)
	}
	if got := hookRun(t, a, []string{"stats"}, nil); !strings.Contains(got, "Sub-minds: 1 active, 1 on probation, 1 retired\n") {
		t.Fatalf("stats = %q", got)
	}
	expectRefusal(t, a, "retired", "research", "Investigate the cache.", "--agent", "aa")
	expectRefusal(t, a, "subconscious revive", "tune", "aa")
	expectRefusal(t, a, "not retired", "revive", "bb")
	expectRefusal(t, a, "unknown sub-mind", "revive", "research")
	expectRefusal(t, a, "unknown sub-mind", "revive", "missing")
	if got := hookRun(t, a, []string{"revive", "aa"}, nil); got != "aa, probation 0/20\n" {
		t.Fatalf("revive aa = %q", got)
	}
	expectRefusal(t, a, "not retired", "revive", "aa")
	if rows := hookEvents(t, a.state, "revived"); len(rows) != 1 || rows[0]["agent"] != "aa" {
		t.Fatalf("revived rows = %v", rows)
	}
	if got := workerRead(t, cache); strings.TrimSpace(got) != `{"research":true}` {
		t.Fatalf("revived cache = %q", got)
	}
	if got := hookRun(t, a, []string{"record", "aa"}, nil); !strings.HasPrefix(got, "aa, probation 0/20\n") {
		t.Fatalf("revived record = %q", got)
	}
}

func TestRetiredFilesDoNotTakeAnActiveSlot(t *testing.T) {
	dir := testAgentsDir(t)
	a := app{state: t.TempDir()}
	for i := range 10 {
		writeAgentFile(t, dir, fmt.Sprintf("mind-%d.md", i), "Read the project history.")
	}
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"event": "retired", "agent": "mind-0", "used": 0, "settled": 20})
	got := hookRun(t, a, []string{"agents"}, nil)
	if strings.Count(got, "\tprobation 0/20\n") != 8 || !strings.Contains(got, "mind-8\t") ||
		strings.Contains(got, "mind-9\t") || !strings.Contains(got, "\nmind-0\t") {
		t.Fatalf("agents with eight active files = %q", got)
	}
}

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

func TestStatusesCountOnlyValuedConfiguredRules(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		rules        []*ruleValue
		valued       int
	}{
		{
			name: "unvalued exploration", status: "not yet valued",
			rules: []*ruleValue{
				{Stimulus: "prompt", Call: "explore"},
				{Stimulus: "turns", Call: "explore"},
			},
		},
		{
			name: "valued current rules", status: "keep (2 rules valued)", valued: 1,
			rules: []*ruleValue{
				{Stimulus: "prompt", Call: "keep", Utility: &[3]float64{1, 2, 3}},
				{Stimulus: "word:cache", Call: "keep", Utility: &[3]float64{1, 2, 3}},
			},
		},
		{
			name: "valued uncertain rule", status: "explore (1 rules valued)", valued: 1,
			rules: []*ruleValue{
				{Stimulus: "turns", Call: "explore", Utility: &[3]float64{-1, 0, 1}},
			},
		},
		{
			name: "obsolete valued rule", status: "not yet valued",
			rules: []*ruleValue{
				{Stimulus: "word:removed", Call: "keep", Utility: &[3]float64{1, 2, 3}},
			},
		},
		{
			name: "mixed current and obsolete rules", status: "explore (1 rules valued)", valued: 1,
			rules: []*ruleValue{
				{Stimulus: "prompt", Call: "explore", Utility: &[3]float64{-1, 0, 1}},
				{Stimulus: "turns", Call: "explore"},
				{Stimulus: "word:removed", Call: "keep", Utility: &[3]float64{1, 2, 3}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := testAgentsDir(t)
			writeAgentFile(t, dir, "cache.md", tuneOriginal)
			a := app{state: t.TempDir()}
			for _, rule := range tc.rules {
				rule.Agent = "cache"
			}
			if err := writeJSONAtomic(filepath.Join(a.state, "value.json"), valueReport{Generated: time.Now().UTC(), Rules: tc.rules}); err != nil {
				t.Fatal(err)
			}
			checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), map[string]any{
				"at": time.Now().Unix(), "event": "started", "agent": "cache", "job": "observed", "stimulus": "prompt",
			})
			if got := hookRun(t, a, []string{"record", "cache"}, nil); !strings.HasPrefix(got, "cache, "+tc.status+"\n") {
				t.Fatalf("record = %q, want status %q", got, tc.status)
			}
			if got := hookRun(t, a, []string{"agents"}, nil); got != fmt.Sprintf("cache\t%s\t%s\n", filepath.Join(dir, "cache.md"), tc.status) {
				t.Fatalf("agents = %q, want status %q", got, tc.status)
			}
			if got := hookRun(t, a, []string{"stats"}, nil); !strings.Contains(got, fmt.Sprintf("Sub-minds: %d valued, %d not yet valued, 0 retired\n", tc.valued, 1-tc.valued)) {
				t.Fatalf("stats = %q", got)
			}
			data := dashboardJSON(t, a, "")
			if len(data.Minds) != 1 || data.Minds[0].Name != "cache" || data.Minds[0].Status != tc.status {
				t.Fatalf("dashboard minds = %+v, want status %q", data.Minds, tc.status)
			}
		})
	}
}

func TestRetirementRequiresCurrentConfiguration(t *testing.T) {
	dir := testAgentsDir(t)
	writeAgentFile(t, dir, "cache.md", tuneOriginal)
	a := app{state: t.TempDir()}
	valueCalls(t, a, map[string]string{"cache": "retire"})
	writeAgentFile(t, dir, "cache.md", strings.Replace(tuneOriginal, "cache, retry", "cache, retry, expiry", 1))
	hookRun(t, a, []string{"review"}, nil)
	if got := hookRun(t, a, []string{"record", "cache"}, nil); !strings.HasPrefix(got, "cache, explore (4 rules valued)\n") {
		t.Fatalf("changed configuration inherited retirement: %q", got)
	}
	t.Setenv("SUBCONSCIOUS_AGENTS", "relative")
	hookRun(t, a, []string{"review"}, nil)
	if got := workerRead(t, filepath.Join(a.state, retiredFile)); strings.TrimSpace(got) != "{}" {
		t.Fatalf("unreadable configuration retired a mind: %q", got)
	}
	if rows := hookEvents(t, a.state, "retired"); len(rows) != 0 {
		t.Fatalf("incomplete configuration retired a mind: %v", rows)
	}
	expectRefusal(t, a, "SUBCONSCIOUS_AGENTS must be an absolute path", "agents")
}

func TestVerdictRequiresInvalidatingReadableRetirementCache(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-only directories do not reject root writes")
	}
	for _, turns := range []bool{false, true} {
		t.Run(fmt.Sprintf("turns=%v", turns), func(t *testing.T) {
			checkinJudge(t, `{"verdict":"ignored","cause":"off-topic","reason":"not used"}`)
			a := app{state: t.TempDir()}
			valueCalls(t, a, map[string]string{"research": "explore"})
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
			if rows := hookEvents(t, a.state, "reviewed"); len(rows) != 0 {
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

func TestRetiredSubMindDoesNotWakeButStillFollowsUp(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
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
		map[string]any{"event": "retired", "agent": "cache", "selected_by": "value"})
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
				map[string]any{"event": "retired", "agent": "cache", "selected_by": "value"})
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
	// Follow-ups run only while learning is on; the test package turns it off
	// by default (cost_test.go init) since the learning switch landed.
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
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
		map[string]any{"event": "retired", "agent": "cache", "selected_by": "value"})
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

func TestReviveAndStatusCommands(t *testing.T) {
	dir := testAgentsDir(t)
	for _, name := range []string{"aa", "bb", "cc"} {
		writeAgentFile(t, dir, name+".md", tuneOriginal)
	}
	a := app{state: t.TempDir()}
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", "/usr/bin/false")
	valueCalls(t, a, map[string]string{"aa": "explore", "cc": "keep"})
	var report valueReport
	if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
		t.Fatal(err)
	}
	for _, rule := range report.Rules {
		if rule.Agent == "cc" && rule.Stimulus == "word:cache" {
			rule.Call = "retire"
		}
	}
	if err := writeJSONAtomic(filepath.Join(a.state, "value.json"), report); err != nil {
		t.Fatal(err)
	}
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"event": "retired", "agent": "aa", "selected_by": "value"},
		map[string]any{"event": "retired", "agent": "research", "selected_by": "value"})
	cache := filepath.Join(a.state, "retired.json")
	if err := os.WriteFile(cache, []byte(`{"aa":true,"research":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("bb\t%s/bb.md\tnot yet valued\ncc\t%s/cc.md\tkeep (4 rules valued)\naa\t%s/aa.md\tretired\n", dir, dir, dir)
	if got := hookRun(t, a, []string{"agents"}, nil); got != want {
		t.Fatalf("agents = %q, want %q", got, want)
	}
	if got := hookRun(t, a, []string{"record"}, nil); !strings.Contains(got, ", retired\n") || strings.Contains(got, "research:") {
		t.Fatalf("record = %q", got)
	}
	if got := hookRun(t, a, []string{"record", "aa"}, nil); !strings.HasPrefix(got, "aa, retired\n") {
		t.Fatalf("record aa = %q", got)
	}
	if got := hookRun(t, a, []string{"stats"}, nil); !strings.Contains(got, "Sub-minds: 1 valued, 1 not yet valued, 1 retired\n") {
		t.Fatalf("stats = %q", got)
	}
	expectRefusal(t, a, "retired", "research", "Investigate the cache.", "--agent", "aa")
	expectRefusal(t, a, "subconscious revive", "tune", "aa")
	expectRefusal(t, a, "not retired", "revive", "bb")
	expectRefusal(t, a, "unknown sub-mind", "revive", "research")
	expectRefusal(t, a, "unknown sub-mind", "revive", "missing")
	if got := hookRun(t, a, []string{"revive", "aa"}, nil); got != "aa, not yet valued\n" {
		t.Fatalf("revive aa = %q", got)
	}
	expectRefusal(t, a, "not retired", "revive", "aa")
	if rows := hookEvents(t, a.state, "revived"); len(rows) != 1 || rows[0]["agent"] != "aa" {
		t.Fatalf("revived rows = %v", rows)
	}
	if got := workerRead(t, cache); strings.TrimSpace(got) != `{"research":true}` {
		t.Fatalf("revived cache = %q", got)
	}
	if got := hookRun(t, a, []string{"record", "aa"}, nil); !strings.HasPrefix(got, "aa, not yet valued\n") {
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
		map[string]any{"event": "retired", "agent": "mind-0", "selected_by": "value"})
	got := hookRun(t, a, []string{"agents"}, nil)
	if strings.Count(got, "\tnot yet valued\n") != 8 || !strings.Contains(got, "mind-8\t") ||
		strings.Contains(got, "mind-9\t") || !strings.Contains(got, "\nmind-0\t") {
		t.Fatalf("agents with eight active files = %q", got)
	}
}

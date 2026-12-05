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

func TestRetirementAfterReview(t *testing.T) {
	for _, tc := range []struct {
		name, call, secondCall, status string
		viaFollowup, retired           bool
		revivedAgo                     time.Duration
	}{
		{"unvalued", "", "", "not yet valued", false, false, 0},
		{"explore", "explore", "", "not yet valued", false, false, 0},
		{"one explored rule prevents retirement", "retire", "explore", "explore (4 rules valued)", false, false, 0},
		{"keep", "keep", "", "keep (4 rules valued)", false, false, 0},
		{"retire after review", "retire", "", "retired", false, true, 0},
		{"all configured rules retire", "retire", "retire", "retired", false, true, 0},
		{"retire after followup", "retire", "", "retired", true, true, 0},
		{"recent revival", "retire", "", "explore (4 rules valued)", false, false, 6 * 24 * time.Hour},
		{"revival grace boundary", "retire", "", "retired", false, true, 7 * 24 * time.Hour},
		{"revival grace elapsed", "retire", "", "retired", false, true, 8 * 24 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkinJudge(t, `{"verdict":"ignored","cause":"off-topic","reason":"not relevant"}`)
			dir := testAgentsDir(t)
			writeAgentFile(t, dir, "research.md", tuneOriginal)
			a := app{state: t.TempDir()}
			if tc.call != "" {
				valueCalls(t, a, map[string]string{"research": tc.call})
			}
			if tc.secondCall != "" {
				var report valueReport
				if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
					t.Fatal(err)
				}
				for _, rule := range report.Rules {
					if rule.Stimulus == "word:cache" {
						rule.Call = tc.secondCall
						if tc.secondCall == "explore" {
							rule.Utility = &[3]float64{-1, 0, 1}
						}
					}
				}
				if err := writeJSONAtomic(filepath.Join(a.state, "value.json"), report); err != nil {
					t.Fatal(err)
				}
			}
			if tc.revivedAgo != 0 {
				var report valueReport
				if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
					t.Fatal(err)
				}
				checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), map[string]any{
					"event": "revived", "agent": "research", "at": report.Generated.Add(-tc.revivedAgo).Unix(),
				})
			}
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
			if len(rows) != 1 || rows[0]["agent"] != "research" || rows[0]["selected_by"] != "value" {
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
			if got := hookRun(t, a, []string{"agents"}, nil); !strings.HasSuffix(got, "\tretired\n") {
				t.Fatalf("retired sub-mind's status after another verdict = %q", got)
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

func TestRetirementRequiresEveryConfiguredRule(t *testing.T) {
	for _, tc := range []struct {
		name, missing, staleCall, currentCall string
		variant, retired                      bool
	}{
		{name: "missing prompt", missing: "prompt"},
		{name: "missing turns", missing: "turns"},
		{name: "missing first word", missing: "word:cache"},
		{name: "missing second word", missing: "word:retry"},
		{name: "variant missing word", missing: "word:retry", variant: true},
		{name: "complete variant", variant: true, retired: true},
		{name: "removed word was kept", staleCall: "keep", retired: true},
		{name: "removed word was exploring", staleCall: "explore", retired: true},
		{name: "removed keep does not keep exploring rules", staleCall: "keep", currentCall: "explore"},
		{name: "removed explore does not change exploring rules", staleCall: "explore", currentCall: "explore"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := testAgentsDir(t)
			writeAgentFile(t, dir, "cache.md", tuneOriginal)
			a := app{state: t.TempDir()}
			name := "cache"
			if tc.variant {
				name = "cache-v1"
				if err := os.Mkdir(filepath.Join(a.state, variantsDir), 0700); err != nil {
					t.Fatal(err)
				}
				if err := writeJSONAtomic(filepath.Join(a.state, variantsDir, name+".json"), variant{
					Parent: "cache", Markdown: tuneOriginal,
				}); err != nil {
					t.Fatal(err)
				}
			}
			call := tc.currentCall
			if call == "" {
				call = "retire"
			}
			valueCalls(t, a, map[string]string{name: call})
			var report valueReport
			if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
				t.Fatal(err)
			}
			for i, rule := range report.Rules {
				if rule.Stimulus == tc.missing {
					report.Rules = append(report.Rules[:i], report.Rules[i+1:]...)
					break
				}
			}
			valuedRules := len(report.Rules)
			if tc.staleCall != "" {
				report.Rules = append(report.Rules, &ruleValue{Agent: name, Stimulus: "word:removed", Call: tc.staleCall, Utility: &[3]float64{1, 2, 3}})
			}
			if err := writeJSONAtomic(filepath.Join(a.state, "value.json"), report); err != nil {
				t.Fatal(err)
			}
			hookRun(t, a, []string{"review"}, nil)
			status := fmt.Sprintf("explore (%d rules valued)", valuedRules)
			if call == "explore" {
				status = "not yet valued"
			}
			if tc.retired {
				status = "retired"
			}
			if got := hookRun(t, a, []string{"record", name}, nil); !strings.HasPrefix(got, name+", "+status+"\n") {
				t.Fatalf("record = %q, want %s", got, status)
			}
			rows := hookEvents(t, a.state, "retired")
			var cached map[string]bool
			if err := readJSON(filepath.Join(a.state, retiredFile), &cached); err != nil {
				t.Fatal(err)
			}
			if cached[name] != tc.retired || (len(rows) == 1) != tc.retired || len(rows) > 1 {
				t.Fatalf("retirement rows %v, cache %v, want retired=%v", rows, cached, tc.retired)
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

func TestRetirementUsesDurableVerdictsWhenPublishingFails(t *testing.T) {
	for _, tc := range []struct {
		name, by, answer, blocked string
		seedVerdict               bool
		wantVerdicts, wantRetired int
	}{
		{"review cache fails", "review", "used", "retired.json", false, 1, 1},
		{"followup cache fails", "followup", "ignored", "retired.json", false, 1, 1},
		{"append fails", "review", "ignored", "ledger.jsonl", false, 0, 0},
		{"marker invalidation fails", "review", "ignored", ".retired-cache-ready", false, 0, 0},
		{"marker fails after durable verdict", "review", "ignored", ".retired-cache-ready", true, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := testAgentsDir(t)
			writeAgentFile(t, dir, "research.md", tuneOriginal)
			a := app{state: t.TempDir()}
			valueCalls(t, a, map[string]string{"research": "retire"})
			ledger := filepath.Join(a.state, "ledger.jsonl")
			if err := os.WriteFile(ledger, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if tc.seedVerdict {
				checkinRows(t, ledger, map[string]any{"event": "reviewed", "agent": "research", "verdict": "ignored"})
			}
			blocked := filepath.Join(a.state, tc.blocked)
			if tc.blocked == "ledger.jsonl" {
				if os.Geteuid() == 0 {
					t.Skip("read-only files do not reject root appends")
				}
				if err := os.Chmod(blocked, 0400); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(blocked, 0700); err != nil {
				t.Fatal(err)
			}
			var err error
			if tc.seedVerdict {
				err = a.reviewNotes(&bytes.Buffer{})
			} else {
				err = a.saveVerdict(ledgerRow{Job: "job", Agent: "research", Stimulus: "turns"}, "research", tc.by, verdict{Verdict: tc.answer})
			}
			if err == nil || !strings.Contains(err.Error(), tc.blocked) {
				t.Fatalf("publication error = %v, want %s", err, tc.blocked)
			}
			if rows := hookEvents(t, a.state, "reviewed"); len(rows) != tc.wantVerdicts {
				t.Fatalf("durable verdicts = %v, want %d", rows, tc.wantVerdicts)
			}
			if !tc.seedVerdict && tc.wantVerdicts != 0 {
				row := hookEvents(t, a.state, "reviewed")[0]
				if row["verdict"] != tc.answer || row["by"] != tc.by {
					t.Fatalf("durable verdict = %v", row)
				}
				if _, present := row["interval"]; present {
					t.Fatalf("turns verdict contains an adaptive interval: %v", row)
				}
			}
			if rows := hookEvents(t, a.state, "retired"); len(rows) != tc.wantRetired {
				t.Fatalf("retirements = %v, want %d", rows, tc.wantRetired)
			}
			if tc.blocked == "retired.json" {
				a.spawn = func(string) (int, error) {
					t.Fatal("retired sub-mind woke after cache publication failed")
					return 0, nil
				}
				hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("failed-publication"))
			}
			if tc.blocked == "ledger.jsonl" {
				if err := os.Chmod(blocked, 0600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Remove(blocked); err != nil {
				t.Fatal(err)
			}
			hookRun(t, a, []string{"review"}, nil)
			hookRun(t, a, []string{"review"}, nil)
			if got := strings.TrimSpace(workerRead(t, filepath.Join(a.state, "retired.json"))); got != `{"research":true}` {
				t.Fatalf("repaired retirement cache = %q", got)
			}
			rows := hookEvents(t, a.state, "retired")
			if len(rows) != 1 || rows[0]["agent"] != "research" || rows[0]["selected_by"] != "value" {
				t.Fatalf("repaired retirement = %v", rows)
			}
			if rows := hookEvents(t, a.state, "reviewed"); len(rows) != tc.wantVerdicts {
				t.Fatalf("repair changed verdicts: %v", rows)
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
	valueCalls(t, h.a, map[string]string{"cache": "retire"})
	ledger := filepath.Join(h.a.state, "ledger.jsonl")
	checkinRows(t, ledger, map[string]any{
		"event": "reviewed", "agent": "cache", "job": "settled", "verdict": "ignored",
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
		if err := encodeJSON(later, map[string]any{"event": "reviewed", "agent": "cache", "verdict": "used"}); err != nil {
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
	if got := hookRun(t, h.a, []string{"agents"}, nil); !strings.HasSuffix(got, "\tretire (4 rules valued)\n") {
		t.Fatalf("pending retirement status = %q", got)
	}
	if got := hookRun(t, h.a, []string{"record", "cache"}, nil); !strings.HasPrefix(got, "cache, retire (4 rules valued)\n") {
		t.Fatalf("pending retirement record = %q", got)
	}
	if got := hookRun(t, h.a, []string{"stats"}, nil); !strings.Contains(got, "Sub-minds: 1 valued, 0 not yet valued, 0 retired\n") {
		t.Fatalf("pending retirement stats = %q", got)
	}
	if err := os.Chmod(ledger, 0600); err != nil {
		t.Fatal(err)
	}
	hookRun(t, h.a, []string{"review"}, nil)
	hookRun(t, h.a, []string{"review"}, nil)
	rows := hookEvents(t, h.a.state, "retired")
	if len(rows) != 1 || rows[0]["agent"] != "cache" || rows[0]["selected_by"] != "value" {
		t.Fatalf("recovered retirement = %v, want cache selected by value once", rows)
	}
	if rows := hookEvents(t, h.a.state, "reviewed"); len(rows) != 3 {
		t.Fatalf("retirement repair changed verdicts: %v", rows)
	}
	if got := hookRun(t, h.a, []string{"agents"}, nil); !strings.HasSuffix(got, "\tretired\n") {
		t.Fatalf("retired status = %q", got)
	}
	expectRefusal(t, h.a, "retired", "research", "Investigate cache", "--agent", "cache")
	expectRefusal(t, h.a, "retired", "tune", "cache")
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("retired"))
	if len(h.calls) != 0 {
		t.Fatalf("recovered retired mind woke: %v", h.calls)
	}
	hookRun(t, h.a, []string{"revive", "cache"}, nil)
	hookRun(t, h.a, []string{"review"}, nil)
	hookRun(t, h.a, []string{"review"}, nil)
	if got := hookRun(t, h.a, []string{"agents"}, nil); !strings.HasSuffix(got, "\texplore (4 rules valued)\n") {
		t.Fatalf("revived mind inherited retirement eligibility: %q", got)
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

func TestRetirementBatchAppendsEveryEventBeforePublishingCache(t *testing.T) {
	h := newHookHarness(t)
	dir, _ := agentsPath()
	for _, name := range []string{"cache", "other"} {
		writeAgentFile(t, dir, name+".md", tuneOriginal)
	}
	valueCalls(t, h.a, map[string]string{"cache": "retire", "other": "retire"})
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
			valueCalls(t, h.a, map[string]string{"cache": "retire"})
			checkinRows(t, filepath.Join(h.a.state, "ledger.jsonl"),
				map[string]any{"event": "reviewed", "agent": "cache", "verdict": "ignored"},
				map[string]any{"event": "retired", "agent": "other", "selected_by": "value"})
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
			} else if got := hookRun(t, h.a, []string{"revive", tc.target}, nil); got != tc.target+", not yet valued\n" {
				t.Fatalf("revive output = %q", got)
			}
			hookRun(t, h.a, []string{"review"}, nil)
			hookRun(t, h.a, []string{"review"}, nil)
			expectRefusal(t, h.a, "not retired", "revive", tc.target)
			rows := hookEvents(t, h.a.state, "retired")
			if len(rows) != 2 || rows[1]["agent"] != "cache" || rows[1]["selected_by"] != "value" {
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

package subconscious

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTakesTurnGivesEachStimulusToExactlyOneRival(t *testing.T) {
	first := 0
	for i := range 2000 {
		id := strconv.Itoa(i)
		a, b := takesTurn("cache", "cache-v1", id), takesTurn("cache-v1", "cache", id)
		if a == b {
			t.Fatalf("wake %s: both or neither took the turn", id)
		}
		if a {
			first++
		}
	}
	if first < 900 || first > 1100 {
		t.Fatalf("parent took %d of 2000 turns, want about half", first)
	}
}

func TestRuleStimulusValuesEachTriggerWord(t *testing.T) {
	for _, tc := range []struct{ stimulus, word, want string }{
		{"word", "cache", "word:cache"}, {"word", "", "word"}, {"prompt", "cache", "prompt"}, {"turns", "", "turns"},
	} {
		if got := ruleStimulus(tc.stimulus, tc.word); got != tc.want {
			t.Fatalf("ruleStimulus(%q, %q) = %q, want %q", tc.stimulus, tc.word, got, tc.want)
		}
	}
}

func TestRevivedVariantWaitsInOneReciprocalCompetition(t *testing.T) {
	h := newHookHarness(t)
	hookRivals(t, h, "deadlock", "deadlock")
	if err := writeJSON(filepath.Join(h.a.state, variantsDir, "cache-v2.json"), variant{
		Parent: "cache", Markdown: "---\nwords: deadlock\nwhen: Look into prior failures.\n---\nCheck earlier incidents.",
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.a.changeRetirement(map[string]any{"event": "retired", "agent": "cache-v1"}, map[string]bool{"cache-v1": true}); err != nil {
		t.Fatal(err)
	}
	assertPopulation := func(wantPair string) {
		t.Helper()
		retired, err := h.a.readRetired()
		if err != nil {
			t.Fatal(err)
		}
		for _, includeRetired := range []bool{false, true} {
			minds, err := h.a.loadMinds(retired, includeRetired)
			if err != nil {
				t.Fatal(err)
			}
			rivals := map[string]string{}
			for _, mind := range minds {
				rivals[mind.Name] = mind.Rival
			}
			if rivals["cache"] != wantPair || rivals[wantPair] != "cache" {
				t.Fatalf("inspection=%v rivals=%v, want pair cache/%s", includeRetired, rivals, wantPair)
			}
			for name, rival := range rivals {
				if rival != "" && rivals[rival] != name {
					t.Fatalf("nonreciprocal pair: %v", rivals)
				}
			}
			wantCount := 2
			if includeRetired {
				wantCount = 3
			}
			if len(minds) != wantCount {
				t.Fatalf("inspection=%v population=%v, want %d minds", includeRetired, rivals, wantCount)
			}
		}
	}
	assertPopulation("cache-v2")
	hookRun(t, h.a, []string{"revive", "cache-v1"}, nil)
	assertPopulation("cache-v1")
	listing := hookRun(t, h.a, []string{"agents"}, nil)
	if !strings.Contains(listing, "cache-v1\tvariant of cache\t") || !strings.Contains(listing, "cache-v2\tvariant of cache\t") {
		t.Fatalf("active siblings missing from agents: %s", listing)
	}
	t.Setenv("SUBCONSCIOUS_EVERY", "25")
	for i, via := range []string{"prompt", "tool"} {
		session := "s" + strconv.Itoa(i)
		if err := h.a.writeSession(session, sessionState{Turns: map[string]int{"cache": 2, "cache-v1": 24, "cache-v2": 19}}); err != nil {
			t.Fatal(err)
		}
		hookRun(t, h.a, []string{"hook", via}, hookTestEvent(session))
		rows := hookEvents(t, h.a.state, "started")
		if len(rows) != i+1 || (rows[i]["agent"] != "cache" && rows[i]["agent"] != "cache-v1") {
			t.Fatalf("revived population started more than one competitor: %v", rows)
		}
		state, err := h.a.readSession(session)
		if err != nil || state.Turns["cache"] != 0 || state.Turns["cache-v1"] != 0 || state.Turns["cache-v2"] != 19 {
			t.Fatalf("revived pair counters=%v, error=%v", state.Turns, err)
		}
		if via == "tool" && (rows[i]["stimulus"] != "turns" || rows[i]["steps"] != float64(25)) {
			t.Fatalf("paired maximum counter did not trigger periodic work: %v", rows[i])
		}
	}
	if err := h.a.changeRetirement(map[string]any{"event": "retired", "agent": "cache-v2"}, map[string]bool{"cache-v2": true}); err != nil {
		t.Fatal(err)
	}
	hookRun(t, h.a, []string{"revive", "cache-v2"}, nil)
	assertPopulation("cache-v1")
	if err := h.a.changeRetirement(map[string]any{"event": "retired", "agent": "cache-v1"}, map[string]bool{"cache-v1": true}); err != nil {
		t.Fatal(err)
	}
	assertPopulation("cache-v2")
	hookRun(t, h.a, []string{"revive", "cache-v1"}, nil)
	if err := h.a.changeRetirement(map[string]any{"event": "retired", "agent": "cache"}, map[string]bool{"cache": true}); err != nil {
		t.Fatal(err)
	}
	for _, includeRetired := range []bool{false, true} {
		minds, err := h.a.loadMinds(map[string]bool{"cache": true}, includeRetired)
		if err != nil {
			t.Fatal(err)
		}
		wantCount := 1
		if includeRetired {
			wantCount = 3
		}
		if len(minds) != wantCount || (!includeRetired && minds[0].Name != "cache-v1") {
			t.Fatalf("retired parent inspection=%v population=%v", includeRetired, minds)
		}
		for _, mind := range minds {
			if mind.Rival != "" {
				t.Fatalf("retired parent retained a competitor: %+v", mind)
			}
		}
	}
	for i, via := range []string{"prompt", "tool"} {
		session := "retired-parent-" + strconv.Itoa(i)
		if err := h.a.writeSession(session, sessionState{Turns: map[string]int{"cache": 24, "cache-v1": 24, "cache-v2": 24}}); err != nil {
			t.Fatal(err)
		}
		hookRun(t, h.a, []string{"hook", via}, hookTestEvent(session))
		rows := hookEvents(t, h.a.state, "started")
		if len(rows) != i+3 || rows[i+2]["agent"] != "cache-v1" {
			t.Fatalf("retired parent dispatched multiple siblings: %v", rows)
		}
	}
}

func TestVaryWritesAVariantThatSplitsItsParentsStimuli(t *testing.T) {
	a, _ := tuneFixture(t, 20)
	prompts := 0
	a.tuneCommand = func(model, prompt string) ([]byte, error) {
		prompts++
		return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n- narrowed when (rows 1-20)\n"), nil
	}
	valueCalls(t, a, map[string]string{"cache": "explore"})
	var report valueReport
	if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := a.vary(report, now); err != nil {
		t.Fatal(err)
	}
	var v variant
	if err := readJSON(filepath.Join(a.state, variantsDir, "cache-v1.json"), &v); err != nil || v.Parent != "cache" || v.Markdown != tuneRevised {
		t.Fatalf("variant = %+v, %v", v, err)
	}
	if rows := hookEvents(t, a.state, "varied"); len(rows) != 1 || rows[0]["agent"] != "cache-v1" || rows[0]["parent"] != "cache" {
		t.Fatalf("varied rows = %v", rows)
	}
	minds, err := a.loadMinds(nil, false)
	if err != nil {
		t.Fatal(err)
	}
	rivals := map[string]string{}
	for _, m := range minds {
		rivals[m.Name] = m.Rival
	}
	if rivals["cache"] != "cache-v1" || rivals["cache-v1"] != "cache" {
		t.Fatalf("rivals = %v", rivals)
	}
	// A paired parent is not varied again, and a recent variation is not repeated.
	if err := a.vary(report, now.Add(time.Hour)); err != nil || prompts != 1 {
		t.Fatalf("second vary ran the writer %d times, err %v", prompts, err)
	}
}

func TestVarySkipsKeptAndUnderSampledSubMinds(t *testing.T) {
	for _, tc := range []struct {
		name  string
		call  string
		wakes int
	}{{"kept", "keep", minExperience}, {"too few wakes", "explore", minExperience - 1}} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := tuneFixture(t, 20)
			a.tuneCommand = func(string, string) ([]byte, error) {
				t.Fatal("writer ran")
				return nil, nil
			}
			report := valueReport{Generated: time.Now().UTC(), Rules: []*ruleValue{{Agent: "cache", Stimulus: "prompt", Wakes: tc.wakes, Call: tc.call}}}
			if err := writeJSONAtomic(filepath.Join(a.state, "value.json"), report); err != nil {
				t.Fatal(err)
			}
			if err := a.vary(report, time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(a.state, variantsDir)); err == nil {
				t.Fatal("variant written")
			}
		})
	}
}

func TestVaryDoesNothingWhenDisabled(t *testing.T) {
	for _, source := range []string{"environment", "off marker"} {
		t.Run(source, func(t *testing.T) {
			t.Setenv("SUBCONSCIOUS", "")
			a, _ := tuneFixture(t, 20)
			a.tuneCommand = func(string, string) ([]byte, error) {
				t.Fatal("writer ran while disabled")
				return nil, nil
			}
			valueCalls(t, a, map[string]string{"cache": "explore"})
			var report valueReport
			if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
				t.Fatal(err)
			}
			if source == "environment" {
				t.Setenv("SUBCONSCIOUS", "off")
			} else {
				hookRun(t, a, []string{"off"}, nil)
			}
			if err := a.vary(report, time.Now()); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{".vary.lock", variantsDir} {
				if _, err := os.Stat(filepath.Join(a.state, name)); !os.IsNotExist(err) {
					t.Fatalf("disabled variation created %s: %v", name, err)
				}
			}
			if events := hookEvents(t, a.state, "varied"); len(events) != 0 {
				t.Fatalf("disabled variation was recorded: %v", events)
			}
		})
	}
}

func TestVaryChecksDisabledBeforeFallback(t *testing.T) {
	for _, source := range []string{"enabled", "off marker", "environment"} {
		t.Run(source, func(t *testing.T) {
			t.Setenv("SUBCONSCIOUS", "")
			a, path := tuneFixture(t, 20)
			valueCalls(t, a, map[string]string{"cache": "explore"})
			var report valueReport
			if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
				t.Fatal(err)
			}
			failure := errors.New("first writer failed")
			var models []string
			a.tuneCommand = func(model, _ string) ([]byte, error) {
				models = append(models, model)
				if len(models) == 1 {
					if source == "off marker" {
						hookRun(t, a, []string{"off"}, nil)
					} else if source == "environment" {
						t.Setenv("SUBCONSCIOUS", "off")
					}
					return nil, failure
				}
				return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n"), nil
			}
			err := a.vary(report, time.Now())
			wantModels := []string{"claude-fable-5-2"}
			if source == "enabled" {
				wantModels = append(wantModels, "claude-opus-5-5")
				if err != nil {
					t.Fatal(err)
				}
				var v variant
				if err := readJSON(filepath.Join(a.state, variantsDir, "cache-v1.json"), &v); err != nil || v.Markdown != tuneRevised || v.Model != "claude-opus-5-5" {
					t.Fatalf("fallback variant = %+v, %v", v, err)
				}
				if rows := hookEvents(t, a.state, "varied"); len(rows) != 1 || rows[0]["model"] != "claude-opus-5-5" {
					t.Fatalf("varied events = %v", rows)
				}
			} else {
				if !errors.Is(err, failure) {
					t.Fatalf("variation error = %v, want %v", err, failure)
				}
				if rows := hookEvents(t, a.state, "varied"); len(rows) != 0 {
					t.Fatalf("disabled variation was recorded: %v", rows)
				}
				if _, err := os.Stat(filepath.Join(a.state, variantsDir)); !os.IsNotExist(err) {
					t.Fatalf("disabled variation created variants: %v", err)
				}
			}
			if !reflect.DeepEqual(models, wantModels) {
				t.Fatalf("writers = %v, want %v", models, wantModels)
			}
			for _, event := range []string{"utility_attempt_started", "utility_attempt_finished"} {
				if rows := hookEvents(t, a.state, event); len(rows) != len(wantModels) {
					t.Fatalf("%s events = %v, want %d attempts", event, rows, len(wantModels))
				}
			}
			if got := workerRead(t, path); got != tuneOriginal {
				t.Fatalf("parent file = %q", got)
			}
		})
	}
}

func TestVaryDoesNotCreateStateWhenEnvironmentDisabled(t *testing.T) {
	t.Setenv("SUBCONSCIOUS", "off")
	a := app{state: filepath.Join(t.TempDir(), "state")}
	if err := a.vary(valueReport{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.state); !os.IsNotExist(err) {
		t.Fatalf("disabled variation created state: %v", err)
	}
}

func TestValueReportRetiresSubMindOnlyWhenEveryRuleRetires(t *testing.T) {
	a, _ := tuneFixture(t, 0)
	report := valueReport{Generated: time.Now().UTC(), Rules: []*ruleValue{
		{Agent: "cache", Stimulus: "prompt", Call: "retire"}, {Agent: "cache", Stimulus: "word:cache", Call: "explore"},
		{Agent: "cache", Stimulus: "turns", Call: "retire"}, {Agent: "cache", Stimulus: "word:retry", Call: "retire"},
	}}
	if err := writeJSONAtomic(filepath.Join(a.state, "value.json"), report); err != nil {
		t.Fatal(err)
	}
	if retired, err := a.syncRetirements(nil); err != nil || retired["cache"] {
		t.Fatalf("retired with an exploring rule: %v %v", retired, err)
	}
	report.Rules[1].Call = "retire"
	if err := writeJSONAtomic(filepath.Join(a.state, "value.json"), report); err != nil {
		t.Fatal(err)
	}
	rows, _ := a.readLedger()
	if retired, err := a.syncRetirements(rows); err != nil || !retired["cache"] {
		t.Fatalf("not retired: %v %v", retired, err)
	}
	// After a revival the same report, measured over days before it, does not retire again.
	rows, _ = a.readLedger()
	rows = append(rows, ledgerRow{Event: "revived", Agent: "cache", At: nowSeconds()})
	if retired, err := a.syncRetirements(rows); err != nil || retired["cache"] {
		t.Fatalf("retired again right after revival: %v %v", retired, err)
	}
}

func TestVaryRewritesRetiredParentsWithoutRevivingThem(t *testing.T) {
	a, path := tuneFixture(t, 20)
	a.tuneCommand = func(string, string) ([]byte, error) {
		return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n"), nil
	}
	valueCalls(t, a, map[string]string{"cache": "retire"})
	hookRun(t, a, []string{"review"}, nil)
	var report valueReport
	if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := a.vary(report, now); err != nil {
		t.Fatal(err)
	}
	var v variant
	if err := readJSON(filepath.Join(a.state, variantsDir, "cache-v1.json"), &v); err != nil || v.Parent != "cache" || v.Markdown != tuneRevised {
		t.Fatalf("retired parent's variant = %+v, %v", v, err)
	}
	var retired map[string]bool
	if err := readJSON(filepath.Join(a.state, retiredFile), &retired); err != nil || !retired["cache"] || retired["cache-v1"] {
		t.Fatalf("retirement cache = %v, %v", retired, err)
	}
	if got := workerRead(t, path); got != tuneOriginal || len(hookEvents(t, a.state, "revived")) != 0 {
		t.Fatalf("variation revived or rewrote the parent: %q", got)
	}
	if out := hookRun(t, a, []string{"agents"}, nil); !strings.Contains(out, path+"\tretired\n") || !strings.Contains(out, "cache-v1\tvariant of cache\tnot yet valued\n") {
		t.Fatalf("population = %q", out)
	}
	if err := a.vary(report, now.Add((learnDays*24+1)*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if events := hookEvents(t, a.state, "varied"); len(events) != 1 {
		t.Fatalf("live variant of retired parent was duplicated: %v", events)
	}
}

func TestVaryHasNoLifetimeAttemptLimit(t *testing.T) {
	for _, storedVariants := range []bool{false, true} {
		t.Run(strconv.FormatBool(storedVariants), func(t *testing.T) {
			a, _ := tuneFixture(t, 20)
			now := time.Now()
			beforeWindow := now.Add(-(learnDays*24 + 1) * time.Hour).Unix()
			for i := 1; i <= 9; i++ {
				name := "cache-v" + strconv.Itoa(i)
				row := map[string]any{"at": beforeWindow, "event": "varied", "parent": "cache", "reason": "writer kept the file"}
				if storedVariants {
					path := filepath.Join(a.state, variantsDir, name+".json")
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := writeJSON(path, variant{Parent: "cache", Markdown: tuneOriginal}); err != nil {
						t.Fatal(err)
					}
					row["agent"] = name
					delete(row, "reason")
					checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), map[string]any{"at": beforeWindow, "event": "retired", "agent": name})
				}
				checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), row)
			}
			a.tuneCommand = func(string, string) ([]byte, error) {
				return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n"), nil
			}
			valueCalls(t, a, map[string]string{"cache": "explore"})
			var report valueReport
			if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
				t.Fatal(err)
			}
			if err := a.vary(report, now); err != nil {
				t.Fatal(err)
			}
			var v variant
			if err := readJSON(filepath.Join(a.state, variantsDir, "cache-v10.json"), &v); err != nil || v.Markdown != tuneRevised {
				t.Fatalf("tenth attempt = %+v, %v", v, err)
			}
			if events := hookEvents(t, a.state, "varied"); len(events) != 10 || events[9]["agent"] != "cache-v10" {
				t.Fatalf("variation history = %v", events)
			}
		})
	}
}

func TestVaryThrottlesUnchangedWritersForOneReportWindow(t *testing.T) {
	a, _ := tuneFixture(t, 20)
	valueCalls(t, a, map[string]string{"cache": "explore"})
	var report valueReport
	if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
		t.Fatal(err)
	}
	answer := tuneOriginal
	a.tuneCommand = func(string, string) ([]byte, error) {
		return []byte("<<<FILE\n" + answer + "FILE>>>\nChanges:\n"), nil
	}
	now := time.Now()
	for _, at := range []time.Time{now, now.Add(time.Hour)} {
		if err := a.vary(report, at); err != nil {
			t.Fatal(err)
		}
	}
	if events := hookEvents(t, a.state, "varied"); len(events) != 1 || events[0]["reason"] != "writer kept the file" {
		t.Fatalf("unchanged writer history = %v", events)
	}
	answer = tuneRevised
	if err := a.vary(report, now.Add((learnDays*24+1)*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var v variant
	if err := readJSON(filepath.Join(a.state, variantsDir, "cache-v2.json"), &v); err != nil || v.Markdown != tuneRevised {
		t.Fatalf("next-window variant = %+v, %v", v, err)
	}
}

func TestVaryRanksOnlyParentsWithEnoughVerdicts(t *testing.T) {
	a, path := tuneFixture(t, 10)
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "noisy.md"), []byte(tuneOriginal), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range 9 {
		id := "noisy-" + strconv.Itoa(i)
		checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
			map[string]any{"event": "started", "job": id, "agent": "noisy"},
			map[string]any{"event": "reviewed", "job": id, "verdict": "ignored"},
		)
	}
	report := valueReport{Generated: time.Now().UTC(), Rules: []*ruleValue{
		{Agent: "cache", Stimulus: "prompt", Wakes: minExperience, Call: "explore"},
		{Agent: "noisy", Stimulus: "prompt", Wakes: minExperience * 10, Call: "explore"},
	}}
	if err := writeJSON(filepath.Join(a.state, "value.json"), report); err != nil {
		t.Fatal(err)
	}
	a.tuneCommand = func(string, string) ([]byte, error) {
		return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n"), nil
	}
	if err := a.vary(report, time.Now()); err != nil {
		t.Fatal(err)
	}
	if events := hookEvents(t, a.state, "varied"); len(events) != 1 || events[0]["parent"] != "cache" {
		t.Fatalf("eligible lower-wake parent was blocked: %v", events)
	}
}

func TestVaryKeepsOccupiedIdentities(t *testing.T) {
	for _, tc := range []struct {
		name       string
		parent     string
		configured bool
		occupied   int
	}{
		{"configured", "cache", true, 1},
		{"truncated parents", strings.Repeat("a", 31) + "x", false, 1},
		{"two digit suffix", strings.Repeat("a", 31) + "x", false, 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, original := tuneFixture(t, 20)
			if tc.parent != "cache" {
				if err := os.Rename(original, filepath.Join(filepath.Dir(original), tc.parent+".md")); err != nil {
					t.Fatal(err)
				}
				ledger := filepath.Join(a.state, "ledger.jsonl")
				if err := os.WriteFile(ledger, []byte(strings.ReplaceAll(workerRead(t, ledger), `"cache"`, strconv.Quote(tc.parent))), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			occupied := map[string]string{}
			for i := 1; i <= tc.occupied; i++ {
				name := cut(tc.parent, 29) + "-v" + strconv.Itoa(i)
				path := filepath.Join(a.state, variantsDir, name+".json")
				if tc.configured {
					path = filepath.Join(filepath.Dir(original), name+".md")
					if err := os.WriteFile(path, []byte(tuneOriginal), 0o600); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := writeJSONAtomic(path, variant{Parent: strings.Repeat("a", 31) + "y", Markdown: tuneOriginal}); err != nil {
						t.Fatal(err)
					}
				}
				occupied[path] = workerRead(t, path)
			}
			a.tuneCommand = func(string, string) ([]byte, error) {
				return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n"), nil
			}
			valueCalls(t, a, map[string]string{tc.parent: "explore"})
			var report valueReport
			if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
				t.Fatal(err)
			}
			if err := a.vary(report, time.Now()); err != nil {
				t.Fatal(err)
			}
			for path, before := range occupied {
				if got := workerRead(t, path); got != before {
					t.Fatalf("occupied identity changed: %s", path)
				}
			}
			events := hookEvents(t, a.state, "varied")
			if len(events) != 1 {
				t.Fatalf("varied events = %v", events)
			}
			name, _ := events[0]["agent"].(string)
			if !validAgent.MatchString(name) || events[0]["parent"] != tc.parent {
				t.Fatalf("variant identity = %v", events[0])
			}
			minds, err := a.loadMinds(nil, false)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, mind := range minds {
				if mind.Name == name && mind.Rival == tc.parent && mind.Instructions == "Look for cache limits in public docs.\n" {
					found = true
				}
			}
			if !found {
				t.Fatalf("generated variant %q did not load with its parent: %+v", name, minds)
			}
		})
	}
}

func TestVaryReservesWriterBeforeConcurrentWork(t *testing.T) {
	a, _ := tuneFixture(t, 20)
	valueCalls(t, a, map[string]string{"cache": "explore"})
	var report valueReport
	if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	releaseWriter := sync.OnceFunc(func() { close(release) })
	defer releaseWriter()
	var prompts atomic.Int32
	a.tuneCommand = func(string, string) ([]byte, error) {
		if prompts.Add(1) == 1 {
			close(started)
			<-release
		}
		return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n"), nil
	}
	first := make(chan error, 1)
	go func() { first <- a.vary(report, time.Now()) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first writer did not start")
	}
	second := make(chan error, 1)
	go func() { second <- a.vary(report, time.Now()) }()
	select {
	case err := <-second:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent variation blocked on the writer")
	}
	releaseWriter()
	select {
	case err := <-first:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first variation did not finish")
	}
	if err := a.vary(report, time.Now()); err != nil {
		t.Fatal(err)
	}
	if prompts.Load() != 1 || len(hookEvents(t, a.state, "varied")) != 1 {
		t.Fatalf("writers = %d, varied = %v", prompts.Load(), hookEvents(t, a.state, "varied"))
	}
}

func TestVaryDiscardsWriterResultsAfterParentBecomesIneligible(t *testing.T) {
	for _, answer := range []string{tuneOriginal, tuneRevised} {
		for _, mutation := range []string{"kept", "undersampled", "tuned", "revived competitor", "off"} {
			t.Run(mutation+"/unchanged="+strconv.FormatBool(answer == tuneOriginal), func(t *testing.T) {
				a, path := tuneFixture(t, 20)
				if mutation == "revived competitor" {
					if err := os.MkdirAll(filepath.Join(a.state, variantsDir), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := writeJSONAtomic(filepath.Join(a.state, variantsDir, "cache-v1.json"), variant{Parent: "cache", Markdown: tuneRevised}); err != nil {
						t.Fatal(err)
					}
					if err := a.changeRetirement(map[string]any{"event": "retired", "agent": "cache-v1"}, map[string]bool{"cache-v1": true}); err != nil {
						t.Fatal(err)
					}
				}
				valueCalls(t, a, map[string]string{"cache": "explore"})
				var report valueReport
				if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
					t.Fatal(err)
				}
				started, release := make(chan struct{}), make(chan struct{})
				releaseWriter := sync.OnceFunc(func() { close(release) })
				defer releaseWriter()
				a.tuneCommand = func(string, string) ([]byte, error) {
					close(started)
					<-release
					return []byte("<<<FILE\n" + answer + "FILE>>>\nChanges:\n"), nil
				}
				done := make(chan error, 1)
				go func() { done <- a.vary(report, time.Now()) }()
				select {
				case <-started:
				case <-time.After(5 * time.Second):
					t.Fatal("writer did not start")
				}
				switch mutation {
				case "kept", "undersampled":
					lock, err := a.lockState()
					if err != nil {
						t.Fatal(err)
					}
					latest := valueReport{Generated: time.Now().UTC(), Rules: []*ruleValue{{Agent: "cache", Stimulus: "prompt", Wakes: minExperience, Call: "keep"}}}
					if mutation == "undersampled" {
						latest.Rules[0].Call, latest.Rules[0].Wakes = "explore", minExperience-1
					}
					err = writeJSONAtomic(filepath.Join(a.state, "value.json"), latest)
					lock.Close()
					if err != nil {
						t.Fatal(err)
					}
				case "tuned":
					tuner := a
					tuner.tuneCommand = func(string, string) ([]byte, error) {
						return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n"), nil
					}
					hookRun(t, tuner, []string{"tune", "cache", "--apply"}, nil)
				case "revived competitor":
					hookRun(t, a, []string{"revive", "cache-v1"}, nil)
				case "off":
					hookRun(t, a, []string{"off"}, nil)
				}
				releaseWriter()
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("variation did not finish")
				}
				if events := hookEvents(t, a.state, "varied"); len(events) != 0 {
					t.Fatalf("stale writer result was recorded: %v", events)
				}
				files, err := filepath.Glob(filepath.Join(a.state, variantsDir, "*.json"))
				if err != nil {
					t.Fatal(err)
				}
				wantVariants := 0
				if mutation == "revived competitor" {
					wantVariants = 1
					var v variant
					if err := readJSON(filepath.Join(a.state, variantsDir, "cache-v1.json"), &v); err != nil || v.Markdown != tuneRevised {
						t.Fatalf("revived competitor changed: %+v, %v", v, err)
					}
				}
				if len(files) != wantVariants {
					t.Fatalf("variants = %v, want %d", files, wantVariants)
				}
				wantParent := tuneOriginal
				if mutation == "tuned" {
					wantParent = tuneRevised
				}
				if got := workerRead(t, path); got != wantParent {
					t.Fatalf("parent = %q, want %q", got, wantParent)
				}
			})
		}
	}
}

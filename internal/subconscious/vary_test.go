package subconscious

import (
	"os"
	"path/filepath"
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

func TestValueReportRetiresSubMindOnlyWhenEveryRuleRetires(t *testing.T) {
	a, _ := tuneFixture(t, 0)
	report := valueReport{Generated: time.Now().UTC(), Rules: []*ruleValue{
		{Agent: "cache", Stimulus: "prompt", Call: "retire"}, {Agent: "cache", Stimulus: "word:cache", Call: "explore"},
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

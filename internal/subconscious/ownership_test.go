package subconscious

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPromptOwnership(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "8") // three sessions retain their stub worker locks
	for _, name := range []string{"a-specialist", "incumbent", "other"} {
		writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), name+".md", "---\nwords: deadlock\nwhen: Look into prior failures.\n---\nCheck earlier incidents.")
	}
	path := filepath.Join(t.TempDir(), "routes.json")
	if err := os.WriteFile(path, []byte(`[{"parent":"incumbent","specialist":"a-specialist","terms":["prior decision"]}]`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_ROUTES", path)
	for _, tc := range []struct{ id, prompt, owner string }{
		{"match", "Check the PRIOR DECISION about the new delivery rules today.", "a-specialist"},
		{"boundary", "Check the prior decisions about the new delivery rules today.", "incumbent"},
		{"word", "deadlock", "incumbent"},
	} {
		e := hookTestEvent(tc.id)
		e["prompt"] = tc.prompt
		before := len(h.calls)
		hookRun(t, h.a, []string{"hook", "prompt"}, e)
		if len(h.calls) != before+2 {
			t.Fatalf("%s: started %d jobs", tc.id, len(h.calls)-before)
		}
		for i, want := range []string{tc.owner, "other"} {
			var j job
			if err := readJSON(filepath.Join(h.calls[before+i], "job.json"), &j); err != nil || j.Agent != want {
				t.Fatalf("%s: got %s, want %s: %v", tc.id, j.Agent, want, err)
			}
		}
	}
}

func TestOwnershipReplay(t *testing.T) {
	for _, tc := range []struct {
		name, prompt                                     string
		reassigned, multipleMatches, simpler, concurrent int
	}{
		{"no match", "separate investigation", 0, 0, 0, 0},
		{"first route only", "simplify this task", 1, 0, 1, 0},
		{"second route only", "other session", 1, 0, 0, 1},
		{"competing claims", "simplify other session", 1, 1, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			now := h.a.clock()
			file := filepath.Join(t.TempDir(), "routes.json")
			if err := os.WriteFile(file, []byte(`[{"parent":"existing-work","specialist":"simpler","terms":["simplify"]},{"parent":"existing-work","specialist":"concurrent","terms":["other session"]}]`), 0600); err != nil {
				t.Fatal(err)
			}
			ledger := filepath.Join(h.a.state, "ledger.jsonl")
			checkinRows(t, ledger, map[string]any{"event": "started", "session": "s", "agent": "existing-work", "job": "a", "at": now - 1, "stimulus": "prompt", "prompt": tc.prompt}, map[string]any{"event": "reviewed", "job": "a", "verdict": "used"}, map[string]any{"event": "started", "agent": "existing-work", "job": "b", "at": now - 8*86400, "stimulus": "prompt", "prompt": "other session"})
			before, err := os.ReadFile(ledger)
			if err != nil {
				t.Fatal(err)
			}
			raw := hookRun(t, h.a, []string{"inventor", "overlap", file}, nil)
			var report struct {
				Prompts         int            `json:"prompt_starts"`
				Reassigned      int            `json:"reassigned"`
				MultipleMatches int            `json:"multiple_matches"`
				Routed          map[string]int `json:"routed"`
				Used            int            `json:"used_at_risk"`
			}
			if err := json.Unmarshal([]byte(raw), &report); err != nil || report.Prompts != 1 || report.Reassigned != tc.reassigned || report.MultipleMatches != tc.multipleMatches || report.Routed["simpler"] != tc.simpler || report.Routed["concurrent"] != tc.concurrent || report.Used != tc.reassigned || len(h.calls) > 0 {
				t.Fatal(raw, err)
			}
			if after, err := os.ReadFile(ledger); err != nil || !bytes.Equal(before, after) {
				t.Fatalf("replay changed ledger: %v", err)
			}
		})
	}
}

func TestOwnershipKeepsOneFamilySlot(t *testing.T) {
	h := newHookHarness(t)
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
		writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), name+".md", "Check this question.")
	}
	t.Setenv("SUBCONSCIOUS_MAX_AGENTS", "10")
	path := filepath.Join(t.TempDir(), "routes.json")
	if err := os.WriteFile(path, []byte(`[{"parent":"a","specialist":"j","terms":["session"]},{"parent":"a","specialist":"i","terms":["other session"]}]`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_ROUTES", path)
	e := hookTestEvent("s")
	e["prompt"] = "Check the other session before continuing with this change."
	hookRun(t, h.a, []string{"hook", "prompt"}, e)
	starts := hookEvents(t, h.a.state, "started")
	if len(starts) != 4 || starts[0]["agent"] != "j" {
		t.Fatalf("priority or concurrency changed: %v", starts)
	}
	t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "10")
	e["prompt"] = "Please continue that investigation and double check the result."
	hookRun(t, h.a, []string{"hook", "prompt"}, e)
	starts = hookEvents(t, h.a.state, "started")
	if len(starts) != 8 {
		t.Fatalf("expected seven unrelated workers and exactly one owner: %v", starts)
	}
	for _, r := range starts {
		if r["agent"] == "a" || r["agent"] == "i" {
			t.Fatalf("sibling ran while owner busy: %v", r)
		}
	}
}

func TestOwnershipRejectsAmbiguousFamilies(t *testing.T) {
	for _, raw := range []string{`[]`, `[{"parent":"a","specialist":"a","terms":["test"]}]`, `[{"parent":"a","specialist":"b","terms":[" "]}]`, `[{"parent":"a","specialist":"b","terms":["test"]},{"parent":"b","specialist":"c","terms":["test"]}]`, `[{"parent":"a","specialist":"b","terms":["test"]},{"parent":"c","specialist":"b","terms":["test"]}]`} {
		path := filepath.Join(t.TempDir(), "routes.json")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readRoutes(path); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestOwnershipNeedsAnActiveSpecialist(t *testing.T) {
	rs := routes{{"a", "b", []string{"prior decision"}}}
	selected, _, err := rs.selectMinds([]agent{{Name: "a"}}, "prior decision")
	if err != nil || len(selected) != 1 || selected[0].Name != "a" {
		t.Fatal(selected, err)
	}
	if _, _, err := rs.selectMinds([]agent{{Name: "a", Rival: "v"}}, "prior decision"); err == nil {
		t.Fatal("routed an active rival")
	}
}

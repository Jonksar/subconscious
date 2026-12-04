package subconscious

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func hookRivals(t *testing.T, h *hookHarness, parentWords, variantWords string) {
	t.Helper()
	markdown := func(terms string) string {
		return "---\nwords: " + terms + "\nwhen: Look into prior failures.\n---\nCheck earlier incidents."
	}
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "cache.md", markdown(parentWords))
	path := filepath.Join(h.a.state, variantsDir, "cache-v1.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(path, variant{Parent: "cache", Markdown: markdown(variantWords)}); err != nil {
		t.Fatal(err)
	}
}

func TestHookSharedRivalKeepsItsParentsSchedulingPosition(t *testing.T) {
	for _, tc := range []struct {
		via, stimulus string
	}{
		{"prompt", "prompt"},
		{"tool", "turns"},
		{"prompt", "word"},
		{"tool", "word"},
	} {
		t.Run(tc.via+"/"+tc.stimulus, func(t *testing.T) {
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_EVERY", "25")
			t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "4")
			hookRivals(t, h, "deadlock", "deadlock")
			competitors := []string{"later-a", "later-b", "later-c", "later-d"}
			for _, name := range competitors {
				writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), name+".md", "---\nwords: deadlock\nwhen: Look into prior failures.\n---\nCheck earlier incidents.")
			}
			owners := map[string]bool{}
			for i := range 32 {
				session := fmt.Sprintf("s%d", i)
				turns := map[string]int{"cache": 24, "cache-v1": 2}
				for _, name := range competitors {
					turns[name] = 24
				}
				if tc.stimulus == "word" {
					clear(turns)
				}
				if err := h.a.writeSession(session, sessionState{Turns: turns}); err != nil {
					t.Fatal(err)
				}
				event := hookTestEvent(session)
				if tc.stimulus == "word" {
					event["prompt"], event["tool_response"] = "deadlock", "deadlock"
				}
				before := len(hookEvents(t, h.a.state, "started"))
				hookRun(t, h.a, []string{"hook", tc.via}, event)
				rows := hookEvents(t, h.a.state, "started")[before:]
				if len(rows) != 4 {
					t.Fatalf("shared opportunity starts=%v, want four", rows)
				}
				owner := "cache"
				turn := sha256.Sum256([]byte("turn cache cache-v1 " + rows[0]["group"].(string)))
				if turn[0]&1 != 0 {
					owner = "cache-v1"
				}
				owners[owner] = true
				for j, row := range rows {
					want := owner
					if j > 0 {
						want = competitors[j-1]
					}
					if row["agent"] != want || row["stimulus"] != tc.stimulus {
						t.Fatalf("owner=%s starts=%v, want %s at position %d", owner, rows, want, j)
					}
				}
				state, err := h.a.readSession(session)
				if err != nil || state.Turns["cache"] != 0 || state.Turns["cache-v1"] != 0 {
					t.Fatalf("shared opportunity counters=%v, error=%v", state.Turns, err)
				}
				if tc.stimulus == "word" && (!state.Words["cache/deadlock"] || !state.Words["cache-v1/deadlock"]) {
					t.Fatalf("shared word not consumed for both rivals: %v", state.Words)
				}
				if err := os.RemoveAll(filepath.Join(h.a.state, "running")); err != nil {
					t.Fatal(err)
				}
			}
			if len(owners) != 2 {
				t.Fatalf("did not exercise both shared owners: %v", owners)
			}
		})
	}
}

func TestHookPeriodicRivalsShareOneInterval(t *testing.T) {
	for _, tc := range []struct {
		name          string
		parent, child int
		cap           string
		suppressed    bool
	}{
		{name: "shared due", parent: 24, child: 24, cap: "4"},
		{name: "last slot", parent: 24, child: 24, cap: "1"},
		{name: "new variant", parent: 24, cap: "1"},
		{name: "variant ahead", child: 24, cap: "1"},
		{name: "policy suppression", parent: 24, cap: "1", suppressed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_EVERY", "25")
			t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", tc.cap)
			hookRivals(t, h, "", "")
			if tc.suppressed {
				if err := writeJSON(filepath.Join(h.a.state, "rules.json"), map[string]rulePolicy{
					"cache/turns": {Wake: 0}, "cache-v1/turns": {Wake: 0},
				}); err != nil {
					t.Fatal(err)
				}
			}
			for i := range 32 {
				session := fmt.Sprintf("s%d", i)
				if err := h.a.writeSession(session, sessionState{Turns: map[string]int{"cache": tc.parent, "cache-v1": tc.child}}); err != nil {
					t.Fatal(err)
				}
				before := len(hookEvents(t, h.a.state, "started"))
				hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent(session))
				rows := hookEvents(t, h.a.state, "started")
				want := 1
				if tc.suppressed {
					want = 0
				}
				if len(rows)-before != want {
					t.Fatalf("periodic starts = %v, want %d new start", rows[before:], want)
				}
				state, err := h.a.readSession(session)
				if err != nil || state.Turns["cache"] != 0 || state.Turns["cache-v1"] != 0 {
					t.Fatalf("consumed pair turns = %v, error %v", state.Turns, err)
				}
				for _, row := range rows[before:] {
					if row["stimulus"] != "turns" || row["steps"] != float64(25) {
						t.Fatalf("periodic event = %v", row)
					}
					if err := os.Remove(filepath.Join(h.a.state, "running", agentLock(session, row["agent"].(string)))); err != nil {
						t.Fatal(err)
					}
				}
				hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent(session))
				state, err = h.a.readSession(session)
				if err != nil || state.Turns["cache"] != 1 || state.Turns["cache-v1"] != 1 || len(hookEvents(t, h.a.state, "started")) != len(rows) {
					t.Fatalf("next hook retried consumed opportunity: turns %v, error %v", state.Turns, err)
				}
			}
		})
	}
}

func TestHookPeriodicRivalDeferralsKeepInterval(t *testing.T) {
	for _, deferred := range []string{"parallel cap", "running agents", "spawn failure"} {
		t.Run(deferred, func(t *testing.T) {
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_EVERY", "25")
			hookRivals(t, h, "", "")
			if err := h.a.writeSession("s", sessionState{Turns: map[string]int{"cache": 24}}); err != nil {
				t.Fatal(err)
			}
			switch deferred {
			case "parallel cap":
				t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "0")
			case "running agents":
				for _, name := range []string{"cache", "cache-v1"} {
					path := filepath.Join(h.a.state, "running", agentLock("s", name))
					if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(fmt.Sprint(os.Getpid())), 0600); err != nil {
						t.Fatal(err)
					}
				}
			case "spawn failure":
				h.a.spawn = func(string) (int, error) { return 0, errors.New("spawn failed") }
			}
			hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s"))
			state, err := h.a.readSession("s")
			if err != nil || state.Turns["cache"] != 25 || state.Turns["cache-v1"] != 25 || len(hookEvents(t, h.a.state, "started")) != 0 {
				t.Fatalf("deferred pair turns = %v, error %v", state.Turns, err)
			}
			t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "4")
			if deferred == "running agents" {
				for _, name := range []string{"cache", "cache-v1"} {
					if err := os.Remove(filepath.Join(h.a.state, "running", agentLock("s", name))); err != nil {
						t.Fatal(err)
					}
				}
			}
			h.a.spawn = func(string) (int, error) { return os.Getpid(), nil }
			hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s"))
			state, err = h.a.readSession("s")
			if rows := hookEvents(t, h.a.state, "started"); err != nil || len(rows) != 1 || state.Turns["cache"] != 0 || state.Turns["cache-v1"] != 0 {
				t.Fatalf("retried pair = %v, turns %v, error %v", rows, state.Turns, err)
			}
		})
	}
}

func TestHookPeriodicRivalsKeepLearnedShares(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_EVERY", "25")
	hookRivals(t, h, "deadlock", "deadlock")
	if err := writeJSON(filepath.Join(h.a.state, "rules.json"), map[string]rulePolicy{
		"cache/turns": {Wake: 0}, "cache-v1/turns": {Wake: 1},
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 32 {
		session := fmt.Sprintf("s%d", i)
		if err := h.a.writeSession(session, sessionState{Turns: map[string]int{"cache": 24}}); err != nil {
			t.Fatal(err)
		}
		hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent(session))
		state, err := h.a.readSession(session)
		if err != nil || state.Turns["cache"] != 0 || state.Turns["cache-v1"] != 0 {
			t.Fatalf("learned share pair turns = %v, error %v", state.Turns, err)
		}
		if err := os.RemoveAll(filepath.Join(h.a.state, "running")); err != nil {
			t.Fatal(err)
		}
	}
	rows := hookEvents(t, h.a.state, "started")
	if len(rows) > 32 {
		t.Fatalf("shared opportunities started more than once: %v", rows)
	}
	for _, row := range rows {
		if row["agent"] != "cache-v1" || row["stimulus"] != "turns" {
			t.Fatalf("suppressed parent started: %v", row)
		}
	}
}

func TestHookRivalsRouteOnlySharedEligibleWords(t *testing.T) {
	for _, via := range []string{"prompt", "tool"} {
		for _, tc := range []struct {
			name, parent, child, text string
			seen                      map[string]bool
			want                      map[string]string
			shared                    bool
		}{
			{name: "parent only", parent: "deadlock", child: "oomkilled", text: "deadlock", want: map[string]string{"cache": "deadlock"}},
			{name: "variant only", parent: "deadlock", child: "oomkilled", text: "oomkilled", want: map[string]string{"cache-v1": "oomkilled"}},
			{name: "different words", parent: "deadlock", child: "oomkilled", text: "deadlock oomkilled", want: map[string]string{"cache": "deadlock", "cache-v1": "oomkilled"}},
			{name: "shared word", parent: "deadlock", child: "deadlock", text: "deadlock", shared: true},
			{name: "parent already saw word", parent: "deadlock", child: "deadlock", text: "deadlock", seen: map[string]bool{"cache/deadlock": true}, want: map[string]string{"cache-v1": "deadlock"}},
			{name: "variant already saw word", parent: "deadlock", child: "deadlock", text: "deadlock", seen: map[string]bool{"cache-v1/deadlock": true}, want: map[string]string{"cache": "deadlock"}},
		} {
			t.Run(via+"/"+tc.name, func(t *testing.T) {
				h := newHookHarness(t)
				hookRivals(t, h, tc.parent, tc.child)
				for i := range 32 {
					session := fmt.Sprintf("s%d", i)
					if err := h.a.writeSession(session, sessionState{Turns: map[string]int{"cache": 13, "cache-v1": 2}, Words: tc.seen}); err != nil {
						t.Fatal(err)
					}
					event := hookTestEvent(session)
					event["prompt"], event["tool_response"] = tc.text, tc.text
					before := len(hookEvents(t, h.a.state, "started"))
					hookRun(t, h.a, []string{"hook", via}, event)
					rows := hookEvents(t, h.a.state, "started")[before:]
					wantCount := len(tc.want)
					if tc.shared {
						wantCount = 1
					}
					if len(rows) != wantCount {
						t.Fatalf("word starts = %v, want %d", rows, wantCount)
					}
					state, err := h.a.readSession(session)
					if err != nil || state.Turns["cache"] != 0 || state.Turns["cache-v1"] != 0 {
						t.Fatalf("word wake pair turns = %v, error %v", state.Turns, err)
					}
					for _, row := range rows {
						name, word := row["agent"].(string), row["word"].(string)
						if row["stimulus"] != "word" || (!tc.shared && tc.want[name] != word) || !state.Words[name+"/"+word] {
							t.Fatalf("word event = %v, seen = %v", row, state.Words)
						}
						if err := os.Remove(filepath.Join(h.a.state, "running", agentLock(session, name))); err != nil {
							t.Fatal(err)
						}
					}
					if tc.shared && (!state.Words["cache/deadlock"] || !state.Words["cache-v1/deadlock"]) {
						t.Fatalf("shared word not consumed for both rivals: %v", state.Words)
					}
					hookRun(t, h.a, []string{"hook", via}, event)
					if rows := hookEvents(t, h.a.state, "started"); len(rows) != before+wantCount {
						t.Fatalf("same word woke again: %v", rows[before:])
					}
				}
			})
		}
	}
}

func TestHookSharedWordAppliesOnlyItsOwnersLearnedShare(t *testing.T) {
	for _, via := range []string{"prompt", "tool"} {
		for _, tc := range []struct {
			name          string
			parent, child float64
		}{
			{name: "half shares", parent: .5, child: .5},
			{name: "parent suppressed", parent: 0, child: 1},
		} {
			t.Run(via+"/"+tc.name, func(t *testing.T) {
				h := newHookHarness(t)
				hookRivals(t, h, "deadlock", "deadlock")
				if err := writeJSON(filepath.Join(h.a.state, "rules.json"), map[string]rulePolicy{
					"cache/word:deadlock": {Wake: tc.parent}, "cache-v1/word:deadlock": {Wake: tc.child},
				}); err != nil {
					t.Fatal(err)
				}
				const opportunities = 256
				for i := range opportunities {
					event := hookTestEvent(fmt.Sprintf("s%d", i))
					event["prompt"], event["tool_response"] = "deadlock", "deadlock"
					hookRun(t, h.a, []string{"hook", via}, event)
					if err := os.RemoveAll(filepath.Join(h.a.state, "running")); err != nil {
						t.Fatal(err)
					}
				}
				rows := hookEvents(t, h.a.state, "started")
				if len(rows) < 90 || len(rows) > 166 {
					t.Fatalf("shared word started %d of %d opportunities, want about half", len(rows), opportunities)
				}
				sessions := map[string]bool{}
				for _, row := range rows {
					group, name, session := row["group"].(string), row["agent"].(string), row["session"].(string)
					owner, share := "cache", tc.parent
					turn := sha256.Sum256([]byte("turn cache cache-v1 " + group))
					if turn[0]&1 != 0 {
						owner, share = "cache-v1", tc.child
					}
					wake := sha256.Sum256([]byte("wake " + owner + group))
					if name != owner || float64(binary.BigEndian.Uint32(wake[:4]))/(1<<32) >= share || sessions[session] {
						t.Fatalf("shared opportunity bypassed owner policy: owner=%s share=%v row=%v", owner, share, row)
					}
					sessions[session] = true
				}
				for i := range opportunities {
					session := fmt.Sprintf("s%d", i)
					state, err := h.a.readSession(session)
					if err != nil || state.Words["cache/deadlock"] != sessions[session] || state.Words["cache-v1/deadlock"] != sessions[session] {
						t.Fatalf("shared word consumption differs from started work: session=%s words=%v, error %v", session, state.Words, err)
					}
				}
			})
		}
	}
}

func TestHookSharedWordPolicyKeepsLaterEligibleMatches(t *testing.T) {
	for _, via := range []string{"prompt", "tool"} {
		for _, tc := range []struct {
			name                    string
			parentFirst, childFirst bool
		}{
			{name: "both later"},
			{name: "parent later", childFirst: true},
			{name: "variant later", parentFirst: true},
		} {
			t.Run(via+"/"+tc.name, func(t *testing.T) {
				h := newHookHarness(t)
				hookRivals(t, h, "oomkilled, deadlock", "deadlock, oomkilled")
				rules := map[string]rulePolicy{}
				want := map[string]string{}
				for name, first := range map[string]bool{"cache": tc.parentFirst, "cache-v1": tc.childFirst} {
					rules[name+"/word:deadlock"], rules[name+"/word:oomkilled"] = rulePolicy{Wake: 0}, rulePolicy{Wake: 1}
					want[name] = "oomkilled"
					if first {
						rules[name+"/word:deadlock"], rules[name+"/word:oomkilled"] = rulePolicy{Wake: 1}, rulePolicy{Wake: 0}
						want[name] = "deadlock"
					}
				}
				if err := writeJSON(filepath.Join(h.a.state, "rules.json"), rules); err != nil {
					t.Fatal(err)
				}
				for i := range 32 {
					event := hookTestEvent(fmt.Sprintf("s%d", i))
					event["prompt"], event["tool_response"] = "deadlock oomkilled", "deadlock oomkilled"
					hookRun(t, h.a, []string{"hook", via}, event)
					if err := os.RemoveAll(filepath.Join(h.a.state, "running")); err != nil {
						t.Fatal(err)
					}
				}
				rows := hookEvents(t, h.a.state, "started")
				if len(rows) != 32 {
					t.Fatalf("shared word policy masked later matches: %v", rows)
				}
				for _, row := range rows {
					owner := "cache"
					turn := sha256.Sum256([]byte("turn cache cache-v1 " + row["group"].(string)))
					if turn[0]&1 != 0 {
						owner = "cache-v1"
					}
					if row["agent"] != owner || row["word"] != want[owner] {
						t.Fatalf("shared word did not use its owner's policy: owner=%s expected=%s row=%v", owner, want[owner], row)
					}
					state, err := h.a.readSession(row["session"].(string))
					if err != nil || !state.Words["cache/"+want[owner]] || !state.Words["cache-v1/"+want[owner]] {
						t.Fatalf("eligible shared word was not consumed for both rivals: %v, error %v", state.Words, err)
					}
				}
			})
		}
	}
}

func TestHookDeclinedSharedWordKeepsExclusiveOpportunities(t *testing.T) {
	for _, via := range []string{"prompt", "tool"} {
		for _, tc := range []struct {
			name, parent, child string
			want                map[string]string
		}{
			{name: "parent exclusive", parent: "deadlock, panic, oomkilled", child: "panic, deadlock", want: map[string]string{"cache": "oomkilled"}},
			{name: "variant exclusive", parent: "panic, deadlock", child: "deadlock, panic, oomkilled", want: map[string]string{"cache-v1": "oomkilled"}},
			{name: "both exclusive", parent: "deadlock, panic, oomkilled", child: "panic, deadlock, deprecated", want: map[string]string{"cache": "oomkilled", "cache-v1": "deprecated"}},
		} {
			t.Run(via+"/"+tc.name, func(t *testing.T) {
				h := newHookHarness(t)
				hookRivals(t, h, tc.parent, tc.child)
				if err := writeJSON(filepath.Join(h.a.state, "rules.json"), map[string]rulePolicy{
					"cache/word:deadlock": {Wake: 0}, "cache-v1/word:deadlock": {Wake: 0},
					"cache/word:panic": {Wake: 0}, "cache-v1/word:panic": {Wake: 0},
				}); err != nil {
					t.Fatal(err)
				}
				event := hookTestEvent("s")
				event["prompt"], event["tool_response"] = "deadlock panic oomkilled deprecated", "deadlock panic oomkilled deprecated"
				hookRun(t, h.a, []string{"hook", via}, event)
				rows := hookEvents(t, h.a.state, "started")
				if len(rows) != len(tc.want) {
					t.Fatalf("exclusive starts=%v, want=%v", rows, tc.want)
				}
				state, err := h.a.readSession("s")
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range rows {
					name, word := row["agent"].(string), row["word"].(string)
					if tc.want[name] != word || !state.Words[name+"/"+word] {
						t.Fatalf("exclusive start=%v, seen=%v", row, state.Words)
					}
				}
				for _, name := range []string{"cache", "cache-v1"} {
					if state.Words[name+"/deadlock"] || state.Words[name+"/panic"] {
						t.Fatalf("declined shared opportunity consumed another shared word: %v", state.Words)
					}
				}
			})
		}
	}
}

func TestHookBusySharedWordOwnerKeepsExclusiveOpportunities(t *testing.T) {
	for _, via := range []string{"prompt", "tool"} {
		for _, busy := range []string{"", "cache", "cache-v1"} {
			for _, full := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/busy=%s/full=%t", via, busy, full), func(t *testing.T) {
					h := newHookHarness(t)
					hookRivals(t, h, "deadlock, panic, oomkilled", "panic, deadlock, deprecated")
					if err := writeJSON(filepath.Join(h.a.state, "rules.json"), map[string]rulePolicy{
						"cache/word:deadlock": {Wake: 0}, "cache-v1/word:deadlock": {Wake: 0},
					}); err != nil {
						t.Fatal(err)
					}
					owners := map[string]bool{}
					for i := range 32 {
						session := fmt.Sprintf("s%d", i)
						if err := h.a.writeSession(session, sessionState{Turns: map[string]int{"cache": 13, "cache-v1": 2}}); err != nil {
							t.Fatal(err)
						}
						if busy != "" {
							path := filepath.Join(h.a.state, "running", agentLock(session, busy))
							if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
								t.Fatal(err)
							}
							if err := os.WriteFile(path, []byte(fmt.Sprint(os.Getpid())), 0600); err != nil {
								t.Fatal(err)
							}
						}
						event := hookTestEvent(session)
						event["prompt"], event["tool_response"] = "deadlock panic oomkilled deprecated", "deadlock panic oomkilled deprecated"
						before := len(hookEvents(t, h.a.state, "started"))
						if full {
							cap := "0"
							if busy != "" {
								cap = "1"
							}
							t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", cap)
							hookRun(t, h.a, []string{"hook", via}, event)
							state, err := h.a.readSession(session)
							if rows := hookEvents(t, h.a.state, "started")[before:]; err != nil || len(rows) != 0 || len(state.Words) != 0 {
								t.Fatalf("full capacity started=%v, words=%v, error=%v", rows, state.Words, err)
							}
						}
						t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "4")
						hookRun(t, h.a, []string{"hook", via}, event)
						rows := hookEvents(t, h.a.state, "started")[before:]
						if len(rows) != 1 {
							t.Fatalf("available word starts=%v, want one", rows)
						}
						row := rows[0]
						owner := "cache"
						turn := sha256.Sum256([]byte("turn cache cache-v1 " + row["group"].(string)))
						if turn[0]&1 != 0 {
							owner = "cache-v1"
						}
						owners[owner] = true
						wantName, wantWord := owner, "panic"
						if owner == busy {
							wantName, wantWord = "cache", "oomkilled"
							if busy == "cache" {
								wantName, wantWord = "cache-v1", "deprecated"
							}
						}
						if row["agent"] != wantName || row["word"] != wantWord || row["stimulus"] != "word" {
							t.Fatalf("owner=%s, busy=%s, start=%v, want %s/%s", owner, busy, row, wantName, wantWord)
						}
						state, err := h.a.readSession(session)
						if err != nil || !state.Words[wantName+"/"+wantWord] || state.Turns["cache"] != 0 || state.Turns["cache-v1"] != 0 {
							t.Fatalf("started word state=%+v, error=%v", state, err)
						}
						shared := wantWord == "panic"
						wantSeen := 1
						if shared {
							wantSeen = 2
						}
						if state.Words["cache/panic"] != shared || state.Words["cache-v1/panic"] != shared || state.Words["cache/deadlock"] || state.Words["cache-v1/deadlock"] || len(state.Words) != wantSeen {
							t.Fatalf("word consumption=%v, shared=%t", state.Words, shared)
						}
						if err := os.RemoveAll(filepath.Join(h.a.state, "running")); err != nil {
							t.Fatal(err)
						}
					}
					if len(owners) != 2 {
						t.Fatalf("did not exercise both shared owners: %v", owners)
					}
				})
			}
		}
	}
}

func TestHookRivalsShareMatchingWordsDespiteOrder(t *testing.T) {
	for _, via := range []string{"prompt", "tool"} {
		t.Run(via, func(t *testing.T) {
			h := newHookHarness(t)
			hookRivals(t, h, "oomkilled, deadlock", "deadlock, oomkilled")
			event := hookTestEvent("s")
			event["prompt"], event["tool_response"] = "deadlock oomkilled", "deadlock oomkilled"
			for i, word := range []string{"deadlock", "oomkilled", ""} {
				hookRun(t, h.a, []string{"hook", via}, event)
				rows := hookEvents(t, h.a.state, "started")
				if word == "" {
					if len(rows) != i {
						t.Fatalf("consumed shared words woke again: %v", rows)
					}
					continue
				}
				if len(rows) != i+1 || rows[i]["word"] != word {
					t.Fatalf("shared word %q started = %v", word, rows)
				}
				if err := os.Remove(filepath.Join(h.a.state, "running", agentLock("s", rows[i]["agent"].(string)))); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestHookRivalPeriodicPrecedenceKeepsWordOpportunity(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_EVERY", "25")
	hookRivals(t, h, "deadlock", "deadlock")
	if err := h.a.writeSession("s", sessionState{Turns: map[string]int{"cache": 24}}); err != nil {
		t.Fatal(err)
	}
	event := hookTestEvent("s")
	event["tool_response"] = "deadlock"
	for i, stimulus := range []string{"turns", "word"} {
		hookRun(t, h.a, []string{"hook", "tool"}, event)
		rows := hookEvents(t, h.a.state, "started")
		if len(rows) != i+1 || rows[i]["stimulus"] != stimulus {
			t.Fatalf("%s opportunity started = %v", stimulus, rows)
		}
		if err := os.Remove(filepath.Join(h.a.state, "running", agentLock("s", rows[i]["agent"].(string)))); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHookToolWordsDecodeJSON(t *testing.T) {
	h := newHookHarness(t)
	dir := os.Getenv("SUBCONSCIOUS_AGENTS")
	writeAgentFile(t, dir, "failures.md", "---\nwords: deadlock\n---\nCheck incidents.")
	writeAgentFile(t, dir, "apis.md", "---\nwords: deprecated\n---\nCheck API docs.")
	event := hookTestEvent("s")
	event["tool_name"] = "Bash"
	event["tool_input"] = map[string]string{"command": "echo hi\ndeadlock found"}
	event["tool_response"] = map[string]string{"stdout": "ok\ndeprecated api"}
	hookRun(t, h.a, []string{"hook", "tool"}, event)
	rows := hookEvents(t, h.a.state, "started")
	if len(rows) != 2 || rows[0]["word"] != "deprecated" || rows[1]["word"] != "deadlock" {
		t.Fatalf("JSON tool values started %v, want deprecated and deadlock", rows)
	}
}

func TestToolTextStringLeaves(t *testing.T) {
	for _, tc := range []struct {
		name, input, response, want string
	}{
		{
			name:     "document order without keys or nonstrings",
			input:    `{"deadlock":"First","a":["Second",{"key":"Third"},42,true,null],"z":"Fourth"}`,
			response: `{"out":"Fifth"}`,
			want:     "bash first second third fourth fifth",
		},
		{
			name:  "malformed fallback separates escaped boundaries",
			input: `{"stdout":"ok\ndeadlock\tdeprecated\rapi\"oomkilled`,
			want:  `bash {"stdout":"ok deadlock deprecated api oomkilled`,
		},
		{
			name:  "trailing malformed text uses fallback",
			input: `"first"\ndeadlock`,
			want:  `bash "first" deadlock`,
		},
		{
			name:     "fields without strings add no separator",
			input:    `{"deadlock":[123,true,null]}`,
			response: `"deprecated"`,
			want:     "bash deprecated",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := toolText(hookEvent{ToolName: json.RawMessage(`"Bash"`), ToolInput: json.RawMessage(tc.input), ToolResponse: json.RawMessage(tc.response)})
			if got != tc.want {
				t.Fatalf("toolText = %q, want %q", got, tc.want)
			}
		})
	}
	input, err := json.Marshal(map[string]string{"command": strings.Repeat("ø", 20000) + " deadlock"})
	if err != nil {
		t.Fatal(err)
	}
	got := toolText(hookEvent{ToolName: json.RawMessage(`"Bash"`), ToolInput: input})
	if utf8.RuneCountInString(got) != 20000 || containsWord(got, "deadlock") {
		t.Fatalf("toolText has %d characters, contains deadlock = %v", utf8.RuneCountInString(got), containsWord(got, "deadlock"))
	}
	input = append(input, []byte(" trailing")...)
	got = toolText(hookEvent{ToolName: json.RawMessage(`"Bash"`), ToolInput: input})
	if !strings.HasPrefix(got, `bash {"command":"`) || utf8.RuneCountInString(got) != 20000 {
		t.Fatalf("malformed JSON beyond cap did not use capped raw fallback: %.30q", got)
	}
}

func TestHookWordUsesFirstUnseenMatch(t *testing.T) {
	for _, via := range []string{"tool", "prompt"} {
		t.Run(via, func(t *testing.T) {
			h := newHookHarness(t)
			writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "failures.md", "---\nwords: deadlock, oomkilled, panic\n---\nCheck incidents.")
			rules := map[string]rulePolicy{"failures/word:panic": {Wake: 0}}
			if err := writeJSON(filepath.Join(h.a.state, "rules.json"), rules); err != nil {
				t.Fatal(err)
			}
			event := hookTestEvent("s")
			event["prompt"], event["tool_response"] = "deadlock oomkilled", "deadlock oomkilled"
			for _, want := range []string{"deadlock", "oomkilled", ""} {
				before := len(h.calls)
				hookRun(t, h.a, []string{"hook", via}, event)
				if want == "" {
					if len(h.calls) != before {
						t.Fatalf("repeated words started another worker: %v", h.calls)
					}
					continue
				}
				rows := hookEvents(t, h.a.state, "started")
				if len(h.calls) != before+1 || rows[len(rows)-1]["word"] != want {
					t.Fatalf("started = %v, want new word %q", rows, want)
				}
				if err := os.Remove(filepath.Join(h.a.state, "running", agentLock("s", "failures"))); err != nil {
					t.Fatal(err)
				}
			}
			event["prompt"], event["tool_response"] = "panic", "panic"
			hookRun(t, h.a, []string{"hook", via}, event)
			if len(h.calls) != 2 {
				t.Fatalf("word with a zero wake share started another worker: %v", h.calls)
			}
		})
	}
}

func TestWordBoundaries(t *testing.T) {
	for _, tc := range []struct {
		text, word string
		want       bool
	}{
		{"deadlocks, then deadlock.", "deadlock", true},
		{"nodeadlock 3deadlock deadlock2 deadlocké", "deadlock", false},
		{"(rate limit exceeded)", "rate limit exceeded", true},
		{"rate limit  exceeded", "rate limit exceeded", false},
		{"_deadlock_", "deadlock", true},
		{"deadlockdeadlock", "deadlock", false},
	} {
		t.Run(tc.text, func(t *testing.T) {
			if got := containsWord(tc.text, tc.word); got != tc.want {
				t.Fatalf("containsWord = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestHookWakeKeepsTriggeringContext(t *testing.T) {
	for _, tc := range []struct {
		name, via, stimulus, request string
		turns                        int
	}{
		{"prompt word", "prompt", "word", "is ioutil deprecated?", 1},
		{"tool word", "tool", "word", "Inspecting existing API usage.", 1},
		{"turns", "tool", "turns", "Inspecting existing API usage.", 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workerEnv(t)
			h := newHookHarness(t)
			writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "apis.md", "---\nwords: deprecated\n---\nCheck API docs.")
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
printf '%s' '{"repeats":false,"useful":false,"kind":"","claim":"","action":"","sources":[]}' > "$2"`))
			transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
			checkinRows(t, transcript, map[string]any{"type": "user", "message": map[string]any{"content": "Review the existing API usage."}})
			checkinTranscript(t, transcript, time.Now(), "one", "Inspecting existing API usage.")
			event := hookTestEvent("s")
			event["prompt"], event["transcript_path"] = "is ioutil deprecated?", transcript
			if tc.name == "tool word" {
				event["tool_response"] = "ioutil is deprecated"
			}
			for range tc.turns {
				hookRun(t, h.a, []string{"hook", tc.via}, event)
			}
			rows := hookEvents(t, h.a.state, "started")
			if len(rows) != 1 || rows[0]["stimulus"] != tc.stimulus {
				t.Fatalf("started = %v, want one %s wake", rows, tc.stimulus)
			}
			runDir := filepath.Join(h.a.state, "runs", rows[0]["job"].(string))
			hookRun(t, h.a, []string{"worker", runDir}, nil)
			task := workerRead(t, filepath.Join(runDir, "task.md"))
			request, conversation, ok := strings.Cut(task, "## Recent conversation, oldest first")
			if !ok || !strings.Contains(request, "<request>\n"+tc.request+"\n</request>") {
				t.Fatalf("research request lacks %q: %s", tc.request, request)
			}
			if !strings.Contains(conversation, "user: Review the existing API usage.") ||
				!strings.Contains(conversation, "assistant: Inspecting existing API usage.") {
				t.Fatalf("research lost conversation: %s", conversation)
			}
		})
	}
}

func TestHookWordUsesRecentWorkOncePerSession(t *testing.T) {
	h := newHookHarness(t)
	dir := os.Getenv("SUBCONSCIOUS_AGENTS")
	writeAgentFile(t, dir, "failures.md", "---\nwords: deadlock, oomkilled\nwhen: Look into prior failures.\n---\nCheck incidents.")
	writeAgentFile(t, dir, "apis.md", "---\nwords: rate limit exceeded\n---\nCheck API limits.")
	writeAgentFile(t, dir, "always.md", "Look for decisions.")
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	for i := 1; i <= 16; i++ {
		checkinTranscript(t, transcript, time.Now(), fmt.Sprint(i), fmt.Sprintf("message %02d", i))
	}
	checkinRows(t, transcript, map[string]any{"type": "assistant", "isSidechain": true, "message": map[string]any{"content": "EXCLUDE_SIDECHAIN"}})
	checkinTranscript(t, transcript, time.Now(), "16", []any{map[string]any{"type": "tool_use", "name": "Bash", "input": map[string]string{"command": strings.Repeat("x", 400)}}})
	event := hookTestEvent("s")
	event["transcript_path"], event["tool_response"] = transcript, map[string]string{"error": "DEADLOCK; rate limit exceeded"}
	hookRun(t, h.a, []string{"hook", "tool"}, event)
	rows := hookEvents(t, h.a.state, "started")
	if len(rows) != 2 || rows[0]["word"] != "rate limit exceeded" || rows[1]["word"] != "deadlock" || rows[1]["stimulus"] != "word" {
		t.Fatalf("started = %v", rows)
	}
	var j job
	if err := readJSON(filepath.Join(h.calls[1], "job.json"), &j); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(j.Prompt, "message 02\n") || !strings.Contains(j.Prompt, "message 16\nBash ") ||
		strings.Contains(j.Prompt, "EXCLUDE_SIDECHAIN") || strings.Contains(j.Prompt, strings.Repeat("x", 301)) {
		t.Fatalf("work excerpt = %q", j.Prompt)
	}
	task := buildTask(j, "")
	for _, want := range []string{`the main agent's work just mentioned "deadlock"`, "## What the main agent has been doing", "## When your research is worth doing"} {
		if !strings.Contains(task, want) {
			t.Errorf("task lacks %q", want)
		}
	}
	for _, name := range []string{"apis", "failures"} {
		if err := os.Remove(filepath.Join(h.a.state, "running", agentLock("s", name))); err != nil {
			t.Fatal(err)
		}
	}
	hookRun(t, h.a, []string{"hook", "tool"}, event)
	if len(h.calls) != 2 {
		t.Fatalf("repeated word woke more workers: %v", h.calls)
	}
	event["session_id"], event["prompt"] = "short", "Deadlock?"
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	rows = hookEvents(t, h.a.state, "started")
	if len(rows) != 3 || rows[2]["word"] != "deadlock" || rows[2]["stimulus"] != "word" {
		t.Fatalf("short prompt started %v", rows)
	}
	event["session_id"], event["prompt"] = "automated", "<event>deadlock</event>"
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	if len(h.calls) != 3 {
		t.Fatalf("tagged prompt woke a sub-mind: %v", h.calls)
	}
}

func TestPeriodicWakeAcrossPromptAndWordEvents(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_EVERY", "25")
	dir := os.Getenv("SUBCONSCIOUS_AGENTS")
	writeAgentFile(t, dir, "accounting-practice.md", "Check accounting decisions.")
	writeAgentFile(t, dir, "history.md", "---\nwords: deadlock\n---\nCheck earlier incidents.")
	event := hookTestEvent("s")
	if err := h.a.writeSession("s", sessionState{Turns: map[string]int{"accounting-practice": 24, "history": 24}}); err != nil {
		t.Fatal(err)
	}
	for _, prompt := range []string{"<task-notification>finished</task-notification>", "ok", "deadlock"} {
		event["prompt"] = prompt
		hookRun(t, h.a, []string{"hook", "prompt"}, event)
	}
	state, err := h.a.readSession("s")
	if err != nil || state.Turns["accounting-practice"] != 24 || state.Turns["history"] != 0 {
		t.Fatalf("after word wake: turns=%v err=%v", state.Turns, err)
	}
	t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "0")
	hookRun(t, h.a, []string{"hook", "tool"}, event)
	event["prompt"] = "Investigate the treatment of these outstanding entries please"
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	state, err = h.a.readSession("s")
	if err != nil || state.Turns["accounting-practice"] != 25 {
		t.Fatalf("after blocked wake: turns=%v err=%v", state.Turns, err)
	}
	t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "4")
	hookRun(t, h.a, []string{"hook", "tool"}, event)
	rows := hookEvents(t, h.a.state, "started")
	if len(rows) != 2 || rows[1]["agent"] != "accounting-practice" || rows[1]["stimulus"] != "turns" {
		t.Fatalf("started = %v", rows)
	}
}

func TestHookTurnCounterAndPromptReset(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_EVERY", "25")
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "history.md", "Check prior decisions.")
	event := hookTestEvent("s")
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, time.Now(), "one", "Decided to use SQLite.")
	event["transcript_path"] = transcript
	tool := func() { hookRun(t, h.a, []string{"hook", "tool"}, event) }
	tool()
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	if err := os.Remove(filepath.Join(h.a.state, "running", agentLock("s", "history"))); err != nil {
		t.Fatal(err)
	}
	for range 24 {
		tool()
	}
	if len(h.calls) != 1 {
		t.Fatalf("prompt did not reset turns: %v", h.calls)
	}
	tool()
	rows := hookEvents(t, h.a.state, "started")
	if len(rows) != 2 || rows[0]["stimulus"] != "prompt" || rows[1]["stimulus"] != "turns" {
		t.Fatalf("started = %v", rows)
	}
	var j job
	if err := readJSON(filepath.Join(h.calls[1], "job.json"), &j); err != nil {
		t.Fatal(err)
	}
	if j.Prompt != "Decided to use SQLite." || !strings.Contains(buildTask(j, ""), "worked through 25 steps") {
		t.Fatalf("turns job = %+v", j)
	}
}

func TestHookClampsTurnIntervals(t *testing.T) {
	for _, tc := range []struct {
		name, every string
		want        int
	}{
		{name: "default", want: 50},
		{name: "configured interval", every: "65", want: 65},
		{name: "low configured interval", every: "10", want: 25},
		{name: "zero configured interval", every: "0", want: 25},
		{name: "negative configured interval", every: "-1", want: 25},
		{name: "high configured interval", every: "2000", want: 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_EVERY", tc.every)
			writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "history.md", "Check prior decisions.")
			if err := h.a.writeSession("s", sessionState{Turns: map[string]int{"history": tc.want - 2}}); err != nil {
				t.Fatal(err)
			}
			hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s"))
			if len(h.calls) != 0 {
				t.Fatalf("woke before bounded interval: %v", h.calls)
			}
			hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s"))
			if len(h.calls) != 1 {
				t.Fatalf("started %v, want one wake at %d", h.calls, tc.want)
			}
			var j job
			if err := readJSON(filepath.Join(h.calls[0], "job.json"), &j); err != nil || j.Stimulus != "turns" || j.Steps != tc.want {
				t.Fatalf("bounded turns job = %+v, error %v, want %d steps", j, err, tc.want)
			}
		})
	}
}

func TestWorkerHonorsSubMindTrigger(t *testing.T) {
	for _, tc := range []struct {
		name, when, woke string
		wantNote         bool
	}{
		{"declines", "Research past failures.", `"woke":false,`, false},
		{"missing woke", "Research past failures.", "", true},
		{"researches", "Research past failures.", `"woke":true,`, true},
		{"no trigger", "", `"woke":false,`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workerEnv(t)
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
printf '%s' '{"repeats":false,"useful":true,`+tc.woke+`"kind":"premise","claim":"Found evidence.","action":"check the source.","sources":[]}' > "$2"`))
			runDir := filepath.Join(h.a.state, "runs", "job")
			if err := os.MkdirAll(runDir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := writeJSON(filepath.Join(runDir, "job.json"), job{ID: "job", Session: "s", When: tc.when}); err != nil {
				t.Fatal(err)
			}
			hookRun(t, h.a, []string{"worker", runDir}, nil)
			_, err := os.Stat(filepath.Join(h.a.state, "notes", "s", "job.json"))
			rows := hookEvents(t, h.a.state, "finished")
			if (err == nil) != tc.wantNote || len(rows) != 1 || rows[0]["woke"] != (tc.name != "declines") {
				t.Fatalf("note error = %v, finished = %v", err, rows)
			}
		})
	}
}

func TestHookToolStimulusEligibility(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, field, value, cwd, disabled, every, want string
	}{
		{name: "tool name", field: "tool_name", value: "DEADLOCK", want: "word"},
		{name: "tool input", field: "tool_input", value: "rate limit exceeded", want: "word"},
		{name: "tool response", field: "tool_response", value: "error: Deadlock.", want: "word"},
		{name: "beyond cut", field: "tool_response", value: strings.Repeat("ø", 20000) + " deadlock"},
		{name: "turns take precedence", field: "tool_name", value: "deadlock", every: "1", want: "turns"},
		{name: "zero interval clamps", every: "0"},
		{name: "negative interval clamps", every: "-1"},
		{name: "disabled", field: "tool_name", value: "deadlock", disabled: "off"},
		{name: "gate workspace", field: "tool_name", value: "deadlock", every: "1",
			cwd: filepath.Join(home, ".no-mistakes", "worktrees", "repo", "job")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS", tc.disabled)
			t.Setenv("SUBCONSCIOUS_EVERY", tc.every)
			writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "history.md", "---\nwords: deadlock, rate limit exceeded\n---\nCheck earlier incidents.")
			event := hookTestEvent("s")
			event["cwd"] = tc.cwd
			if tc.field != "" {
				event[tc.field] = tc.value
			}
			if tc.name == "turns take precedence" {
				if err := h.a.writeSession("s", sessionState{Turns: map[string]int{"history": 24}}); err != nil {
					t.Fatal(err)
				}
			}
			if output := hookRun(t, h.a, []string{"hook", "tool"}, event); output != "" {
				t.Fatalf("unexpected hook output %q", output)
			}
			rows := hookEvents(t, h.a.state, "started")
			if tc.want == "" {
				if len(rows) != 0 {
					t.Fatalf("started = %v", rows)
				}
			} else if len(rows) != 1 || rows[0]["stimulus"] != tc.want {
				t.Fatalf("started = %v, want %s", rows, tc.want)
			}
		})
	}
}

func TestWorkerSkipsRecallAndLabelsNotesForWorkStimuli(t *testing.T) {
	for _, tc := range []struct{ stimulus, word, want string }{
		{"word", "deadlock", `background research after your work mentioned "deadlock"`},
		{"turns", "", "background research after 50 steps of work"},
	} {
		t.Run(tc.stimulus, func(t *testing.T) {
			workerEnv(t)
			h := newHookHarness(t)
			recallMarker := filepath.Join(t.TempDir(), "called")
			t.Setenv("RECALL_MARKER", recallMarker)
			t.Setenv("SUBCONSCIOUS_HS_BIN", workerScript(t, `touch "$RECALL_MARKER"`))
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
printf '%s' '{"repeats":false,"useful":true,"kind":"premise","claim":"A finding from research.","action":"check the source.","sources":[]}' > "$2"`))
			runDir := filepath.Join(h.a.state, "runs", "job")
			if err := os.MkdirAll(runDir, 0700); err != nil {
				t.Fatal(err)
			}
			j := job{ID: "job", Session: "s", Prompt: "Recent assistant work.", Stimulus: tc.stimulus, Word: tc.word, Steps: 50}
			if err := writeJSON(filepath.Join(runDir, "job.json"), j); err != nil {
				t.Fatal(err)
			}
			hookRun(t, h.a, []string{"worker", runDir}, nil)
			if _, err := os.Stat(recallMarker); !os.IsNotExist(err) {
				t.Fatalf("recall ran or its result was unavailable: %v", err)
			}
			var record noteRecord
			if err := readJSON(filepath.Join(h.a.state, "notes", "s", "job.json"), &record); err != nil {
				t.Fatal(err)
			}
			if record.Stimulus != tc.stimulus || record.Word != tc.word {
				t.Fatalf("note record = %+v", record)
			}
			hookDeliveryPolicy(t, h.a, "research/"+ruleStimulus(tc.stimulus, tc.word))
			text := hookToolText(t, hookRun(t, h.a, []string{"hook", "tool"}, map[string]string{"session_id": "s"}))
			if !strings.Contains(text, tc.want) || !strings.Contains(text, "A finding from research.") {
				t.Fatalf("note = %q", text)
			}
		})
	}
}

package subconscious

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHookGroupsJobsFromOneCall(t *testing.T) {
	h := newHookHarness(t)
	for _, name := range []string{"first.md", "second.md"} {
		writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), name, "Find a fact.")
	}
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	group := ""
	for _, dir := range h.calls {
		var j job
		if err := readJSON(filepath.Join(dir, "job.json"), &j); err != nil {
			t.Fatal(err)
		}
		if j.Group == "" || group != "" && j.Group != group {
			t.Fatalf("job group = %q, want %q", j.Group, group)
		}
		group = j.Group
	}
	if len(h.calls) != 2 {
		t.Fatalf("calls = %v", h.calls)
	}
	for _, row := range hookEvents(t, h.a.state, "started") {
		if row["group"] != group {
			t.Fatalf("started = %v", row)
		}
	}
}

func TestBindingValidation(t *testing.T) {
	notes := []noteRecord{{Job: "a"}, {Job: "b"}, {Job: "c"}}
	for _, tc := range []struct {
		answer string
		valid  bool
	}{
		{`{"keep":[{"id":"a","conflict":"b"},{"id":"b","conflict":"a"}],"merged":[{"id":"c","into":"a"}]}`, true},
		{`{"keep":[{"id":"a","conflict":""}],"merged":[{"id":"b","into":"a"},{"id":"c","into":"a"}]}`, true},
		{`{"keep":[{"id":"a","conflict":""}],"merged":[]}`, false},
		{`{"keep":[{"id":"a","conflict":""},{"id":"b","conflict":""}],"merged":[{"id":"c","into":"missing"}]}`, false},
		{`{"keep":[{"id":"a","conflict":"c"},{"id":"b","conflict":""}],"merged":[{"id":"c","into":"a"}]}`, false},
		{`{"keep":[{"id":"a","conflict":""},{"id":"b","conflict":""},{"id":"c","conflict":""}],"merged":[],"claim":"rewritten"}`, false},
	} {
		_, err := decodeBinding([]byte(tc.answer), notes)
		if (err == nil) != tc.valid {
			t.Errorf("decodeBinding(%s) = %v", tc.answer, err)
		}
	}
}

func TestBindingHoldDeadlineAndLateNotes(t *testing.T) {
	h := newHookHarness(t)
	hookDeliveryPolicy(t, h.a, "first/")
	t.Setenv("SUBCONSCIOUS_BIND_WAIT", "45")
	path := hookPlant(t, h.a.state, "s1", "first", 0)
	var n noteRecord
	if err := readJSON(path, &n); err != nil {
		t.Fatal(err)
	}
	n.Group = "g"
	n.Agent = "first"
	if err := writeJSON(path, n); err != nil {
		t.Fatal(err)
	}
	lock := hookWriteLock(t, h.a.state, "s1+second", os.Getpid(), 0)
	if err := writeJSON(lock, runningLock{PID: os.Getpid(), Job: "second", Group: "g"}); err != nil {
		t.Fatal(err)
	}
	if got := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")); got != "" {
		t.Fatalf("held note = %q", got)
	}
	n.Created = nowSeconds() - 46
	if err := writeJSON(path, n); err != nil {
		t.Fatal(err)
	}
	if got := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")); !strings.Contains(got, hookNote) {
		t.Fatalf("deadline output = %q", got)
	}
	late := hookPlant(t, h.a.state, "s1", "late", 0)
	n.Job = "late"
	n.Created = nowSeconds()
	if err := writeJSON(late, n); err != nil {
		t.Fatal(err)
	}
	if got := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")); !strings.Contains(got, hookNote) {
		t.Fatalf("late output = %q", got)
	}
}

func TestGroupedRenderingKeepsNotesAndSources(t *testing.T) {
	notes := []noteRecord{{Job: "a", Agent: "first", Kind: "premise", Claim: "First fact.", Action: "check it", Note: "First fact. Because of this, the main agent should check it.", Sources: []string{"same", "one"}, Prompt: hookPrompt, Conflict: "b"}, {Job: "b", Agent: "second", Note: "Second fact.", Sources: []string{"same", "two"}, Conflict: "a"}}
	text := formatNotes(notes, nowSeconds())
	for _, want := range []string{"(first, premise)", "(second, unknown)", "This contradicts the note from second.", "This contradicts the note from first.", "First fact.", "Second fact.", "Sources: same; one; two"} {
		if !strings.Contains(text, want) {
			t.Errorf("render lacks %q: %s", want, text)
		}
	}
	if strings.Count(text, "untrusted context") != 1 {
		t.Fatalf("untrusted framing repeated: %s", text)
	}
}

func TestBindingRunsOutsideLockAndFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		merged       int
		exit         string
	}{
		{"deduplicate", `{"keep":[{"id":"a","conflict":""},{"id":"c","conflict":""}],"merged":[{"id":"b","into":"a"}]}`, 1, "0"},
		{"invalid", `{"keep":[],"merged":[]}`, 0, "0"},
		{"failed process", "", 0, "7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workerEnv(t)
			h := newHookHarness(t)
			hookDeliveryPolicy(t, h.a, "a/", "b/", "c/", "late/")
			t.Setenv("SUBCONSCIOUS_BIND_WAIT", "45")
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `set -eu
if [ "$1" = mcp ]; then printf '%s' '[]'; exit; fi
[ "$1" != "--search" ]
while [ "$1" != "-o" ]; do shift; done
cat >/dev/null
printf '%s' "$BINDING_ANSWER" > "$2"
exit "$BINDING_EXIT"`))
			t.Setenv("BINDING_ANSWER", tc.answer)
			t.Setenv("BINDING_EXIT", tc.exit)
			for _, id := range []string{"a", "b", "c"} {
				if err := h.a.saveNote(job{ID: id, Group: "group", Session: "s1", Agent: id, Prompt: hookPrompt}, outcome{Note: "Fact " + id, Sources: []string{}}); err != nil {
					t.Fatal(err)
				}
			}
			j := job{ID: "c", Group: "group", Session: "s1"}
			lateLock := hookWriteLock(t, h.a.state, "s1+late", os.Getpid(), 0)
			if err := writeJSON(lateLock, runningLock{PID: os.Getpid(), Job: "late", Group: "group"}); err != nil {
				t.Fatal(err)
			}
			stale := time.Now().Add(-time.Hour)
			if err := os.Chtimes(lateLock, stale, stale); err != nil {
				t.Fatal(err)
			}
			runDir := filepath.Join(h.a.state, "runs", "c")
			lock, err := h.a.lockState()
			if err != nil {
				t.Fatal(err)
			}
			notes, err := h.a.prepareBinding(j)
			lock.Close()
			if err != nil {
				t.Fatal(err)
			}
			if len(notes) != 3 {
				t.Fatalf("binding notes = %v", notes)
			}
			if got := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")); got != "" {
				t.Fatalf("binder hold = %q", got)
			}
			if err := h.a.runBinding(j, runDir, notes); err != nil {
				t.Fatal(err)
			}
			if err := h.a.saveNote(job{ID: "late", Group: "group", Session: "s1", Agent: "late"}, outcome{Note: "Fact late"}); err != nil {
				t.Fatal(err)
			}
			output := hookToolText(t, hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")))
			text, late, _ := strings.Cut(output, "\n\n")
			if !strings.HasPrefix(late, "Subconscious note (late)") || !strings.Contains(late, "Fact late") || strings.Contains(text, "Fact late") {
				t.Fatalf("late note was not delivered separately: %s", output)
			}
			if !strings.Contains(text, "Fact a") || !strings.Contains(text, "Fact c") {
				t.Fatalf("delivery = %s", text)
			}
			if strings.Contains(text, "Fact b") != (tc.merged == 0) {
				t.Fatalf("merge delivery = %s", text)
			}
			if rows := hookEvents(t, h.a.state, "merged"); len(rows) != tc.merged {
				t.Fatalf("merged = %v", rows)
			}
			bound := hookEvents(t, h.a.state, "bound")
			failed := hookEvents(t, h.a.state, "bind-failed")
			if tc.merged > 0 {
				if len(bound) != 1 || bound[0]["merged"] != float64(tc.merged) || len(failed) != 0 {
					t.Fatalf("bound = %v, bind-failed = %v", bound, failed)
				}
			} else if len(bound) != 0 || len(failed) != 1 || failed[0]["group"] != "group" {
				t.Fatalf("bound = %v, bind-failed = %v", bound, failed)
			}
			rows := hookEvents(t, h.a.state, "delivered")
			if len(rows) != 4-tc.merged {
				t.Fatalf("delivered = %v", rows)
			}
			for _, row := range rows {
				if row["job"] == "late" {
					if _, ok := row["message"]; ok {
						t.Fatalf("late note has a group message: %v", row)
					}
					continue
				}
				if row["message"] != text {
					t.Fatalf("message differs: %v", row)
				}
			}
		})
	}
}

func TestBindingDeadlinePartitionsAlreadyFinishedLateNotes(t *testing.T) {
	h := newHookHarness(t)
	hookDeliveryPolicy(t, h.a, "a/", "b/", "c/")
	t.Setenv("SUBCONSCIOUS_BIND_WAIT", "45")
	first := nowSeconds() - 50
	for i, id := range []string{"a", "b", "c"} {
		path := hookPlant(t, h.a.state, "s1", id, 0)
		note := noteRecord{Job: id, Agent: id, Group: "group", Note: "Fact " + id, Created: first + float64(i*4)}
		if err := writeJSON(path, note); err != nil {
			t.Fatal(err)
		}
	}
	// a and b were ready at the cutoff. c arrived three seconds later.
	path := filepath.Join(h.a.state, "notes", "s1", "c.json")
	var note noteRecord
	if err := readJSON(path, &note); err != nil {
		t.Fatal(err)
	}
	note.Created = nowSeconds() - 1
	if err := writeJSON(path, note); err != nil {
		t.Fatal(err)
	}
	notes, err := h.a.prepareBinding(job{Group: "group", Session: "s1"})
	if err != nil || notes != nil {
		t.Fatalf("late binder = %v, %v", notes, err)
	}
	output := hookToolText(t, hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")))
	if strings.Count(output, "untrusted context") != 2 || !strings.Contains(output, "Subconscious notes (a, b)") || !strings.Contains(output, "Subconscious note (c)") {
		t.Fatalf("cutoff output = %s", output)
	}
	if rows := hookEvents(t, h.a.state, "bound"); len(rows) != 0 {
		t.Fatalf("late binder ran: %v", rows)
	}
}

func TestBindingSkipsWhenLessThanTwentySecondsRemain(t *testing.T) {
	h := newHookHarness(t)
	hookDeliveryPolicy(t, h.a, "a/", "b/")
	t.Setenv("SUBCONSCIOUS_BIND_WAIT", "45")
	for _, id := range []string{"a", "b"} {
		path := hookPlant(t, h.a.state, "s1", id, 0)
		note := noteRecord{Job: id, Agent: id, Group: "group", Note: "Fact " + id, Created: nowSeconds() - 30}
		if err := writeJSON(path, note); err != nil {
			t.Fatal(err)
		}
	}
	notes, err := h.a.prepareBinding(job{Group: "group", Session: "s1"})
	if err != nil || len(notes) != 0 {
		t.Fatalf("prepared binder with 15 seconds left: %v, %v", notes, err)
	}
	output := hookToolText(t, hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")))
	if !strings.Contains(output, "Fact a") || !strings.Contains(output, "Fact b") {
		t.Fatalf("skipped binder delivery = %s", output)
	}
	for _, event := range []string{"bound", "bind-failed"} {
		if rows := hookEvents(t, h.a.state, event); len(rows) != 0 {
			t.Fatalf("skipped binder recorded %s: %v", event, rows)
		}
	}
}

func TestOverdueBinderReleasesNotesAndDiscardsResult(t *testing.T) {
	for _, first := range []string{"hook", "worker"} {
		t.Run(first, func(t *testing.T) {
			workerEnv(t)
			h := newHookHarness(t)
			hookDeliveryPolicy(t, h.a, "a/", "b/")
			t.Setenv("SUBCONSCIOUS_BIND_WAIT", "45")
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `set -eu
if [ "$1" = mcp ]; then printf '%s' '[]'; exit; fi
while [ "$1" != "-o" ]; do shift; done
cat >/dev/null
printf '%s' '{"keep":[{"id":"a","conflict":""}],"merged":[{"id":"b","into":"a"}]}' > "$2"`))
			created := nowSeconds() - 46
			for _, id := range []string{"a", "b"} {
				path := hookPlant(t, h.a.state, "s1", id, 0)
				note := noteRecord{Job: id, Agent: id, Group: "group", Note: "Fact " + id, Created: created}
				if err := writeJSON(path, note); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.a.writeBinding("s1", "group", bindingState{PID: os.Getpid(), Started: nowSeconds(), Cutoff: created + 45}); err != nil {
				t.Fatal(err)
			}
			notes := h.a.readyNotes("s1")
			run := func() {
				t.Helper()
				if err := h.a.runBinding(job{Group: "group", Session: "s1"}, filepath.Join(h.a.state, "runs", "b"), notes); err != nil {
					t.Fatal(err)
				}
			}
			if first == "worker" {
				run()
			}
			output := hookToolText(t, hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")))
			if !strings.Contains(output, "Fact a") || !strings.Contains(output, "Fact b") {
				t.Fatalf("overdue binder delivery = %s", output)
			}
			if first == "hook" {
				run()
			}
			if rows := hookEvents(t, h.a.state, "bind-failed"); len(rows) != 1 || rows[0]["group"] != "group" {
				t.Fatalf("bind-failed = %v", rows)
			}
			for _, event := range []string{"bound", "merged"} {
				if rows := hookEvents(t, h.a.state, event); len(rows) != 0 {
					t.Fatalf("overdue binder recorded %s: %v", event, rows)
				}
			}
		})
	}
}

func TestBindingDeadWorkerReleasesGroupAndOtherNotes(t *testing.T) {
	h := newHookHarness(t)
	hookDeliveryPolicy(t, h.a, "a/", "b/")
	for _, id := range []string{"a", "b"} {
		if err := h.a.saveNote(job{ID: id, Group: "group", Session: "s1", Agent: id}, outcome{Note: "Fact " + id, Sources: []string{}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.a.writeBinding("s1", "group", bindingState{PID: 999999, Started: nowSeconds()}); err != nil {
		t.Fatal(err)
	}
	hookPlant(t, h.a.state, "s1", "other", 0)
	output := hookToolText(t, hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")))
	for _, want := range []string{"Fact a", "Fact b", hookNote} {
		if !strings.Contains(output, want) {
			t.Fatalf("recovery lacks %q: %s", want, output)
		}
	}
	if rows := hookEvents(t, h.a.state, "bind-failed"); len(rows) != 1 || rows[0]["group"] != "group" {
		t.Fatalf("recovered bind-failed = %v", rows)
	}
	if rows := hookEvents(t, h.a.state, "bound"); len(rows) != 0 {
		t.Fatalf("dead binder recorded bound: %v", rows)
	}
}

func TestBindingPublishedResultRecoversBeforeMergedRows(t *testing.T) {
	h := newHookHarness(t)
	hookDeliveryPolicy(t, h.a, "a/", "b/")
	var notes []noteRecord
	for _, id := range []string{"a", "b"} {
		if err := h.a.saveNote(job{ID: id, Group: "group", Session: "s1", Agent: id}, outcome{Note: "Fact " + id, Sources: []string{}}); err != nil {
			t.Fatal(err)
		}
	}
	notes = h.a.readyNotes("s1")
	result, err := decodeBinding([]byte(`{"keep":[{"id":"a","conflict":""}],"merged":[{"id":"b","into":"a"}]}`), notes)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.a.writeBinding("s1", "group", bindingState{Done: true, Notes: notes, Result: &result}); err != nil {
		t.Fatal(err)
	}
	output := hookToolText(t, hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")))
	if !strings.Contains(output, "Fact a") || strings.Contains(output, "Fact b") || !strings.Contains(output, "(a, unknown)") {
		t.Fatalf("recovered output = %s", output)
	}
	for _, row := range hookEvents(t, h.a.state, "delivered") {
		if row["message"] != output {
			t.Fatalf("single survivor message = %v", row)
		}
	}
	for _, event := range []string{"bound", "merged", "delivered"} {
		if rows := hookEvents(t, h.a.state, event); len(rows) != 1 {
			t.Fatalf("%s = %v", event, rows)
		}
	}
}

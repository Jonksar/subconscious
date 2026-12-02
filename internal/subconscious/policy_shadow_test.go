package subconscious

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func accountingHook(t *testing.T) *hookHarness {
	t.Helper()
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_ACCOUNTING_SHADOW", "1")
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "accounting-practice.md",
		"---\nwords: matching pair\n---\nCheck accounting practice.")
	return h
}

func shadowRows(t *testing.T, a app) []policyObservation {
	t.Helper()
	lock, err := a.lockState()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	rows, err := a.readPolicyObservations()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestAccountingShadowOptInAndLoadedMind(t *testing.T) {
	for _, value := range []string{"", "0", "true", "1"} {
		t.Run(value, func(t *testing.T) {
			h := accountingHook(t)
			t.Setenv("SUBCONSCIOUS_ACCOUNTING_SHADOW", value)
			event := hookTestEvent("s")
			event["prompt"] = "invoice reconciliation matching pair"
			hookRun(t, h.a, []string{"hook", "prompt"}, event)
			want := 0
			if value == "1" {
				want = 1
			}
			if rows := shadowRows(t, h.a); len(rows) != want || len(h.calls) != 1 {
				t.Fatalf("shadow=%d, starts=%d", len(rows), len(h.calls))
			}
		})
	}
	h := accountingHook(t)
	if err := os.Remove(filepath.Join(os.Getenv("SUBCONSCIOUS_AGENTS"), "accounting-practice.md")); err != nil {
		t.Fatal(err)
	}
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "other.md", "Check a fact.")
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s"))
	if rows := shadowRows(t, h.a); len(rows) != 0 {
		t.Fatalf("unloaded mind observed: %+v", rows)
	}
}

func TestAccountingShadowTermsRepeatAndPrivacy(t *testing.T) {
	h := accountingHook(t)
	event := hookTestEvent("private-session-8675309")
	event["prompt"] = "invoice reconciliation matching pair"
	event["cwd"], event["transcript_path"] = "/private/project-path", "/private/transcript-path"
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	if err := os.Remove(filepath.Join(h.a.state, "running", agentLock("private-session-8675309", "accounting-practice"))); err != nil {
		t.Fatal(err)
	}
	event["prompt"] = "layout button matching pair"
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	rows := shadowRows(t, h.a)
	if len(rows) != 2 || len(h.calls) != 1 {
		t.Fatalf("rows=%+v starts=%d", rows, len(h.calls))
	}
	first, repeat := rows[0], rows[1]
	var launched job
	if err := readJSON(filepath.Join(h.calls[0], "job.json"), &launched); err != nil {
		t.Fatal(err)
	}
	if first.Actual != actionRun || repeat.Actual != actionSkip ||
		first.Features.Origin != "term" || repeat.Features.Origin != "term" ||
		first.Features.Scope != "accounting" || repeat.Features.Scope != "ui" ||
		first.Features.Prior != "unknown" || repeat.Features.Prior != "seen" ||
		first.Session != repeat.Session || first.ID == repeat.ID || first.Job != launched.ID || repeat.Job != "" ||
		first.Distribution[actionRun] != 1 || repeat.Behavior[actionSkip] != 1 {
		t.Fatalf("first=%+v repeat=%+v", first, repeat)
	}
	state, err := h.a.readSession("private-session-8675309")
	if err != nil || state.ShadowID != first.Session {
		t.Fatalf("persisted pseudonym=%q err=%v", state.ShadowID, err)
	}
	data, err := os.ReadFile(filepath.Join(h.a.state, shadowLogFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"private-session-8675309", "matching pair", "/private/", "Check accounting practice", "invoice reconciliation", "layout button"} {
		if bytes.Contains(data, []byte(secret)) {
			t.Fatalf("shadow leaked %q", secret)
		}
	}
	info, err := os.Stat(filepath.Join(h.a.state, shadowLogFile))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("private log mode: %v %v", info, err)
	}
}

func TestAccountingShadowUnavailable(t *testing.T) {
	for _, capacity := range []string{"busy", "session-busy", "disabled", "launch_failed"} {
		t.Run(capacity, func(t *testing.T) {
			h := accountingHook(t)
			event := hookTestEvent("s")
			event["prompt"] = "matching pair"
			hook := "prompt"
			want := capacity
			switch capacity {
			case "busy":
				t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "0")
			case "session-busy":
				hookRun(t, h.a, []string{"hook", "prompt"}, event)
				want = "busy"
			case "disabled":
				t.Setenv("SUBCONSCIOUS", "off")
				hook = "tool"
				event["tool_name"] = "matching pair"
				hookRun(t, h.a, []string{"hook", "prompt"}, event)
				if len(shadowRows(t, h.a)) != 0 {
					t.Fatal("disabled prompt ran the agent loader for shadow")
				}
			case "launch_failed":
				h.a.spawn = func(string) (int, error) { return 0, errors.New("private launch error") }
			}
			hookRun(t, h.a, []string{"hook", hook}, event)
			rows := shadowRows(t, h.a)
			if len(rows) == 0 {
				t.Fatal("missing opportunity")
			}
			row := rows[len(rows)-1]
			if capacity == "launch_failed" {
				if row.Features.Capacity != "ready" || row.Actual != actionUnavailable || row.UnavailableReason != "launch_failed" ||
					row.Proposed != actionRun || len(row.Feasible) != 2 || len(row.Behavior) != 0 || row.Distribution[actionRun] != 1 {
					t.Fatalf("launch failure lost predecision features: %+v", row)
				}
				return
			}
			if row.Features.Capacity != want || row.Actual != actionUnavailable || row.Proposed != actionUnavailable ||
				len(row.Feasible) != 0 || len(row.Behavior) != 0 || len(row.Distribution) != 0 {
				t.Fatalf("blocked opportunity=%+v", row)
			}
		})
	}
}

func TestAccountingShadowProposesUIWithoutChangingWake(t *testing.T) {
	h := accountingHook(t)
	event := hookTestEvent("s")
	event["prompt"] = "layout button matching pair"
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	rows := shadowRows(t, h.a)
	if len(rows) != 1 || len(h.calls) != 1 || rows[0].Actual != actionRun || rows[0].Proposed != actionSkip ||
		rows[0].Behavior[actionRun] != 1 || rows[0].Distribution[actionSkip] != 1 {
		t.Fatalf("shadow proposal affected incumbent or missing proposal: %+v starts=%d", rows, len(h.calls))
	}
}

func TestAccountingShadowRepeatCapacityIsBoundedAndReadOnly(t *testing.T) {
	h := accountingHook(t)
	t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "1")
	if err := h.a.writeSession("s", sessionState{Words: map[string]bool{"accounting-practice/matching pair": true}}); err != nil {
		t.Fatal(err)
	}
	running := filepath.Join(h.a.state, "running")
	if err := os.MkdirAll(running, 0700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(running, "stale.lock")
	if err := os.WriteFile(stale, []byte("999999"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(stale, time.Unix(1, 0), time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	event := hookTestEvent("s")
	event["prompt"] = "matching pair"
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	rows := shadowRows(t, h.a)
	if len(rows) != 1 || rows[0].Actual != actionUnavailable || rows[0].Features.Capacity != "busy" || len(h.calls) != 0 {
		t.Fatalf("conservative repeat capacity=%+v starts=%d", rows, len(h.calls))
	}
	if _, err := os.Stat(stale); err != nil {
		t.Fatalf("shadow pruned stale incumbent lock: %v", err)
	}
	if err := os.Remove(stale); err != nil {
		t.Fatal(err)
	}
	for i := range 33 {
		if err := os.WriteFile(filepath.Join(running, strconv.Itoa(i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.a.shadowCapacity("s", "accounting-practice", 100, nil); got != "busy" {
		t.Fatalf("overflow capacity=%q", got)
	}
}

func TestAccountingShadowExistingWakesAndEligibility(t *testing.T) {
	for _, tc := range []struct{ via, text, origin string }{
		{"prompt", hookPrompt, "prompt"},
		{"tool", "invoice reconciliation matching pair", "term"},
		{"tool", "nothing relevant", "turns"},
		{"prompt", "ok", ""},
		{"prompt", "<scheduled-task>matching pair</scheduled-task>", ""},
		{"prompt", "nonmatching pair", ""},
	} {
		t.Run(tc.via+tc.origin+tc.text, func(t *testing.T) {
			h := accountingHook(t)
			if tc.origin == "turns" {
				t.Setenv("SUBCONSCIOUS_EVERY", "25")
				if err := h.a.writeSession("s", sessionState{Turns: map[string]int{"accounting-practice": 24}}); err != nil {
					t.Fatal(err)
				}
			}
			event := hookTestEvent("s")
			event["prompt"], event["tool_response"] = tc.text, tc.text
			hookRun(t, h.a, []string{"hook", tc.via}, event)
			rows := shadowRows(t, h.a)
			if tc.origin == "" {
				if len(rows) != 0 {
					t.Fatalf("ineligible opportunity=%+v", rows)
				}
				return
			}
			if len(rows) != 1 || rows[0].Features.Origin != tc.origin || rows[0].Features.Phase != tc.via || rows[0].Actual != actionRun {
				t.Fatalf("rows=%+v", rows)
			}
		})
	}
}

func TestAccountingShadowBoundedPrivateAppend(t *testing.T) {
	h := accountingHook(t)
	event := hookTestEvent("s")
	event["prompt"] = "matching pair"
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	row := shadowRows(t, h.a)[0]
	path := filepath.Join(h.a.state, shadowLogFile)
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), shadowLogLimit), 0600); err != nil {
		t.Fatal(err)
	}
	if err := h.a.appendPolicyObservation(row); err == nil {
		t.Fatal("append exceeded hard cap")
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() != shadowLogLimit {
		t.Fatalf("capped log=%v %v", info, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := h.a.appendPolicyObservation(row); err == nil {
		t.Fatal("followed symlink")
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "keep" {
		t.Fatalf("symlink target changed: %q %v", data, err)
	}
}

func TestAccountingShadowLoaderRejectsInvalidAndDuplicateObservations(t *testing.T) {
	h := accountingHook(t)
	event := hookTestEvent("s")
	event["prompt"] = "matching pair"
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	row := shadowRows(t, h.a)[0]
	if err := h.a.appendPolicyObservation(row); err != nil {
		t.Fatal(err)
	}
	if _, err := h.a.readPolicyObservations(); err == nil {
		t.Fatal("accepted duplicate ID")
	}
	row.ID = strings.Repeat("a", 32)
	row.Features.Scope = "private raw text"
	if row.valid() {
		t.Fatal("accepted noncategorical feature")
	}
}

package subconscious

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLearningOffPreservesDeliveryWithoutFollowup(t *testing.T) {
	for _, mode := range []string{"SUBCONSCIOUS_LEARNING", "SUBCONSCIOUS_WITHHOLD"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("SUBCONSCIOUS_LEARNING", "")
			t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
			h := newHookHarness(t)
			t.Setenv(mode, "0")
			h.a.spawnFollowup = func(string) (int, error) { return os.Getpid(), nil }
			pending := []followup{{Job: "old", Agent: "research", Delivered: nowSeconds(), TurnsLeft: 1}}
			if err := h.a.writeFollowups("session", pending); err != nil {
				t.Fatal(err)
			}
			hookPlant(t, h.a.state, "session", "new", 0)
			if output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("session")); !strings.Contains(output, hookNote) {
				t.Fatalf("learning-off delivery missing: %q", output)
			}
			if got, err := h.a.readFollowups("session"); err != nil || len(got) != 1 || got[0].Job != "old" || got[0].TurnsLeft != 1 {
				t.Fatalf("learning-off hook changed judging queue: %+v, %v", got, err)
			}
			if _, err := os.Stat(filepath.Join(h.a.state, "runs", "old", "followup.json")); !os.IsNotExist(err) {
				t.Fatalf("learning-off hook created a judge run: %v", err)
			}
			hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("session"))
			if len(h.calls) == 0 {
				t.Fatal("learning-off hook stopped research")
			}
		})
	}
}

func TestLearningOffStopsDetachedAndManualJudging(t *testing.T) {
	for _, mode := range []string{"SUBCONSCIOUS_LEARNING", "SUBCONSCIOUS_WITHHOLD", "persisted", "unreadable"} {
		t.Run(mode, func(t *testing.T) {
			h := newHookHarness(t)
			judgeDir := checkinJudge(t, `{"verdict":"used","evidence":"Applied the finding.","reason":"used"}`)
			switch mode {
			case "persisted":
				if err := writeJSON(filepath.Join(h.a.state, experimentFile), experiment{Period: 1}); err != nil {
					t.Fatal(err)
				}
			case "unreadable":
				if err := os.WriteFile(filepath.Join(h.a.state, experimentFile), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			default:
				t.Setenv(mode, "0")
			}
			at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
			transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
			checkinTranscript(t, transcript, at.Add(time.Second), "one", "Applied the finding.")
			checkinDelivered(t, h.a, "job", at, transcript)
			work := followupWork{followup{Job: "job", Agent: "research", Delivered: float64(at.Unix()), TurnsLeft: 1}, "session"}
			if err := h.a.writeFollowups("session", []followup{work.followup}); err != nil {
				t.Fatal(err)
			}
			h.a.spawnFollowup = func(string) (int, error) { return os.Getpid(), nil }
			pending := []followup{work.followup}
			if changed, err := h.a.scheduleFollowups("session", &pending, 0, true, h.a.liveLocks); err != nil || changed || len(pending) != 1 || pending[0].TurnsLeft != 1 {
				t.Fatalf("learning-off scheduling changed work: %+v", pending)
			}
			if mode == "persisted" {
				hookPlant(t, h.a.state, "session", "new", 0)
				exp, err := h.a.readExperiment()
				if err != nil {
					t.Fatal(err)
				}
				if output, err := h.a.deliver("session", "tool", &pending, exp); err != nil || !strings.Contains(output, hookNote) || len(pending) != 1 {
					t.Fatalf("persisted learning-off delivery = %q, queue %+v", output, pending)
				}
			}
			if h.a.startFollowup("session", work.followup, h.a.liveLocks) {
				t.Fatal("learning-off judge started")
			}
			runDir := filepath.Join(h.a.state, "runs", "job")
			if _, err := os.Stat(filepath.Join(runDir, "followup.json")); !os.IsNotExist(err) {
				t.Fatalf("learning-off start created work: %v", err)
			}
			if err := os.MkdirAll(runDir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := writeJSON(filepath.Join(runDir, "followup.json"), work); err != nil {
				t.Fatal(err)
			}
			reserveFollowup(t, h.a, "session", "research", "job")
			hookRun(t, h.a, []string{"followup", runDir}, nil)
			if got, err := h.a.readFollowups("session"); err != nil || len(got) != 1 || got[0].TurnsLeft != 1 || got[0].Tries != 0 {
				t.Fatalf("learning-off execution changed queue: %+v, %v", got, err)
			}
			if err := h.a.writeFollowups("session", nil); err != nil {
				t.Fatal(err)
			}
			if err := h.a.retryFollowup(work); err != nil {
				t.Fatal(err)
			}
			if got, err := h.a.readFollowups("session"); err != nil || len(got) != 0 {
				t.Fatalf("learning-off retry queued work: %+v, %v", got, err)
			}
			if output := hookRun(t, h.a, []string{"review"}, nil); output != "" {
				t.Fatalf("learning-off review judged note: %q", output)
			}
			if _, err := h.a.judgeNote(ledgerRow{Job: "job"}, "note", "", reviewWindow{text: "Applied the finding."}); err == nil {
				t.Fatal("learning-off judge accepted work")
			}
			if err := h.a.saveVerdict(ledgerRow{Job: "job"}, "research", "review", verdict{Verdict: "used"}); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(judgeDir, "args")); !os.IsNotExist(err) {
				t.Fatalf("learning-off model was invoked: %v", err)
			}
			if rows := hookEvents(t, h.a.state, "reviewed"); len(rows) != 0 {
				t.Fatalf("learning-off verdict published: %v", rows)
			}
		})
	}
}

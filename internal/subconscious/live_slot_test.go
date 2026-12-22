package subconscious

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// agedSlot writes a research slot older than the lock's lifetime, with its run directory.
func agedSlot(t *testing.T, state, name, job string) (slot, runDir string) {
	t.Helper()
	runDir = filepath.Join(state, "runs", job)
	slot = filepath.Join(state, "running", name)
	for _, dir := range []string{runDir, filepath.Dir(slot)} {
		if err := os.MkdirAll(dir, 0o777); err != nil {
			t.Fatal(err)
		}
	}
	// The PID is alive but proves nothing: a finished worker's PID is reused.
	if err := writeJSON(slot, runningLock{PID: os.Getpid(), Job: job}); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-runningLockTTL() - time.Hour)
	if err := os.Chtimes(slot, old, old); err != nil {
		t.Fatal(err)
	}
	return slot, runDir
}

// TestSlowWorkerKeepsItsSlot: a worker still running past the lock's lifetime
// keeps counting towards the limit. On 2026-12-22 a loaded machine freed such
// slots and ran 15 workers at a limit of 4.
func TestSlowWorkerKeepsItsSlot(t *testing.T) {
	a := app{state: t.TempDir()}
	slot, runDir := agedSlot(t, a.state, "session.lock", "slow")
	if err := os.WriteFile(filepath.Join(runDir, workerLease), nil, 0o666); err != nil {
		t.Fatal(err)
	}
	lease, err := holdWorkerLease(runDir)
	if err != nil {
		t.Fatal(err)
	}
	if !a.liveLocks()["session.lock"] {
		t.Fatal("a running worker lost its slot")
	}
	if _, err := os.Stat(slot); err != nil {
		t.Fatalf("a running worker's slot was removed: %v", err)
	}
	lease.Close() // as the system does when the worker ends for any reason
	if a.liveLocks()["session.lock"] {
		t.Fatal("a finished worker still holds its slot")
	}
	if _, err := os.Stat(slot); !os.IsNotExist(err) {
		t.Fatalf("a finished worker's slot remains: %v", err)
	}
}

func TestAgedSlotWithoutALeaseIsFreed(t *testing.T) {
	for _, job := range []string{"crashed", "", "../escape"} {
		t.Run(job, func(t *testing.T) {
			a := app{state: t.TempDir()}
			_, runDir := agedSlot(t, a.state, "session.lock", job)
			if job != "crashed" {
				if err := os.WriteFile(filepath.Join(runDir, workerLease), nil, 0o666); err != nil {
					t.Fatal(err)
				}
				lease, err := holdWorkerLease(runDir)
				if err != nil {
					t.Fatal(err)
				}
				defer lease.Close()
			}
			if a.liveLocks()["session.lock"] {
				t.Fatal("an abandoned slot still counts")
			}
		})
	}
}

func TestLedgerRowsReadsEveryLineShape(t *testing.T) {
	a := app{state: t.TempDir()}
	long := strings.Repeat("x", 300_000) // longer than any read buffer
	var lines []string
	for i := range 200 {
		lines = append(lines, fmt.Sprintf(`{"event":"started","job":"j%d"}`, i))
	}
	longRow, err := json.Marshal(map[string]string{"event": "finished", "job": long})
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(lines, "\n") + "\n\n  \n" + string(longRow) + "\nnot json\n" + `{"job":"no event"}` + "\n" + `{"event":"started","job":"last"}`
	path := filepath.Join(a.state, "ledger.jsonl")
	if err := os.WriteFile(path, []byte(text), 0o666); err != nil {
		t.Fatal(err)
	}
	rows, unreadable, err := a.ledgerRows(false)
	if err != nil || unreadable != 2 || len(rows) != 202 {
		t.Fatalf("rows %d, unreadable %d, err %v; want 202, 2, nil", len(rows), unreadable, err)
	}
	if rows[0].Job != "j0" || rows[199].Job != "j199" || rows[200].Job != long || rows[201].Job != "last" {
		t.Fatal("rows out of order or corrupted")
	}
	if _, _, err := a.ledgerRows(true); err == nil || !strings.Contains(err.Error(), "line 204") {
		t.Fatalf("strict error = %v, want line 204", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if rows, unreadable, err := a.ledgerRows(true); rows != nil || unreadable != 0 || err != nil {
		t.Fatalf("missing ledger: %v %d %v", rows, unreadable, err)
	}
}

// TestWorkerHoldsItsLeaseWhileResearching runs a real worker on a codex that
// waits, and checks the lease before and after the worker ends.
func TestWorkerHoldsItsLeaseWhileResearching(t *testing.T) {
	a := app{state: t.TempDir()}
	workerEnv(t)
	started, release := filepath.Join(a.state, "started"), filepath.Join(a.state, "release")
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, fmt.Sprintf(`while [ "$1" != "-o" ]; do shift; done
cat >/dev/null
: > '%s'
while [ ! -e '%s' ]; do sleep 0.02; done
printf '%%s' '{"repeats":false,"useful":false,"kind":"","claim":"","action":"","sources":[]}' > "$2"`, started, release)))
	runDir := filepath.Join(a.state, "runs", "leased")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(runDir, "job.json"), job{ID: "leased", Session: "s1", Prompt: "Research this."}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, workerLease), nil, 0o666); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.runWorker(runDir) }()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("codex never started")
		}
	}
	running := a.workerRunning("leased")
	if err := os.WriteFile(release, nil, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !running {
		t.Error("a researching worker held no lease")
	}
	if a.workerRunning("leased") {
		t.Error("a finished worker still holds its lease")
	}
}

// TestHookCreatesTheLeaseItsWorkerHolds: the worker opens the lease and never
// creates it, so a hook that left it out would silently bring the pile-up back.
func TestHookCreatesTheLeaseItsWorkerHolds(t *testing.T) {
	h := newHookHarness(t)
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	runs, err := filepath.Glob(filepath.Join(h.a.state, "runs", "*"))
	if err != nil || len(runs) == 0 {
		t.Fatalf("the prompt started no research: %v", err)
	}
	for _, runDir := range runs {
		lease, err := holdWorkerLease(runDir)
		if err != nil {
			t.Fatalf("worker cannot hold the lease of %s: %v", filepath.Base(runDir), err)
		}
		lease.Close()
	}
}

// TestProbesDoNotLookLikeAWorker: a hook, a worker and a settlement may probe
// the same finished worker at once.
func TestProbesDoNotLookLikeAWorker(t *testing.T) {
	a := app{state: t.TempDir()}
	_, runDir := agedSlot(t, a.state, "session.lock", "done")
	path := filepath.Join(runDir, workerLease)
	if err := os.WriteFile(path, nil, 0o666); err != nil {
		t.Fatal(err)
	}
	probe, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	if locked, err := tryLockShared(probe); err != nil || !locked {
		t.Fatalf("first probe: %v %v", locked, err)
	}
	if a.workerRunning("done") {
		t.Fatal("another probe counts as a running worker")
	}
}

// TestWorkerTakesItsLeaseAfterAProbe: a worker that starts while something
// probes its lease must still hold it for the rest of its life.
func TestWorkerTakesItsLeaseAfterAProbe(t *testing.T) {
	a := app{state: t.TempDir()}
	_, runDir := agedSlot(t, a.state, "session.lock", "late")
	path := filepath.Join(runDir, workerLease)
	if err := os.WriteFile(path, nil, 0o666); err != nil {
		t.Fatal(err)
	}
	probe, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	if locked, err := tryLockShared(probe); err != nil || !locked {
		t.Fatalf("probe: %v %v", locked, err)
	}
	type result struct {
		lease *os.File
		err   error
	}
	held := make(chan result, 1)
	go func() {
		lease, err := holdWorkerLease(runDir)
		held <- result{lease, err}
	}()
	select {
	case got := <-held:
		t.Fatalf("the worker did not wait for the probe: %v", got.err)
	case <-time.After(100 * time.Millisecond):
	}
	probe.Close()
	select {
	case got := <-held:
		if got.err != nil {
			t.Fatal(got.err)
		}
		defer got.lease.Close()
	case <-time.After(10 * time.Second):
		t.Fatal("the worker never took its lease")
	}
	if !a.workerRunning("late") {
		t.Fatal("the late worker does not count as running")
	}
}

// TestProbesDoNotLookLikeAnOverdueFollowup: only the follow-up's own worker
// keeps an overdue slot pending, and it never counts towards the limit.
func TestProbesDoNotLookLikeAnOverdueFollowup(t *testing.T) {
	a := app{state: t.TempDir()}
	slot, runDir := agedSlot(t, a.state, followupLock("session", "research"), "done")
	path := filepath.Join(runDir, "followup.json")
	if err := os.WriteFile(path, []byte("{}"), 0o666); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		lock    func(*os.File) (bool, error)
		pending bool
	}{{"worker", tryLockExclusive, true}, {"probe", tryLockShared, false}} {
		t.Run(c.name, func(t *testing.T) {
			file, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if locked, err := c.lock(file); err != nil || !locked {
				t.Fatalf("lock: %v %v", locked, err)
			}
			if _, pending, counted := a.followupSlotStatus(slot); pending != c.pending || counted {
				t.Errorf("pending %v, counted %v; want %v, false", pending, counted, c.pending)
			}
		})
	}
}

// TestSlowWorkerIsStillInProgressEverywhere: every reader of a slot's age agrees
// that a worker holding its lease is running.
func TestSlowWorkerIsStillInProgressEverywhere(t *testing.T) {
	a := app{state: t.TempDir()}
	slot, runDir := agedSlot(t, a.state, "session.lock", "slow")
	old := time.Now().Add(-runningLockTTL() - time.Hour)
	if err := writeJSON(slot, runningLock{PID: os.Getpid(), Job: "slow", Group: "g"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(slot, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, workerLease), nil, 0o666); err != nil {
		t.Fatal(err)
	}
	rows := []ledgerRow{{Event: "started", Job: "slow", Session: "session", Prompt: "Slow question", Agent: "research", At: 1}}
	lease, err := holdWorkerLease(runDir)
	if err != nil {
		t.Fatal(err)
	}
	if !a.liveGroup("session", "g") {
		t.Error("a running sibling counts as gone")
	}
	if got := sharedAwareness(rows, "session", "/project", "self", 1e6, a.slotExpired); !strings.Contains(got, "Slow question") {
		t.Errorf("running research is not announced: %q", got)
	}
	lease.Close()
	if a.liveGroup("session", "g") {
		t.Error("a finished sibling still counts")
	}
	if got := sharedAwareness(rows, "session", "/project", "self", 1e6, a.slotExpired); got != "" {
		t.Errorf("finished research is still announced: %q", got)
	}
}

// TestSettleWaitsForASlowWorker: a settled row is final, so settling while a
// slow worker still runs would record its cost as unknown for good.
func TestSettleWaitsForASlowWorker(t *testing.T) {
	f, _ := ruleFixture(t)
	f.rows(started("slow", "research", "prompt", "", "g-slow", settleT+200))
	_, runDir := agedSlot(t, f.a.state, agentLock("s1", "research"), "slow")
	if err := os.WriteFile(filepath.Join(runDir, workerLease), nil, 0o666); err != nil {
		t.Fatal(err)
	}
	lease, err := holdWorkerLease(runDir)
	if err != nil {
		t.Fatal(err)
	}
	if row := outcomesBy(settlementCLI(t, f, false))["system_cost "]; row != nil {
		t.Errorf("settled while the worker was running: %v", row)
	}
	lease.Close()
	if row := outcomesBy(settlementCLI(t, f, false))["system_cost "]; row == nil {
		t.Error("never settled after the worker ended")
	}
}

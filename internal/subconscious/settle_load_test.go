package subconscious

import (
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// The limits cannot be undone, so each case runs in a child process.
func TestOnlyDetachedSettleYieldsTheMachine(t *testing.T) {
	const marker, childVar = "limits: ", "SETTLE_LOAD_CHILD"
	if mode := os.Getenv(childVar); mode != "" {
		runtime.LockOSThread() // Linux keeps a priority per thread
		a := app{state: t.TempDir()}
		args := map[string][]string{
			"detached": {"settle", a.state},
			"by hand":  {"settle"},
			"dry run":  {"settle", "--dry-run"},
			"estimate": {"estimate", "--refresh"},
		}[mode]
		before := inheritedNice(t)
		lock, err := a.lockState()
		if err != nil {
			t.Fatal(err)
		}
		locked := make(chan string, 1)
		go func() {
			defer lock.Close()
			time.Sleep(500 * time.Millisecond)
			locked <- threadNices()
		}()
		if code := a.run(args, nil, io.Discard, os.Stderr); code != 0 {
			t.Fatalf("%v: exit code %d", args, code)
		}
		fmt.Printf("%s%d threads, nice %s, %s at the state lock, then %s\n",
			marker, runtime.GOMAXPROCS(0), before, <-locked, inheritedNice(t))
		return
	}
	nice := inheritedNice(t)
	yielded := "10"
	if runtime.GOOS == "windows" {
		yielded = nice
	}
	start := " threads, nice " + nice + ", " + nice + " at the state lock, then "
	for mode, limits := range map[string]string{
		"detached": "2" + start + yielded,
		"by hand":  "8" + start + nice,
		"dry run":  "8" + start + nice,
		"estimate": "8" + start + nice,
	} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestOnlyDetachedSettleYieldsTheMachine$", "-test.v")
			cmd.Env = append(os.Environ(), childVar+"="+mode, "GOMAXPROCS=8")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if want := marker + limits + "\n"; !strings.Contains(string(out), want) {
				t.Fatalf("want %q in\n%s", want, out)
			}
		})
	}
}

// inheritedNice reports the priority a process started here gets.
func inheritedNice(t *testing.T) string {
	t.Helper()
	cmd := exec.Command("sh", "-c", "ps -o ni= -p $$")
	switch runtime.GOOS {
	case "windows":
		return "unmeasured"
	case "linux":
		cmd = exec.Command("nice")
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// threadNices lists the distinct priorities of this process's threads.
func threadNices() string {
	args := []string{"-o", "ni=", "-p", fmt.Sprint(os.Getpid())}
	switch runtime.GOOS {
	case "windows":
		return "unmeasured"
	case "linux":
		args = append([]string{"-L"}, args...)
	}
	out, err := exec.Command("ps", args...).Output()
	if err != nil {
		return err.Error()
	}
	nices := strings.Fields(string(out))
	slices.Sort(nices)
	return strings.Join(slices.Compact(nices), " ")
}

// The thread limit may only change how long an estimate takes, never its numbers.
func TestSamplerDrawsDoNotDependOnThreads(t *testing.T) {
	draws := func(threads int) []chainResult {
		defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(threads))
		results, err := sampleChains(func() logDensity { return correlatedNormal{} },
			func(rng *rand.Rand, q []float64) { q[0], q[1] = rng.Float64(), rng.Float64() },
			samplerOptions{chains: 8, warmup: 200, draws: 200, targetAccept: 0.8, maxDepth: 10, seed: 11})
		if err != nil {
			t.Fatal(err)
		}
		return results
	}
	if !reflect.DeepEqual(draws(2), draws(8)) {
		t.Fatal("the draws differ between 2 and 8 threads")
	}
}

func TestHooksStartSettlementAtMostEveryThreeHours(t *testing.T) {
	h := newHookHarness(t)
	spawned := 0
	previous := spawnSettle
	spawnSettle = func(app, string) (int, error) {
		spawned++
		return os.Getpid(), nil
	}
	t.Cleanup(func() { spawnSettle = previous })
	if err := h.a.writeState(h.a.clusterPath("done"), cluster{ID: "done", Closed: "complete"}); err != nil {
		t.Fatal(err)
	}
	running := filepath.Join(h.a.state, "running")
	for _, tc := range []struct {
		since time.Duration // since hooks last looked; 0 for never
		want  int
	}{{0, 1}, {179 * time.Minute, 1}, {181 * time.Minute, 2}} {
		_ = os.Remove(filepath.Join(running, settleLock)) // the previous run has ended
		if tc.since > 0 {
			at := time.Now().Add(-tc.since)
			if err := os.Chtimes(filepath.Join(running, ".settle-scan"), at, at); err != nil {
				t.Fatal(err)
			}
		}
		hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
		if spawned != tc.want {
			t.Fatalf("%v after the last look: %d settlements, want %d", tc.since, spawned, tc.want)
		}
	}
}

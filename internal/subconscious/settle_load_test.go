package subconscious

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// The limits cannot be undone, so they are checked in a child process.
func TestDetachedSettleYieldsTheMachine(t *testing.T) {
	const marker, childVar = "limits: ", "SETTLE_LOAD_CHILD"
	if os.Getenv(childVar) != "" {
		a := app{state: t.TempDir()}
		_ = a.settleCLI([]string{a.state}, os.Stdout)
		nice := "10"
		if runtime.GOOS == "darwin" { // Linux keeps a priority per thread
			out, err := exec.Command("ps", "-o", "ni=", "-p", fmt.Sprint(os.Getpid())).Output()
			if err != nil {
				t.Fatal(err)
			}
			nice = strings.TrimSpace(string(out))
		}
		fmt.Printf("%s%d threads, nice %s\n", marker, runtime.GOMAXPROCS(0), nice)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestDetachedSettleYieldsTheMachine$", "-test.v")
	cmd.Env = append(os.Environ(), childVar+"=1", "GOMAXPROCS=8")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if want := marker + "2 threads, nice 10"; !strings.Contains(string(out), want) {
		t.Fatalf("want %q in\n%s", want, out)
	}
}

// yieldMachine may only change how long an estimate takes, never its numbers.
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

package subconscious

import (
	"math/rand/v2"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestZZScratchRejections(t *testing.T) {
	if os.Getenv("ZZ") == "" {
		t.Skip()
	}
	n, _ := strconv.Atoi(os.Getenv("ZZ_N"))
	clusters, _ := strconv.Atoi(os.Getenv("ZZ_C"))
	warm, _ := strconv.Atoi(os.Getenv("ZZ_W"))
	draws, _ := strconv.Atoi(os.Getenv("ZZ_D"))
	ta, _ := strconv.ParseFloat(os.Getenv("ZZ_TA"), 64)
	pr := defaultModelPriors()
	rules := testRules(4, 0.5)
	var mu sync.Mutex
	fails := 0
	start := time.Now()
	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	for rep := range n {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			rng := rand.New(rand.NewPCG(uint64(rep), 77))
			ct, at := drawPriorTruth(pr, rules, 2, 1, 0, rng)
			p := simParams{Clusters: clusters, Periods: 2, Workspaces: 4, Rules: rules, Holdout: 0.3, Withhold: 0.4,
				Features: 1, Cost: ct, Accept: at, TasksMean: 2, OperatingShare: .1, SpendShare: .15,
				Censor: [2]float64{0.15, 0.05}, Missing: [2]float64{0.05, 0.1}}
			rows := simulate(p, uint64(rep)+1000)
			o := defaultModelOptions()
			o.Seed = uint64(rep) + 1
			o.Warmup, o.Draws, o.TargetAccept = warm, draws, ta
			o.Holdout = p.Holdout
			o.NeutralOnly = true
			_, err := fitModel(rows, o)
			if err != nil {
				mu.Lock()
				fails++
				mu.Unlock()
				t.Logf("rep %d: %v", rep, err)
			}
		}()
	}
	wg.Wait()
	t.Logf("%d/%d failed in %s", fails, n, time.Since(start))
}

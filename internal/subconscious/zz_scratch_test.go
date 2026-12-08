package subconscious

import (
	"math/rand/v2"
	"os"
	"strconv"
	"sync"
	"testing"
)

func TestZZScratchSpendCoverage(t *testing.T) {
	if os.Getenv("ZZ") == "" {
		t.Skip()
	}
	n, _ := strconv.Atoi(os.Getenv("ZZ_N"))
	clusters, _ := strconv.Atoi(os.Getenv("ZZ_C"))
	pr := defaultModelPriors()
	rules := testRules(4, 0.5)
	var mu sync.Mutex
	cov := map[string]int{}
	tot := 0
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
			if os.Getenv("ZZ_NOCENSOR") != "" {
				p.Censor = [2]float64{}
			}
			rows := simulate(p, uint64(rep)+1000)
			d, _ := newModelDesign(rows)
			o := defaultModelOptions()
			o.Seed = uint64(rep) + 1
			o.Holdout = p.Holdout
			o.SkipAcceptance = true
			fit, err := fitModel(rows, o)
			if err != nil {
				t.Logf("rep %d: %v", rep, err)
				return
			}
			name := p.ruleNames()[rep%len(rules)]
			T := armMeans(d, ct)[name][1]
			c := map[string]bool{}
			in := func(k string, draws []float64, truth float64) {
				lo, hi := centralInterval(draws, .9)
				c[k] = lo <= truth && truth <= hi
			}
			in("C", fit.Draws["C/"+name], p.OperatingShare*T)
			in("T", fit.treated[name], T)
			rate := make([]float64, len(fit.treated[name]))
			for j := range rate {
				rate[j] = fit.Draws["C/"+name][j] / fit.treated[name][j]
			}
			in("rate", rate, p.OperatingShare)
			Ts := armMeans(d, ct)[""][1]
			in("Ts", fit.treated[""], Ts)
			in("S", fit.Draws["S"], (1-p.Holdout)*p.SpendShare*Ts)
			mu.Lock()
			tot++
			for k, v := range c {
				if v {
					cov[k]++
				}
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	for k, v := range cov {
		t.Logf("%s coverage %d/%d = %.3f", k, v, tot, float64(v)/float64(tot))
	}
}

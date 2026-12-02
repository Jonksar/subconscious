package subconscious

import (
	"bytes"
	"testing"
)

func TestBenchmarkPanelsKeepRelatedDecisionsTogether(t *testing.T) {
	families, ids := map[string]string{}, map[string]bool{}
	for _, split := range []string{"train", "validation", "test"} {
		for _, seed := range policySeeds {
			for _, e := range syntheticEpisodes(seed, split, benchmarkScenarios[0]) {
				if previous := families[e.family]; previous != "" && previous != split {
					t.Fatalf("family %s shared by %s and %s", e.family, previous, split)
				}
				families[e.family] = split
				if ids[e.id] {
					t.Fatalf("repeated episode %s", e.id)
				}
				ids[e.id] = true
			}
		}
	}
}

func TestBenchmarkIsReproducibleAndOnlyConfirmsValidationChoice(t *testing.T) {
	var a, b bytes.Buffer
	for _, out := range []*bytes.Buffer{&a, &b} {
		if code := (app{}).run([]string{"policy", "benchmark"}, nil, out, out); code != 0 {
			t.Fatalf("benchmark exit %d: %s", code, out)
		}
	}
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("benchmark output changed on the same fixtures and seeds")
	}
	r := policyBenchmark()
	if r.Selected == nil || !r.Confirmed || r.Validation[0].Config != *r.Selected {
		t.Fatalf("synthetic fixture did not select and confirm its validation winner: selected=%+v confirmed=%t", r.Selected, r.Confirmed)
	}
	for _, comparison := range r.Test {
		if comparison.Winner == nil || comparison.Winner.Config != *r.Selected {
			t.Fatal("the test panel scored another learned configuration")
		}
	}
	base := r.Test[0]
	if base.VersusRun == nil || base.VersusRun.CI95[0] <= 0 ||
		base.VersusSkip != nil || base.AlwaysSkip.Metrics.Failed == 0 || base.AlwaysSkip.Metrics.Unknown == 0 {
		t.Fatalf("the expected spend and quality comparisons against simple baselines did not hold: %+v", base)
	}
}

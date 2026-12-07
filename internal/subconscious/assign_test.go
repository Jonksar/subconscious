package subconscious

import (
	"encoding/hex"
	"fmt"
	"math"
	"testing"

	"gonum.org/v1/gonum/stat/distuv"
)

func TestDrawReproducesTestVectors(t *testing.T) {
	var file struct {
		Vectors []struct {
			Seed  string   `json:"seed"`
			Parts []string `json:"parts"`
			U     float64  `json:"u"`
		} `json:"vectors"`
	}
	if err := readJSON("testdata/assign_vectors.json", &file); err != nil || len(file.Vectors) == 0 {
		t.Fatalf("vectors: %v", err)
	}
	for _, v := range file.Vectors {
		seed, err := hex.DecodeString(v.Seed)
		if err != nil {
			t.Fatal(err)
		}
		if got := draw(seed, v.Parts...); got != v.U {
			t.Errorf("draw(%s, %q) = %v, want %v", v.Seed, v.Parts, got, v.U)
		}
	}
}

func TestAssignIsDeterministicPerSeed(t *testing.T) {
	seed, other := make([]byte, 32), make([]byte, 32)
	other[0] = 1
	arm, u := assign(seed, "cluster", "research\x00prompt", 0.3)
	again, same := assign(seed, "cluster", "research\x00prompt", 0.3)
	if arm != again || u != same || arm != (u < 0.3) {
		t.Fatalf("assign not deterministic: %v %v / %v %v", arm, u, again, same)
	}
	if _, differs := assign(other, "cluster", "research\x00prompt", 0.3); differs == u {
		t.Fatalf("a different seed gave the same draw %v", u)
	}
	if _, factor := assign(seed, "cluster", "holdout", 0.3); factor == u {
		t.Fatalf("a different factor gave the same draw %v", u)
	}
}

// binomialBand is the central 99.9% interval of Binomial(n, p).
func binomialBand(n int, p float64) (int, int) {
	b := distuv.Binomial{N: float64(n), P: p}
	low, high := 0, n
	for k, cumulative := 0, 0.0; k <= n; k++ {
		cumulative += b.Prob(float64(k))
		if cumulative < 0.0005 {
			low = k + 1
		}
		if cumulative >= 0.9995 {
			high = k
			break
		}
	}
	return low, high
}

func TestAssignSharesMatchProbabilities(t *testing.T) {
	seed, _ := hex.DecodeString("0f1e2d3c4b5a69788796a5b4c3d2e1f000112233445566778899aabbccddeeff")
	const n = 10000
	holdouts, withheld := 0, 0
	for i := range n {
		id := fmt.Sprintf("%016x", i*7919)
		if arm, _ := assign(seed, id, "holdout", 0.10); arm {
			holdouts++
		}
		if arm, _ := assign(seed, id, "research\x00prompt", 0.30); arm {
			withheld++
		}
	}
	for _, tc := range []struct {
		k int
		p float64
	}{{holdouts, 0.10}, {withheld, 0.30}} {
		low, high := binomialBand(n, tc.p)
		if tc.k < low || tc.k > high {
			t.Errorf("share %d/%d outside the 99.9%% band [%d, %d] of %v", tc.k, n, low, high, tc.p)
		}
		if p := auditShares(n, tc.k, tc.p); p < 0.001 {
			t.Errorf("auditShares(%d, %d, %v) = %v", n, tc.k, tc.p, p)
		}
	}
}

// Reference values: R's binom.test two-sided p-values.
func TestAuditSharesMatchesBinomTest(t *testing.T) {
	for _, tc := range []struct {
		n, k int
		p    float64
		want float64
		tol  float64
	}{
		{10, 9, 0.5, 22.0 / 1024, 1e-12}, // 2 * P(X >= 9) by hand
		{20, 7, 0.5, 0.2631760, 1e-6},    // binom.test(7, 20)
		{925, 682, 0.75, 0.3825, 5e-5},   // the binom.test help-page example
		{10000, 1000, 0.1, 1, 1e-9},      // the mode
		{10000, 1200, 0.1, 0, 1e-9},      // far outside the band
	} {
		if got := auditShares(tc.n, tc.k, tc.p); math.Abs(got-tc.want) > tc.tol {
			t.Errorf("auditShares(%d, %d, %v) = %v, want %v", tc.n, tc.k, tc.p, got, tc.want)
		}
	}
}

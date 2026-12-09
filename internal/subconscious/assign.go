package subconscious

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"strings"

	"gonum.org/v1/gonum/stat/distuv"
)

// Cluster-randomised Bernoulli assignment with keyed-hash draws. This module
// knows units, factors and probabilities; it does not know rules or notes.

// draw is HMAC-SHA256(seed, parts joined with 0x00) read as a number in [0, 1):
// the top 53 bits of the first 8 bytes over 2^53, which is the first 8 bytes as
// a uint64 over 2^64 rounded down to a double, so it never reaches 1.
func draw(seed []byte, parts ...string) float64 {
	mac := hmac.New(sha256.New, seed)
	mac.Write([]byte(strings.Join(parts, "\x00")))
	return float64(binary.BigEndian.Uint64(mac.Sum(nil)[:8])>>11) / (1 << 53)
}

// assign draws unit's arm for factor: true with probability p.
func assign(seed []byte, unit, factor string, p float64) (arm bool, u float64) {
	u = draw(seed, unit, factor)
	return u < p, u
}

// auditShares is the exact two-sided binomial test of k successes in n draws at
// probability p, summing every outcome no more likely than k (R's binom.test).
func auditShares(n, k int, p float64) float64 {
	b := distuv.Binomial{N: float64(n), P: p}
	limit := b.Prob(float64(k)) * (1 + 1e-7)
	total := 0.0
	for i := 0; i <= n; i++ {
		if q := b.Prob(float64(i)); q <= limit {
			total += q
		}
	}
	return min(1, total)
}

package subconscious

// Calibration of a two-arm comparison and of a sequential decision policy run
// on it.
//
//   - A/A balance: one arm's units split at random into two halves many times
//     (seeded); the posterior contrast of each split is collected. The check
//     passes when the posterior centres average to zero and the central
//     intervals cover zero at their nominal rate (Kohavi, Tang and Xu 2020,
//     "Trustworthy Online Controlled Experiments", ch. 19, A/A tests).
//   - Operating characteristics by replay: whole strata are resampled with
//     replacement (the stratum bootstrap; Davison and Hinkley 1997, "Bootstrap
//     Methods and their Application", §3.8), units are assigned to arms with
//     the block's recorded probability, a known effect is injected into the
//     treated arm (a shift of the whole distribution or a change of its upper
//     tail only), and the decision policy is replayed block by block as it
//     would run, stopping at its first call. Over replicates this gives the
//     rates of wrong keeps (kept while the true utility is not above zero) and
//     wrong retirements (retired while it is), and the coverage of the central
//     posterior intervals of the contrast and of the utility on all blocks,
//     each against its replayed truth. The fitter may predict a block absent
//     from the rows it is given (the next period), as the live check does.
//   - Simulation-based calibration ranks (Talts et al. 2018, "Validating
//     Bayesian Inference Algorithms with Simulation-Based Calibration"; the R
//     SBC package): the rank of the true value among posterior draws, uniform
//     when the posterior is calibrated, tested by chi-square over bins.
//   - Residual intraclass correlation: from fitted variance terms, between²
//     over the total, or by one-way ANOVA, ICC(1) of Shrout and Fleiss (1979,
//     "Intraclass correlations: uses in assessing rater reliability", Psychol.
//     Bull. 86(2)) with its F-based confidence interval; unequal group sizes
//     use the average size k0 of Snedecor and Cochran.

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"

	"gonum.org/v1/gonum/stat"
	"gonum.org/v1/gonum/stat/distuv"
)

// contrastFitter returns posterior draws of E[untreated] − E[treated] for rows
// of one comparison. It must be deterministic in its seed. No draws and no
// error means the fit failed its own gate: the estimate is unknown.
type comparisonDraws struct {
	Contrast, Utility []float64
}

type contrastFitter func(rows []obsRow, seed uint64) (comparisonDraws, error)

func boolInt01(b bool) int {
	if b {
		return 1
	}
	return 0
}

type unitValue struct {
	unit    string
	treated bool
	value   float64
}

// unitMeans averages each unit's observed rows, in order of first appearance.
func unitMeans(rows []obsRow) []unitValue {
	index := map[string]int{}
	var out []unitValue
	var n []int
	for _, r := range rows {
		if r.Missing {
			continue
		}
		i, ok := index[r.Unit]
		if !ok {
			i = len(out)
			index[r.Unit] = i
			out = append(out, unitValue{unit: r.Unit, treated: r.Treated})
			n = append(n, 0)
		}
		out[i].value += r.Value
		n[i]++
	}
	for i := range out {
		out[i].value /= float64(n[i])
	}
	return out
}

// centralInterval is the equal-tailed interval holding mass of the draws.
func centralInterval(draws []float64, mass float64) (float64, float64) {
	sorted := slices.Clone(draws)
	slices.Sort(sorted)
	tail := (1 - mass) / 2
	return stat.Quantile(tail, stat.Empirical, sorted, nil), stat.Quantile(1-tail, stat.Empirical, sorted, nil)
}

func units(rows []obsRow) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range rows {
		if !seen[r.Unit] {
			seen[r.Unit] = true
			out = append(out, r.Unit)
		}
	}
	return out
}

// ---- A/A balance ----

type aaResult struct {
	Splits, Covered int
	Nominal         float64
	MeanCentre      float64 // mean of the splits' posterior means
	SECentre        float64 // its standard error over splits
	Coverage        float64 // share of splits whose interval covers zero
	CoverageP       float64 // one-sided binomial P(covered ≤ observed | nominal)
	Verdict         standing
	Reason          string
}

// aaBalance splits rows' units in two halves at random, splits times, and
// fits each split. Pass: |mean centre| ≤ 2.58 standard errors and coverage
// not below nominal at the 1% level. Units fewer than 2·minUnits: not shown.
func aaBalance(rows []obsRow, fit contrastFitter, splits, minUnits int, nominal float64, seed uint64, child string) (aaResult, error) {
	res := aaResult{Nominal: nominal, Verdict: verdictNotShown}
	ids := units(comparisonRows(rows, child))
	if len(ids) < 2*minUnits || splits < 2 {
		res.Reason = fmt.Sprintf("%d units, need %d for two halves of %d", len(ids), 2*minUnits, minUnits)
		return res, nil
	}
	rng := rand.New(rand.NewPCG(seed, 0xaa))
	centres := make([]float64, 0, splits)
	for s := range splits {
		order := slices.Clone(ids)
		rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
		half := map[string]bool{}
		for i, u := range order {
			half[u] = i < len(order)/2
		}
		for _, row := range rows {
			if _, ok := half[row.Unit]; !ok {
				half[row.Unit] = rng.Float64() < 0.5
			}
		}
		split := slices.Clone(rows)
		for i := range split {
			split[i].Treated = half[split[i].Unit]
		}
		fitted, err := fit(split, seed+uint64(s)+1)
		if err != nil {
			return res, err
		}
		draws := fitted.Contrast
		if len(draws) == 0 {
			res.Reason = "a split failed the fit gate"
			return res, nil
		}
		centres = append(centres, stat.Mean(draws, nil))
		if lo, hi := centralInterval(draws, nominal); lo <= 0 && hi >= 0 {
			res.Covered++
		}
	}
	res.Splits = len(centres)
	res.MeanCentre = stat.Mean(centres, nil)
	res.SECentre = stat.StdDev(centres, nil) / math.Sqrt(float64(len(centres)))
	res.Coverage = float64(res.Covered) / float64(res.Splits)
	res.CoverageP = distuv.Binomial{N: float64(res.Splits), P: nominal}.CDF(float64(res.Covered))
	centred := math.Abs(res.MeanCentre) <= 2.58*res.SECentre
	covers := res.CoverageP >= 0.01
	res.Verdict = verdictPassed
	switch {
	case !centred && !covers:
		res.Verdict, res.Reason = verdictFailed, "centres are off zero and intervals under-cover"
	case !centred:
		res.Verdict, res.Reason = verdictFailed, "centres are off zero"
	case !covers:
		res.Verdict, res.Reason = verdictFailed, "intervals cover zero less often than nominal"
	}
	return res, nil
}

// ---- operating characteristics of a sequential policy ----

type call int

const (
	callNone call = iota // not enough units, or neither threshold crossed
	callKeep
	callRetire
)

// injection describes a known effect on the treated arm: values are multiplied
// by Factor, all of them (TailQuantile 0) or only those above the pool's
// TailQuantile quantile. Factor 1 is an A/A replay.
type injection struct {
	Name         string
	Factor       float64
	TailQuantile float64
}

type ocSettings struct {
	Replicates   int
	Seed         uint64
	Keep, Retire float64 // posterior probability thresholds
	MinBlocks    int
	MinUnits     int     // units per arm before any call
	Interval     float64 // nominal central interval
	// Treated gives the probability that a unit of a block is treated; nil
	// means one half.
	Treated func(block int) float64
	Child   string
	Assign  func(rows []obsRow, rng *rand.Rand)
	Truth   func(rows []obsRow, observedBlock int, effect func(float64) float64) (contrast, utility float64, known bool)
}

type ocResult struct {
	Name                     string
	Replicates, Fits         int
	FailedFits               int // fits that returned no draws
	SkippedLooks             int
	Keeps, Retires           int
	WrongKeeps, WrongRetires int
	Covered, Intervals       int
	UtilityCovered           int     // utility intervals covering the true utility, of Intervals
	WrongKeep, WrongRetire   float64 // shares of replicates
	Coverage                 float64
	UtilityCoverage          float64
	MeanTruth                float64 // mean true utility over replicates
}

// decide is the threshold policy on posterior draws of utility.
func decide(utility []float64, keep, retire float64) call {
	if len(utility) == 0 {
		return callNone
	}
	above := 0
	for _, u := range utility {
		if u > 0 {
			above++
		}
	}
	p := float64(above) / float64(len(utility))
	switch {
	case p >= keep:
		return callKeep
	case 1-p >= retire:
		return callRetire
	}
	return callNone
}

// operatingCharacteristics replays the policy on stratum-bootstrap replicates
// of rows (one arm's rows; their Treated flags are reassigned) with inj.
func operatingCharacteristics(rows []obsRow, fit contrastFitter, inj injection, s ocSettings) (ocResult, error) {
	res := ocResult{Name: inj.Name}
	strata := map[string][]obsRow{}
	for _, r := range rows {
		strata[r.Stratum] = append(strata[r.Stratum], r)
	}
	names := sortedKeys(strata)
	if len(names) == 0 {
		return res, errors.New("calibrate: no rows")
	}
	treated := s.Treated
	if treated == nil {
		treated = func(int) float64 { return 0.5 }
	}
	truthSum := 0.0
	for rep := range s.Replicates {
		rng := rand.New(rand.NewPCG(s.Seed, uint64(rep)))
		var pool []obsRow
		for i := range names {
			k := names[rng.IntN(len(names))]
			tag := fmt.Sprintf("#%d", i)
			for _, r := range strata[k] {
				r.Unit, r.Stratum = r.Unit+tag, r.Stratum+tag
				pool = append(pool, r)
			}
		}
		if s.Assign != nil {
			s.Assign(pool, rng)
		} else {
			arm := map[string]bool{}
			for _, row := range pool {
				if _, ok := arm[row.Unit]; !ok {
					arm[row.Unit] = rng.Float64() < treated(row.Block)
				}
			}
			for i := range pool {
				pool[i].Treated = arm[pool[i].Unit]
			}
		}
		cut := math.Inf(-1)
		if inj.TailQuantile > 0 {
			var observed []float64
			for _, r := range comparisonRows(pool, s.Child) {
				if !r.Missing {
					observed = append(observed, r.Value)
				}
			}
			if len(observed) == 0 {
				return res, errors.New("calibrate: no observed values for injection")
			}
			slices.Sort(observed)
			cut = stat.Quantile(inj.TailQuantile, stat.Empirical, observed, nil)
		}
		effect := func(v float64) float64 {
			if v > cut {
				return v * inj.Factor
			}
			return v
		}
		potential := slices.Clone(pool)
		for i := range pool {
			if pool[i].Child == s.Child && pool[i].Treated && !pool[i].Missing {
				pool[i].Value = effect(pool[i].Value)
			}
		}
		truthAt := func(block int) (float64, float64, bool) {
			var sub []obsRow
			for _, row := range potential {
				if row.Block <= block {
					sub = append(sub, row)
				}
			}
			if s.Truth != nil {
				return s.Truth(potential, block, effect)
			}
			truth, n := 0.0, 0
			for _, row := range comparisonRows(sub, s.Child) {
				if !row.Missing {
					truth += row.Value - effect(row.Value)
					n++
				}
			}
			if n > 0 {
				truth /= float64(n)
			}
			return truth, truth, true
		}
		blocks := map[int]bool{}
		for _, r := range pool {
			blocks[r.Block] = true
		}
		order := make([]int, 0, len(blocks))
		for b := range blocks {
			order = append(order, b)
		}
		slices.Sort(order)
		var last, lastUtility []float64
		lastBlock, finalBlock := 0, 0
		haveFinal := false
		utilityTruth := 0.0
		for _, block := range order {
			if _, utility, known := truthAt(block); known {
				finalBlock, haveFinal, utilityTruth = block, true, utility
			}
		}
		decision := callNone
		for bi, b := range order {
			if _, _, known := truthAt(b); !known {
				res.SkippedLooks++
				continue
			}
			var sub []obsRow
			for _, r := range pool {
				if r.Block <= b {
					sub = append(sub, r)
				}
			}
			comparison := comparisonRows(sub, s.Child)
			if !enoughBlocks(comparison, s.MinBlocks) {
				res.SkippedLooks++
				continue
			}
			if !enoughUnits(comparison, s.MinUnits) {
				continue
			}
			fitted, err := fit(sub, s.Seed^uint64(rep)<<20^uint64(bi))
			if err != nil {
				return res, err
			}
			res.Fits++
			draws := fitted.Contrast
			if len(draws) == 0 || len(fitted.Utility) != len(draws) {
				res.FailedFits++
				continue
			}
			last, lastUtility, lastBlock = draws, fitted.Utility, b
			if decision = decide(fitted.Utility, s.Keep, s.Retire); decision != callNone {
				_, utilityTruth, _ = truthAt(b)
				break
			}
		}
		switch decision {
		case callKeep:
			res.Keeps++
			if utilityTruth <= 0 {
				res.WrongKeeps++
			}
		case callRetire:
			res.Retires++
			if utilityTruth > 0 {
				res.WrongRetires++
			}
		}
		truthSum += utilityTruth
		if haveFinal && (last == nil || lastBlock != finalBlock) {
			var finalRows []obsRow
			for _, row := range pool {
				if row.Block <= finalBlock {
					finalRows = append(finalRows, row)
				}
			}
			if enoughBlocks(comparisonRows(finalRows, s.Child), s.MinBlocks) && enoughUnits(comparisonRows(finalRows, s.Child), s.MinUnits) {
				fitted, err := fit(finalRows, s.Seed^uint64(rep)<<20^0xfffff)
				if err != nil {
					return res, err
				}
				res.Fits++
				if len(fitted.Contrast) > 0 && len(fitted.Utility) == len(fitted.Contrast) {
					last, lastUtility, lastBlock = fitted.Contrast, fitted.Utility, finalBlock
				} else {
					res.FailedFits++
				}
			}
		}
		if last != nil && lastBlock == finalBlock {
			res.Intervals++
			truth, utility, _ := truthAt(finalBlock)
			if lo, hi := centralInterval(last, s.Interval); lo <= truth && truth <= hi {
				res.Covered++
			}
			if lo, hi := centralInterval(lastUtility, s.Interval); lo <= utility && utility <= hi {
				res.UtilityCovered++
			}
		}
	}
	res.Replicates = s.Replicates
	if s.Replicates > 0 {
		res.WrongKeep = float64(res.WrongKeeps) / float64(s.Replicates)
		res.WrongRetire = float64(res.WrongRetires) / float64(s.Replicates)
		res.MeanTruth = truthSum / float64(s.Replicates)
	}
	if res.Intervals > 0 {
		res.Coverage = float64(res.Covered) / float64(res.Intervals)
		res.UtilityCoverage = float64(res.UtilityCovered) / float64(res.Intervals)
	}
	return res, nil
}

// ocVerdict judges a replay: not shown below minReplicates attempted
// replicates or evaluated intervals; failed when a wrong-call rate is above target at the one-sided 1%
// level, or the coverage of the contrast or the utility interval differs from
// nominal at the two-sided 1% level;
// passed when both rates are at most target and coverage is consistent with
// nominal; not shown otherwise (a rate above target that the replicates
// cannot yet tell from it).
func ocVerdict(r ocResult, target, nominal float64, minReplicates int) standing {
	if r.Replicates < minReplicates || r.Intervals < minReplicates || r.FailedFits > 0 {
		return verdictNotShown
	}
	above := func(k int) bool {
		return distuv.Binomial{N: float64(r.Replicates), P: target}.Survival(float64(k)-0.5) < 0.01
	}
	if above(r.WrongKeeps) || above(r.WrongRetires) || binomialTwoSided(r.Covered, r.Intervals, nominal) < 0.01 ||
		binomialTwoSided(r.UtilityCovered, r.Intervals, nominal) < 0.01 {
		return verdictFailed
	}
	if r.WrongKeep <= target && r.WrongRetire <= target {
		return verdictPassed
	}
	return verdictNotShown
}

func enoughBlocks(rows []obsRow, minimum int) bool {
	if minimum == 0 {
		return true
	}
	blocks := map[int]bool{}
	for _, row := range rows {
		if !row.Missing {
			blocks[row.Block] = blocks[row.Block] || row.Treated
		}
	}
	if len(blocks) < minimum {
		return false
	}
	for _, active := range blocks {
		if !active {
			return false
		}
	}
	return true
}

func comparisonRows(rows []obsRow, child string) []obsRow {
	var selected []obsRow
	for _, row := range rows {
		if row.Child == child {
			selected = append(selected, row)
		}
	}
	return selected
}

// enoughUnits reports whether both arms have at least min observed units.
func enoughUnits(rows []obsRow, min int) bool {
	var n [2]int
	for _, u := range unitMeans(rows) {
		n[boolInt01(u.treated)]++
	}
	return n[0] >= min && n[1] >= min
}

// ---- simulation-based calibration ranks ----

// sbcRank is the number of draws below the true value.
func sbcRank(truth float64, draws []float64) int {
	n := 0
	for _, d := range draws {
		if d < truth {
			n++
		}
	}
	return n
}

// rankUniformity is the chi-square p-value that ranks in [0, maxRank] are
// uniform, over bins of equal width.
func rankUniformity(ranks []int, maxRank, bins int) float64 {
	counts := make([]float64, bins)
	for _, r := range ranks {
		counts[min(bins-1, r*bins/(maxRank+1))]++
	}
	probs := make([]float64, bins)
	for i := range probs {
		probs[i] = 1
	}
	_, p := chiSquareGoodness(counts, probs)
	return p
}

// ---- residual intraclass correlation ----

// varianceICC is the intraclass correlation from the standard deviations of a
// shared group term and of everything else.
func varianceICC(between, within float64) float64 {
	b, w := between*between, within*within
	if b+w == 0 {
		return math.NaN()
	}
	return b / (b + w)
}

type iccResult struct {
	ICC, Lower, Upper float64
	Groups, N         int
}

// anovaICC is the one-way ANOVA ICC(1) of the groups with a level-confidence
// interval. Groups with fewer than one value are ignored; fewer than two
// groups, or no within-group degrees of freedom, give NaN.
func anovaICC(groups [][]float64, level float64) iccResult {
	var keep [][]float64
	N := 0
	grand := 0.0
	for _, g := range groups {
		if len(g) > 0 {
			keep = append(keep, g)
			N += len(g)
			for _, v := range g {
				grand += v
			}
		}
	}
	res := iccResult{ICC: math.NaN(), Lower: math.NaN(), Upper: math.NaN(), Groups: len(keep), N: N}
	g := len(keep)
	if g < 2 || N-g < 1 {
		return res
	}
	grand /= float64(N)
	ssb, ssw, sumSq := 0.0, 0.0, 0.0
	for _, grp := range keep {
		m := stat.Mean(grp, nil)
		ssb += float64(len(grp)) * (m - grand) * (m - grand)
		for _, v := range grp {
			ssw += (v - m) * (v - m)
		}
		sumSq += float64(len(grp) * len(grp))
	}
	df1, df2 := float64(g-1), float64(N-g)
	msb, msw := ssb/df1, ssw/df2
	k0 := (float64(N) - sumSq/float64(N)) / df1
	icc := func(f float64) float64 { return (f - 1) / (f + k0 - 1) }
	if msw == 0 {
		res.ICC = 1
		res.Lower, res.Upper = 1, 1
		return res
	}
	f := msb / msw
	res.ICC = icc(f)
	q := 1 - (1-level)/2
	res.Lower = icc(f / distuv.F{D1: df1, D2: df2}.Quantile(q))
	res.Upper = icc(f * distuv.F{D1: df2, D2: df1}.Quantile(q))
	return res
}

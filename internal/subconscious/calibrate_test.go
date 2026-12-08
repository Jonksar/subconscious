package subconscious

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

// logNormalRows is n units with one log-normal value each, spread over
// strata and blocks, all in one arm.
func logNormalRows(n, strata, blocks int, sigma float64, seed uint64) []obsRow {
	rng := rand.New(rand.NewPCG(seed, 2))
	rows := make([]obsRow, n)
	for i := range rows {
		rows[i] = obsRow{Unit: fmt.Sprintf("u%04d", i), Stratum: fmt.Sprintf("s%02d", i%strata),
			Block: i * blocks / n, Value: math.Exp(sigma * rng.NormFloat64())}
	}
	return rows
}

// TestAABalancePassesAndBiasFails: random halves of one arm give posterior
// contrasts centred on zero whose 90% intervals cover zero near 90% of the
// time. A fitter that adds a bias of half the mean fails (the must-fail case),
// and too few units are not shown.
func TestAABalancePassesAndBiasFails(t *testing.T) {
	rows := logNormalRows(400, 8, 2, 0.8, 31)
	fit := bootstrapContrast(400)
	res, err := aaBalance(rows, fit, 200, 30, 0.9, 7, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("A/A: mean centre %.4f (se %.4f), coverage %.3f (p %.3f)", res.MeanCentre, res.SECentre, res.Coverage, res.CoverageP)
	if res.Verdict != verdictPassed {
		t.Errorf("calibrated fitter: %s (%s)", res.Verdict, res.Reason)
	}
	biased := func(r []obsRow, seed uint64) (comparisonDraws, error) {
		d, err := fit(r, seed)
		for i := range d.Contrast {
			d.Contrast[i] += 0.6
		}
		return d, err
	}
	if res, _ := aaBalance(rows, biased, 200, 30, 0.9, 7, ""); res.Verdict != verdictFailed {
		t.Errorf("biased fitter: %s", res.Verdict)
	}
	if res, _ := aaBalance(rows[:40], fit, 200, 30, 0.9, 7, ""); res.Verdict != verdictNotShown {
		t.Errorf("40 units: %s", res.Verdict)
	}
	again, _ := aaBalance(rows, fit, 200, 30, 0.9, 7, "")
	if again != res {
		t.Error("same seed, different A/A result")
	}
}

// TestOperatingCharacteristics replays the threshold policy (keep 0.90,
// retire 0.95) over two blocks on stratum-bootstrap replicates. With a known
// cost of 5% of the mean and no effect the true utility is negative, so every
// keep is wrong; with a 30% shift or a halved top decile it is positive, so
// every retirement is wrong. Both rates stay at or below 5% and 90% intervals
// cover near 90%. Thresholds of 0.5 (the must-fail case) keep far too often.
func TestOperatingCharacteristics(t *testing.T) {
	rows := logNormalRows(600, 12, 2, 0.8, 41)
	mean := 0.0
	for _, r := range rows {
		mean += r.Value
	}
	mean /= float64(len(rows))
	s := ocSettings{Replicates: 120, Seed: 5, Keep: 0.90, Retire: 0.95, MinUnits: 30, Interval: 0.9}
	fit := utilityBootstrap(400, 0.05*mean)
	s.Truth = empiricalTruth(0.05 * mean)
	for _, inj := range []injection{{"none", 1, 0}, {"shift", 0.7, 0}, {"tail", 0.5, 0.9}} {
		res, err := operatingCharacteristics(rows, fit, inj, s)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: keeps %d retires %d, wrong keep %.3f, wrong retire %.3f, coverage %.3f over %d, mean truth %.4f",
			inj.Name, res.Keeps, res.Retires, res.WrongKeep, res.WrongRetire, res.Coverage, res.Intervals, res.MeanTruth)
		if v := ocVerdict(res, 0.05, 0.9, 100); v != verdictPassed {
			t.Errorf("%s: %s", inj.Name, v)
		}
		if inj.Name == "none" && res.Retires <= res.Keeps {
			t.Errorf("no effect retired %d, kept %d", res.Retires, res.Keeps)
		}
		if inj.Name == "shift" && res.Keeps < res.Replicates/2 {
			t.Errorf("shift kept only %d of %d", res.Keeps, res.Replicates)
		}
	}
	loose := s
	loose.Keep, loose.Retire = 0.5, 0.5
	loose.Truth = empiricalTruth(0)
	fit = utilityBootstrap(400, 0)
	res, err := operatingCharacteristics(rows, fit, injection{"none", 1, 0}, loose)
	if err != nil {
		t.Fatal(err)
	}
	if v := ocVerdict(res, 0.05, 0.9, 100); v != verdictFailed {
		t.Errorf("loose thresholds: %s (wrong keep %.3f)", v, res.WrongKeep)
	}
	again, _ := operatingCharacteristics(rows, fit, injection{"none", 1, 0}, loose)
	if again != res {
		t.Error("same seed, different replay")
	}
	if v := ocVerdict(ocResult{Replicates: 20}, 0.05, 0.9, 100); v != verdictNotShown {
		t.Errorf("20 replicates: %s", v)
	}
}

// TestSBCRanksUniformAndMiscalibrationFails: in the conjugate model
// θ ~ N(0, 1), y | θ ~ N(θ, 1) the posterior is N(y/2, 1/2), so ranks of the
// true θ among exact posterior draws are uniform (Talts et al. 2018, §4).
// Draws from a posterior too narrow by a factor of five are not (must fail).
func TestSBCRanksUniformAndMiscalibrationFails(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 3))
	var good, narrow []int
	draws := make([]float64, 99)
	for range 1000 {
		theta := rng.NormFloat64()
		y := theta + rng.NormFloat64()
		for i := range draws {
			draws[i] = y/2 + math.Sqrt(0.5)*rng.NormFloat64()
		}
		good = append(good, sbcRank(theta, draws))
		for i := range draws {
			draws[i] = y/2 + math.Sqrt(0.5)/5*rng.NormFloat64()
		}
		narrow = append(narrow, sbcRank(theta, draws))
	}
	if p := rankUniformity(good, 99, 10); p < 0.01 {
		t.Errorf("calibrated ranks: p %.4f", p)
	}
	if p := rankUniformity(narrow, 99, 10); p > 1e-6 {
		t.Errorf("narrow ranks: p %.4g", p)
	}
}

// TestICCMatchesShroutFleiss reproduces ICC(1) = 0.17 for the six targets
// rated by four judges in Shrout and Fleiss (1979), Table 2 (BMS 11.24,
// WMS 6.26), and the variance form between²/(between² + within²).
func TestICCMatchesShroutFleiss(t *testing.T) {
	data := [][]float64{{9, 2, 5, 8}, {6, 1, 3, 2}, {8, 4, 6, 8}, {7, 1, 2, 6}, {10, 5, 6, 9}, {6, 2, 4, 7}}
	res := anovaICC(data, 0.95)
	if math.Abs(res.ICC-0.1657417684054754) > 1e-9 || math.Round(res.ICC*100) != 17 {
		t.Errorf("ICC %.6f, want 0.165742 (0.17 in the paper)", res.ICC)
	}
	if !(res.Lower < res.ICC && res.ICC < res.Upper) {
		t.Errorf("interval [%.3f, %.3f]", res.Lower, res.Upper)
	}
	if got := varianceICC(0.3, 0.9); math.Abs(got-0.1) > 1e-12 {
		t.Errorf("variance ICC %v", got)
	}
	if !math.IsNaN(anovaICC([][]float64{{1, 2}}, 0.95).ICC) {
		t.Error("one group must be NaN")
	}
	// Must fail a 0.05 cap: groups that differ by far more than their spread.
	rng := rand.New(rand.NewPCG(8, 8))
	var groups [][]float64
	for g := range 10 {
		var grp []float64
		for range 5 {
			grp = append(grp, float64(g)+0.1*rng.NormFloat64())
		}
		groups = append(groups, grp)
	}
	if icc := anovaICC(groups, 0.95).ICC; icc < 0.9 {
		t.Errorf("strongly grouped ICC %.3f", icc)
	}
}

// bootstrapContrast is a contrastFitter by the Bayesian bootstrap of each arm's
// mean over units (bootstrap.go). A unit's value is the mean of its observed
// rows; censored rows count at their bound, missing rows not at all.
func bootstrapContrast(draws int) contrastFitter {
	return func(rows []obsRow, seed uint64) (comparisonDraws, error) {
		var arm [2][]float64
		for _, u := range unitMeans(rows) {
			arm[boolInt01(u.treated)] = append(arm[boolInt01(u.treated)], u.value)
		}
		if len(arm[0]) == 0 || len(arm[1]) == 0 {
			return comparisonDraws{}, errors.New("calibrate: an arm has no observed units")
		}
		boot := bayesianBootstrap{rng: rand.New(rand.NewPCG(seed, 0xb007))}
		m0 := boot.means(draws, len(arm[0]), func(_, i int) float64 { return arm[0][i] })
		m1 := boot.means(draws, len(arm[1]), func(_, i int) float64 { return arm[1][i] })
		out := make([]float64, draws)
		for j := range out {
			out[j] = m0[j] - m1[j]
		}
		return comparisonDraws{Contrast: out, Utility: slices.Clone(out)}, nil
	}
}

func utilityBootstrap(draws int, cost float64) contrastFitter {
	fit := bootstrapContrast(draws)
	return func(rows []obsRow, seed uint64) (comparisonDraws, error) {
		out, err := fit(rows, seed)
		for j := range out.Utility {
			out.Utility[j] -= cost
		}
		return out, err
	}
}

func empiricalTruth(cost float64) func([]obsRow, int, func(float64) float64) (float64, float64, bool) {
	return func(rows []obsRow, _ int, effect func(float64) float64) (float64, float64, bool) {
		truth := 0.0
		for _, row := range rows {
			truth += row.Value - effect(row.Value)
		}
		truth /= float64(len(rows))
		return truth, truth - cost, true
	}
}

func TestOperatingCharacteristicsNeedsPairedUtility(t *testing.T) {
	rows := logNormalRows(80, 4, 2, 0.3, 5)
	fit := func(rows []obsRow, seed uint64) (comparisonDraws, error) {
		return comparisonDraws{Contrast: []float64{1, 1, 1}}, nil
	}
	res, err := operatingCharacteristics(rows, fit, injection{Name: "none", Factor: 1},
		ocSettings{Replicates: 2, MinUnits: 10, Keep: 0.9, Retire: 0.95, Interval: 0.9})
	if err != nil {
		t.Fatal(err)
	}
	if res.FailedFits == 0 || res.Keeps != 0 || res.Retires != 0 || ocVerdict(res, 0.05, 0.9, 1) != verdictNotShown {
		t.Errorf("missing utility manufactured decisions or a pass: %+v", res)
	}
}

func TestCalibrationNeedsEnoughEvaluatedIntervals(t *testing.T) {
	partial := ocResult{Replicates: 100, Intervals: 1, Covered: 1}
	if got := ocVerdict(partial, 0.05, 0.9, 100); got != verdictNotShown {
		t.Errorf("one evaluated interval out of 100 attempts: %s", got)
	}
	complete := ocResult{Replicates: 100, Intervals: 100, Covered: 90, UtilityCovered: 90}
	if got := ocVerdict(complete, 0.05, 0.9, 100); got != verdictPassed {
		t.Errorf("100 evaluated calibrated intervals: %s", got)
	}
	// A calibrated contrast does not vouch for an under-covering utility.
	utility := complete
	utility.UtilityCovered = 70
	if got := ocVerdict(utility, 0.05, 0.9, 100); got != verdictFailed {
		t.Errorf("utility intervals covering 70 of 100: %s", got)
	}
}

func TestOperatingCharacteristicsSkipsThinPredictiveSupport(t *testing.T) {
	rows := logNormalRows(240, 4, 3, 0.2, 19)
	s := ocSettings{Replicates: 2, Seed: 8, Keep: 0.9, Retire: 0.95, MinUnits: 10, MinBlocks: 2, Interval: 0.9, Truth: empiricalTruth(0)}
	res, err := operatingCharacteristics(rows, utilityBootstrap(400, 0), injection{Name: "saving", Factor: 0.2}, s)
	if err != nil {
		t.Fatal(err)
	}
	if res.Intervals != 2 || res.Keeps != 2 || res.FailedFits != 0 || res.SkippedLooks < 2 {
		t.Fatalf("predictive readiness prevented evaluated decisions: %+v", res)
	}
	failed := func([]obsRow, uint64) (comparisonDraws, error) { return comparisonDraws{}, nil }
	res, err = operatingCharacteristics(rows, failed, injection{Name: "saving", Factor: 0.2}, s)
	if err != nil {
		t.Fatal(err)
	}
	if res.FailedFits == 0 || res.SkippedLooks == 0 || ocVerdict(res, 0.05, 0.9, 1) != verdictNotShown {
		t.Fatal("readiness hid an actual fit failure")
	}
}

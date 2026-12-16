package subconscious

// The observation layout shared by the multilevel regression (multilevel.go)
// and the hierarchical logistic regression (logistic.go): rows of a two-arm
// comparison, indexed by unit, nested group, block and stratum, as in the
// design matrix of a multilevel model (Gelman and Hill 2007, "Data Analysis
// Using Regression and Multilevel/Hierarchical Models", ch. 11-13).

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
)

// obsRow is one observation. A row with an empty Child belongs to the overall
// comparison, which has its own intercept, scale and arm contrast; a row with a
// Child belongs to that group, nested in Parent. Rows of one Unit share a unit
// term; rows of one Stratum and Block share a cell term.
type obsRow struct {
	Source        string
	Unit, Stratum string
	Block         int
	Parent, Child string
	Treated       bool
	Value         float64 // nonnegative; a lower bound when Censored
	Censored      bool    // right-censored: the true value is at least Value
	Missing       bool    // Value is unobserved and contributes nothing
	Successes     int     // binomial outcome; Trials 0 is missing
	Trials        int
	Covariates    []float64
}

const zeroCostReason = "zero-valued observations are unsupported by the log-normal model"

// A comparison is fitted only when each of its arms has minArmUncensored
// uncensored values, and the model only when minUncensoredUnits units have
// one. A censored value is a lower bound: without uncensored values an arm's
// location and scale come from the prior alone, and the sampler diverges or,
// worse, returns the prior as if it were an estimate. Below about thirty units
// roughly one fit in ten diverged on simulated data (2026-12-12 sweep); with
// both minimums none of 192 fits over 30 to 90 units did.
const (
	minArmUncensored   = 2
	minUncensoredUnits = 30
	thinArmReason      = "an arm has fewer than 2 uncensored values"
	thinModelReason    = "fewer than 30 units have an uncensored value"
)

// requireUncensored marks every comparison with a thin arm unsupported, and
// returns thinModelReason when the comparisons left have too few units with an
// uncensored value to fit at all.
func (d *design) requireUncensored() string {
	uncensored := map[string]*[2]int{}
	for _, o := range d.observations {
		if uncensored[o.Child] == nil {
			uncensored[o.Child] = new([2]int)
		}
		if !o.Missing && !o.Censored {
			arm := 0
			if o.Treated {
				arm = 1
			}
			uncensored[o.Child][arm]++
		}
	}
	for child, n := range uncensored {
		if d.unsupported[child] == "" && (n[0] < minArmUncensored || n[1] < minArmUncensored) {
			d.unsupported[child] = thinArmReason
		}
	}
	units := map[string]bool{}
	for i, o := range d.observations {
		if d.unsupported[o.Child] != "" {
			d.rows[i].unsupported = true
		} else if !o.Missing && !o.Censored {
			units[o.Unit] = true
		}
	}
	if len(units) > 0 && len(units) < minUncensoredUnits {
		return thinModelReason
	}
	return ""
}

type designRow struct {
	overall, treated  bool
	child, parent     int // -1 for overall rows
	block             int // index into design.blocks
	unit, cell        int
	censored, missing bool
	unsupported       bool
	logY              float64
	successes, trials int
	x                 []float64
}

type design struct {
	observations []obsRow
	unsupported  map[string]string
	children     []string
	childParent  []int
	parents      []string
	blocks       []int
	units        []string
	cells        []string // stratum-block cells
	k            int      // covariates per row
	rows         []designRow
	byChild      [][]int // row indexes per child
	overall      []int   // overall row indexes
	prediction   int
}

func (d *design) current() int { return d.prediction }

func (d *design) predict(block int) {
	d.prediction = slices.Index(d.blocks, block)
	if d.prediction < 0 {
		d.prediction = len(d.blocks)
		d.blocks = append(d.blocks, block)
	}
}

func (d *design) predictionRows(rows []int) []int {
	var selected []int
	for _, i := range rows {
		if d.rows[i].block == d.current() {
			selected = append(selected, i)
		}
	}
	if len(selected) > 0 {
		return selected
	}
	return rows
}

// newDesign indexes rows; row i of the design is input row i.
func newDesign(rows []obsRow) (*design, error) {
	if len(rows) == 0 {
		return nil, errors.New("model: no outcomes")
	}
	d := &design{k: len(rows[0].Covariates), observations: rows, unsupported: map[string]string{}}
	index := func(names []string) map[string]int {
		m := map[string]int{}
		for i, n := range names {
			m[n] = i
		}
		return m
	}
	childParent, blockSet, unitSet, cellSet := map[string]string{}, map[int]bool{}, map[string]bool{}, map[string]bool{}
	for i, o := range rows {
		if len(o.Covariates) != d.k {
			return nil, fmt.Errorf("model: row %d has %d covariates, want %d", i, len(o.Covariates), d.k)
		}
		if !o.Missing && (o.Value < 0 || math.IsNaN(o.Value) || math.IsInf(o.Value, 0)) {
			return nil, fmt.Errorf("model: row %d needs a finite nonnegative value, got %v", i, o.Value)
		}
		// A censored value is a lower bound, and a bound of 0 holds for
		// every cost: it says nothing and is no zero-valued observation.
		if !o.Missing && !o.Censored && o.Value == 0 {
			d.unsupported[o.Child] = zeroCostReason
		}
		if o.Trials < 0 || o.Successes < 0 || o.Successes > o.Trials {
			return nil, fmt.Errorf("model: row %d has %d successes of %d trials", i, o.Successes, o.Trials)
		}
		if o.Child != "" {
			childParent[o.Child] = o.Parent
		}
		blockSet[o.Block] = true
		unitSet[o.Unit] = true
		cellSet[cellKey(o)] = true
	}
	d.children = sortedKeys(childParent)
	parents := map[string]bool{}
	for _, p := range childParent {
		parents[p] = true
	}
	d.parents = sortedKeys(parents)
	for b := range blockSet {
		d.blocks = append(d.blocks, b)
	}
	slices.Sort(d.blocks)
	d.prediction = len(d.blocks) - 1
	d.units = sortedKeys(unitSet)
	d.cells = sortedKeys(cellSet)
	ci, pi, ui, wi := index(d.children), index(d.parents), index(d.units), index(d.cells)
	bi := map[int]int{}
	for i, b := range d.blocks {
		bi[b] = i
	}
	for _, c := range d.children {
		d.childParent = append(d.childParent, pi[childParent[c]])
	}
	d.byChild = make([][]int, len(d.children))
	for _, o := range rows {
		missing := o.Missing || o.Censored && o.Value == 0 // a bound of 0 contributes nothing
		r := designRow{overall: o.Child == "", treated: o.Treated, child: -1, parent: -1, block: bi[o.Block],
			unit: ui[o.Unit], cell: wi[cellKey(o)], censored: o.Censored && !missing, missing: missing,
			successes: o.Successes, trials: o.Trials, x: o.Covariates, unsupported: d.unsupported[o.Child] != ""}
		if !r.missing && o.Value > 0 {
			r.logY = math.Log(o.Value)
		}
		if r.overall {
			d.overall = append(d.overall, len(d.rows))
		} else {
			r.child = ci[o.Child]
			r.parent = d.childParent[r.child]
			d.byChild[r.child] = append(d.byChild[r.child], len(d.rows))
		}
		d.rows = append(d.rows, r)
	}
	return d, nil
}

func (d *design) supportedCosts() (*design, []int, error) {
	if len(d.unsupported) == 0 {
		return d, nil, nil
	}
	var rows []obsRow
	var original []int
	for i, row := range d.observations {
		if d.unsupported[row.Child] == "" {
			rows, original = append(rows, row), append(original, i)
		}
	}
	if len(rows) == 0 {
		return nil, nil, nil
	}
	supported, err := newDesign(rows)
	if err != nil {
		return nil, nil, err
	}
	supported.predict(d.blocks[d.current()])
	return supported, original, nil
}

func cellKey(o obsRow) string { return fmt.Sprintf("%s\x00%d", o.Stratum, o.Block) }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// meanExpCovariates is the average of exp(x·beta) over the given rows.
func meanExpCovariates(d *design, rows []int, beta []float64) float64 {
	s := 0.0
	for _, i := range rows {
		xb := 0.0
		for k, x := range d.rows[i].x {
			xb += x * beta[k]
		}
		s += math.Exp(xb)
	}
	return s / float64(len(rows))
}

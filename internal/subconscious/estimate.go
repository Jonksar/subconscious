package subconscious

// The stage-1 estimate of docs/design/goal.md ("Inference", "Missing Data",
// "Cost Boundary", "Rule Effect", "Utility", "System", "Outcome"). This file is
// the only one that knows rules, sub-minds, clusters and the holdout: it maps
// settled cluster outcomes onto the domain-neutral models and names their
// outputs.
//
//   - Cost: multilevel.go, with the cluster as the unit, the rule as the child
//     nested in its sub-mind, the period as the block and the workspace as the
//     stratum. A rule's contrast is its saving G_r; the system rows (no rule)
//     form the overall comparison, holdout clusters its untreated arm, and its
//     contrast scaled by the non-holdout share 1 − h is the gross system saving.
//   - Acceptance: logistic.go on the same layout, fitted under a neutral prior
//     and under a sceptical prior centred on a harm equal to the acceptance
//     margin.
//   - Spend: bootstrap.go. The operating cost C_r and the system's sub-mind
//     spend S are means of per-outcome spend; U_r = G_r − C_r and
//     N = (1 − h)·gross − S per draw.
//
// Censored spend ("Missing Data"). A truncated outcome's spend stops at the
// same moment as its cost, so the recorded spend is a lower bound too. One
// assumption covers both: within the window, sub-mind spend accrues in
// proportion to main-agent cost, so the unobserved remainder of the window
// would have added the same fraction to each. A truncated row's full spend is
// therefore its recorded spend times its cost completion factor
// E[cost | cost > recorded, θ, cluster and workspace-period terms] / recorded,
// taken from the same posterior draw of the cost model (multilevel.go,
// completion), which already models the censored cost under uninformative
// censoring. Each draw of C_r and S is one Bayesian-bootstrap mean of the rows'
// completed spend, so imputation and sampling uncertainty are both carried.
// Spend on a missing outcome is used as recorded.
//
// Draw names: G/<rule>, C/<rule>, U/<rule>, A/<rule>/<prior>, A/system/<prior>,
// N/gross, S, N.

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"

	"gonum.org/v1/gonum/stat"
)

const (
	armDelivered   = "delivered"
	armWithheld    = "withheld"
	statusComplete = "complete"
	statusCensored = "censored" // USD is a lower bound
	statusMissing  = "missing"
)

// clusterOutcome is one settled outcome: a rule's outcome in one eligible
// cluster, or the system outcome of a cluster (empty Agent, Stimulus and Arm).
type clusterOutcome struct {
	Cluster, Workspace string
	Period             int
	Holdout            bool
	Agent, Stimulus    string  // empty for system outcomes
	Arm                string  // "delivered", "withheld"; empty for system outcomes
	Status             string  // "complete", "censored", "missing"
	USD                float64 // main-agent cost in the window
	Operating, Spend   apiCost // a rule's operating cost; a system outcome's sub-mind spend
	Watching           *apiCost
	Accepted, Tasks    int // acceptance outcome; Tasks 0 = missing
	Features           []float64
}

func (o clusterOutcome) system() bool { return o.Agent == "" }

func (o clusterOutcome) rule() string { return o.Agent + "/" + o.Stimulus }

func (o clusterOutcome) watching() apiCost {
	if o.Watching == nil {
		return apiCost{known: true}
	}
	return sumCosts(*o.Watching)
}

// modelPriors holds every prior scale. "hn(s)" is a half-normal with scale s on
// a standard deviation; "N(0, s)" a normal. Log costs are in log dollars and
// effects are log ratios, so 0.3 means about ±30%. Features are expected to be
// standardised.
type modelPriors struct {
	Intercept       float64 // N(0, s) on the rule and system log-cost intercepts. Default 3
	Scale           float64 // N(0, s) on the log of the rule and system log-cost sds, so they stay away from zero. Default 0.75
	Period          float64 // N(0, s) on each period effect. Default 0.5
	Mind            float64 // N(0, s) on each sub-mind baseline. Default 0.5
	Rule            float64 // N(sub-mind baseline, s) on each rule baseline. Default 0.5
	Effect          float64 // N(0, s) on the population log effect theta. Default 0.3
	EffectMind      float64 // hn(s) on the sd of sub-mind effects around theta. Default 0.2
	EffectRule      float64 // hn(s) on the sd of rule long-run effects around their sub-mind. Default 0.2
	EffectPeriod    float64 // hn(s) on the sd of a rule's period effects around its long-run effect. Default 0.1
	ScaleEffect     float64 // hn(s) on the sd of rule scale effects; N(0, s) on the system's. Default 0.2
	SystemEffect    float64 // N(0, s) on the system's long-run log effect. Default 0.3
	SystemPeriod    float64 // hn(s) on the sd of the system's period effects. Default 0.1
	Cluster         float64 // hn(s) on the sd of cluster terms. Default 0.5
	WorkspacePeriod float64 // hn(s) on the sd of workspace-period terms. Default 0.5
	Beta            float64 // N(0, s) on each feature coefficient, both models. Default 1

	AcceptIntercept    float64 // N(0, s) on the logit intercepts. Default 2
	AcceptPeriod       float64 // N(0, s) on each period effect. Default 0.5
	AcceptMind         float64 // N(0, s) on each sub-mind baseline. Default 0.5
	AcceptRule         float64 // N(sub-mind baseline, s) on each rule baseline. Default 0.5
	AcceptCluster      float64 // hn(s). Default 0.5
	AcceptEffect       float64 // N(centre, s) on phi0 and psi. Default 0.5
	AcceptEffectMind   float64 // hn(s). Default 0.2
	AcceptEffectPeriod float64
	AcceptSystemPeriod float64
	AcceptEffectRule   float64 // hn(s). Default 0.2
	AcceptMargin       float64 // the acceptance margin in probability. Default 0.05
	AcceptReference    float64 // acceptance rate converting the margin to a logit harm. Default 0.8
}

func defaultModelPriors() modelPriors {
	return modelPriors{
		Intercept: 3, Scale: 0.75, Period: 0.5, Mind: 0.5, Rule: 0.5,
		Effect: 0.3, EffectMind: 0.2, EffectRule: 0.2, EffectPeriod: 0.1,
		ScaleEffect: 0.2, SystemEffect: 0.3, SystemPeriod: 0.1,
		Cluster: 0.5, WorkspacePeriod: 0.5, Beta: 1,
		AcceptIntercept: 2, AcceptPeriod: 0.5, AcceptMind: 0.5, AcceptRule: 0.5, AcceptCluster: 0.5,
		AcceptEffect: 0.5, AcceptEffectMind: 0.2, AcceptEffectRule: 0.2, AcceptEffectPeriod: 0.2, AcceptSystemPeriod: 0.2,
		AcceptMargin: 0.05, AcceptReference: 0.8,
	}
}

// scepticalCentre is the logit harm equal to the acceptance margin at the reference rate.
func (p modelPriors) scepticalCentre() float64 {
	return -p.AcceptMargin / (p.AcceptReference * (1 - p.AcceptReference))
}

func (p modelPriors) cost() multilevelPriors {
	return multilevelPriors{Intercept: p.Intercept, Scale: p.Scale, Block: p.Period, Parent: p.Mind, Child: p.Rule,
		Effect: p.Effect, EffectParent: p.EffectMind, EffectChild: p.EffectRule, EffectBlock: p.EffectPeriod,
		ScaleEffect: p.ScaleEffect, OverallEffect: p.SystemEffect, OverallBlock: p.SystemPeriod,
		Unit: p.Cluster, Cell: p.WorkspacePeriod, Beta: p.Beta}
}

func (p modelPriors) accept() logisticPriors {
	return logisticPriors{Intercept: p.AcceptIntercept, Block: p.AcceptPeriod, Parent: p.AcceptMind,
		Child: p.AcceptRule, Unit: p.AcceptCluster, Effect: p.AcceptEffect,
		EffectParent: p.AcceptEffectMind, EffectChild: p.AcceptEffectRule, EffectBlock: p.AcceptEffectPeriod, OverallBlock: p.AcceptSystemPeriod, Beta: p.Beta}
}

type modelOptions struct {
	Priors          modelPriors
	TargetPeriod    int
	Holdout         float64 // holdout share h in N
	Seed            uint64
	Chains          int
	Warmup, Draws   int // per chain
	TargetAccept    float64
	MaxDepth        int
	SkipAcceptance  bool // fit the cost model only (tests)
	NeutralOnly     bool // skip the sceptical acceptance fit (tests)
	IgnoreCensoring bool // drop censored rows instead of modelling them (tests)
	// IgnoreSpendCensoring takes a truncated outcome's recorded spend as
	// complete, as 7d2a067 did (tests).
	IgnoreSpendCensoring bool
}

// defaultModelOptions are the production sampler settings. The hierarchical
// scale terms (unit and cell sds) mix slowly; with 500 warm-up and 500 draws
// per chain at a target acceptance of 0.95, 5 of 40 prior-drawn calibration
// data sets failed the gate (tail ESS of the sds, one divergence). 1000 and
// 1000 at 0.99 rejected none of 80 (2026-12-08).
func defaultModelOptions() modelOptions {
	return modelOptions{Priors: defaultModelPriors(), Holdout: 0.10, Seed: 1,
		Chains: 4, Warmup: 1000, Draws: 1000, TargetAccept: 0.99, MaxDepth: 10}
}

func (o modelOptions) sampler(stream uint64) samplerOptions {
	return samplerOptions{chains: o.Chains, warmup: o.Warmup, draws: o.Draws, targetAccept: o.TargetAccept,
		maxDepth: o.MaxDepth, seed: o.Seed, stream: stream}
}

// newModelDesign validates outcomes and lays them out for the models; design
// row i is outcome i.
func newModelDesign(rows []clusterOutcome) (*design, error) {
	if len(rows) == 0 {
		return nil, errors.New("model: no outcomes")
	}
	obs := make([]obsRow, len(rows))
	for i, o := range rows {
		if err := validOutcome(o); err != nil {
			return nil, fmt.Errorf("model: row %d: %w", i, err)
		}
		r := obsRow{Unit: o.Cluster, Stratum: o.Workspace, Block: o.Period, Value: o.USD,
			Censored: o.Status == statusCensored, Missing: o.Status == statusMissing,
			Successes: o.Accepted, Trials: o.Tasks, Covariates: o.Features}
		if o.system() {
			r.Treated = !o.Holdout
		} else {
			r.Parent, r.Child, r.Treated = o.Agent, o.rule(), o.Arm == armDelivered
		}
		obs[i] = r
	}
	return newDesign(obs)
}

func validOutcome(o clusterOutcome) error {
	switch o.Status {
	case statusComplete:
		if o.USD < 0 || math.IsNaN(o.USD) || math.IsInf(o.USD, 0) {
			return fmt.Errorf("complete outcome needs a finite nonnegative cost, got %v", o.USD)
		}
	case statusCensored:
		if o.USD < 0 || math.IsNaN(o.USD) || math.IsInf(o.USD, 0) {
			return fmt.Errorf("censored outcome needs a finite nonnegative lower bound, got %v", o.USD)
		}
	case statusMissing:
	default:
		return fmt.Errorf("unknown status %q", o.Status)
	}
	if o.Tasks < 0 || o.Accepted < 0 || o.Accepted > o.Tasks {
		return fmt.Errorf("accepted %d of %d tasks", o.Accepted, o.Tasks)
	}
	if o.system() {
		if o.Arm != "" || o.Stimulus != "" {
			return errors.New("system outcome with an arm or stimulus")
		}
		return nil
	}
	if o.Holdout {
		return errors.New("rule outcome in a holdout cluster")
	}
	if o.Arm != armDelivered && o.Arm != armWithheld {
		return fmt.Errorf("unknown arm %q", o.Arm)
	}
	return nil
}

// hashOutcomes is the SHA-256 of every field of every row, in order.
func hashOutcomes(rows []clusterOutcome) string {
	h := sha256.New()
	str := func(s string) {
		_ = binary.Write(h, binary.LittleEndian, uint64(len(s)))
		h.Write([]byte(s))
	}
	num := func(v float64) { _ = binary.Write(h, binary.LittleEndian, math.Float64bits(v)) }
	cost := func(c apiCost) {
		num(c.usd)
		if c.known {
			h.Write([]byte{1})
		} else {
			h.Write([]byte{0})
		}
	}
	for _, o := range rows {
		str(o.Cluster)
		str(o.Workspace)
		_ = binary.Write(h, binary.LittleEndian, int64(o.Period))
		if o.Holdout {
			h.Write([]byte{1})
		} else {
			h.Write([]byte{0})
		}
		str(o.Agent)
		str(o.Stimulus)
		str(o.Arm)
		str(o.Status)
		num(o.USD)
		cost(o.Operating)
		cost(o.watching())
		cost(o.Spend)
		_ = binary.Write(h, binary.LittleEndian, [2]int64{int64(o.Accepted), int64(o.Tasks)})
		_ = binary.Write(h, binary.LittleEndian, uint64(len(o.Features)))
		for _, x := range o.Features {
			num(x)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func hashModelInputs(rows []clusterOutcome, period int) string {
	base := hashOutcomes(rows)
	if period == 0 {
		return base
	}
	h := sha256.New()
	h.Write([]byte(base))
	_ = binary.Write(h, binary.LittleEndian, int64(period))
	return hex.EncodeToString(h.Sum(nil))
}

type modelFit struct {
	drawSet
	Seed      uint64
	InputHash string
	Unknown   map[string]string // reported quantities that are unknown, with the reason
	// completion is the cost completion factor of each censored outcome (by
	// row index) in every draw, in the order of Draws.
	completion map[int][]float64
	// Variance is the posterior mean of the cost model's variance terms and
	// cell terms (workspace by period), read by the workspace dependence check.
	Variance varianceTerms
}

// summary gives the posterior mean and 90% interval of a reported quantity.
func (f *modelFit) summary(name string) (mean, lo, hi float64, known bool) {
	if f == nil || len(f.Draws[name]) == 0 {
		return 0, 0, 0, false
	}
	draws := f.Draws[name]
	sorted := slices.Clone(draws)
	slices.Sort(sorted)
	return stat.Mean(sorted, nil), stat.Quantile(interval90, stat.Empirical, sorted, nil),
		stat.Quantile(1-interval90, stat.Empirical, sorted, nil), true
}

// probability gives the posterior probability that a quantity exceeds threshold.
func (f *modelFit) probability(name string, threshold float64) (float64, bool) {
	if f == nil || len(f.Draws[name]) == 0 {
		return 0, false
	}
	draws := f.Draws[name]
	n := 0
	for _, v := range draws {
		if v > threshold {
			n++
		}
	}
	return float64(n) / float64(len(draws)), true
}

// fitModel fits the cost model and the two acceptance models. Callers treat an
// error as an unknown estimate.
func fitModel(rows []clusterOutcome, o modelOptions) (*modelFit, error) {
	d, err := newModelDesign(rows)
	if err != nil {
		return nil, err
	}
	if o.TargetPeriod != 0 {
		d.predict(o.TargetPeriod)
	}
	fit := &modelFit{drawSet: drawSet{Draws: map[string][]float64{}}, Seed: o.Seed, InputHash: hashModelInputs(rows, o.TargetPeriod),
		Unknown: map[string]string{}}
	gain := func(child string) string {
		if child == "" {
			return "N/gross"
		}
		return "G/" + child
	}
	cost, err := fitMultilevel(d, o.Priors.cost(), o.IgnoreCensoring, o.sampler(0), gain, &fit.drawSet)
	if err != nil {
		return nil, fmt.Errorf("cost %w", err)
	}
	fit.completion, fit.Variance = cost.Completion, cost.Variance
	for _, child := range append(slices.Clone(d.children), "") {
		if child == "" && len(d.overall) == 0 {
			continue
		}
		name := gain(child)
		if len(fit.Draws[name]) != 0 {
			continue
		}
		reason := d.unsupported[child]
		if reason == "" {
			reason = "no supported cost observations"
		}
		fit.Unknown[name] = reason
		if child == "" {
			fit.Unknown["N"] = reason
		} else {
			fit.Unknown["C/"+child], fit.Unknown["U/"+child] = reason, reason
		}
	}
	gross := fit.Draws["N/gross"]
	for j := range gross {
		gross[j] = (1 - o.Holdout) * gross[j] // the overall contrast is per non-holdout cluster
	}
	if !o.SkipAcceptance {
		priors := []struct {
			label  string
			centre float64
		}{{"neutral", 0}, {"sceptical", o.Priors.scepticalCentre()}}
		if o.NeutralOnly {
			priors = priors[:1]
		}
		for i, p := range priors {
			key := func(child string) string {
				if child == "" {
					child = "system"
				}
				return "A/" + child + "/" + p.label
			}
			if err := fitLogistic(d, o.Priors.accept(), p.centre, o.sampler(uint64(i+1)), key, &fit.drawSet); err != nil {
				return nil, fmt.Errorf("%s acceptance %w", p.label, err)
			}
			for _, child := range append(slices.Clone(d.children), "") {
				if child == "" && len(d.overall) == 0 {
					continue
				}
				if len(fit.Draws[key(child)]) == 0 {
					fit.Unknown[key(child)] = "no acceptance observations"
				}
			}
		}
	}
	addSpend(rows, d, o, fit)
	return fit, nil
}

func spendSupport(rows []clusterOutcome, indices []int, target int) ([][]int, bool) {
	var current []int
	past := map[int][]int{}
	for _, i := range indices {
		if rows[i].Period == target {
			current = append(current, i)
		} else if rows[i].Period < target {
			past[rows[i].Period] = append(past[rows[i].Period], i)
		}
	}
	if len(current) > 0 {
		return [][]int{current}, false
	}
	periods := make([]int, 0, len(past))
	for period := range past {
		periods = append(periods, period)
	}
	slices.Sort(periods)
	var groups [][]int
	for _, period := range periods {
		groups = append(groups, past[period])
	}
	return groups, true
}

// addSpend adds C_r, U_r, S and N. Operating cost and system spend are recorded
// per outcome and completed for truncated outcomes (see the file comment);
// their uncertainty is a Bayesian bootstrap of the mean, one weight vector per
// posterior draw, seeded from the fit seed. An unknown cost makes the mean, and
// every quantity built on it, unknown.
func addSpend(rows []clusterOutcome, d *design, o modelOptions, fit *modelFit) {
	boot := bayesianBootstrap{rng: rand.New(rand.NewPCG(o.Seed, 0xc057))}
	n, target := o.Chains*o.Draws, d.blocks[d.current()]
	mean := func(idx []int, cost func(clusterOutcome) apiCost) ([]float64, bool) {
		if len(idx) == 0 {
			return nil, false
		}
		values, factors := make([]float64, len(idx)), make([][]float64, len(idx))
		for i, r := range idx {
			c := sumCosts(cost(rows[r]))
			if !c.known {
				return nil, false
			}
			values[i] = c.usd
			if !o.IgnoreSpendCensoring && rows[r].Status == statusCensored {
				factors[i] = fit.completion[r]
				if len(factors[i]) != n {
					return nil, false
				}
			}
		}
		return boot.means(n, len(values), func(j, i int) float64 {
			if factors[i] == nil {
				return values[i]
			}
			return values[i] * factors[i][j]
		}), true
	}
	operating := func(idx []int, where string) ([]float64, string) {
		factors := make([][]float64, len(idx))
		ok, delivered := true, false
		for i, r := range idx {
			row := rows[r]
			ok = ok && row.watching().known
			if row.Arm == armDelivered {
				delivered = true
				active := sumCosts(apiCost{known: row.Operating.known, usd: row.Operating.usd - row.watching().usd})
				ok = ok && active.known
			}
			if !o.IgnoreSpendCensoring && row.Status == statusCensored {
				factors[i] = fit.completion[r]
				ok = ok && len(factors[i]) == n
			}
		}
		if !delivered {
			return nil, "no delivered operating spend observations in the " + where
		}
		if !ok {
			return nil, "an operating cost is unknown"
		}
		cost := make([]float64, n)
		for j := range cost {
			total, deliveredWeight, watching, active := 0.0, 0.0, 0.0, 0.0
			for i, r := range idx {
				row := rows[r]
				weight, factor := boot.rng.ExpFloat64(), 1.0
				if factors[i] != nil {
					factor = factors[i][j]
				}
				total += weight
				watching += weight * factor * row.watching().usd
				if row.Arm == armDelivered {
					deliveredWeight += weight
					active += weight * factor * (row.Operating.usd - row.watching().usd)
				}
			}
			cost[j] = watching/total + active/deliveredWeight
		}
		return cost, ""
	}
	for c, name := range d.children {
		delete(fit.Draws, "C/"+name)
		delete(fit.Draws, "U/"+name)
		delete(fit.Unknown, "C/"+name)
		delete(fit.Unknown, "U/"+name)
		reason := fit.Unknown["G/"+name]
		periods, predict := spendSupport(rows, d.byChild[c], target)
		if reason == "" && predict && len(periods) < 2 {
			reason = "predictive operating spend needs two historical periods"
		}
		var completed [][]float64
		where := "selected period"
		if predict {
			where = "historical source period"
		}
		if reason == "" {
			for _, idx := range periods {
				values, why := operating(idx, where)
				if why != "" {
					reason = why
					break
				}
				completed = append(completed, values)
			}
		}
		if reason != "" {
			fit.Unknown["C/"+name], fit.Unknown["U/"+name] = reason, reason
			continue
		}
		cost := completed[0]
		if predict {
			cost = boot.predictive(completed)
		}
		fit.Draws["C/"+name] = cost
		if g, ok := fit.Draws["G/"+name]; ok {
			u := make([]float64, n)
			for j := range u {
				u[j] = g[j] - cost[j]
			}
			fit.Draws["U/"+name] = u
		}
	}
	delete(fit.Draws, "S")
	delete(fit.Draws, "N")
	delete(fit.Unknown, "S")
	if fit.Unknown["N/gross"] == "" {
		delete(fit.Unknown, "N")
	}
	if len(d.overall) == 0 {
		return
	}
	periods, predict := spendSupport(rows, d.overall, target)
	reason := ""
	if predict && len(periods) < 2 {
		reason = "predictive system spend needs two historical periods"
	}
	var completed [][]float64
	if reason == "" {
		for _, idx := range periods {
			if predict {
				var active []int
				for _, i := range idx {
					if !rows[i].Holdout {
						active = append(active, i)
					}
				}
				idx = active
			}
			values, known := mean(idx, func(row clusterOutcome) apiCost {
				if row.Holdout {
					return apiCost{known: true}
				}
				return row.Spend
			})
			if !known {
				reason = "a system spend or source-period nonholdout mean is unknown"
				break
			}
			completed = append(completed, values)
		}
	}
	if reason != "" {
		fit.Unknown["S"] = reason
		if d.unsupported[""] != "" {
			fit.Unknown["S"] = d.unsupported[""]
		}
		if fit.Unknown["N"] == "" {
			fit.Unknown["N"] = fit.Unknown["S"]
		}
		return
	}
	s := completed[0]
	if predict {
		s = boot.predictive(completed)
		for j := range s {
			s[j] *= 1 - o.Holdout
		}
	}
	fit.Draws["S"] = s
	if g, ok := fit.Draws["N/gross"]; ok {
		net := make([]float64, n)
		for j := range net {
			net[j] = g[j] - s[j]
		}
		fit.Draws["N"] = net
	}
}

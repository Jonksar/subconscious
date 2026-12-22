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
//   - Spend: estimate_spend.go, with bootstrap.go. The operating cost C_r and
//     the system's sub-mind spend S are a bootstrapped spend rate per dollar
//     of cost times the cost model's treated arm mean; U_r = G_r − C_r and
//     N = (1 − h)·gross − S per draw.
//
// Censored spend ("Missing Data"). A truncated outcome's spend stops at the
// same moment as its cost, so the recorded spend is a lower bound too. One
// assumption covers both: within the window, sub-mind spend accrues in
// proportion to main-agent cost, so the unobserved remainder of the window
// would have added the same fraction to each. With a positive cost bound,
// full spend is therefore its recorded spend times its cost completion factor
// E[cost | cost > recorded, θ, cluster and workspace-period terms] / recorded,
// taken from the same posterior draw of the cost model (multilevel.go,
// completion), which already models the censored cost under uninformative
// censoring. Each draw of C_r and S uses one Bayesian-bootstrap weighting of
// the rows' completed spend and cost, so imputation and sampling uncertainty
// are both carried. A missing outcome has no cost to rate its spend by and is
// left out of the rate under the missing-data assumption.
// Zero-bound truncations follow the exclusions in estimate_spend.go.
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
	Learning           apiCost // a rule's learning cost; reported, not a model input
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
		Chains: 8, Warmup: 1000, Draws: 1000, TargetAccept: 0.99, MaxDepth: 10}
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
	// treated is the cost model's treated arm mean of each rule (and of the
	// system under "") in every draw, in the order of Draws.
	treated map[string][]float64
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
	modelReason := d.requireUncensored()
	var cost multilevelOutput
	if modelReason == "" {
		if cost, err = fitMultilevel(d, o.Priors.cost(), o.IgnoreCensoring, o.sampler(0), gain, &fit.drawSet); err != nil {
			return nil, fmt.Errorf("cost %w", err)
		}
	}
	fit.completion, fit.Variance = cost.Completion, cost.Variance
	fit.treated = cost.Treated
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
			reason = modelReason
		}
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

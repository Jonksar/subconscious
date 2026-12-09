package subconscious

// A simulator of settled cluster outcomes from known parameters, for the model's
// calibration tests and the later calibration checks (S8). By default it draws
// from the model's own generative process, so simulation-based calibration is
// exact. TailOnly instead injects the delivery effect into the top of each
// outcome's cost distribution only, a case the model does not assume.

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"

	"gonum.org/v1/gonum/stat/distuv"
)

type simRule struct {
	Agent, Stimulus string
	Rate            float64 // probability the rule becomes eligible in a non-holdout cluster
}

type simParams struct {
	Clusters, Periods, Workspaces int
	Rules                         []simRule
	Holdout                       float64 // h
	Withhold                      float64 // probability an eligible cluster gets the withheld arm
	Features                      int
	Cost                          multilevelTruth // Children as "agent/stimulus", Blocks 0..Periods-1
	Accept                        logisticTruth   // same indexing
	// TailOnly: delivery leaves the location alone and multiplies cost by
	// TailFactor when the outcome's own noise is above its TailCut quantile.
	TailOnly            bool
	TailCut, TailFactor float64
	// Rates indexed by arm: [0] withheld rule outcomes and holdout system
	// outcomes, [1] delivered rule outcomes and non-holdout system outcomes.
	Censor, Missing [2]float64
	TasksMean       float64 // cohort size is 1 + Poisson(TasksMean)
	OperatingUSD    float64 // mean operating cost per rule outcome; 0 gives a known zero
	SpendUSD        float64 // mean sub-mind spend per non-holdout cluster; 0 gives a known zero
	// OperatingShare and SpendShare, when positive, replace OperatingUSD and
	// SpendUSD: the full spend is the share, times log-normal noise of mean 1,
	// times the outcome's full cost. This is the model's spend assumption: spend
	// accrues in proportion to cost at a rate unrelated to how long the window
	// runs. With OperatingUSD and SpendUSD the full spend is unrelated to the
	// cost, so the rate falls as the window grows and the assumption fails
	// under censoring.
	OperatingShare, SpendShare float64
	// A truncated window reports only the spend incurred before truncation:
	// spend accrues in proportion to cost, so it is cut by the same fraction
	// (observed cost / full cost). UncensoredSpend reports the full spend
	// instead, as the simulator did before spend was censored.
	UncensoredSpend bool
}

func (p simParams) ruleNames() []string {
	names := make([]string, len(p.Rules))
	for i, r := range p.Rules {
		names[i] = r.Agent + "/" + r.Stimulus
	}
	return names
}

func (p simParams) periodList() []int {
	out := make([]int, p.Periods)
	for i := range out {
		out[i] = i
	}
	return out
}

// simulate draws one data set. The same params and seed give the same rows.
func simulate(p simParams, seed uint64) []clusterOutcome {
	rng := rand.New(rand.NewPCG(seed, 0x51a1))
	ct, at := p.Cost, p.Accept
	P := p.Periods
	wpTerm := make([]float64, p.Workspaces*P)
	for i := range wpTerm {
		wpTerm[i] = ct.CellSD * rng.NormFloat64()
	}
	cut := distuv.UnitNormal.Quantile(p.TailCut)
	// lastComplete holds, per comparison (system first, then each rule) and
	// arm, the log cost of the latest complete outcome: the source of the next
	// censoring point (see drawCost).
	lastComplete := make([]float64, 2*(len(p.Rules)+1))
	for i := range lastComplete {
		lastComplete[i] = math.NaN()
	}
	var rows []clusterOutcome
	for c := range p.Clusters {
		period := c * P / p.Clusters
		ws := c % p.Workspaces
		holdout := rng.Float64() < p.Holdout
		x := make([]float64, p.Features)
		for k := range x {
			x[k] = rng.NormFloat64()
		}
		u := ct.UnitSD * rng.NormFloat64()
		v := at.UnitSD * rng.NormFloat64()
		xb, xa := 0.0, 0.0
		for k := range x {
			xb += x[k] * ct.Beta[k]
			xa += x[k] * at.Beta[k]
		}
		common := ct.Block[period] + u + wpTerm[ws*P+period] + xb
		base := clusterOutcome{Cluster: fmt.Sprintf("c%04d", c), Workspace: fmt.Sprintf("w%02d", ws),
			Period: period, Holdout: holdout, Features: x}

		sys := base
		arm := 0
		loc, scale, effect, lam := ct.AlphaOverall+common, ct.SigmaOverall, 0.0, 0.0
		if !holdout {
			arm, effect, lam = 1, ct.OverallEffect[period], ct.LambdaOverall
		}
		observed, full := p.drawCost(rng, &sys, arm, loc, scale, effect, lam, cut, &lastComplete[arm])
		p.drawAcceptance(rng, &sys, arm, at.InterceptOverall+at.Block[period]+v+xa, at.OverallEffect[period])
		sys.Operating = apiCost{known: true}
		sys.Spend = apiCost{known: true}
		switch {
		case holdout:
		case p.SpendShare > 0:
			sys.Spend.usd = p.SpendShare * math.Exp(0.5*rng.NormFloat64()-0.125) * full * observed
		case p.SpendUSD > 0:
			sys.Spend.usd = p.SpendUSD * math.Exp(0.5*rng.NormFloat64()-0.125) * observed
		}
		rows = append(rows, sys)
		if holdout {
			continue
		}
		for r, rule := range p.Rules {
			if rng.Float64() >= rule.Rate {
				continue
			}
			o := base
			o.Agent, o.Stimulus, o.Arm = rule.Agent, rule.Stimulus, armDelivered
			arm := 1
			if rng.Float64() < p.Withhold {
				o.Arm, arm = armWithheld, 0
			}
			effect, lam := 0.0, 0.0
			if arm == 1 {
				effect, lam = ct.Effect[r*P+period], ct.Lambda[r]
			}
			observed, full := p.drawCost(rng, &o, arm, ct.Alpha+ct.Base[r]+common, ct.Sigma, effect, lam, cut, &lastComplete[2*(r+1)+arm])
			effA := 0.0
			if arm == 1 {
				effA = at.Effect[r*P+period]
			}
			p.drawAcceptance(rng, &o, arm, at.Intercept+at.Block[period]+at.Base[r]+v+xa, effA)
			o.Operating = apiCost{known: true}
			switch {
			case p.OperatingShare > 0:
				o.Operating.usd = p.OperatingShare * math.Exp(0.5*rng.NormFloat64()-0.125) * full * observed
			case p.OperatingUSD > 0:
				o.Operating.usd = p.OperatingUSD * math.Exp(0.5*rng.NormFloat64()-0.125) * observed
			}
			o.Spend = apiCost{known: true}
			rows = append(rows, o)
		}
	}
	return rows
}

// drawCost sets USD and Status. loc and scale are the withheld arm's; arm 1 is
// treated. It returns the share of the window's spend that is observed (the
// observed over the full cost for a censored outcome, 1 otherwise) and the full
// cost.
//
// Censoring is uninformative and ignorable: the censoring point depends on no
// parameter, only on outcomes already observed. It is the log cost of the
// latest complete outcome of the same comparison and arm (last), jittered by a
// fixed amount, so a flagged outcome is truncated about half the time in every
// arm whatever the parameters. A censoring point drawn from the arm's own
// cost distribution would depend on the parameters, which the censored
// likelihood ignores, and would break simulation-based calibration.
func (p simParams) drawCost(rng *rand.Rand, o *clusterOutcome, arm int, loc, scale, effect, lam, cut float64, last *float64) (float64, float64) {
	z := rng.NormFloat64()
	var logY, cLoc, cScale float64
	if p.TailOnly {
		logY, cLoc, cScale = loc+scale*z, loc, scale
		if arm == 1 && z > cut {
			logY += math.Log(p.TailFactor)
		}
	} else {
		cLoc, cScale = loc-effect, scale*math.Exp(lam)
		logY = cLoc + cScale*z
	}
	o.Status, o.USD = statusComplete, math.Exp(logY)
	censorDraw, missingDraw := rng.Float64(), rng.Float64()
	censorAt := *last + 0.5*rng.NormFloat64()
	observed := 1.0
	if censorDraw < 2*p.Censor[arm] && censorAt < logY { // false while last is NaN
		o.Status, o.USD = statusCensored, math.Exp(censorAt)
		if !p.UncensoredSpend {
			observed = math.Exp(censorAt - logY)
		}
	}
	if missingDraw < p.Missing[arm] {
		o.Status, o.USD, observed = statusMissing, 0, 1
	}
	if o.Status == statusComplete {
		*last = logY
	}
	return observed, math.Exp(logY)
}

func (p simParams) drawAcceptance(rng *rand.Rand, o *clusterOutcome, arm int, eta, effect float64) {
	if arm == 1 {
		eta += effect
	}
	tasks := 1 + int(distuv.Poisson{Lambda: p.TasksMean, Src: rng}.Rand())
	accepted := int(distuv.Binomial{N: float64(tasks), P: sigmoid(eta), Src: rng}.Rand())
	missing := rng.Float64() < p.Missing[arm]
	if missing {
		tasks, accepted = 0, 0
	}
	o.Tasks, o.Accepted = tasks, accepted
}

// trueGains gives the true G_r (and the gross system saving under "") as the
// model defines them, over the design of the simulated rows.
func (p simParams) trueGains(d *design) map[string]float64 {
	if !p.TailOnly {
		ct := p.Cost
		cur := slices.Index(ct.Blocks, d.blocks[d.current()])
		gain := func(level, sigma, effect, lambda float64, rows []int) float64 {
			mean := 0.0
			for _, i := range rows {
				location := level
				for k, x := range d.rows[i].x {
					location += x * ct.Beta[k]
				}
				untreated := math.Exp(location + (sigma*sigma+ct.UnitSD*ct.UnitSD+ct.CellSD*ct.CellSD)/2)
				mean += -untreated * math.Expm1(-effect+sigma*sigma*math.Expm1(2*lambda)/2)
			}
			return mean / float64(len(rows))
		}
		out := map[string]float64{}
		for r, name := range d.children {
			i := slices.Index(ct.Children, name)
			if i >= 0 && len(d.byChild[r]) > 0 {
				out[name] = gain(ct.Alpha+ct.Block[cur]+ct.Base[i], ct.Sigma, ct.Effect[i*len(ct.Blocks)+cur], ct.Lambda[i], d.predictionRows(d.byChild[r]))
			}
		}
		if len(d.overall) > 0 {
			out[""] = gain(ct.AlphaOverall+ct.Block[cur], ct.SigmaOverall, ct.OverallEffect[cur], ct.LambdaOverall, d.predictionRows(d.overall))
		}
		return out
	}
	// Tail-only: the delivered mean loses (1-f)·E[Y; noise above the cut].
	ct := p.Cost
	cur := slices.Index(ct.Blocks, d.blocks[d.current()])
	v := 0.5 * (ct.UnitSD*ct.UnitSD + ct.CellSD*ct.CellSD)
	cut := distuv.UnitNormal.Quantile(p.TailCut)
	gain := func(level, s float64, rows []int) float64 {
		tail := distuv.UnitNormal.Survival(cut - s)
		return math.Exp(level+v+s*s/2) * (1 - p.TailFactor) * tail * meanExpCovariates(d, rows, ct.Beta)
	}
	out := map[string]float64{}
	names := p.ruleNames()
	for r, name := range d.children {
		i := slices.Index(names, name)
		if i >= 0 && len(d.byChild[r]) > 0 {
			out[name] = gain(ct.Alpha+ct.Block[cur]+ct.Base[i], ct.Sigma, d.predictionRows(d.byChild[r]))
		}
	}
	if len(d.overall) > 0 {
		out[""] = gain(ct.AlphaOverall+ct.Block[cur], ct.SigmaOverall, d.predictionRows(d.overall))
	}
	return out
}

// drawPriorTruth draws cost and acceptance parameters from the model's priors,
// the acceptance effects from the prior centred on acceptCentre. Used by
// simulation-based calibration.
func drawPriorTruth(pr modelPriors, rules []simRule, periods, features int, acceptCentre float64, rng *rand.Rand) (multilevelTruth, logisticTruth) {
	hn := func(scale float64) float64 { return math.Abs(scale * rng.NormFloat64()) }
	n := func(mean, sd float64) float64 { return mean + sd*rng.NormFloat64() }
	minds := map[string]int{}
	ruleMind := make([]int, len(rules))
	for i, r := range rules {
		if _, ok := minds[r.Agent]; !ok {
			minds[r.Agent] = len(minds)
		}
		ruleMind[i] = minds[r.Agent]
	}
	M, R, P := len(minds), len(rules), periods
	names := simParams{Rules: rules}.ruleNames()
	periodList := simParams{Periods: periods}.periodList()

	ct := multilevelTruth{Children: names, Blocks: periodList}
	ct.Alpha, ct.AlphaOverall = n(0, pr.Intercept), n(0, pr.Intercept)
	ct.Sigma, ct.SigmaOverall = math.Exp(n(0, pr.Scale)), math.Exp(n(0, pr.Scale))
	sdP := pr.Period
	ct.Block = make([]float64, P)
	for p := range P {
		ct.Block[p] = n(0, sdP)
	}
	sdM, sdR := pr.Mind, pr.Rule
	mindBase := make([]float64, M)
	for m := range M {
		mindBase[m] = n(0, sdM)
	}
	ct.Base = make([]float64, R)
	for r := range R {
		ct.Base[r] = n(mindBase[ruleMind[r]], sdR)
	}
	theta := n(0, pr.Effect)
	sdEM, sdER, sdEP := hn(pr.EffectMind), hn(pr.EffectRule), hn(pr.EffectPeriod)
	effMind := make([]float64, M)
	for m := range M {
		effMind[m] = n(theta, sdEM)
	}
	ct.Effect = make([]float64, R*P)
	for r := range R {
		long := n(effMind[ruleMind[r]], sdER)
		for p := range P {
			ct.Effect[r*P+p] = n(long, sdEP)
		}
	}
	sdL := hn(pr.ScaleEffect)
	ct.Lambda = make([]float64, R)
	for r := range R {
		ct.Lambda[r] = n(0, sdL)
	}
	ct.LambdaOverall = n(0, pr.ScaleEffect)
	eta, sdSP := n(0, pr.SystemEffect), hn(pr.SystemPeriod)
	ct.OverallEffect = make([]float64, P)
	for p := range P {
		ct.OverallEffect[p] = n(eta, sdSP)
	}
	ct.UnitSD, ct.CellSD = hn(pr.Cluster), hn(pr.WorkspacePeriod)
	ct.Beta = make([]float64, features)
	for k := range ct.Beta {
		ct.Beta[k] = n(0, pr.Beta)
	}

	at := logisticTruth{Children: names, Blocks: periodList}
	at.Intercept, at.InterceptOverall = n(0, pr.AcceptIntercept), n(0, pr.AcceptIntercept)
	sdAP := pr.AcceptPeriod
	at.Block = make([]float64, P)
	for p := range P {
		at.Block[p] = n(0, sdAP)
	}
	sdAM, sdAR := pr.AcceptMind, pr.AcceptRule
	aMind := make([]float64, M)
	for m := range M {
		aMind[m] = n(0, sdAM)
	}
	at.Base = make([]float64, R)
	for r := range R {
		at.Base[r] = n(aMind[ruleMind[r]], sdAR)
	}
	at.UnitSD = hn(pr.AcceptCluster)
	phi0 := n(acceptCentre, pr.AcceptEffect)
	sdPM, sdPR := hn(pr.AcceptEffectMind), hn(pr.AcceptEffectRule)
	phiMind := make([]float64, M)
	for m := range M {
		phiMind[m] = n(phi0, sdPM)
	}
	sdPB := hn(pr.AcceptEffectPeriod)
	at.Effect = make([]float64, R*P)
	for r := range R {
		longRun := n(phiMind[ruleMind[r]], sdPR)
		for p := range P {
			at.Effect[r*P+p] = n(longRun, sdPB)
		}
	}
	psi, sdOB := n(acceptCentre, pr.AcceptEffect), hn(pr.AcceptSystemPeriod)
	at.OverallEffect = make([]float64, P)
	for p := range P {
		at.OverallEffect[p] = n(psi, sdOB)
	}
	at.Beta = make([]float64, features)
	for k := range at.Beta {
		at.Beta[k] = n(0, pr.Beta)
	}
	return ct, at
}

package subconscious

import (
	"math"
	"math/rand"
)

type policyAction string

const (
	actionRun         policyAction = "run"
	actionSkip        policyAction = "skip"
	actionUnavailable policyAction = "unavailable"
	actionCheck       policyAction = "check_local"
	actionStop        policyAction = "stop"
	actionEscalate    policyAction = "escalate"
)

type policyFeatures struct {
	Origin   string `json:"origin"`
	Phase    string `json:"phase"`
	Scope    string `json:"scope"`
	Prior    string `json:"prior"`
	Context  string `json:"context"`
	Capacity string `json:"capacity"`
	Version  string `json:"version"`
}

const shadowPolicyVersion = "accounting-ui-shadow-v1"

// Text is already lowercased and bounded by the caller's matching budget.
func policyScope(text string) string {
	accounting, ui := false, false
	for _, term := range []string{"accounting", "invoice", "tax", "vat", "ledger", "bookkeeping", "reconciliation"} {
		accounting = accounting || containsWord(text, term)
	}
	for _, term := range []string{"button", "layout", "css", "sidebar", "tooltip", "color", "interface"} {
		ui = ui || containsWord(text, term)
	}
	if accounting && !ui {
		return "accounting"
	}
	if ui && !accounting {
		return "ui"
	}
	return "unknown"
}

// Shadow proposals are a hypothesis about explicit UI matches. With no
// verified training pairs loaded, every other scope follows the incumbent.
func accountingShadowDistribution(f policyFeatures, incumbent policyAction) map[policyAction]float64 {
	if f.Capacity == "ready" && f.Scope == "ui" && f.Origin == "term" {
		return map[policyAction]float64{actionSkip: 1}
	}
	return (bandit{}).distribution(f, incumbent, 0)
}

type policyQuality string

const (
	qualityCorrect  policyQuality = "correct"
	qualityFailed   policyQuality = "failed"
	qualityUnknown  policyQuality = "unknown"
	localResolved                 = "resolved"
	localUnresolved               = "unresolved"
	localUnknown                  = "unknown"
)

// All components are incremental, price-weighted USD on one billing basis.
type policyCost struct {
	Research float64 `json:"research_usd"`
	Local    float64 `json:"local_usd"`
	Verify   float64 `json:"verification_usd"`
	Rework   float64 `json:"rework_usd"`
}

func (c policyCost) total() float64 { return c.Research + c.Local + c.Verify + c.Rework }

func (c *policyCost) add(d policyCost) {
	c.Research += d.Research
	c.Local += d.Local
	c.Verify += d.Verify
	c.Rework += d.Rework
}

func (c policyCost) per100(n int) policyCost {
	scale := 100 / float64(n)
	return policyCost{c.Research * scale, c.Local * scale, c.Verify * scale, c.Rework * scale}
}

type policyOutcome struct {
	cost    policyCost
	quality policyQuality
}

type policyEpisode struct {
	family, id                        string
	features                          policyFeatures
	incumbent                         policyAction
	protected                         bool
	budget, researchQuote, localPrice float64
	localResult                       string
	run, skip, stop                   policyOutcome
}

type banditCell struct {
	delta float64
	pairs int
	veto  bool
}

type bandit struct {
	cells map[policyFeatures]banditCell
	prior float64
}

func trainBandit(episodes []policyEpisode, prior float64) bandit {
	b := bandit{cells: map[policyFeatures]banditCell{}, prior: prior}
	for _, e := range episodes {
		if !newPolicyEnv(e).state().allows(actionRun) || e.protected {
			continue
		}
		c := b.cells[e.features]
		if e.skip.quality != qualityCorrect || e.run.quality != qualityCorrect {
			c.veto = true
		} else {
			c.pairs++
			c.delta += e.run.cost.total() - e.skip.cost.total()
		}
		b.cells[e.features] = c
	}
	return b
}

func (b bandit) distribution(f policyFeatures, incumbent policyAction, epsilon float64) map[policyAction]float64 {
	if f.Capacity != "ready" {
		return nil
	}
	c := b.cells[f]
	if c.veto || c.pairs < 3 {
		return map[policyAction]float64{incumbent: 1}
	}
	// Zero-advantage pseudo-pairs shrink a decision's edge toward the incumbent.
	edge := c.delta / (float64(c.pairs) + b.prior)
	best := incumbent
	other := actionSkip
	if incumbent == actionSkip {
		other = actionRun
		edge = -edge
	}
	if edge > 0.005 {
		best, other = other, best
	}
	return map[policyAction]float64{best: 1 - epsilon/2, other: epsilon / 2}
}

type policyState struct {
	features policyFeatures
	// local is empty before the check. The mask is computed using only quotes
	// and restrictions available before each action.
	local string
	mask  uint8
}

type policyArm struct {
	action policyAction
	mask   uint8
}

const (
	maskRun uint8 = 1 << iota
	maskSkip
	maskCheck
	maskStop
	maskEscalate
)

var policyArms = [...]policyArm{
	{actionRun, maskRun}, {actionSkip, maskSkip}, {actionCheck, maskCheck},
	{actionStop, maskStop}, {actionEscalate, maskEscalate},
}

func (s policyState) allows(action policyAction) bool {
	for _, arm := range policyArms {
		if action == arm.action {
			return s.mask&arm.mask != 0
		}
	}
	return false
}

type policyEnv struct {
	episode policyEpisode
	local   string
	spent   policyCost
	done    bool
}

func newPolicyEnv(e policyEpisode) *policyEnv { return &policyEnv{episode: e} }

func (env *policyEnv) state() policyState {
	e := env.episode
	state := policyState{features: e.features, local: env.local}
	if env.done || e.features.Capacity != "ready" || e.researchQuote > e.budget {
		return state
	}
	if env.local != "" {
		state.mask = maskEscalate // Escalation was reserved before the check.
		if env.local == localResolved {
			state.mask |= maskStop
		}
		return state
	}
	state.mask = maskRun
	if !e.protected {
		state.mask |= maskSkip
		if e.localPrice+e.researchQuote <= e.budget {
			state.mask |= maskCheck
		}
	}
	return state
}

type policyStep struct {
	accepted, terminal bool
	reward             float64
	quality            policyQuality
}

func (env *policyEnv) step(action policyAction) policyStep {
	if !env.state().allows(action) {
		return policyStep{}
	}
	e := env.episode
	if action == actionCheck {
		env.spent.Local += e.localPrice
		env.local = e.localResult
		return policyStep{accepted: true, reward: -e.localPrice}
	}
	outcome := e.run
	switch action {
	case actionStop:
		outcome = e.stop
	case actionSkip:
		outcome = e.skip
	}
	env.spent.add(outcome.cost)
	env.done = true
	return policyStep{true, true, -outcome.cost.total(), outcome.quality}
}

type qKey struct {
	state policyState
	arm   policyAction
}

type qValue struct {
	value float64
	seen  int
	veto  bool
}

type qTable map[qKey]qValue

func (q qTable) choose(state policyState, fallback policyAction, epsilon float64, rng *rand.Rand) policyAction {
	if state.local != "" {
		fallback = actionEscalate
	} else if q[qKey{state, fallback}].veto {
		fallback = actionRun
	}
	best, bestValue := actionUnavailable, math.Inf(-1)
	var feasible [len(policyArms)]policyAction
	n := 0
	for _, arm := range policyArms {
		if state.mask&arm.mask == 0 {
			continue
		}
		value := q[qKey{state, arm.action}]
		if value.veto {
			continue
		}
		feasible[n] = arm.action
		n++
		if (value.seen > 0 || arm.action == fallback) && value.value > bestValue {
			best, bestValue = arm.action, value.value
		}
	}
	if n > 0 && epsilon > 0 && rng.Float64() < epsilon {
		return feasible[rng.Intn(n)]
	}
	return best
}

func trainQ(episodes []policyEpisode, alpha, epsilon float64, rng *rand.Rand) qTable {
	q := qTable{}
	for _, i := range rng.Perm(len(episodes)) {
		e := episodes[i]
		env := newPolicyEnv(e)
		for !env.done {
			state := env.state()
			arm := q.choose(state, e.incumbent, epsilon, rng)
			step := env.step(arm)
			if !step.accepted {
				break
			}
			key := qKey{state, arm}
			v := q[key]
			v.seen++
			v.veto = v.veto || (step.terminal && step.quality != qualityCorrect)
			target := step.reward
			if !step.terminal {
				next := env.state()
				// gamma=1 over at most two steps. The only postcheck state
				// available here is the one returned after paying for it.
				target += q[qKey{next, q.choose(next, e.incumbent, 0, nil)}].value
			}
			v.value += alpha * (target - v.value)
			q[key] = v
		}
	}
	return q
}

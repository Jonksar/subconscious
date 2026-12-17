package subconscious

import (
	"encoding/json"
	"maps"
	"math"
)

// Each rule has two actions: watch for this whole cluster or skip it. The
// conditional delivery experiment still runs inside watched clusters. Credit
// is the change in all-in cluster cost, including silent opportunities.
type watchEvidence struct {
	on, off weightedLoss
}

type weightedLoss struct {
	n                          int
	low, high, weight, squares float64
}

func (w *watchEvidence) observe(on bool, p, cost float64, complete bool) {
	if !(p >= .1 && p <= .9) || !money(cost) {
		return
	}
	lo, hi := min(cost/trialLimit, 1), 1.0
	if complete {
		hi = lo
	}
	arm := &w.on
	if !on {
		arm = &w.off
		p = 1 - p
	}
	arm.n++
	arm.low += lo / p
	arm.high += hi / p
	arm.weight += 1 / p
	arm.squares += 1 / (p * p)
}

// Exponential weights with a shrinking step and a symmetric exploration
// floor. Take the endpoint nearest a tie; incomplete data cannot by itself
// force a winner. This is allocation, not permission to promote or retire.
func (w watchEvidence) probability() float64 {
	a, b := w.off, w.on
	if min(a.n, b.n) < 5 {
		return .5
	}
	score := max(0, a.low/a.weight-b.high/b.weight) + min(0, a.high/a.weight-b.low/b.weight)
	scale := math.Sqrt(a.squares/(a.weight*a.weight) + b.squares/(b.weight*b.weight))
	return .1 + .8/(1+math.Exp(-score/scale))
}

type watchDraw struct {
	P    float64 `json:"p"`
	Draw float64 `json:"draw"`
}

func watchDraws(seed []byte, id string, policy map[string]float64) map[string]watchDraw {
	if len(policy) == 0 {
		return nil
	}
	out := make(map[string]watchDraw, len(policy))
	for key, p := range policy {
		if p >= .1 && p <= .9 {
			out[key] = watchDraw{p, draw(seed, id, "watch", key)}
		}
	}
	return out
}

func (r *contextAssignment) watches(agent, stimulus string) bool {
	d, ok := r.c.Watches[ruleKey(agent, stimulus)]
	return !r.live || !ok || d.Draw < d.P
}

func nextWatch(rows []settleRow, e experiment, now float64) map[string]float64 {
	evidence := map[string]watchEvidence{}
	periods := map[int]experiment{}
	seen := map[string]bool{}
	costs := map[string]settleRow{}
	quality := map[string]settleRow{}
	for _, r := range rows {
		switch r.Event {
		case "period_started":
			periods[r.Period] = experiment{Seed: r.Seed, Watch: r.Watch}
		case "rule_eligible":
			if r.At >= e.Switched && r.At <= now {
				evidence[ruleKey(r.Agent, r.Stimulus)] = watchEvidence{}
			}
		case "outcome_settled":
			switch r.Kind {
			case "system_cost":
				costs[r.Cluster] = r
			case "system_acceptance":
				quality[r.Cluster] = r
			}
		}
	}
	horizon := e.clusterSettings().Horizon
	for _, r := range rows {
		if r.Event != "cluster_started" || r.Holdout == nil || *r.Holdout || r.At < e.Switched || r.At+horizon > now || r.Learning != nil && !*r.Learning {
			continue
		}
		if r.Cluster == "" || seen[r.Cluster] || !validTrialDraw(r) {
			return e.Watch
		}
		seen[r.Cluster] = true
		period := periods[r.Period]
		if !maps.Equal(r.Watches, watchDraws(period.seed(), r.Cluster, period.Watch)) {
			return e.Watch
		}
		c, q := costs[r.Cluster], quality[r.Cluster]
		cost, complete, _ := trialBill(r, c, horizon)
		// An incomplete quality check cannot earn a cheap win. A task that
		// definitively failed acceptance pays the maximum loss.
		var accepted *int
		missing := q.extra.MissingTasks
		if !matchingWindow(r, q, horizon) || q.extra.Status != statusComplete || q.TaskCount <= 0 || missing < 0 || missing > q.TaskCount || json.Unmarshal(q.extra.Accepted, &accepted) != nil || accepted == nil || *accepted < 0 || *accepted > q.TaskCount-missing {
			complete = false
		} else if *accepted < q.TaskCount-missing {
			cost = trialLimit
		} else if missing > 0 {
			complete = false
		}
		for key, d := range r.Watches {
			w, ok := evidence[key]
			if !ok {
				continue
			}
			w.observe(d.Draw < d.P, d.P, cost, complete)
			evidence[key] = w
		}
	}
	if len(evidence) == 0 {
		return nil
	}
	policy := map[string]float64{}
	for key, w := range evidence {
		policy[key] = w.probability()
	}
	return policy
}

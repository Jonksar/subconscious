package subconscious

import (
	"cmp"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// The first eligible rule is selected before its own draw. Later eligibility,
// whether research succeeded and whether anyone used the note can all be
// affected by that draw. Never condition this comparison on those events.
type deliveryReport struct {
	Acceptance *acceptanceContrast          `json:"acceptance,omitempty"`
	Withheld   int                          `json:"withheld"`
	Allowed    int                          `json:"allowed"`
	Invalid    int                          `json:"invalid"`
	Pending    int                          `json:"pending"`
	Main       *deliveryContrast            `json:"main,omitempty"`
	Work       map[string]*deliveryContrast `json:"work,omitempty"`
}

type deliveryContrast struct {
	Low      float64    `json:"low"`
	High     float64    `json:"high"`
	Gaps     int        `json:"gaps"`
	Sequence scoreRange `json:"anytime_95"`
}

// Divide the policy score by mean probability of allowing delivery. This
// targets the allow-vs-withhold difference, weighted by that probability.
func deliveryResult(b *costTrial) *deliveryContrast {
	r := b.result()
	if r == nil {
		return nil
	}
	scale := float64(r.Off+r.On) / b.sequence.support
	ci := *r.Sequence
	ci.Low = max(-trialLimit, ci.Low*scale)
	ci.High = min(trialLimit, ci.High*scale)
	return &deliveryContrast{Low: r.Low * scale, High: r.High * scale, Gaps: r.Gaps, Sequence: ci}
}

type deliveryObservation struct {
	start    *settleRow
	bill     trialParts
	work     workBill
	labelled bool
}

func eligibleDraw(start, rule settleRow, periods map[int]settleRow, horizon float64) bool {
	origin, period := periods[start.Period], periods[rule.Period]
	if origin.Settings == nil || period.Settings == nil || start.Holdout == nil || *start.Holdout || rule.Arm == nil || start.Cluster == "" || start.Cluster != rule.Cluster || rule.Agent == "" || rule.Stimulus == "" || strings.ContainsAny(rule.Agent+rule.Stimulus, "\x00") {
		return false
	}
	if origin.line >= start.line || period.line >= rule.line || start.line >= rule.line || rule.Period < start.Period || origin.At <= 0 || period.At <= 0 || origin.At > start.At || period.At > rule.At || rule.At < start.At || rule.At >= start.At+origin.Settings.AdmissionHours*3600 || rule.At >= start.At+horizon || origin.Settings.HorizonDays*86400 != horizon {
		return false
	}
	h := rule.WithholdP
	if !(h >= .001 && h <= .999) || h != period.Settings.WithholdP || start.HoldoutP != origin.Settings.HoldoutP {
		return false
	}
	var fields struct {
		Watched bool     `json:"watched"`
		Draw    *float64 `json:"draw"`
	}
	if json.Unmarshal(rule.raw, &fields) != nil || !fields.Watched || fields.Draw == nil || *fields.Draw != rule.Draw {
		return false
	}
	seed, err := hex.DecodeString(origin.Seed)
	if err != nil || len(seed) != 32 {
		return false
	}
	off, u := assign(seed, start.Cluster, "holdout", start.HoldoutP)
	if off || u != start.Draw || !maps.Equal(start.Watches, watchDraws(seed, start.Cluster, origin.Watch)) {
		return false
	}
	if d, ok := start.Watches[ruleKey(rule.Agent, rule.Stimulus)]; ok && d.Draw >= d.P {
		return false
	}
	seed, err = hex.DecodeString(period.Seed)
	if err != nil || len(seed) != 32 {
		return false
	}
	withheld, u := assign(seed, start.Cluster, rule.Agent+"\x00"+rule.Stimulus, h)
	return withheld == *rule.Arm && u == rule.Draw
}

func deliveryEstimate(rows []settleRow, observed map[string]deliveryObservation, quality map[string]settleRow, now, horizon float64) *deliveryReport {
	periods := map[int]settleRow{}
	seen := map[string]int{}
	var first []int
	var rep deliveryReport
	for i, r := range rows {
		switch r.Event {
		case "period_started":
			if _, exists := periods[r.Period]; exists {
				rep.Invalid++
			}
			periods[r.Period] = r
		case "rule_eligible":
			if index, found := seen[r.Cluster]; found {
				prior := rows[index]
				if r.At <= now && (r.At < prior.At || r.Agent == prior.Agent && r.Stimulus == prior.Stimulus) {
					rep.Invalid++
				}
				continue
			}
			seen[r.Cluster] = i
			if r.At > now {
				continue
			}
			if r.At+horizon > now {
				rep.Pending++
				continue
			}
			first = append(first, i)
		}
	}
	if len(first) == 0 && rep.Pending == 0 && rep.Invalid == 0 {
		return nil
	}
	slices.SortStableFunc(first, func(i, j int) int { return cmp.Compare(rows[i].At, rows[j].At) })
	var acceptance acceptanceEvidence
	var costs [6]costTrial
	for i := range costs {
		costs[i].sequence = &scoreSequence{}
	}
	for _, i := range first {
		r := rows[i]
		obs := observed[r.Cluster]
		if obs.start == nil || !money(obs.bill.main) || !eligibleDraw(*obs.start, r, periods, horizon) {
			rep.Invalid++
			continue
		}
		acceptance.addAssignment(*obs.start, quality[r.Cluster], horizon, *r.Arm, r.WithholdP)
		w := obs.work
		costs[0].add(*r.Arm, r.WithholdP, obs.bill.main, obs.bill.priced)
		for j, usd := range []float64{w.Lookup, w.Check, w.Repair, w.Other, w.Advice} {
			costs[j+1].add(*r.Arm, r.WithholdP, usd, obs.labelled)
		}
	}
	rep.Withheld, rep.Allowed = costs[0].off, costs[0].on
	if rep.Invalid == 0 && rep.Withheld > 0 && rep.Allowed > 0 {
		rep.Main = deliveryResult(&costs[0])
		rep.Acceptance = acceptance.result(float64(rep.Allowed + rep.Withheld))
		rep.Work = map[string]*deliveryContrast{}
		for j, key := range []string{"lookup", "check", "repair", "other", "advice"} {
			rep.Work[key] = deliveryResult(&costs[j+1])
		}
	}
	return &rep
}

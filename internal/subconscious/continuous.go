package subconscious

import (
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strings"
)

// A second, restricted-dollar estimand. Unlike the predictive log-normal fit,
// randomization identifies this contrast even with a point mass at zero. The
// cap is on each potential bill before weighting, never on a fitted saving.
const trialLimit = 100.0

type costTrial struct {
	off, on, gaps, clipped int
	low, high, rangeSq     float64
	mean, m2               float64
	missingOff, missingOn  int
}

type uncappedResult struct {
	Low  *float64 `json:"low"`
	High *float64 `json:"high"`
	SE   *float64 `json:"se"`
	Gaps int      `json:"gaps"`
}

type trialResult struct {
	Uncapped uncappedResult `json:"uncapped"`
	Off      int            `json:"off"`
	On       int            `json:"on"`
	Gaps     int            `json:"gaps"`
	Clipped  int            `json:"clipped"`
	Low      float64        `json:"low"`
	High     float64        `json:"high"`
	Radius   float64        `json:"radius"`
}

// Inverse probability score for the realized policy relative to always off:
// (1-p) * (I_off * bill/p - I_on * bill/(1-p)). An incomplete bill
// lies between its observed lower bound and the cap, not at the lower bound.
func (b *costTrial) add(off bool, p, usd float64, complete bool) {
	if !(p > 0 && p < 1) || !money(usd) {
		return
	}
	lo, hi := min(usd, trialLimit), trialLimit
	if complete {
		hi = lo
	} else if lo < hi {
		b.gaps++
	}
	if usd >= trialLimit {
		b.clipped++
	}
	if off {
		b.off++
		b.low += (1 - p) / p * lo
		b.high += (1 - p) / p * hi
	} else {
		b.on++
		b.low -= hi
		b.high -= lo
	}
	b.rangeSq += math.Pow(trialLimit/p, 2)
	// Missing enabled charges can only lower the score; missing off charges
	// can only raise it. This remains true above the restricted bill cap.
	score := -usd
	if off {
		score = (1 - p) / p * usd
		if !complete {
			b.missingOff++
		}
	} else if !complete {
		b.missingOn++
	}
	delta := score - b.mean
	b.mean += delta / float64(b.off+b.on)
	b.m2 += delta * (score - b.mean)
}

func (b costTrial) result() *trialResult {
	if b.off == 0 || b.on == 0 {
		return nil
	}
	n := float64(b.off + b.on)
	u := uncappedResult{Gaps: b.missingOff + b.missingOn}
	if b.missingOn == 0 {
		u.Low = &b.mean
	}
	if b.missingOff == 0 {
		u.High = &b.mean
	}
	if u.Gaps == 0 {
		se := math.Sqrt(max(0, b.m2) / (n * (n - 1)))
		u.SE = &se
	}
	// Fixed-look Hoeffding radius conditional on a fixed design and no spillover.
	// This is a precision diagnostic, never a repeated-look decision boundary.
	return &trialResult{Uncapped: u, Off: b.off, On: b.on, Gaps: b.gaps, Clipped: b.clipped, Low: b.low / n, High: b.high / n, Radius: math.Sqrt(b.rangeSq*math.Log(40)/2) / n}
}

type workKind uint8

const (
	otherWork workKind = iota
	lookupWork
	checkWork
	repairWork
	adviceWork
)

// Use identical observable markers in both arms. Never look at note verdicts
// when labelling the work the agent did. Keep only the label after parsing.
type workBlock struct {
	Type, Name, Text, ID string
	Input                json.RawMessage
}

func classifyWork(blocks []workBlock) workKind {
	var kind workKind
	for _, b := range blocks {
		switch b.Type {
		case "text":
			text := strings.ToLower(b.Text)
			if strings.Contains(text, "note was wrong") || strings.Contains(text, "incorrect advice") || strings.Contains(text, "bad advice") || strings.Contains(text, "misleading note") {
				return adviceWork
			}
			for _, marker := range []string{"i was wrong", "my mistake", "i misread", "i incorrectly", "i broke ", "i introduced a regression", "i need to undo"} {
				if strings.Contains(text, marker) {
					kind = max(kind, repairWork)
				}
			}
		case "tool_use":
			switch b.Name {
			case "Read", "Glob", "Grep", "WebSearch", "WebFetch", "ToolSearch":
				kind = max(kind, lookupWork)
			case "Bash":
				var input struct{ Command string }
				if json.Unmarshal(b.Input, &input) != nil {
					continue
				}
				cmd := strings.Join(strings.Fields(input.Command), " ") + " "
				for _, prefix := range []string{"go test ", "go vet ", "npm test ", "pnpm test ", "make test ", "pytest ", "cargo test ", "node --test ", "npx tsc ", "make lint "} {
					if strings.HasPrefix(cmd, prefix) {
						kind = max(kind, checkWork)
					}
				}
				for _, prefix := range []string{"rg ", "grep ", "find ", "git log ", "git blame ", "git show ", "graphify query "} {
					if strings.HasPrefix(cmd, prefix) {
						kind = max(kind, lookupWork)
					}
				}
			}
		}
	}
	return kind
}

type workBill struct {
	// Ledger publications serialize maps in key order; dry runs must match.
	Advice float64 `json:"advice"`
	Check  float64 `json:"check"`
	Lookup float64 `json:"lookup"`
	Other  float64 `json:"other"`
	Repair float64 `json:"repair"`
}

func (w *workBill) add(kind workKind, usd float64) {
	switch kind {
	case lookupWork:
		w.Lookup += usd
	case checkWork:
		w.Check += usd
	case repairWork:
		w.Repair += usd
	case adviceWork:
		w.Advice += usd
	default:
		w.Other += usd
	}
}
func (w workBill) total() float64 { return w.Lookup + w.Check + w.Repair + w.Other + w.Advice }

type attentionEstimate struct {
	Messages int     `json:"messages"`
	Priced   int     `json:"priced"`
	USD      float64 `json:"usd"`
}

// Model the first insertion only. A batch produces one prompt even when the
// ledger contains a delivery for each member. Do not retain prompt text.
func firstInsertion(x *settleIndex, from float64) attentionEstimate {
	type delivery struct {
		session string
		at      float64
		body    string
	}
	seen := map[delivery]bool{}
	calls := map[string][]int{}
	for i, st := range x.in.steps {
		if st.agentID == "" && !st.boundary {
			calls[st.session] = append(calls[st.session], i)
		}
	}
	for _, indices := range calls {
		slices.SortStableFunc(indices, func(i, j int) int { return x.in.steps[i].at.Compare(x.in.steps[j].at) })
	}
	var out attentionEstimate
	var ledger []ledgerRow
	for _, r := range x.in.rows {
		switch r.Event {
		case "started", "finished", "delivered":
			ledger = append(ledger, r.ledgerRow)
		}
	}
	for _, j := range ledgerJobs(ledger) {
		d := j.Delivered
		if d == nil || d.At < from || d.At > x.in.now {
			continue
		}
		if j.Start == nil {
			out.Messages++
			continue
		}
		session := j.Start.Session
		key := delivery{session, d.At, cmp.Or(d.Message, d.Job)}
		if seen[key] {
			continue
		}
		seen[key] = true
		out.Messages++
		size := d.MessageBytes
		if size <= 0 {
			size = len(d.Message)
			if size == 0 && j.Finished != nil {
				size = len(j.Finished.Note)
			}
		}
		if size <= 0 || session == "" {
			continue
		}
		indices := calls[session]
		i, _ := slices.BinarySearchFunc(indices, d.At, func(i int, at float64) int { return cmp.Compare(seconds(x.in.steps[i].at), at) })
		if i == len(indices) {
			continue
		}
		st := x.in.steps[indices[i]]
		if !st.write.known || seconds(st.at)-d.At > 3600 || seconds(st.at) > x.in.now {
			continue
		}
		out.USD += math.Ceil(float64(size)/4) * st.write.usd
		out.Priced++
	}
	return out
}

type continuousReport struct {
	Watch     map[string]float64      `json:"watch,omitempty"`
	Attention attentionEstimate       `json:"attention"`
	Limit     float64                 `json:"limit"`
	Net       *trialResult            `json:"net"`
	Work      map[string]*trialResult `json:"work"`
	Invalid   int                     `json:"invalid"`
	Pending   int                     `json:"pending"`
}

func matchingWindow(start, bill settleRow, horizon float64) bool {
	w := bill.extra.Window
	return start.Holdout != nil && bill.Holdout != nil && *bill.Holdout == *start.Holdout && len(w) == 2 && math.Abs(w[0]-start.At) <= .01 && math.Abs(w[1]-start.At-horizon) <= .01
}

func trialBill(start, bill settleRow, horizon float64) (float64, bool, bool) {
	w := bill.extra.Window
	truncated := bill.extra.Status == statusCensored || bill.extra.Status == statusMissing
	partial := truncated && start.Holdout != nil && bill.Holdout != nil && *bill.Holdout == *start.Holdout && len(w) == 2 && math.Abs(w[0]-start.At) <= .01 && w[1] >= w[0] && w[1] <= start.At+horizon+.01
	if !partial && (bill.extra.Status != statusComplete || !matchingWindow(start, bill, horizon)) {
		return 0, false, false
	}
	total := 0.0
	if partial && bill.extra.Status == statusCensored {
		var floor struct {
			USD *float64 `json:"usd"`
		}
		if json.Unmarshal(bill.raw, &floor) == nil && floor.USD != nil && money(*floor.USD) {
			total = *floor.USD
		}
	}
	main := bill.extra.Status == statusComplete && bill.OutcomeUSD != nil && money(*bill.OutcomeUSD)
	if main {
		total = *bill.OutcomeUSD
	}
	if *start.Holdout {
		return total, main, main
	}
	var spend struct {
		Full  *float64 `json:"spend_usd"`
		Known float64  `json:"known_spend_usd"`
	}
	if json.Unmarshal(bill.raw, &spend) == nil {
		if spend.Full != nil && money(*spend.Full) {
			return total + *spend.Full, main, main
		}
		if money(spend.Known) {
			total += spend.Known
		}
	}
	return total, false, main
}

func validTrialDraw(r settleRow) bool {
	var fields struct {
		Draw *float64 `json:"draw"`
	}
	return json.Unmarshal(r.raw, &fields) == nil && fields.Draw != nil && *fields.Draw >= 0 && *fields.Draw < 1 && r.Holdout != nil && *r.Holdout == (*fields.Draw < r.HoldoutP)
}

// Index only the linked charges. Orphans can invalidate completeness but
// never supply dollars to a particular cluster's lower bound.
func (x *settleIndex) spendFloors(costs map[string]settleRow) map[string]float64 {
	floors := map[string]float64{}
	linked := map[string]string{}
	for _, id := range x.jobOrder {
		j := x.jobs[id]
		w := costs[j.cluster].extra.Window
		if len(w) != 2 || j.at < w[0] || j.at >= w[1] {
			continue
		}
		linked[id] = j.cluster
		floors[j.cluster] += sumSpend(j.research...).usd + sumSpend(j.judging...).usd
	}
	for _, b := range x.bindings {
		id, ok := linked[b.waker]
		if !ok {
			continue
		}
		if len(b.parts) == 0 {
			floors[id] += b.cost.usd
		}
		for _, part := range b.parts {
			floors[id] += part.cost.usd
		}
	}
	return floors
}

func continuousEstimate(rows []settleRow, x *settleIndex, from float64, legacy map[string]workBill) continuousReport {
	rep := continuousReport{Limit: trialLimit, Work: map[string]*trialResult{}}
	rep.Watch = x.in.set.Watch
	rep.Attention = firstInsertion(x, from)
	costs := map[string]settleRow{}
	for _, r := range rows {
		if r.Event == "outcome_settled" && r.Kind == "system_cost" {
			costs[r.Cluster] = r
		}
	}
	var floors map[string]float64
	var net costTrial
	var work [5]costTrial
	seen := map[string]bool{}
	for _, r := range rows {
		if r.Event != "cluster_started" || r.Learning != nil && !*r.Learning {
			continue
		}
		if r.Cluster == "" || seen[r.Cluster] || !validTrialDraw(r) || !(r.HoldoutP >= .001 && r.HoldoutP <= .999) || r.At <= 0 {
			rep.Invalid++
			continue
		}
		seen[r.Cluster] = true
		if r.At+x.in.set.Horizon > x.in.now {
			rep.Pending++
			continue
		}
		bill := costs[r.Cluster]
		off := *r.Holdout
		total, complete, valid := trialBill(r, bill, x.in.set.Horizon)
		// Later price proofs can tighten a floor, but cannot certify that an
		// old settlement captured every job. Never reopen the main bill.
		if valid && !complete && !off {
			if c := x.byID[r.Cluster]; c != nil && c.assigned && c.createdLine == r.line && c.Started == r.At {
				if floors == nil {
					floors = x.spendFloors(costs)
				}
				floor := floors[r.Cluster]
				if money(floor) {
					total = max(total, *bill.OutcomeUSD+floor)
				}
			}
		}
		net.add(off, r.HoldoutP, total, complete)
		var w workBill
		labelled := false
		if valid {
			var extra struct {
				Work *workBill `json:"work_v1"`
			}
			if json.Unmarshal(bill.raw, &extra) == nil && extra.Work != nil {
				w = *extra.Work
				labelled = true
			} else if *bill.OutcomeUSD == 0 {
				// Nonnegative call charges summing to zero imply zero in every bucket.
				labelled = true
			} else {
				w, labelled = legacy[r.Cluster]
			}
			labelled = labelled && math.Abs(w.total()-*bill.OutcomeUSD) < 1e-6 && money(w.Lookup) && money(w.Check) && money(w.Repair) && money(w.Other) && money(w.Advice)
		}
		if !labelled {
			w = workBill{}
		}
		for i, v := range []float64{w.Lookup, w.Check, w.Repair, w.Other, w.Advice} {
			work[i].add(off, r.HoldoutP, v, labelled)
		}
	}
	if rep.Invalid == 0 {
		rep.Net = net.result()
		for i, k := range []string{"lookup", "check", "repair", "other", "advice"} {
			rep.Work[k] = work[i].result()
		}
	}
	return rep
}

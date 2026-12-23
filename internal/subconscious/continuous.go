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
	sequence               *scoreSequence
	off, on, gaps, clipped int
	low, high, rangeSq     float64
	mean                   float64
	missingOff, missingOn  int
	missingOffWeight       float64
}

// Add the weighted off-arm residuals and subtract the enabled residuals
// from the recorded score. These slopes are not imputed prices.
type chargeSensitivity struct {
	Recorded  float64 `json:"recorded"`
	Off       int     `json:"off"`
	On        int     `json:"on"`
	OffWeight float64 `json:"off_weight"`
	OnWeight  float64 `json:"on_weight"`
}

type uncappedResult struct {
	Sensitivity *chargeSensitivity `json:"sensitivity,omitempty"`
	Low         *float64           `json:"low"`
	High        *float64           `json:"high"`
	Gaps        int                `json:"gaps"`
}

type trialResult struct {
	Sequence *scoreRange    `json:"anytime_95,omitempty"`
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
		lo, hi = (1-p)/p*lo, (1-p)/p*hi
	} else {
		b.on++
		lo, hi = -hi, -lo
	}
	b.low += lo
	b.high += hi
	if b.sequence != nil {
		b.sequence.add(p, lo/trialLimit, hi/trialLimit)
	}
	b.rangeSq += math.Pow(trialLimit/p, 2)
	// Missing enabled charges can only lower the score; missing off charges
	// can only raise it. This remains true above the restricted bill cap.
	score := -usd
	if off {
		score = (1 - p) / p * usd
		if !complete {
			b.missingOff++
			b.missingOffWeight += (1 - p) / p
		}
	} else if !complete {
		b.missingOn++
	}
	b.mean += (score - b.mean) / float64(b.off+b.on)
}

func (b costTrial) result() *trialResult {
	if b.off == 0 || b.on == 0 {
		return nil
	}
	n := float64(b.off + b.on)
	u := uncappedResult{Gaps: b.missingOff + b.missingOn}
	if u.Gaps > 0 {
		u.Sensitivity = &chargeSensitivity{Recorded: b.mean, Off: b.missingOff, On: b.missingOn, OffWeight: b.missingOffWeight / n, OnWeight: float64(b.missingOn) / n}
	}
	if b.missingOn == 0 {
		u.Low = &b.mean
	}
	if b.missingOff == 0 {
		u.High = &b.mean
	}
	// Fixed-look Hoeffding radius conditional on a fixed design and no spillover.
	// This is a precision diagnostic, never a repeated-look decision boundary.
	r := &trialResult{Uncapped: u, Off: b.off, On: b.on, Gaps: b.gaps, Clipped: b.clipped, Low: b.low / n, High: b.high / n, Radius: math.Sqrt(b.rangeSq*math.Log(40)/2) / n}
	if b.sequence != nil {
		ci := b.sequence.bounds(n)
		ci.Low *= trialLimit
		ci.High *= trialLimit
		r.Sequence = &ci
	}
	return r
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
	Delivery   *deliveryReport         `json:"delivery,omitempty"`
	Acceptance *acceptanceContrast     `json:"acceptance"`
	Policy     *policyResult           `json:"policy"`
	Typical    *typicalResult          `json:"typical,omitempty"`
	Watch      map[string]float64      `json:"watch,omitempty"`
	Attention  attentionEstimate       `json:"attention"`
	Limit      float64                 `json:"limit"`
	Net        *trialResult            `json:"net"`
	Work       map[string]*trialResult `json:"work"`
	Invalid    int                     `json:"invalid"`
	Pending    int                     `json:"pending"`
}

func matchingWindow(start, bill settleRow, horizon float64) bool {
	w := bill.extra.Window
	return start.Holdout != nil && bill.Holdout != nil && *bill.Holdout == *start.Holdout && len(w) == 2 && math.Abs(w[0]-start.At) <= .01 && math.Abs(w[1]-start.At-horizon) <= .01
}

type trialParts struct {
	main, spend    float64
	priced, billed bool
}

func matchingPartialWindow(start, bill settleRow, horizon float64) bool {
	w := bill.extra.Window
	truncated := bill.extra.Status == statusCensored || bill.extra.Status == statusMissing
	return truncated && start.Holdout != nil && bill.Holdout != nil && *bill.Holdout == *start.Holdout && len(w) == 2 && math.Abs(w[0]-start.At) <= .01 && w[1] >= w[0] && w[1] <= start.At+horizon+.01
}

func censoredTrialFloor(bill settleRow) float64 {
	var floor struct {
		USD *float64 `json:"usd"`
	}
	if json.Unmarshal(bill.raw, &floor) == nil && floor.USD != nil && money(*floor.USD) {
		return *floor.USD
	}
	return 0
}

func trialBill(start, bill settleRow, horizon float64) (float64, bool, bool) {
	partial := matchingPartialWindow(start, bill, horizon)
	if !partial && (bill.extra.Status != statusComplete || !matchingWindow(start, bill, horizon)) {
		return 0, false, false
	}
	var total float64
	var main bool
	if partial && bill.extra.Status == statusCensored {
		total = censoredTrialFloor(bill)
	}
	if bill.extra.Status == statusComplete && bill.OutcomeStatus == statusComplete {
		var cost struct {
			USD   *float64 `json:"usd"`
			Spend *float64 `json:"spend_usd"`
		}
		if json.Unmarshal(bill.raw, &cost) == nil && cost.USD != nil && money(*cost.USD) {
			total, main = *cost.USD, true
		}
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

func readTrialParts(start, bill settleRow, horizon float64) trialParts {
	partial := matchingPartialWindow(start, bill, horizon)
	if !partial && (bill.extra.Status != statusComplete || !matchingWindow(start, bill, horizon)) {
		return trialParts{}
	}
	var v trialParts
	if partial && bill.extra.Status == statusCensored {
		v.main = censoredTrialFloor(bill)
	}
	v.priced = bill.extra.Status == statusComplete && bill.OutcomeUSD != nil && money(*bill.OutcomeUSD)
	if v.priced {
		v.main = *bill.OutcomeUSD
	}
	if *start.Holdout {
		v.billed = true
		return v
	}
	var spend struct {
		Full  json.RawMessage `json:"spend_usd"`
		Known json.RawMessage `json:"known_spend_usd"`
	}
	if json.Unmarshal(bill.raw, &spend) == nil {
		var full, known *float64
		if json.Unmarshal(spend.Full, &full) == nil && full != nil && money(*full) {
			v.spend = *full
			v.billed = bill.extra.Status != statusCensored && matchingWindow(start, bill, horizon)
		} else if json.Unmarshal(spend.Known, &known) == nil && known != nil && money(*known) {
			v.spend = *known
		}
	}
	return v
}

func validTrialDraw(r settleRow) bool {
	var fields struct {
		Draw *float64 `json:"draw"`
	}
	return json.Unmarshal(r.raw, &fields) == nil && fields.Draw != nil && *fields.Draw >= 0 && *fields.Draw < 1 && r.Holdout != nil && *r.Holdout == (*fields.Draw < r.HoldoutP)
}

func continuousEstimate(rows []settleRow, x *settleIndex, from float64, legacy map[string]workBill) continuousReport {
	rep := continuousReport{Limit: trialLimit, Work: map[string]*trialResult{}}
	rep.Watch = x.in.set.Watch
	rep.Attention = firstInsertion(x, from)
	quality := map[string]settleRow{}
	var acceptance acceptanceEvidence
	costs := map[string]settleRow{}
	for _, r := range rows {
		if r.Event == "outcome_settled" && r.Kind == "system_acceptance" {
			quality[r.Cluster] = r
		}
		if r.Event == "outcome_settled" && r.Kind == "system_cost" {
			costs[r.Cluster] = r
		}
	}
	net := costTrial{sequence: &scoreSequence{}}
	var policy policyEvidence
	var typical typicalEvidence
	unanswered := unansweredOutcomes(rows)
	var work [5]costTrial
	observed := map[string]deliveryObservation{}
	seen := map[string]bool{}
	var starts []int
	for i, r := range rows {
		if r.Event == "cluster_started" && (r.Learning == nil || *r.Learning) {
			starts = append(starts, i)
		}
	}
	slices.SortStableFunc(starts, func(i, j int) int { return cmp.Compare(rows[i].At, rows[j].At) })
	for _, i := range starts {
		r := rows[i]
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
		v := readTrialParts(r, bill, x.in.set.Horizon)
		if !money(v.main + v.spend) {
			rep.Invalid++
			continue
		}
		net.add(off, r.HoldoutP, v.main+v.spend, v.priced && v.billed)
		policy.add(off, r.HoldoutP, v.main, v.priced, v.spend, v.billed)
		if !unanswered[outcomeKey("system_cost", r.Cluster, "", "")] {
			typical.add(off, r.HoldoutP, v)
		}
		acceptance.add(r, quality[r.Cluster], x.in.set.Horizon)
		var w workBill
		labelled := false
		if v.priced {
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
		observed[r.Cluster] = deliveryObservation{start: &rows[i], bill: v, work: w, labelled: labelled}
		for i, v := range []float64{w.Lookup, w.Check, w.Repair, w.Other, w.Advice} {
			work[i].add(off, r.HoldoutP, v, labelled)
		}
	}
	if rep.Invalid == 0 {
		rep.Delivery = deliveryEstimate(rows, observed, quality, x.in.now, x.in.set.Horizon)
		rep.Net = net.result()
		rep.Policy = policy.result()
		rep.Typical = typical.result()
		if rep.Net != nil {
			rep.Acceptance = acceptance.result(float64(net.on + net.off))
		}
		for i, k := range []string{"lookup", "check", "repair", "other", "advice"} {
			rep.Work[k] = work[i].result()
		}
	}
	return rep
}

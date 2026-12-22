package subconscious

// Cost primitives shared by settlement, the report and the dashboard: a cost
// that is known or unknown (never a defaulted zero), main-agent step pricing
// from a transcript's usage, and repricing of recorded sub-mind calls. The old
// discard-window rule estimator that lived here is replaced by the experiment's
// estimate (estimate.go, report.go).

import (
	"cmp"
	"encoding/json"
	"math"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	minExperience = 20   // wakes before a rule may be varied (XCS theta_del)
	interval90    = 0.05 // tail mass on each side of every reported interval
	learnDays     = 7    // the window vary and retirement read calls over
)

type apiCost struct {
	usd   float64
	known bool
}

func sumCosts(costs ...apiCost) apiCost {
	total := sumSpend(costs...)
	if !total.known {
		return apiCost{}
	}
	return total
}

// sumSpend keeps the priced subtotal for observation. Only a complete
// total may be used as a cost by the estimator.
func sumSpend(costs ...apiCost) apiCost {
	total := apiCost{known: true}
	for _, cost := range costs {
		if !(cost.usd >= 0) || math.IsInf(cost.usd, 0) {
			total.known = false
			continue
		}
		total.known = total.known && cost.known
		total.usd += cost.usd
	}
	if math.IsInf(total.usd, 0) {
		return apiCost{}
	}
	return total
}

func (c apiCost) scale(n float64) apiCost {
	return sumCosts(apiCost{usd: c.usd * n, known: c.known})
}

func (c apiCost) pointer() *float64 {
	if !c.known {
		return nil
	}
	return &c.usd
}

func meanCost(costs []apiCost) apiCost {
	if len(costs) == 0 {
		return apiCost{}
	}
	return sumCosts(costs...).scale(1 / float64(len(costs)))
}

type tokenCounts struct {
	Input   *int64      `json:"input_tokens"`
	Read    int64       `json:"cache_read_input_tokens"`
	Created *int64      `json:"cache_creation_input_tokens"`
	Split   *cacheSplit `json:"cache_creation"`
	Output  *int64      `json:"output_tokens"`
	Tier    string      `json:"service_tier"`
	Geo     string      `json:"inference_geo"`
	Speed   string      `json:"speed"`
}

// cacheSplit is the cache writes of one call by how long they are kept.
type cacheSplit struct {
	W5  int64 `json:"ephemeral_5m_input_tokens"`
	W60 int64 `json:"ephemeral_1h_input_tokens"`
}

// usageIteration is one billed call inside a step: a "message" iteration on
// the step's model, or an "advisor_message" on its own model.
type usageIteration struct {
	tokenCounts
	Type  string `json:"type"`
	Model string `json:"model"`
}

// stepPart is the share of a step billed to one model.
type stepPart struct {
	model string
	cost  apiCost
}

type stepUsage struct {
	tokenCounts
	Iterations []usageIteration `json:"iterations"`
}

func decodeStepUsage(raw json.RawMessage) *stepUsage {
	var usage stepUsage
	if len(raw) == 0 || json.Unmarshal(raw, &usage) != nil {
		return nil
	}
	return &usage
}

// priceStep prices one message from its own usage, or returns unknown when any
// part of the price cannot be established. When the usage lists iterations,
// the cost is the sum over them, each at its own model; the "message"
// iterations must add up to the top-level usage. read and write stay the
// step's own model's rates, using the top-level usage and substituting the
// summed per-call cache split when it covers every cache write.
func priceStep(model string, at time.Time, raw json.RawMessage, book priceBook) (apiCost, apiCost, apiCost, []stepPart) {
	return priceStepUsage(model, at, decodeStepUsage(raw), book)
}

func priceStepUsage(model string, at time.Time, u *stepUsage, book priceBook) (apiCost, apiCost, apiCost, []stepPart) {
	if u == nil {
		return apiCost{}, apiCost{}, apiCost{}, []stepPart{{model: model}}
	}
	if len(u.Iterations) == 0 {
		cost, read, write := priceTokens(model, at, u.tokenCounts, book)
		return cost, read, write, []stepPart{{model: model, cost: cost}}
	}
	parts := make([]stepPart, len(u.Iterations))
	top, complete := u.tokenCounts, true
	var input, output, cacheRead, created int64
	var split cacheSplit
	for i, it := range u.Iterations {
		parts[i].model = it.Model
		if it.Type == "message" {
			parts[i].model = cmp.Or(it.Model, model)
			if it.Input == nil || it.Output == nil || it.Created == nil {
				complete = false
				continue
			}
			input, output, cacheRead, created = input+*it.Input, output+*it.Output, cacheRead+it.Read, created+*it.Created
			if it.Split != nil {
				split.W5, split.W60 = split.W5+it.Split.W5, split.W60+it.Split.W60
			}
		}
	}
	sums := complete && u.Input != nil && u.Output != nil && input == *u.Input && output == *u.Output && cacheRead == u.Read && u.Created != nil && created == *u.Created
	// The host's top-level cache split covers only the step's first call. When
	// the per-call splits account for every cache write, they stand in for it.
	if sums && split.W5+split.W60 == created {
		top.Split = &split
	}
	_, read, write := priceTokens(model, at, top, book)
	if !sums || !top.valid() {
		return apiCost{}, read, write, parts
	}
	total := sumCosts()
	for i, it := range u.Iterations {
		parts[i].cost, _, _ = priceTokens(parts[i].model, at, it.tokenCounts, book)
		total = sumCosts(total, parts[i].cost)
	}
	return total, read, write, parts
}

func (u tokenCounts) valid() bool {
	if u.Input == nil || u.Output == nil {
		return false
	}
	standard := func(v string, ok ...string) bool { return v == "" || slices.Contains(ok, v) }
	var created, w5, w60 int64
	if u.Created != nil {
		created = *u.Created
	}
	if u.Split != nil {
		w5, w60 = u.Split.W5, u.Split.W60
	}
	return min(*u.Input, u.Read, w5, w60, *u.Output) >= 0 && max(*u.Input, u.Read, w5, w60, *u.Output) <= 1e12 &&
		standard(u.Tier, "standard") && standard(u.Geo, "global", "not_available") && standard(u.Speed, "standard") && w5+w60 == created
}

// priceTokens prices one billed call at model, or returns unknown.
func priceTokens(model string, at time.Time, u tokenCounts, book priceBook) (apiCost, apiCost, apiCost) {
	if !u.valid() {
		return apiCost{}, apiCost{}, apiCost{}
	}
	var w5, w60 int64
	if u.Split != nil {
		w5, w60 = u.Split.W5, u.Split.W60
	}
	usd, rate, err := priceAPICall(replayCall{Model: model, At: at, Input: u.Input, Read: &u.Read, Write5: &w5, Write60: &w60, Output: u.Output}, book)
	if err != nil {
		return apiCost{}, apiCost{}, apiCost{}
	}
	write := apiCost{}
	switch {
	case w5 > 0 && w60 == 0:
		write = apiCost{usd: rate.CacheWrite / 1e6, known: true}
	case w60 > 0 && w5 == 0:
		write = apiCost{usd: *rate.CacheWrite1h / 1e6, known: true}
	case u.Created != nil && *u.Created == 0:
		write = apiCost{usd: rate.Input / 1e6, known: true}
	}
	return apiCost{usd: usd, known: true}, apiCost{usd: rate.CacheRead / 1e6, known: true}, write
}

func repriceHistoricalCall(c pricedCall, book priceBook, at time.Time, log string) pricedCall {
	if c.USD == nil {
		if bill, ok := book.verifiedCall(log, c); ok {
			return bill
		}
		if c.Identity == "rejected" || c.Identity == "different" || c.Model != "" && c.Model != c.Requested {
			return c
		}
		// The log is Codex's. It says nothing about a Claude call.
		if log != "" && !strings.HasPrefix(c.Requested, "claude-") {
			if _, err := os.Stat(log); err == nil {
				pricedAt := at
				if !c.PricedAt.IsZero() {
					pricedAt = c.PricedAt
				}
				proof := codexBill(log, c.Requested, nil, book, pricedAt)
				if proof.Identity == "rejected" || proof.Identity == "different" {
					return c
				}
			} else if !os.IsNotExist(err) {
				return c
			}
		}
	}
	return repriceCall(c, book, at)
}

func known(calls []pricedCall, book priceBook, at time.Time, log string) apiCost {
	if len(calls) == 0 {
		return apiCost{}
	}
	total := sumCosts()
	for _, c := range calls {
		c = repriceHistoricalCall(c, book, at, log)
		if c.USD == nil || c.Rate == nil || c.Rate.Basis != "api" {
			total.known = false
			continue
		}
		total = sumSpend(total, apiCost{usd: *c.USD, known: true})
	}
	return total
}

// ruleStimulus names the trigger condition a rule is valued under: each trigger
// word is its own rule, so a word that does not pay can be dropped alone.
func ruleStimulus(stimulus, word string) string {
	if stimulus == "word" && word != "" {
		return "word:" + word
	}
	return stimulus
}

// valueReport is the per-rule call file (value.json) that sub-mind statuses,
// retirement and vary read. Nothing writes it since the old estimator was
// removed: until the stage-2 learning policy writes calls, there is no file and
// every rule is unvalued.
type valueReport struct {
	Generated time.Time    `json:"generated"`
	Rules     []*ruleValue `json:"rules"`
}

type ruleValue struct {
	Agent    string      `json:"sub_mind"`
	Stimulus string      `json:"stimulus"`
	Wakes    int         `json:"wakes"`
	Utility  *[3]float64 `json:"utility_usd_per_wake"`
	Call     string      `json:"call"` // keep, retire, explore
}

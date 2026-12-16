package subconscious

import (
	"hash/fnv"
	"math/rand/v2"
	"slices"
)

// Spend: the operating cost C_r of a rule and the system's sub-mind spend S.
//
// Sub-mind spend accrues in proportion to main-agent cost at a rate unrelated
// to the cost (see estimate.go), so a comparison's mean active spend is its
// mean spend rate times the cost model's treated arm mean, in the same
// posterior draw. Spend inherits the cost's heavy right tail: a bootstrap of
// mean spend covered the true C and S in about 55% of prior-drawn data sets
// for a nominal 90%, and so did a ratio of total spend to total cost, which a
// few expensive rows dominate. Each row's rate, its spend per dollar of its
// cost, is light-tailed, so the rate is the Bayesian-bootstrap mean of the
// rows' rates, one weight vector per posterior draw, and the cost model
// carries the tail. For a truncated row with a positive cost bound, spend and
// cost stop together, so its observed rate is its full rate.
// Missing outcomes, whose cost is unobserved, are left out of the rate under
// the missing-data assumption. A rule's watching spend, which does not follow
// its cost, stays a bootstrap
// mean over the rows selected by comparisonSpend, with completion and the
// same weights. The system's spend is the rate over non-holdout rows times the
// treated mean, scaled by the non-holdout share 1 − h as the gross saving is.
//
// An unsettled target period has no rows: each draw then takes the rate and
// watching mean of one earlier period at random, which keeps between-period
// variation and exact zeros, and applies it to the treated mean the model
// predicts for the target period. An unknown cost makes the quantity, and
// every quantity built on it, unknown.
//
// Each comparison draws its weights from its own stream, seeded from the fit
// seed and its name, so one comparison's spend can be recomputed alone with
// the reported weights (the sensitivity check does so under shifts).

// spendTerms gives a comparison's spend in every draw under a delta
// adjustment ("sensitivity"): the incomplete outcomes of the untreated arm
// shifted by dA·unit dollars and of the treated arm by dB·unit. A truncated
// row's completed cost, and with it its completed watching spend, grows by its
// shift's share of its cost; its rate is unchanged, since its spend grows in
// the same proportion. In draw j
//
//	spend = scale·(W0 + dA·WA + dB·WB + R·(T + shift))
//
// where W0, WA and WB are the watching mean and its change per unit shift of
// each arm, R the mean rate, T the treated mean and shift the caller's change
// of the treated mean. With no shift it is the reported spend.
type spendTerms struct {
	scale            float64
	W0, WA, WB, R, T []float64
}

func (s spendTerms) at(j int, dA, dB, shift float64) float64 {
	return s.scale * (s.W0[j] + dA*s.WA[j] + dB*s.WB[j] + s.R[j]*(s.T[j]+shift))
}

func (s spendTerms) draws() []float64 {
	out := make([]float64, len(s.T))
	for j := range out {
		out[j] = s.at(j, 0, 0, 0)
	}
	return out
}

// spendStream is the bootstrap stream of one comparison ("" is the system).
func spendStream(seed uint64, child string) *rand.Rand {
	h := fnv.New64a()
	h.Write([]byte("spend\x00" + child))
	return rand.New(rand.NewPCG(seed, 0xc057^h.Sum64()))
}

const unknownSpend = "a spend is unknown"

// comparisonSpend builds the spend terms of one comparison: child names a
// rule, "" the system. unit is the dollar size of one unit of shift (0 when no
// shift will be applied). A non-empty reason means the spend is unknown.
func comparisonSpend(rows []clusterOutcome, d *design, o modelOptions, fit *modelFit, child string, unit float64) (spendTerms, string) {
	n, target := o.Chains*o.Draws, d.blocks[d.current()]
	rng := spendStream(o.Seed, child)
	system := child == ""
	indices := d.overall
	if !system {
		indices = d.byChild[slices.Index(d.children, child)]
	}
	periods, predict := spendSupport(rows, indices, target)
	switch {
	case system && fit.Unknown["N/gross"] != "":
		return spendTerms{}, fit.Unknown["N/gross"]
	case !system && fit.Unknown["G/"+child] != "":
		return spendTerms{}, fit.Unknown["G/"+child]
	case predict && len(periods) < 2 && system:
		return spendTerms{}, "predictive system spend needs two historical periods"
	case predict && len(periods) < 2:
		return spendTerms{}, "predictive operating spend needs two historical periods"
	case len(fit.treated[child]) != n:
		return spendTerms{}, "no treated cost draws"
	}
	completion := func(r int) ([]float64, bool) {
		if rows[r].Status != statusCensored {
			return nil, true
		}
		f := fit.completion[r]
		return f, len(f) == n
	}
	treatedRow := func(r int) bool {
		if system {
			return !rows[r].Holdout
		}
		return rows[r].Arm == armDelivered
	}
	active := func(r int) apiCost {
		if system {
			return rows[r].Spend
		}
		return apiCost{known: true, usd: rows[r].Operating.usd - rows[r].watching().usd}
	}
	where := "selected period"
	if predict {
		where = "historical source period"
	}
	var sources []spendTerms
	for _, idx := range periods {
		// The rows of the rate (treated, observed cost) and of the watching
		// mean (rule rows; none for the system), with the exclusions below.
		var used, watchRows []int
		for _, r := range idx {
			row := rows[r]
			if system {
				if !row.Holdout && !sumCosts(row.Spend).known {
					return spendTerms{}, "a system spend or source-period nonholdout mean is unknown"
				}
			} else {
				// Every delivered row's active spend must be valid, rated or
				// not: unknown stays unknown.
				if !row.watching().known || !row.Operating.known || treatedRow(r) && !sumCosts(active(r)).known {
					return spendTerms{}, "an operating cost is unknown"
				}
			}
			// An outcome cut short before any cost was observed has no cost
			// to complete its spend from. Under uninformative censoring it
			// would have gone on like the others, so the rate and the
			// watching mean are taken over the others.
			if row.Status == statusCensored && row.USD == 0 {
				continue
			}
			if !system {
				watchRows = append(watchRows, r)
			}
			if treatedRow(r) && row.Status != statusMissing && !(o.IgnoreCensoring && row.Status == statusCensored) {
				used = append(used, r)
			}
		}
		if !system && !slices.ContainsFunc(idx, treatedRow) {
			return spendTerms{}, "no delivered operating spend observations in the " + where
		}
		if len(used) == 0 {
			return spendTerms{}, "no treated spend observations with an observed cost"
		}
		type entry struct {
			spend, cost, watch float64
			factor             []float64
			treated, rated     bool
		}
		all := watchRows
		if system {
			all = used
		}
		entries := make([]entry, len(all))
		isUsed := map[int]bool{}
		for _, r := range used {
			isUsed[r] = true
		}
		for i, r := range all {
			f, ok := completion(r)
			if !ok && (isUsed[r] || !o.IgnoreSpendCensoring) {
				return spendTerms{}, "a censored outcome has no cost completion"
			}
			e := entry{factor: f, treated: treatedRow(r), rated: isUsed[r], cost: rows[r].USD}
			if e.rated {
				c := sumCosts(active(r))
				if !c.known {
					if system {
						return spendTerms{}, "a system spend or source-period nonholdout mean is unknown"
					}
					return spendTerms{}, "an operating cost is unknown"
				}
				e.spend = c.usd
			}
			if !system {
				w := sumCosts(rows[r].watching())
				if !w.known {
					return spendTerms{}, "an operating cost is unknown"
				}
				e.watch = w.usd
			}
			entries[i] = e
		}
		t := spendTerms{scale: 1, W0: make([]float64, n), WA: make([]float64, n), WB: make([]float64, n), R: make([]float64, n)}
		for j := range n {
			total, rated := 0.0, 0.0
			for _, e := range entries {
				w := rng.ExpFloat64()
				total += w
				f, censored := 1.0, e.factor != nil
				if censored {
					f = e.factor[j]
				}
				spendFactor, spendShift := f, 0.0
				if o.IgnoreSpendCensoring {
					spendFactor = 1 // recorded spend taken as complete, so a shift does not move it
				} else if censored {
					spendShift = unit / e.cost
				}
				t.W0[j] += w * spendFactor * e.watch
				if e.treated {
					t.WB[j] += w * spendShift * e.watch
				} else {
					t.WA[j] += w * spendShift * e.watch
				}
				if e.rated {
					rated += w
					t.R[j] += w * spendFactor * e.spend / (f * e.cost)
				}
			}
			t.R[j] /= rated
			if system {
				t.W0[j], t.WA[j], t.WB[j] = 0, 0, 0
			} else {
				t.W0[j] /= total
				t.WA[j] /= total
				t.WB[j] /= total
			}
		}
		sources = append(sources, t)
	}
	out := spendTerms{scale: 1, T: fit.treated[child], W0: make([]float64, n), WA: make([]float64, n), WB: make([]float64, n), R: make([]float64, n)}
	if system {
		out.scale = 1 - o.Holdout
	}
	for j := range n {
		p := sources[0]
		if predict {
			p = sources[rng.IntN(len(sources))]
		}
		out.W0[j], out.WA[j], out.WB[j], out.R[j] = p.W0[j], p.WA[j], p.WB[j], p.R[j]
	}
	return out, ""
}

// addSpend adds C_r, U_r, S and N.
func addSpend(rows []clusterOutcome, d *design, o modelOptions, fit *modelFit) {
	n := o.Chains * o.Draws
	for _, name := range d.children {
		delete(fit.Draws, "C/"+name)
		delete(fit.Draws, "U/"+name)
		delete(fit.Unknown, "C/"+name)
		delete(fit.Unknown, "U/"+name)
		terms, reason := comparisonSpend(rows, d, o, fit, name, 0)
		if reason != "" {
			fit.Unknown["C/"+name], fit.Unknown["U/"+name] = reason, reason
			continue
		}
		cost := terms.draws()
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
	terms, reason := comparisonSpend(rows, d, o, fit, "", 0)
	if reason != "" {
		fit.Unknown["S"] = reason
		if fit.Unknown["N"] == "" {
			fit.Unknown["N"] = reason
		}
		return
	}
	s := terms.draws()
	fit.Draws["S"] = s
	if g, ok := fit.Draws["N/gross"]; ok {
		net := make([]float64, n)
		for j := range net {
			net[j] = g[j] - s[j]
		}
		fit.Draws["N"] = net
	}
}

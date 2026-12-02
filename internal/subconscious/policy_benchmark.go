package subconscious

import (
	"fmt"
	"math/rand"
	"sort"
)

var policySeeds = []int64{11, 29, 47, 83, 101}

type benchmarkScenario struct {
	name                       string
	researchScale, reworkScale float64
}

var benchmarkScenarios = []benchmarkScenario{
	{"base", 1, 1},
	{"cheap research", 0.3, 1},
	{"expensive research", 2.2, 1},
	{"rare rework", 1, 0.08},
}

func cadenceProxy(f policyFeatures, protected bool) policyAction {
	if protected || f.Phase == "prompt" || f.Origin == "turns" || (f.Origin == "term" && f.Prior != "seen") {
		return actionRun
	}
	return actionSkip
}

func syntheticEpisodes(seed int64, split string, scenario benchmarkScenario) []policyEpisode {
	first, last := 0, 60
	switch split {
	case "validation":
		first, last = 60, 100
	case "test":
		first, last = 100, 140
	}
	episodes := make([]policyEpisode, 0, (last-first)*8)
	for family := first; family < last; family++ {
		rng := rand.New(rand.NewSource(seed*1000 + int64(family)))
		group := fmt.Sprintf("%d-%03d", seed, family)
		kind := rng.Intn(5)
		f := policyFeatures{Origin: "term", Phase: "prompt", Scope: policyScope("invoice reconciliation matching pair"),
			Context: "changed", Prior: "unknown", Capacity: "ready", Version: "synthetic-accounting-v1"}
		resolves, fails, unknowns, rework := 0.25, 0.12, 0.08, 0.42
		switch kind {
		case 0: // Same configured term, UI task.
			f.Scope = policyScope("layout button matching pair")
			resolves, fails, unknowns, rework = 0.80, 0, 0, 0.02
		case 1: // Repeat with a cheap main-agent verification.
			f.Phase, f.Prior, f.Context = "tool", "seen", "same"
			resolves, fails, unknowns, rework = 0.55, 0, 0, 0.08
		case 2: // Reconciliation with an informative local record.
			f.Phase, f.Origin, f.Context = "tool", "turns", "unknown"
			resolves, fails, unknowns, rework = 0.74, 0.24, 0.10, 0.47
		case 4: // High-risk correction, retained for every policy.
			f.Scope, f.Context = "unknown", "unknown"
		}
		protected := kind == 4
		research := (0.10 + 0.16*rng.Float64()) * scenario.researchScale
		for i := 0; i < 8; i++ {
			e := policyEpisode{family: group, id: fmt.Sprintf("%s-%d", group, i), features: f,
				protected: protected, researchQuote: research, localPrice: 0.013 + 0.012*rng.Float64(), budget: 0.60}
			e.incumbent = cadenceProxy(f, protected)
			if rng.Float64() < 0.04 {
				e.features.Capacity = "busy"
			}
			if rng.Float64() < 0.08 {
				e.budget = research + e.localPrice/2
			}
			e.run = policyOutcome{policyCost{Research: research, Verify: 0.015 + 0.014*rng.Float64()}, qualityCorrect}
			e.skip = policyOutcome{policyCost{Verify: 0.009 + 0.013*rng.Float64()}, qualityCorrect}
			e.stop = policyOutcome{policyCost{Verify: 0.009 + 0.010*rng.Float64()}, qualityCorrect}
			draw := rng.Float64()
			switch {
			case draw < fails:
				e.skip.quality = qualityFailed
			case draw < fails+unknowns:
				e.skip.quality = qualityUnknown
			}
			repairDraw, repairPrice := rng.Float64(), 0.09+0.25*rng.Float64()
			if repairDraw < rework*scenario.reworkScale && e.skip.quality == qualityCorrect {
				e.skip.cost.Rework = repairPrice
			}
			signal := rng.Float64()
			e.localResult = localUnresolved
			switch {
			case signal < resolves:
				e.localResult = localResolved
			case signal < resolves+0.12:
				e.localResult = localUnknown
			}
			episodes = append(episodes, e)
		}
	}
	return episodes
}

type policyConfig struct {
	Kind        string  `json:"kind"`
	Exploration float64 `json:"exploration"`
	Prior       float64 `json:"prior_pairs,omitempty"`
	Alpha       float64 `json:"learning_rate,omitempty"`
}

var (
	proxyConfig  = policyConfig{Kind: "incumbent-cadence-proxy"}
	skipConfig   = policyConfig{Kind: "always-skip-when-feasible"}
	runConfig    = policyConfig{Kind: "always-run-when-feasible"}
	shadowConfig = policyConfig{Kind: shadowPolicyVersion}
)

type policyChooser func(policyState, policyAction, float64) policyAction

func (c policyConfig) fit(train []policyEpisode, seed int64) policyChooser {
	switch c.Kind {
	case "bandit":
		b := trainBandit(train, c.Prior)
		return func(state policyState, incumbent policyAction, draw float64) policyAction {
			if state.allows(actionSkip) && draw < b.distribution(state.features, incumbent, c.Exploration)[actionSkip] {
				return actionSkip
			}
			return actionRun
		}
	case "q":
		q := trainQ(train, c.Alpha, c.Exploration, rand.New(rand.NewSource(seed+20000)))
		return func(state policyState, incumbent policyAction, _ float64) policyAction {
			return q.choose(state, incumbent, 0, nil)
		}
	case skipConfig.Kind:
		return func(state policyState, _ policyAction, _ float64) policyAction {
			if state.allows(actionSkip) {
				return actionSkip
			}
			return actionRun
		}
	case runConfig.Kind:
		return func(policyState, policyAction, float64) policyAction { return actionRun }
	case shadowConfig.Kind:
		return func(state policyState, incumbent policyAction, draw float64) policyAction {
			if state.allows(actionSkip) && draw < accountingShadowDistribution(state.features, incumbent)[actionSkip] {
				return actionSkip
			}
			return actionRun
		}
	default:
		return func(_ policyState, incumbent policyAction, _ float64) policyAction { return incumbent }
	}
}

type policyTrial struct {
	available bool
	path      [2]policyAction
	outcome   policyOutcome
}

func evaluatePolicy(episodes []policyEpisode, choose policyChooser, seed int64) []policyTrial {
	rng := rand.New(rand.NewSource(seed + 10000))
	trials := make([]policyTrial, len(episodes))
	for i, e := range episodes {
		draw := rng.Float64() // Same draw for each episode across every comparison.
		env := newPolicyEnv(e)
		trial := &trials[i]
		trial.available = env.state().allows(actionRun)
		if !trial.available {
			continue
		}
		for step := range trial.path {
			arm := choose(env.state(), e.incumbent, draw)
			result := env.step(arm)
			if !result.accepted {
				break
			}
			trial.path[step] = arm
			if result.terminal {
				trial.outcome.quality = result.quality
				break
			}
		}
		trial.outcome.cost = env.spent
	}
	return trials
}

type policyMetrics struct {
	Eligible    int                  `json:"eligible"`
	Unavailable int                  `json:"unavailable"`
	Correct     int                  `json:"correct"`
	Failed      int                  `json:"failed"`
	Unknown     int                  `json:"unknown"`
	Completed   int                  `json:"completed_and_priced"`
	Actions     map[policyAction]int `json:"actions"`
	Spend       policyCost           `json:"spend_per_100_eligible"`
	Total       float64              `json:"total_usd_per_100_eligible"`
}

func summarizePolicy(trials [][]policyTrial) policyMetrics {
	m := policyMetrics{Actions: map[policyAction]int{}}
	for _, panel := range trials {
		for _, trial := range panel {
			if !trial.available {
				m.Unavailable++
				continue
			}
			m.Eligible++
			m.Spend.add(trial.outcome.cost)
			for _, arm := range trial.path {
				if arm != "" {
					m.Actions[arm]++
				}
			}
			if trial.outcome.quality != "" {
				m.Completed++
			}
			switch trial.outcome.quality {
			case qualityCorrect:
				m.Correct++
			case qualityFailed:
				m.Failed++
			default:
				m.Unknown++
			}
		}
	}
	if m.Eligible > 0 {
		m.Spend = m.Spend.per100(m.Eligible)
		m.Total = m.Spend.total()
	}
	return m
}

type pairedScore struct {
	Saved   float64    `json:"saved_usd_per_100_eligible"`
	CI95    [2]float64 `json:"bootstrap_95_ci"`
	PerSeed []float64  `json:"saved_per_seed"`
}

type costBlock struct {
	n     int
	saved float64
}

func (b *costBlock) add(other costBlock) { b.n += other.n; b.saved += other.saved }

func (b costBlock) per100() float64 { return b.saved * 100 / float64(b.n) }

func scorePairs(rows [][]policyEpisode, candidate, control [][]policyTrial) *pairedScore {
	var total costBlock
	var score pairedScore
	blocks := make([][]costBlock, len(rows))
	for seed, panel := range rows {
		var seedTotal costBlock
		var lastFamily string
		for i, e := range panel {
			a, b := candidate[seed][i], control[seed][i]
			if !a.available && !b.available {
				continue
			}
			// A single failed, unknown or incomplete arm vetoes the dollar ranking.
			if !a.available || !b.available || a.outcome.quality != qualityCorrect || b.outcome.quality != qualityCorrect {
				return nil
			}
			if len(blocks[seed]) == 0 || e.family != lastFamily {
				blocks[seed] = append(blocks[seed], costBlock{})
				lastFamily = e.family
			}
			d := costBlock{1, b.outcome.cost.total() - a.outcome.cost.total()}
			blocks[seed][len(blocks[seed])-1].add(d)
			seedTotal.add(d)
		}
		if seedTotal.n == 0 {
			return nil
		}
		total.add(seedTotal)
		score.PerSeed = append(score.PerSeed, seedTotal.per100())
	}
	score.Saved = total.per100()
	rng := rand.New(rand.NewSource(812))
	var samples [1000]float64
	for i := range samples {
		var sample costBlock
		for range blocks {
			seed := blocks[rng.Intn(len(blocks))]
			for range seed {
				sample.add(seed[rng.Intn(len(seed))])
			}
		}
		samples[i] = sample.per100()
	}
	sort.Float64s(samples[:])
	score.CI95 = [2]float64{samples[25], samples[975]}
	return &score
}

type policyRanking struct {
	Config  policyConfig  `json:"configuration"`
	Metrics policyMetrics `json:"metrics"`
	Score   *pairedScore  `json:"versus_incumbent"`
}

type policyComparison struct {
	Scenario   string         `json:"scenario"`
	Winner     *policyRanking `json:"validation_choice,omitempty"`
	Incumbent  policyRanking  `json:"incumbent"`
	AlwaysRun  policyRanking  `json:"always_run"`
	AlwaysSkip policyRanking  `json:"always_skip"`
	VersusRun  *pairedScore   `json:"choice_versus_always_run"`
	VersusSkip *pairedScore   `json:"choice_versus_always_skip"`
}

type benchmarkReport struct {
	Evidence   string             `json:"evidence"`
	Seeds      []int64            `json:"seeds"`
	Validation []policyRanking    `json:"validation_ranking"`
	Baselines  []policyRanking    `json:"validation_baselines"`
	Selected   *policyConfig      `json:"validation_choice"`
	Confirmed  bool               `json:"supported_on_test_vs_incumbent"`
	Test       []policyComparison `json:"test,omitempty"`
	Conclusion string             `json:"conclusion"`
}

func policyPanels(split string, scenario benchmarkScenario) [][]policyEpisode {
	panels := make([][]policyEpisode, len(policySeeds))
	for i, seed := range policySeeds {
		panels[i] = syntheticEpisodes(seed, split, scenario)
	}
	return panels
}

func runModels(rows [][]policyEpisode, models []policyChooser) [][]policyTrial {
	trials := make([][]policyTrial, len(rows))
	for i, seed := range policySeeds {
		trials[i] = evaluatePolicy(rows[i], models[i], seed)
	}
	return trials
}

func policyBenchmark() benchmarkReport {
	r := benchmarkReport{Evidence: "synthetic accounting simulation; assumed USD prices and outcomes", Seeds: policySeeds,
		Conclusion: "No configuration has supported validation savings at equal verified correctness."}
	train := policyPanels("train", benchmarkScenarios[0])
	validation := policyPanels("validation", benchmarkScenarios[0])
	fit := func(c policyConfig) []policyChooser {
		models := make([]policyChooser, len(policySeeds))
		for i, seed := range policySeeds {
			models[i] = c.fit(train[i], seed)
		}
		return models
	}
	proxy, alwaysRun, alwaysSkip := fit(proxyConfig), fit(runConfig), fit(skipConfig)
	rank := func(c policyConfig, rows [][]policyEpisode, trials, control [][]policyTrial) policyRanking {
		return policyRanking{c, summarizePolicy(trials), scorePairs(rows, trials, control)}
	}
	control := runModels(validation, proxy)
	r.Baselines = []policyRanking{
		rank(proxyConfig, validation, control, control),
		rank(runConfig, validation, runModels(validation, alwaysRun), control),
		rank(skipConfig, validation, runModels(validation, alwaysSkip), control),
	}
	configs := []policyConfig{shadowConfig}
	for _, p := range []float64{0, 32} {
		for _, exploration := range []float64{0, 0.1} {
			configs = append(configs, policyConfig{Kind: "bandit", Exploration: exploration, Prior: p})
		}
	}
	for _, alpha := range []float64{0.12, 0.4} {
		for _, exploration := range []float64{0.15, 0.35} {
			configs = append(configs, policyConfig{Kind: "q", Exploration: exploration, Alpha: alpha})
		}
	}
	var selected []policyChooser
	var bestSaved float64
	for _, c := range configs {
		models := fit(c)
		entry := rank(c, validation, runModels(validation, models), control)
		r.Validation = append(r.Validation, entry)
		if entry.Score != nil && entry.Score.CI95[0] > 0 && entry.Score.Saved > bestSaved {
			r.Selected = &entry.Config
			selected = models
			bestSaved = entry.Score.Saved
		}
	}
	sort.SliceStable(r.Validation, func(i, j int) bool {
		a, b := r.Validation[i].Score, r.Validation[j].Score
		return a != nil && (b == nil || a.Saved > b.Saved)
	})
	if r.Selected == nil {
		// Still show baseline test comparisons when there is no supported candidate.
		rows := policyPanels("test", benchmarkScenarios[0])
		ctrl := runModels(rows, proxy)
		r.Test = []policyComparison{{Scenario: "base", Incumbent: rank(proxyConfig, rows, ctrl, ctrl),
			AlwaysRun:  rank(runConfig, rows, runModels(rows, alwaysRun), ctrl),
			AlwaysSkip: rank(skipConfig, rows, runModels(rows, alwaysSkip), ctrl)}}
		return r
	}
	for _, scenario := range benchmarkScenarios {
		rows := policyPanels("test", scenario)
		ctrl, winner := runModels(rows, proxy), runModels(rows, selected)
		run, skip := runModels(rows, alwaysRun), runModels(rows, alwaysSkip)
		winnerRank := rank(*r.Selected, rows, winner, ctrl)
		r.Test = append(r.Test, policyComparison{scenario.name, &winnerRank,
			rank(proxyConfig, rows, ctrl, ctrl), rank(runConfig, rows, run, ctrl), rank(skipConfig, rows, skip, ctrl),
			scorePairs(rows, winner, run), scorePairs(rows, winner, skip)})
	}
	score := r.Test[0].Winner.Score
	r.Confirmed = score != nil && score.CI95[0] > 0
	r.Conclusion = "The validation choice has no supported savings at equal verified correctness on the test split."
	if r.Confirmed {
		r.Conclusion = "The validation choice beats the incumbent proxy on the synthetic test split at equal verified correctness."
	}
	return r
}

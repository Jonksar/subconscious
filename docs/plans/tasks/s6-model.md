# S6. The model

Branch `feat/model`. Plan section "S6"; design sections "Inference", "Missing Data", "Rule
Effect", "Utility", "System", "Outcome" (acceptance guard priors). New files only: `model.go`,
`sampler.go`, `simulate.go` and their tests. Nothing calls this code yet.

## Input

```go
type clusterOutcome struct { // one row per settled outcome
    Cluster, Workspace string
    Period    int
    Holdout   bool
    Agent, Stimulus string  // empty for system outcomes
    Arm       string        // "delivered", "withheld"; empty for system outcomes
    Status    string        // "complete", "censored" (USD is a lower bound), "missing"
    USD       float64       // main-agent cost in the window
    Operating, Spend apiCost // known flag false = unknown
    Accepted, Tasks int     // acceptance outcome; Tasks 0 = missing
    Features  []float64
}
```

Adjust the shape as needed, but keep it one flat row per outcome so settlement (S5) can fill it.

## Model, stage 1

- Unit: the cluster. Outcomes a cluster gives to several rules share a cluster term. Clusters in
  the same workspace and period share a term.
- Cost: `log(USD)` has location = period effect + sub-mind and rule baseline + cluster term +
  workspace-period term + features·beta − (delivered ? effect[rule, period] : 0). Rule effects per
  period are drawn around the rule's long-run effect; rule long-run effects around their
  sub-mind's; sub-minds around the population. Likelihood: normal on the log scale, with a positive
  finite standard deviation $\sigma_a$ per arm, hence log-normal dollar cost. A censored row
  contributes the log-normal survival function at its dollar value. A missing row contributes
  nothing.
- $G_r$ is the difference of arm *means* in dollars, computed per draw from the fitted
  distribution: conditional on finite fitted effects and features, each arm mean is
  $\exp(\mu_a + \sigma_a^2/2)$, not its median $\exp(\mu_a)$. $U_r = G_r - C_r$ with $C_r$ the mean
  operating cost per eligible cluster and its uncertainty; an unknown operating cost makes $U_r$
  unknown. $N = (1-h)(\bar Y_{holdout} - \bar Y_{non-holdout}) - \bar S$ from the system rows.
- Acceptance: hierarchical logistic on accepted/tasks per cohort, with two priors on the delivery
  effect: neutral (centred on zero) and sceptical (centred on a harm equal to the margin).
- Priors weakly informative and centred on no effect. Put every prior scale in one struct with the
  defaults documented.
- Output: named posterior draws plus `summary(name) (mean, lo, hi float64, known bool)` and
  `probability(name, threshold)`.

## Sampler

Hamiltonian Monte Carlo (NUTS or fixed-length with dual-averaging step size and diagonal mass
adaptation) with hand-written gradients, on `gonum` only. Seeded: the same data and seed give
byte-identical draws. Four chains. A fit with any divergence after warm-up, or R-hat above 1.01
for a reported quantity, returns an error, and callers treat a failed fit as unknown. Record the
seed and a SHA-256 of the input rows in the result.

If the Pure-Go sampler cannot meet the tests below, use Stan as a development-time reference for
the same log-normal likelihood with censoring. Keep the same interface and do not weaken the
tests; a fit that fails them stays unknown.

## Simulator

`simulate(params, seed) []clusterOutcome`: clusters over periods and workspaces, holdout with
probability h, per-rule eligibility rates, arms with probability p, heavy-tailed costs, an effect
injected as a shift or into the tail only, censoring and missingness at given rates, optionally
arm-dependent. The checks slice reuses it.

## Acceptance tests

- Gradients match finite differences for every parameter block.
- Arm dollar means match $\exp(\mu_a + \sigma_a^2/2)$, including unequal arm variances.
- Simulation-based calibration: over at least 200 prior draws, the rank of the true $G_r$, $N$ and
  acceptance effect among posterior draws is uniform (chi-square at 1%).
- A known effect is recovered when injected as a shift and when injected into the top decile only.
- 90% intervals for $G_r$ cover the truth in 86% to 94% of 500 simulated data sets.
- With zero true effect and small evidence, the posterior for $G_r$ stays centred on zero.
- Censored rows: dropping them biases the estimate in the simulator's known direction, modelling
  them does not.
- An unknown operating cost gives an unknown $U_r$ and a known $G_r$.
- Same seed, same draws.

Long statistical tests go behind `testing.Short()` and a build tag is not needed; `make test`
must stay under two minutes, so run the heavy ones with reduced sizes by default and at full size
when `SUBCONSCIOUS_SLOW_TESTS=1`. Report the full-size results.

## Live check (run by the orchestrator)

A simulated deployment of 500 clusters and 38 rules fits in under five minutes on an M-series Mac;
report the smallest $G_r$ and $N$ distinguishable from zero at that size.

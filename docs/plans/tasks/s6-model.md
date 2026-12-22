# S6. The model

Original worker brief for `feat/model`. The current implementation, module layout and calibration
criteria are maintained in [S6](../goal-delivery.md#s6-the-model) and
[Abstract modules](../goal-delivery.md#abstract-modules). Design sections "Inference", "Missing
Data", "Rule Effect", "Utility", "System" and "Outcome" define the model and acceptance guard priors.

## Input

The current input contract and settlement prerequisites are maintained in
[S6](../goal-delivery.md#s6-the-model).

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
byte-identical draws. Production settings and diagnostic gates follow
[S6](../goal-delivery.md#s6-the-model); callers treat a failed fit as unknown. Record the seed and
a SHA-256 of the input rows in the result.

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
- Simulation-based calibration and coverage follow [S6](../goal-delivery.md#s6-the-model), which
  distinguishes model-prior quantities from bootstrapped spend and utility.
- A known effect is recovered when injected as a shift and when injected into the top decile only.
- 90% intervals for $G_r$ cover the truth in 86% to 94% of 500 simulated data sets.
- Limited cost evidence follows the [support requirements](../goal-delivery.md#s6-the-model).
- Censored rows: dropping them biases the estimate in the simulator's known direction, modelling
  them does not.
- An unknown operating cost gives an unknown $U_r$ and a known $G_r$.
- Same seed, same draws.

`make test` runs reduced statistical sizes and skips simulation-based calibration; `make test-slow`
(`SUBCONSCIOUS_SLOW_TESTS=1`) runs the full-size checks, except the replay test named in
[CONTRIBUTING](../../../CONTRIBUTING.md). Report the full-size results.

## Live check (run by the orchestrator)

Use the deployment size and fit-time limit in [S6](../goal-delivery.md#s6-the-model); report the
smallest $G_r$ and $N$ distinguishable from zero at that size.

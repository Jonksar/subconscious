# S7 and S8. The checks

Branch `feat/checks`, from `feat/trusted-estimate` (has S1, S2, S3, S5, S6). Plan sections
"Abstract modules" (incl. "Library review"), "S7", "S8", "Starting values", "Orchestrator
acceptance" (C1 to C3); design sections "Outcome" (guards), "Missing Data" (guards),
"Trusting the Estimate", "Inference". New files only, plus additive calls into `estimate.go`.

Build generic modules first, then one adapter. Executable reference and group-label invariance
tests verify domain-neutral behavior. `make lint`, also run by `make test`, executes
`scripts/lint-statistical-domain.sh` and rejects product vocabulary in all eleven generic
statistical modules listed there.

## Generic modules

- `guard.go`: region of practical equivalence. `equivalence(draws []float64, lo, hi, prob
  float64) verdict` with verdicts `passed`, `failed`, `notShown`; one-sided
  `nonInferior(draws, margin, prob)`. A guard never passes for lack of evidence: with wide draws
  the result is `notShown`. Reference: Kruschke's ROPE; reproduce numbers from `bayestestR::rope`
  on a pinned draw vector (compute the expected values by the definition and state them).
- `audit.go`: sample-ratio audit by exact binomial (two arms) and chi-square (gonum
  `stat.ChiSquare`, `distuv.ChiSquared`); balance of a covariate between arms by permutation of
  whole units (seeded); Kish effective sample size; share of total held by the top k units.
- `sensitivity.go`: delta adjustment / tipping point. Given a function that refits or reweights
  the contrast under per-arm shifts (deltaA, deltaB) applied to missing and censored rows,
  search the smallest shift norm that flips a decision; return it and the direction. Reference:
  the `mice` delta-adjustment workflow.
- `power.go`: minimum detectable effect by simulation through a supplied simulator, and the
  smallest difference an equivalence guard can rule out. The adapter computes detectable
  relative change in log-normal arm means with uncertainty in each arm's location and scale.
- `calibrate.go`: (a) A/A: repeatedly split one arm's units at random (seeded) and collect the
  contrast posteriors; pass when their centres are centred on zero and intervals cover zero at
  the stated rate; (b) operating characteristics: replay a supplied sequential decision rule
  period by period on A/A splits and on splits with a known injected effect (shift and tail),
  resampling whole strata (cluster bootstrap), and report wrong-keep and wrong-retire rates and
  interval coverage; (c) residual intraclass correlation within a stratum from the fitted
  variance terms. Reuse `simulate.go`; ranks and uniformity as in the R `SBC` package.

Each module's tests include a case that must fail (C1).

## Adapter: `checks.go`

`runChecks(outcomes []clusterOutcome, rows []ledgerRow, settings) []checkResult`, one result per
row of the design's "Trusting the Estimate" table: name, scope (system or a rule), status
(`pass`, `fail`, `not shown`), the evidence numbers, and the decisions it blocks. Thresholds
from "Starting values". Specifically: assignment audit per period (holdout and arm shares vs
recorded probabilities); placebo (`pre_usd` between arms); cluster size (top-cluster share,
effective sample, unmeasured spend share from reconciliation); censored and missing shares;
arm balance of truncation, missingness and unanswered outcomes; later-work, cohort-agreement and acceptance guards; sensitivity; balance
A/A; calibration; power; workspace dependence. Audit pooling, blocking scope and deployment
scoping follow the design's [Trusting the Estimate](../../design/goal.md#trusting-the-estimate).

`trusted(result set, quantity) (bool, blockedBy []string)`: a number is trusted only when every
check that blocks it passed. With too little data every model-based check is `not shown`, never
`pass`.

Calibration is slow: the adapter takes a budget (replicates, draws) and records seed, inputs
hash and settings in the result so it can be rerun (C3). `subconscious estimate --checks` prints
the results as a table and JSON; the full report is S9.

## Acceptance tests

- Per generic module: reference numbers reproduced; one must-fail case.
- Simulated deployment with no effect: all checks pass or `not shown`, none `fail`, and no
  quantity is `trusted` when clusters are few.
- Injected faults each trip exactly the named check: unequal arm shares (audit), pre-period
  imbalance (placebo), one dominant cluster (cluster size), truncation in one arm only (arm
  balance), fewer later tasks in the delivered arm (later work), lower acceptance (acceptance
  guard shown harmful), excessive residual correlation (workspace dependence).
- A single workspace scopes the estimate to the deployment, as defined in the design; the
  workspace check still needs the fitted model.
- Calibration on the simulator meets the 5% wrong-keep and wrong-retire targets with the stage 2
  thresholds (keep 0.90, retire 0.95) and reports coverage.
- Same seed, same results.

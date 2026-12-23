# Delivering the goal design

Implementation plan for [the target design](../design/goal.md). [status.md](../design/status.md)
records what the code does today. Section names in quotes below are sections of the design.

Written 2026-12-07 against `master` at `bc4ad3c`. All code is in the one Go package
`internal/subconscious`; file and line references are to that commit.

## Stages

| Stage | Contents | Detail here |
|---|---|---|
| 1 | Host contract, clusters, holdout, two arms at full wake share, cost boundary, outcomes, the model, the checks, the report | Full |
| 2 | Calls, withholding policy, exploration budget, retirement sequencing, the note clock | Outline |
| 3 | Wake-share levels | Outline |
| 4 | Variants, the underpowered regime, probes | Outline |

Stage 1 ends when `subconscious estimate` prints $G_r$, $C_r$, $U_r$ and $N$ with posteriors and
the pass or fail of every check in "Trusting the Estimate", from live clusters. Nothing in stage 1
acts on the estimate. The learning that acts today on the old estimate is switched off in slice S4,
so the experiment runs under fixed settings while evidence accumulates.

The first live estimate cannot exist before the first clusters close: 8 days after S4 is installed
(admission period plus horizon, see [Starting values](#starting-values)). The slices after S4 are
built and tested against fixtures and simulation meanwhile.

## What exists, what changes, what is new

| Design section | Today | Stage 1 |
|---|---|---|
| Main Agent | `scanSession` (`value.go:172`) reads `~/.claude/projects/*/*.jsonl`, skips `isSidechain` lines, never opens `<session>/subagents/agent-*.jsonl`. `priceStep` (`value.go:128`) prices a step at its own `message.model`. No price row for `gpt-6.2-sol`, so 21 of 75 note-receiving sessions are unknown | **Change** (S1): read subagent transcripts and count their steps as main-agent spend; report the unpriced share per model. A model without a verified row stays unknown |
| Task, host contract | Nothing. Hooks capture `session_id`, `cwd`, `transcript_path` and no git state (`hooks.go:33`) | **New** (S2): `contract.go`, see [Host contract](#host-contract-on-the-coding-host) |
| Cluster | Nothing. The unit is the note | **New** (S3): `cluster.go`. Live state in small files the hook reads; the same rules replayed offline from the ledger as an audit |
| Sub-mind | `agent` (`agents.go`), research in `worker.go`. Research reads Hindsight (`recall`, `worker.go:70`) and writes only under the state directory | **Keep.** S4 adds a test that a withheld run leaves nothing outside the state directory |
| Stimulus, Rule | Rule key `agent\x00stimulus` (`value.go:560`), stimuli `prompt`, `word:<term>`, `turns` (`hooks.go:242-266`) | **Keep** the key. **New** (S4): eligibility is the first occurrence of the stimulus in a cluster, logged as `rule_eligible` |
| Note | `noteRecord` (`hooks.go:436`), with an `action` field that instructs | **Keep** in stage 1. Removing `action` changes what is delivered and belongs with templates in the follow-up tasks |
| Binding | `binding.go`, cost charged to the waking job | **Change** (S4): withheld-arm notes are never bound. (S5): binder cost is split over the rules whose notes it handled |
| Hook | `hook prompt`, `hook tool`. No ledger read, no model call, no wait on the hook path; it does take a blocking `flock` and reads `rules.json` (`value.go:831`) | **Change** (S2-S4): add `hook session` for context starts and resets. Hooks keep reading only small state files |
| Judge | `followup.go`, `checkin.go`; judges delivered and withheld notes | **Change** (S4): stop judging withheld notes. Sampling by a recorded draw and the note clock are stage 2 |
| Ledger | `ledger.jsonl`, `ledgerRow` (`state.go:289`) | **Change:** new events, see [Ledger events](#ledger-events). Append-only stays |
| Assignment | Per note, `sha256(job) < 0.5 × need` (`value.go:799-816`); `withhold_p` re-read after the draw | **Replace** (S4): `assign.go`. Holdout per cluster, arm per rule per cluster, recorded seeds and probabilities |
| Outcome, Cost Boundary, Missing Data | 30-minute discard window after a note (`session.after`, `value.go:288`); `apiCost{usd, known}` carries unknown | **Replace** (S5): `settle.go`, `outcome.go`. `apiCost` is reused |
| Inference | IPW difference with a bootstrap, seed 1 (`value.go:322-351, 701-719`); Beta shrinkage | **Replace** (S6): `multilevel.go`, `logistic.go`, `sampler.go` |
| Evidence and Change | `learn` every 6 hours over 7 days (`value.go:864`) | **New** (S4): assignment periods, `period.go`. (S5): settlement started by hooks |
| Trusting the Estimate | Nothing | **New** (S7, S8): `checks.go` |
| Learning Policy | `learn` sets wake shares and need (`rules.json`); `mindStatuses` retires (`persistence.go:40`); `vary` runs after every refresh (`value.go:856`) | **Switch off** in S4. Rebuilt in stages 2 to 4 |
| Switch | `SUBCONSCIOUS_WITHHOLD`, `SUBCONSCIOUS_VARY`, the `off` file | **Replace** (S4) with `SUBCONSCIOUS_LEARNING=0` |
| The Learning Loop | Valuation from the detached worker | **Change** (S5): settlement clock. Note clock is stage 2 |
| Dashboard and CLI | `subconscious value`, dashboard reads `value.json` | **Replace** (S9): `subconscious estimate`; `value.go`'s estimator is deleted |

`utility.go` (hand-recorded decision evidence), `inventor.go` (off unless configured) and `tune.go`
(manual) are untouched in stage 1. The inventor's own trigger, `queueInventor`, stays as it is.

## Host contract on the coding host

The coding host is Claude Code. Its transcript lines carry `sessionId`, `cwd`, `gitBranch`,
`isSidechain`, `agentId`, `timestamp`, `message.model` and `message.usage`, written as each step
happens, and a `system` line with `subtype: compact_boundary` at each compaction. Hooks add the
events the experiment must act on at once.

| Field | Source | Notes |
|---|---|---|
| Start | `task_started`, written by the hook at the first step it sees on a task | Start uncertainty and pre-contract work follow [Task](../design/goal.md#task) |
| Membership | Recorded task sightings and each step's own transcript fields, main and subagent alike | Current key derivation and settlement attribution follow [Sessions, segments and tasks](../how-it-works.md#sessions-segments-and-tasks) |
| Contexts | Context = `sessionId`; subagent steps belong to the parent session's context. Segment boundaries: `SessionStart` hook (`source` = `startup`, `resume`, `clear`, `compact`) and `compact_boundary` lines | `hook session` is new and is installed by `install.sh` / `install.ps1` |
| Acceptance | `acceptance_checked`, written by settlement: the branch is merged into its base, squash-aware. GitHub PR merge metadata via `gh` when available | Absent or unavailable PR metadata leaves acceptance missing for the time it does not cover. Context tasks inherit acceptance as defined in [Task](../design/goal.md#task) |
| Workspace | Realpath of the git common directory, so worktrees of one repository share a workspace. `SUBCONSCIOUS_WORKSPACE_GROUP` joins repositories that share persistent memory | Outside git: the working directory. Grouping affects dependence only, never task identity |
| Features | Known at cluster start: main-agent model, workspace, task kind (branch or context), number of tasks open | The model works without them |

The hook reads the branch from `.git/HEAD` by walking up from `cwd` and following a worktree's
`gitdir` and `commondir` files. It runs no subprocess.

Subagent `PostToolUse` events return early today (`hooks.go:106`). From S2 they record task
sightings first and still start no research.

Hosts other than Claude Code are a design open question and are not planned here.

## Ledger events

Fixed here so slices S5 to S8 can be built against fixtures while S2 to S4 ship. Every row has
`event` and `at`. Existing events gain `cluster` where they occur inside one.

| Event | Fields | Writer |
|---|---|---|
| `segment_started` | `session`, `segment`, `cause`, `model` | hook |
| `task_started` | `task`, `kind`, `workspace`, `repo`, `branch`, `base`, `head`, `session` | hook |
| `task_seen` | `task`, `session`, `segment`, `cluster` (first step of a task in a segment) | hook |
| `cluster_started` | `cluster`, `session`, `segment`, `period`, `holdout`, `holdout_p`, `draw`, `tasks` (open at start), `workspace`, `features` | hook |
| `cluster_joined` | `cluster`, `session`, `segment` | hook |
| `task_admitted` | `cluster`, `task`, `group` (`open` or `started`) | hook |
| `rule_eligible` | `cluster`, `agent`, `stimulus`, `task`, `period`, `arm`, `withhold_p`, `draw`, `level` (`full`), `watched` (`true`), `cohort` | hook |
| `cluster_collided` | `clusters`, `session`, `segment` | hook |
| `cluster_closed` | `cluster`, `reason` (`complete`, `collision`) | hook or settlement |
| `period_started` | `period`, `seed`, `series`, `settings` | settlement |
| `learning_switched` | `on` | hook |
| `acceptance_checked` | `task`, `accepted`, `accepted_at`, `covered_from`, `covered_to`, `source` | settlement |
| `outcome_settled` | `kind`, `cluster`, `agent`, `stimulus`, `logic`, `window`, `status` (`complete`, `censored`, `missing`), `usd`, `cohort_usd`, `pre_usd`, `later_tasks`, `accepted`, `tasks`, `operating_usd`, `learning_usd`, `spend_usd`, `reason`, `window_steps`, `inputs` | settlement |
| `outcome_unanswered` | `kind`, `cluster`, `agent`, `stimulus`, `window` | settlement |

For branch tasks, `task_started.repo` is the canonical git common directory used in the task key;
`workspace` is the dependence group and may span several repositories.

`level` and `watched` are constants in stage 1. They are recorded now so later stages add values,
not fields.

**Draws.** A period's `seed` is 32 random bytes, recorded in `period_started` and in
`experiment.json`. A draw is `HMAC-SHA256(seed, cluster | agent | stimulus)` read as a number in
[0, 1); `draw` records it. The same logs reproduce every assignment.

**State files the hook reads**, all under the state lock: `experiment.json` (period, seed,
settings, switch), `contexts/<session>.json` (segment, cluster, holdout, arms drawn, admission and
window ends), `tasks/<key>.json` (owning cluster, open or accepted). The hook never reads
`ledger.jsonl`.

## Slices

Each slice is one worktree, one worker task file in [tasks/](tasks), one gate, one PR.

| Slice | Delivers | Needs | Parallel with |
|---|---|---|---|
| S0 | This plan and the design documents | — | all |
| S1 | Subagent steps priced; unpriced share per model | — | S2, S6 |
| S2 | Host contract events, observe only | — | S1, S6 |
| S3 | Clusters live in the hook, observe only | S2 | S1, S6 |
| S4 | Assignment, periods, the switch; old learning off | S3 | S5, S6 |
| S5 | Settlement: outcomes, cost boundary, truncation, missing | S1, S3 | S4, S6 |
| S6 | The model and its sampler, on simulated data | — | S1 to S5 |
| S7 | Checks observed directly | S5 | S8 |
| S8 | Model-based checks and guards | S5, S6 | S7 |
| S9 | `subconscious estimate`, dashboard, old estimator deleted | S7, S8 | — |

S1, S2 and S6 start at once. S2 → S3 → S4 is the critical path, since evidence starts only when S4
is installed. S5 touches `settle.go` and `outcome.go` only and S4 touches the hook path, so they do
not share files.

Every slice's gate runs `make test`. "Live check" is what is driven on this machine before the PR,
with the gated build installed to `~/.local/bin` and a real Claude Code session.

### S1. Price all main-agent steps

This slice describes the earlier `value` command. S9 replaced it; use
[`subconscious estimate`](../inventor-utility.md#rule-value) for the current report.

- `scanSession` also reads `<project>/<session>/subagents/agent-*.jsonl` and attributes those steps
  to the parent session. Each step keeps its own `cwd`, `gitBranch`, `agentId` and model.
- Extract transcript reading from `value.go` into `transcript.go` as `readSteps(root, from, to)`,
  returning priced steps with context, task-key inputs and timestamps. S5 uses it.
- `subconscious value` prints, per model, steps and the share with unknown cost.
- No price is guessed. A `gpt-6.2-sol` row is added to the owner's price card only from the
  provider's published rates, outside the repository.

Acceptance tests: a session with a subagent file prices both; a step on a model without a row
makes that step unknown and is counted in the model's unknown share; a `<synthetic>` line and a
duplicate `message.id` are still skipped; compaction lines are returned as boundaries.

Live check: `subconscious value 7` on the live state lists every model seen with its unknown share,
and total priced spend rises by the subagent spend.

### S2. Host contract events

- `contract.go`: `taskKey`, `workspaceOf`, `gitHead` (no subprocess), `hook session`.
- Hooks write `segment_started`, `task_started` and `task_seen`. Subagent tool events record
  sightings and return.
- Installers add the `SessionStart` hook.
- `subconscious experiment show` prints a session's segments and tasks from the ledger.
- No behaviour changes: research, delivery and withholding run as before.

Acceptance tests: branch read through a worktree `.git` file; one repository's checkouts give the
same branch task key, but two repositories with the same branch name in one workspace group give
distinct keys; default branch and non-git map to a context task; a `compact` session event opens
segment 2; a task first seen in a second context in its linked worktree gets
one `task_started` and two `task_seen`; the hook test asserts no ledger read and no process wait.

Live check: a Claude Code session in a worktree branch, one `/compact`, one subagent call;
`experiment show` lists two segments and the branch task. Hook wall time stays under 50 ms at the
median over 100 calls on the live state.

### S3. Clusters

- `cluster.go`: segment joins the one cluster whose tasks continue into it, else starts a cluster at
  its first task step. Shared checkouts and collisions follow [Assignment](../design/goal.md#assignment).
- Admission: tasks open at start, plus tasks started in the cluster's segments within the admission
  period. Later tasks are members without admission.
- Closing: admission over and every window ended. Window ends are timestamps in the context state,
  so the hook decides without the ledger.
- `clusterReplay(rows)` rebuilds clusters from the ledger alone. A test and `experiment show
  --audit` compare it with what the hook logged.
- Observe only: `cluster_started` carries `holdout: false` and nothing is assigned.

Acceptance tests: the cases above, each as a ledger fixture and as a hook sequence that must agree;
a context that never resets reports unmeasured spend after its last window; two contexts sharing a
linked-worktree branch form one cluster; a collision closes both and logs once.

Live check: two sessions on one linked-worktree branch form one cluster in `experiment show`;
`--audit` reports no difference over a day of live use.

### S4. Assignment, periods and the switch

- `period.go`: `experiment.json`; `settle` (detached) starts the next period when a hook finds the
  current one over. Settings are constants in stage 1.
- `assign.go`: holdout drawn at `cluster_started`. In a holdout the hook evaluates no stimulus,
  starts no research and delivers nothing. A rule's arm is drawn at `rule_eligible`, at the step
  its stimulus first occurs on an admitted task inside the admission period.
- Withheld arm: research runs and writes notes; `deliver` never shows them and the binder never
  receives them. Expired notes stay in their arm.
- Removed: per-note `withhold`, `wakes` and learned wake shares, `rules.json`, the automatic `vary`
  call, value-driven retirement in `syncRetirements`. Existing retirements stay in force; `revive`
  stays. Judging of withheld notes stops.
- `SUBCONSCIOUS_LEARNING=0`: no assignments or holdouts, every note deliverable, open outcomes
  truncated (`learning_switched`), a new period when it returns. `SUBCONSCIOUS_WITHHOLD=0` is read
  as `SUBCONSCIOUS_LEARNING=0` for one release, so nobody who turned withholding off starts getting
  notes withheld; `SUBCONSCIOUS_VARY` is dropped.
- A collision or the switch stops further assignment in the affected clusters.

Acceptance tests: the same seed and ledger give the same draws; arm and holdout frequencies over
10,000 simulated clusters match the probabilities; a withheld rule's second note in the cluster is
withheld; a withheld note is never in a binding group; a holdout cluster starts no worker; a
withheld research run writes nothing outside the state directory; switching off truncates and
delivers.

Live check: with `holdout_p` forced to 1 and then 0 through a test settings file, a live session
gets no research and then normal research; a rule forced to the withheld arm writes a note that
never appears in the session. `experiment show` lists the draws with their period and seed.

### S5. Settlement

- `settle.go`: detached settlement reads the ledger and transcripts and writes `acceptance_checked`
  and `outcome_settled`. Scheduling and versioned replacement follow [S5](tasks/s5-settlement.md).
- `outcome.go`: the four outcomes of "Outcome"; the cohort-only cost and later-task count the guards
  need; spend before eligibility for the placebo check.
- Cost boundary: operating cost per rule and eligible cluster (evaluation, research, binding share
  after eligibility in the delivered arm; watching before eligibility spread over eligible
  clusters), learning cost (judging, withheld-arm spend after eligibility), system spend per cluster.
  Stimulus evaluation is recorded as a known zero while stimuli are string and counter checks.
- Status and missing-data rules follow [Outcome](../design/goal.md#outcome) and
  [Missing Data](../design/goal.md#missing-data).

Acceptance tests, each a fixture of ledger rows and transcripts with a hand-computed answer: a
complete rule window; a task started late in the window counts in cost and not in the cohort;
fix-up steps after the merge count; one unpriced step makes the outcome missing; a collision
censors both clusters at the same moment; binder cost splits over handled rules; withheld-arm
research is learning cost; settling twice under the same logic writes nothing new.

Live check: `subconscious settle --dry-run` over the live state prints outcomes for the oldest
measured closed clusters, and three are checked by hand against the transcripts.

### S6. The model

- `settledOutcomes` in `outcome.go` joins cost and acceptance rows into one `clusterOutcome`
  per system or rule outcome, without the unanswered ones. `clusterOutcome` is defined in `internal/subconscious/estimate.go`,
  where `newModelDesign` maps it to the domain-neutral `obsRow` in `design.go`. A rule's acceptance
  row can settle while its cost still waits; the adapter excludes that rule outcome until its
  `rule_cost` row supplies the arm.
- `design.requireUncensored`, called before cost fitting by `fitModel` and the A/A balance
  check's `modelContrast`, requires at least two observed, uncensored values in each arm of a
  comparison. Comparisons below that minimum, including all-missing comparisons, leave their
  cost quantities unknown with "an arm has fewer than 2 uncensored values"; an existing
  reason for a complete zero-cost observation takes precedence. After unsupported comparisons
  are excluded, at least 30 distinct units must have an observed, uncensored value across the remaining
  comparisons. Below that minimum, their cost quantities stay unknown with "fewer than 30
  units have an uncensored value". These are support limits, not model errors. Supported
  comparisons can still fit when a sibling is unsupported; acceptance fitting is unchanged.
  An A/A split that cannot fit leaves the balance check not shown. Regression coverage is in
  `model_support_test.go` and `TestChecksBalanceLeavesThinCostModelNotShown`.
- `multilevel.go`: the cost likelihood and priors of "Inference" for stage 1: log-scale location
  with period effect, rule effect nested in sub-mind, arm effect per rule and period drawn around a long-run
  effect, a cluster term shared by a cluster's outcomes, a workspace-period term, covariates; a
  log-normal likelihood with per-arm log-scale standard deviation $\sigma_a$; right-censoring;
  missing outcomes left out under the stated assumption. Conditional on the fitted effects and
  features at each draw, an arm's dollar mean is $\exp(\mu_a + \sigma_a^2/2)$, with finite location
  and scale. These dollar means determine $G_r$, $U_r$ and $N$. Acceptance in `logistic.go` is a
  hierarchical logistic model with the neutral and sceptical priors. Rule and system acceptance effects
  vary by period around their long-run effects, with half-normal(0.2) priors on their standard deviations.
  Sub-mind spend accrues in proportion to main-agent cost, so a comparison's active spend is
  its mean spend rate (spend per dollar of the outcome's cost, a Bayesian bootstrap over the
  treated rows that inform cost, from that period only) times the cost model's treated
  arm mean in the same draw; a bootstrap of mean spend, or of total spend over total cost,
  under-covers the cost's heavy tail (about 55% for a nominal 90%). For an unsettled target,
  each draw selects one earlier period's rate (at least two periods), retaining
  between-period variation and exact zeros, and applies it to the predicted treated mean.
  Rule watching keeps its own denominator and shares the weights; zero-bound exclusions follow
  [Missing Data](../design/goal.md#missing-data).
  System spending is the non-holdout rate times the treated mean times the configured
  non-holdout share. Unknown source spend stays unknown.
  This exchangeable-period model predicts from observed support rather than extrapolating
  a trend or inventing unseen positive costs; sequential replay checks its coverage.
- `sampler.go`: Hamiltonian Monte Carlo with hand-written gradients on `gonum`, seeded, with the
  seed and inputs hash recorded. Pure Go keeps the single-binary install.
- `simulate.go`: generates clusters, arms, heavy-tailed costs, censoring and missingness from known
  parameters. S8's calibration reuses it.

Acceptance tests: every reported quantity is validated by the test that fits how it is estimated.
Simulation-based calibration (rank statistics uniform) applies to the quantities with a prior in
the fitted model whose truth is drawn from that prior: $G_r$, the modelled gross part of $N$, and
the rule and system acceptance effects under the neutral prior and, on data drawn from it, the
sceptical prior. $C_r$ and $S$ come from a Bayesian bootstrap with no prior, so rank uniformity
is the wrong test for them; they, and hence $U_r = G_r - C_r$ and $N$, are validated by
frequentist coverage of the true population mean. For every quantity, 90% intervals cover
between 86% and 94% over 500 simulated data sets, and fewer than 2% of fits are rejected.
Recovery of a known effect in the tail and as a shift; the same seed gives the same draws;
divergence, R-hat and effective-sample-size limits on every sampled parameter and quantity
derived from it fail the fit loudly, and a failed fit is unknown.

Spend support (2026-12-08). The spend rate is a bootstrap over the treated outcomes with an
observed cost, so its interval under-covers when they are few. Coverage of 90% intervals over
400 prior-drawn data sets (100 each of 30, 60, 120 and 240 clusters), by the number of such
outcomes in the target period (rule rows for C and U, non-holdout system rows for S and N):

| Outcomes | C | U | S | N |
|---|---|---|---|---|
| under 5 | 101/119 (84.9%) | 106/119 (89.1%) | 1/1 | 1/1 |
| 5-9 | 82/97 (84.5%) | 83/97 (85.6%) | 45/49 (91.8%) | 43/49 (87.8%) |
| 10-14 | 56/67 (83.6%) | 59/67 (88.1%) | 51/57 (89.5%) | 52/57 (91.2%) |
| 15-19 | 42/46 (91.3%) | 42/46 (91.3%) | 51/55 (92.7%) | 50/55 (90.9%) |
| 20-29 | 53/63 (84.1%) | 56/63 (88.9%) | 31/36 (86.1%) | 31/36 (86.1%) |
| 30-39 | 3/4 | 3/4 | 60/66 (90.9%) | 56/66 (84.8%) |
| 40-59 | | | 31/33 (93.9%) | 31/33 (93.9%) |
| 60 and more | | | 85/99 (85.9%) | 84/99 (84.8%) |

Pooled, C covers 84.5% below 15 outcomes and 86.7% from 15 (U 87.6% and 89.4%); S covers
89.6% from 10. The `spend support` check therefore shows C, U, S and N only when every
source period has at least 15 treated outcomes that inform cost, following
[Missing Data](../design/goal.md#missing-data), and reports the count
and the minimum as evidence. The buckets hold 30-120 data sets each, so their own
differences are mostly noise; C sits at the lower edge of the band even above the minimum.

Live check: fit the simulated week sized like this machine's (about 500 clusters, 38 rules) in
under 8 minutes; report the smallest detectable $G_r$ and $N$ at that size. The limit was 5
minutes with four chains. Production samples eight, because four rejected 3.8% of calibration fits
once every raw parameter was gated; eight reject 0.07% and take 5 min 56 s here. The fit runs in
the detached worker, never in a hook.

### S7. Checks observed directly

Assignment audit per period, placebo, cluster size and unmeasured share, censored and missing
shares, arm balance of truncation, missingness and unanswered outcomes, workspace count. Each
returns pass, fail or not yet shown, and the decisions it blocks.

Live check: `subconscious estimate --checks` on the live state after the first period.

### S8. Model-based checks and guards

Balance (A/A splits), calibration (the decision rule replayed period by period on A/A and
injected-effect splits, resampling whole workspaces), the later-work, cohort-agreement and
acceptance guards as equivalence tests, sensitivity analysis with per-arm shifts, power, residual
workspace correlation.

Live check: calibration on the simulated deployment meets the wrong-call targets; on live data the
checks report honestly, including "not yet shown".

### S9. Report

`subconscious estimate` reports the system and rule quantities, their checks and the
[orchestrator acceptance](#orchestrator-acceptance) results from recorded evidence.
The dashboard's presentation and cached-report validation follow the
[dashboard runbook](../inventor-utility.md#dashboard).

Timing evidence (2026-12-09): a copy-only run used 13,885 JSONL files and a 14-day report
window (2026-11-25 to 2026-12-09). A real CLI refresh built the report in 68.591 s. The first
cold dashboard response completed in 2.603 s with the cache marked checking; validation reached
current 69.0 s after the first request began. After an outside-window transcript append, the
response completed in 2.523 s and current was observed by 2.528 s, within the 5 s target. No
trust was forced: the report had zero settled outcomes and N remained unknown. The source
grew during copying, so this was a non-atomic snapshot; these measurements describe that copy.

`value.go`'s estimator, `value.json`, `value-history.jsonl` and `subconscious value` are removed.
`status.md`, `how-it-works.md` and `model.md` are brought up to date.

Live check: the orchestrator opens the running dashboard (`http://127.0.0.1:8765`) in the browser
on the live ledger and verifies each panel against `subconscious estimate` and the raw logs before
S9 is called done.

## Abstract modules

Owner direction (2026-12-07): build each technique as a domain-neutral module named after the
established method it implements, and prefer an existing library or a published method over an
invention. A proven concept comes with known properties, known failure modes and reference
implementations to validate against.

The statistical code knows units, arms, outcomes and costs. It does not know rules, notes,
sub-minds or sessions. The adapter in `estimate.go` translates settled outcomes from `settle.go`
for the models, and `report.go` builds the report.

| Module | Established concept | Design section it serves | Generic interface |
|---|---|---|---|
| `assign` | Cluster-randomised trial with Bernoulli assignment, keyed-hash draws, sample-ratio-mismatch audit | Assignment, Assignment audit | unit id, factor, probabilities → arm, recorded draw |
| `sampler` | NUTS (Hoffman and Gelman), split R-hat and effective sample size (Vehtari et al.) | Inference | log density and gradient → draws, diagnostics |
| `model` | Multilevel (hierarchical) regression with partial pooling; censored likelihood (Tobit / survival) | Inference, Missing Data | rows of unit, group, arm, outcome, censoring → posterior of arm contrasts |
| `guard` | Equivalence and non-inferiority testing by region of practical equivalence (ROPE) | Outcome guards, Guard form | posterior draws, margin → pass, fail, not shown |
| `sensitivity` | Delta adjustment and tipping-point analysis for missing data | Missing Data | fitted model, per-arm shifts → smallest shift that flips a decision |
| `calibrate` | Simulation-based calibration (Talts et al.), A/A testing, cluster bootstrap, operating characteristics of a sequential rule by replay | Trusting the Estimate | decision rule, data or simulator → error rates, coverage |
| `power` | Minimum detectable effect for a cluster-randomised design, with intraclass correlation | Power, Workspace dependence | variance components, sizes → detectable effect |
| `policy` (stage 2) | Bayesian bandit: probability-matching (Thompson) allocation with a floor and a ceiling, posterior-threshold stopping | Calls, Withholding, Wakes | posterior per arm → allocation probabilities, decisions |
| `budget` (stage 2) | Budgeted exploration (knapsack-constrained sampling) | Exploration budget | costs, cap → sampling shares |

Current checks use published examples, worked formulas and simulated data; they do not
establish agreement with an independent statistical implementation.

**Library review (2026-12-07).** Three reviews found no maintained pure-Go library that replaces a
module, so the reuse is of established methods and reference formulas:

- Sampler: no Go NUTS with adaptation, divergence counts and a seedable generator (infergo lacks
  all three; gonum has random-walk Metropolis only; Stan needs a toolchain or a browser WASM
  host). Keep ours. Bulk and tail effective sample size (Vehtari et al.) are part of the fit
  gate. A posterior comparison with CmdStan on simulated data remains future development-only
  validation.
- Statistics: gonum supplies chi-square, Kolmogorov-Smirnov, moments and quantiles. Equivalence
  tests, delta adjustment, power, calibration and the censored likelihood are small modules
  checked in Go against definitions, worked formulas, a published ICC example and simulation
  calibration/coverage. No independent R/Stan comparison or R/Stan-generated reference fixture
  is committed.
- Git: `go-git` reads linked worktrees fully only in its v6 beta, has no squash-merge detection
  and adds a large dependency tree to replace four file reads. Keep the file reader; a reftable
  repository reports the task as unknown. Acceptance lookup follows [S5](tasks/s5-settlement.md#acceptance).
- Prices: every public table (LiteLLM, models.dev, OpenRouter, genai-prices) lacks dated rows or
  fills missing prices with guesses, which breaks "unknown stays unknown". Keep the card. Compare
  it with LiteLLM in an offline check that reports differences and never changes a price.
- Transcripts: no specification exists. `ccusage` is a cross-check for totals only.

S6's code was regrouped along these lines on 2026-12-07: `sampler.go`, `design.go`,
`density.go`, `multilevel.go`, `logistic.go` and `bootstrap.go` are generic, and `estimate.go` is
the only adapter. Executable reference and group-label invariance tests verify domain-neutral
behavior. `make lint`, also run by `make test`, executes `scripts/lint-statistical-domain.sh`
and rejects product vocabulary in all eleven generic statistical modules listed there.

## Orchestrator acceptance

The orchestrating session is responsible that the numbers are accurate, complete for all sessions
and trusted. The gate and the workers do not certify this. Each criterion below is verified by the
orchestrator on this machine's live state and reported with its evidence at each slice boundary.

**Coverage.** No session drops out silently.

- A1 (S1): every transcript file under the transcript root in the window, subagent files included,
  is either read or listed with the reason it was not. The count of assistant lines with usage in
  the raw files equals priced steps plus unknown steps plus skipped lines by named reason
  (synthetic, duplicate id, meta). Checked by an independent script over the raw files.
- A2 (S3): every main-agent step in the window is in exactly one of: a cluster, a collided segment,
  after the last window, before the first `segment_started`, learning off. `experiment show
  --audit` prints the step count and spend of each bucket, and the buckets sum to the A1 total.
- A3 (S5): sub-mind spend reconciles. The sum over the ledger of every priced call (research,
  binding, judging, stimulus evaluation, writers) equals operating cost plus learning cost plus
  spend attributed to no cluster, with the last reported by cause. Unknown calls are counted, not
  dropped.
- A4 (S5): every measured closed cluster has all its outcomes settled as complete, censored or missing.
  None is absent.

**Accuracy.**

- B1 (S1): every row on the price card is compared with the provider's published price page for
  that model and date, per token class (input, 5-minute and 1-hour cache writes, cache reads,
  output), and the comparison is recorded. A model without a published rate stays unknown.
- B2 (S1): for a sample of at least 20 sessions across models, the cost recomputed by hand from the
  raw `usage` fields equals the tool's cost to the cent, and equals the host's own `totalCostUSD`
  where the transcript records one; every difference is explained or filed as a defect.
- B3 (S5): three settled outcomes per outcome kind are recomputed by hand from the transcripts.
- B4 (all): a search of each diff for a cost defaulted to zero; unknown stays unknown.

**Trust.**

- C1 (S7, S8): every check in "Trusting the Estimate" is implemented and its test includes a case
  that must fail.
- C2 (S9): the checks are run on live clusters. `subconscious estimate` labels a number trusted
  only when every check that blocks it has passed, and otherwise prints which check blocks it. No
  report, dashboard or message from this work calls a number trusted before that.
- C3 (S8): calibration results on the simulated deployment and on live A/A splits are recorded with
  seeds, so they can be rerun.

## Starting values

Decided here. Each is a setting in `experiment.json`, recorded in every `period_started`. The power
check in S8 is the trigger for revisiting them.

| Setting | Value | Why |
|---|---|---|
| Horizon $H$ | 7 days | Of 186 recently merged pull requests in five of the owner's repositories, 97.3% merged within 7 days of their first commit (p95 4.0 days, p99 9.5). Merged-only, so it flatters; S7 reports the share of cohort tasks still unaccepted at $H$ |
| Admission period | 24 hours | A cluster then lives at most 8 days. A working day's tasks in one context are admitted |
| Assignment period | 7 days | Covers the weekly cycle; equal to $H$, so each period's clusters settle during the next two |
| Holdout share $h$ | 0.10 | About 540 sessions a week start research here, so about 50 holdout clusters a week. Raising $h$ to 0.2 would cut the variance of $N$ by 44% at twice the lost notes. Later choice: [Typical session](../design/goal.md#typical-session) |
| Withholding | floor 0.10, ceiling 0.30; every rule at 0.30 in stage 1 | "Mostly delivered". 0.30 needs 19% more clusters than 0.50 for the same precision |
| Acceptance margin | 5 percentage points | |
| Later-work margin | 10% fewer later tasks | |
| Cohort-agreement and sensitivity margins | 10% of mean cluster cost | |
| Guard probability | 0.95 | |
| Minimum cohorts for the acceptance guard | 30 per arm | |
| Censored share cap, missing share threshold | 20%, 10% | |
| Unmeasured spend threshold | 15% of main-agent spend | |
| Cluster size | No cluster above 5% of total cost; effective sample at least half the cluster count | |
| Workspaces | Scoping thresholds: 5 carrying evidence, 50% maximum share; residual correlation margin 0.05 | Applied as defined in [Trusting the Estimate](../design/goal.md#trusting-the-estimate) |
| Calibration targets | Wrong keep 5%, wrong retire 5%, 90% intervals | |
| Balance | 200 splits | |

Stage 2 values, recorded so they are not reopened: keep threshold 0.90, retire 0.95, at least 30
recent clusters for a decision, exploration budget 5% of main-agent spend.

## Open decisions

Each has the answer this plan proceeds on.

1. **The sampler.** Pure-Go HMC, validated by simulation-based calibration, over shelling out to
   Stan. Stan would add a compiler toolchain to a tool installed as one binary. If S6 cannot meet
   its calibration tests with HMC, use Stan as a development-time reference for the same log-normal
   likelihood with censoring. Do not weaken the tests; a fit that fails them stays unknown.
2. **One workspace on this machine.** Every repository here shares the `hermes` Hindsight bank, so
   by the design's definition they are one workspace. Deployment scoping and the remaining
   workspace-dependence requirements follow [Trusting the Estimate](../design/goal.md#trusting-the-estimate).
3. **Work on the default branch.** Context-task acceptance follows
   [Task](../design/goal.md#task).
4. **Acceptance source.** GitHub PR merge metadata via `gh` when available; acceptance is missing
   otherwise. Settlement never fetches into the user's repository or infers non-acceptance from
   local refs.
5. **Old environment switches.** `SUBCONSCIOUS_WITHHOLD=0` maps to learning off for one release;
   `SUBCONSCIOUS_VARY` is dropped.
6. **Old estimator during stage 1.** It keeps printing until S9 and drives nothing after S4.
7. **Note `action` field and judge sampling** stay as they are until stage 2 and the follow-up tasks.
8. **Fix-up work on an accepted task.** The triggering task always belongs to its rule's cohort,
   exactly once, alongside the other open admitted tasks; the cohort is never empty. Acceptance
   before rule eligibility still counts as accepted at the rule window's end, in both arms. Cost
   after eligibility remains part of the rule outcome even when the triggering task was accepted
   earlier.
9. **Utility per wake.** The denominator and reported wake-rate period follow the
   [rule-value runbook](../inventor-utility.md#rule-value).

## Later stages

**Stage 1.1, a trusted estimate on one machine.** The first live week exposed gaps in stage 1 on a
single-owner deployment. The design changed in these places, and the sampler, the model and its
priors did not:

| Found on live data | Change |
|---|---|
| 343 of 372 tasks are the default branch of a workspace and never get an acceptance event | Context tasks inherit branch acceptance under [Task](../design/goal.md#task) |
| Steps of sessions older than the install made their task's start unknown | Pre-contract work follows [Task](../design/goal.md#task) |
| 294 of 347 clusters are in one workspace, so workspace dependence failed | Deployment scoping follows [Trusting the Estimate](../design/goal.md#trusting-the-estimate) |
| A rule with too little data blocked every decision | Rule-scoped balance and calibration, and per-period assignment audits, follow [Trusting the Estimate](../design/goal.md#trusting-the-estimate) |
| Unmeasured spend counted months of history from before the install | The contract-history spend guard follows [Trusting the Estimate](../design/goal.md#trusting-the-estimate), independently of the rolling display window |
| New clusters made a fresh estimate stale within minutes | Cache validation follows the [dashboard runbook](../inventor-utility.md#dashboard) |

**Stage 2, acting on the estimate.** Calls (unvalued, keep, retire, explore) at full level;
withholding probability from need for learning and the probability of harm; watch-share draws at
cluster start enforcing the exploration budget; retirement sequencing among rules that share
clusters; recent-evidence minimum; the note clock with a recorded sampling draw. Starts when the
stage 1 checks pass on live data.

**Stage 3, wake-share levels.** Level draws beside the arm, per-stimulus recorded wake draws, the
joint model across levels, level probabilities moving toward the best level with a floor, the
calibration replay including the choice of level.

**Stage 4.** Sub-mind assignments: variants competing with their parent, the underpowered regime,
probes for retired rules. The writer model for variants returns here.

**Follow-up tasks** from the design: stimulus kinds and learned trigger terms, the wake policy,
per-sub-mind note templates.

## Delivery

Workers: Codex `gpt-6.2-sol` through `cx run`, one worktree per slice. Both Codex accounts report
`usage_limit_reached` until 09:38 on 10 December 2026, so until then slices are implemented by the
`builder` fallback (Opus 5.5) and reviewed in the orchestrating session.

Gating (owner, 2026-12-07): development is gated as a single pull request. The plan and S2 were
already in their own gates and finish there. Every other slice is reviewed and live-checked by the
orchestrator, then merged into the integration branch `feat/trusted-estimate`, which goes through
one no-mistakes gate on the homeserver (bundle route) when stage 1 is complete. Installing a build
to `~/.local/bin` before that gate is limited to observe-only slices (S1 to S3); S4, which changes
what the main agent receives, is installed only from the gated, merged build.

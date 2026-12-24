# S5. Settlement

Branch `feat/settlement`, cut from `feat/trusted-estimate` after S3 is in it. Plan sections
"Ledger events", "S5", "Orchestrator acceptance" (A2 to A4, B3); design sections "Outcome",
"Cost Boundary", "Missing Data", "System", "The Learning Loop" (settlement clock). New files
`settle.go`, `outcome.go` and tests; a small hook change to start settlement.

Settlement runs outside the hook, reads the ledger and transcripts (`readSteps`, S1), and writes
rows. It never changes what the main agent sees. S4 (arms, holdout) lands in parallel: read
`rule_eligible` and `cluster_started.holdout` rows as the plan's "Ledger events" table defines
them and build fixtures by hand; with no such rows there are only system outcomes.

## Step membership

`clusterReplay` (S3) gives clusters with sessions, segments (start times), tasks and admission
groups. A main-agent step (from `readSteps`) belongs to a cluster when its session and time fall
in one of the cluster's segments (segment = from its `segment_started` to the next one in that
session). Current transcript intake and task attribution follow
[Sessions, segments and tasks](../../how-it-works.md#sessions-segments-and-tasks).
Transcript history before the first segment is retained. Task-start authority, pre-contract steps
and unassigned steps follow [Task](../../design/goal.md#task).

## Outcomes (`outcome_settled`, idempotent per logic version)

Each outcome records the `settleLogic` version that wrote it. When that version increases,
settlement appends a replacement for each older outcome, except that a v4 outcome stands unless it
is an acceptance outcome with `missing_tasks` above 0. Every v4 cost stands because its transcripts
may be gone. Settlement never rewrites the ledger. Readers keep the last row for each
kind, cluster, agent and stimulus, marking earlier rows `outcome_superseded` in memory. The assignment requirement in
[Cluster](../../design/goal.md#cluster) also applies to previously written outcomes.
An ended outcome waiting for an active job's spend keeps its previous row until settlement can
append the replacement. A cost row whose reason is `unpriced step` is replaced at the next settlement
run after every step in its window has a price. Until then, or once the named step or a session's
main transcript is gone, or fewer steps are left than its `window_steps`, it stands. Rows written
before `window_steps` skip that last check.

For every measured cluster that has closed or was cut by a collision or `learning_switched`:

- `system_cost`: sum of step cost over all the cluster's steps in [cluster start, start + H).
  `spend_usd`: all sub-mind spend in the cluster in that window (research, binding, judge and
  stimulus-evaluation calls of jobs started in its sessions and window) plus judging of its notes
  whenever it happened. Holdout clusters have spend 0. If any portion is unpriced, `spend_usd`
  stays null and `known_spend_usd` records the priced subtotal for observation. That subtotal
  does not fill the estimator's missing spend; it still requires a fully priced `spend_usd`.
  This diagnostic is optional for existing v4 outcomes. Its absence never triggers re-settlement.
- `system_acceptance`: tasks open at cluster start (admission group `open`); acceptance follows
  [Task](../../design/goal.md#task) and [Outcome](../../design/goal.md#outcome); `tasks` = cohort
  size; missing acceptance counts in `missing_tasks`.
- Per `rule_eligible` row: `rule_cost` over [eligibility, + H), all the cluster's steps;
  `cohort_usd` = the same restricted to the cohort tasks; `later_tasks` = tasks started in the
  cluster after eligibility within the window; `pre_usd` = cluster cost before eligibility
  (placebo); `operating_usd` = the rule's evaluation, research and its share of binding in the
  window (binding cost split equally over the rules whose notes the binder handled), when the arm
  is delivered; `learning_usd` = judging of its notes, plus that same research and binding when
  the arm is withheld. `rule_acceptance` over the rule's cohort, like the system one.
- Watching before eligibility is zero while stimuli are string and counter checks: record it as a
  known 0, not omitted.

Status: `complete` when the window has ended; `censored` when a `cluster_collided` or
`learning_switched` falls inside the window (value = cost so far, `window` end = that moment,
spend so far); missing data follows [Missing Data](../../design/goal.md#missing-data), with
`reason`. A missing cost outcome carries no `usd`. Never write 0 for unknown;
use the `apiCost` known flag end to end.

For each standing `system_cost` or `rule_cost` that is `complete` with `usd` 0, settlement appends one
`outcome_unanswered` row (`kind`, `cluster`, `agent`, `stimulus`, `window`) if the cluster's
transcripts were read without a gap and hold no model call from the cluster's start to the outcome's
end. Synthetic host messages are not calls. Without that proof it writes nothing and the zero keeps
blocking the fit. The outcome itself stays as written; the model and its checks leave it out, as
[Missing Data](../../design/goal.md#missing-data) defines.

`window_steps`, on cost rows only = the number of steps the row was built from; for `rule_cost` this
includes the steps before eligibility. `inputs` = SHA-256 over the ledger rows and step ids used, so a rerun on the same logs is
byte-identical and a changed input is detectable.

## Acceptance

Settlement checks open `branch` tasks of clusters not yet settled, subject to the retry schedule below.
A successful check writes an `acceptance_checked` row. Query GitHub's REST API through `gh api`
for the recorded branch and base in all PR states,
including creation and merge times and head SHA. The head filter uses the origin repository's owner,
so PRs opened from forks are not seen. The recorded task head must match the PR's head or commits.
A PR commit also matches when it has the recorded head's author email and author time, which a rebase
or an amend keeps. If the local lookup of the recorded head fails, this identity matches nothing.
For a PR created in or after the task's start second, immutable commit ancestry may instead link the recorded
head to the PR head, covering tasks that start before their first commit. Fetch the PR's commits
through REST only when neither head equality nor eligible local ancestry establishes that link. This linkage is not
acceptance evidence; only GitHub metadata establishes acceptance or nonacceptance. Merges before
the task start and unrelated old PRs on a reused branch do not count. Missing metadata or history,
including a failed commits lookup, leaves acceptance missing and writes no coverage. No local-ref
acceptance fallback or `git fetch`.
Record `source`, `covered_from` (previous coverage end or task start) and `covered_to` (now). Put the
command runner behind an interface so tests fake it. `context` tasks get no rows of their own;
their inherited acceptance follows [Task](../../design/goal.md#task).

Only settlement writes `STATE/acceptance-checks.json`, a per-task record of the last attempt time
`at` and attempt count `tries`, including failed checks. The first check has no wait. After each
attempt, wait 15 minutes, then 30 minutes, then 60 minutes, doubling up to 24 hours. These are
minimums: a check also needs a settlement run ([Starting it](#starting-it)). An ended,
unwritten acceptance outcome in a task's cluster bypasses the wait to obtain an answer in that run.
`--dry-run` reads the retry record but does not update it. Hooks do not read or write this file.

## Starting it

`subconscious settle [--dry-run]` does the work; `--dry-run` prints the rows as JSON lines and
writes nothing. Any hook that finds, from the cluster state files, a cluster whose windows have
ended and that lacks a current settlement marker starts `settle` detached (`startDetached`, one at
a time with `running/.settle`), never waiting for it. Hooks look at most every three hours
(`settleScanEvery`), because a run rereads every transcript. The wait also follows a look that finds
nothing due and a run that crashes. Outcomes and the estimate are only delayed. Hooks also
learn later that a task was accepted, so it can stay in `open_tasks` and new rule cohorts for longer,
in both arms alike. Settlement writes `settled: true` and
the current `settle_logic` to `clusters/<id>.json` only when all the cluster's outcomes are written.
Hooks skip settled clusters at the current or a newer logic version. Missing or older versions
remain eligible for detached retries, including while an active job delays a replacement.

## Reconciliation (`subconscious settle --reconcile DAYS`, read-only)

Prints and returns as JSON:
- steps and USD in the window by bucket: in a measured cluster window; in a cluster but outside
  every window; collided or after-window segment; session with no `segment_started`; before the
  first contract row. Buckets must sum to the `readSteps` total for the window (assert it).
- sub-mind spend by bucket: operating, learning, attributed to no cluster (by cause), unknown-cost
  calls counted separately. Must sum to the total of all priced calls in the ledger window.
- closed clusters with every outcome settled vs. not.

## Acceptance tests (hand-computed fixtures of ledger rows + transcripts)

- A complete system window and a complete rule window, costs to the cent.
- A task started late in the window counts in cost and `later_tasks`, not in the cohort.
- Steps after the merge still count in cost; acceptance counts the task accepted.
- One unpriced step in the window makes that outcome missing with a reason, and no `usd`. Adding the
  rate settles the cost again, once, without a second acceptance row.
- A collision censors both clusters' open outcomes at the collision time.
- Binder cost splits over the rules it handled; withheld-arm research is learning, not operating.
- A subagent step in another worktree branch counts in the parent session's cluster under its own
  task.
- Settling twice under the same logic writes nothing new; `--dry-run` writes nothing.
- Reconciliation buckets sum to the totals on a fixture with every bucket non-empty.
- The hook starts settlement without waiting and without reading the ledger.

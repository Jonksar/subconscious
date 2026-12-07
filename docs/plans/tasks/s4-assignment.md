# S4. Assignment, periods and the switch

Branch `feat/assignment`, cut from `feat/trusted-estimate` after S3 is in it. Plan sections
"Ledger events", "S4", "Abstract modules" (`assign`), "Starting values"; design sections
"Assignment", "Evidence and Change", "Switch", "Sub-mind", "Binding", "Judge". This is the first
slice that changes what the main agent receives.

## `assign.go`: a domain-neutral module

Cluster-randomised Bernoulli assignment with keyed-hash draws. It knows units, factors and
probabilities, not rules or notes.

- `draw(seed []byte, parts ...string) float64`: HMAC-SHA256(seed, parts joined with 0x00), first
  8 bytes as a uint64 divided by 2^64. Deterministic; no `math/rand`.
- `assign(seed, unit, factor string, p float64) (arm bool, u float64)`: `u < p`.
- A committed test-vector file `testdata/assign_vectors.json` (seed, parts, expected u) that the
  test reproduces, so another implementation can be checked against it.
- `auditShares(n, k int, p float64) (pValue float64)`: exact binomial two-sided test with gonum
  `distuv.Binomial`; used by S7. Validate against three published or hand-computed values.

## `period.go`

`experiment.json` under the state lock: `period` (int), `started`, `seed` (hex, 32 random bytes
from `crypto/rand`), `series` (int), `learning` (bool), and `settings`: `holdout_p` 0.10,
`withhold_p` 0.30 (one value for every rule in stage 1), `admission_hours` 24, `horizon_days` 7,
`period_days` 7. Reuse the names S3's `clusterSettings` reads, or rename there. Created on the
first hook with period 1. When a hook finds `started + period_days` passed, it starts the
detached `subconscious period` command (never waits), which under the lock writes the next
period with a new seed and a `period_started` row. An optional `experiment.override.json`
(test use only, documented as such) replaces settings for live checks.

## Hook changes

- `cluster_started` (S3) now draws holdout: `assign(seed, cluster id, "holdout", holdout_p)`;
  record `holdout`, `holdout_p`, `draw`, `period`. The context state caches `holdout`.
- Holdout cluster: `start` evaluates no stimulus and starts no research; `deliver` delivers
  nothing (there is nothing to deliver). Turn counters do not advance.
- Unmeasured segment (collision, after-window) or learning off: behave as "learning off" below.
- Eligibility: in `start`, when a mind's stimulus occurs (prompt, word, turns: the existing wake
  conditions, before the parallel-limit and lock checks), and the context has a non-holdout open
  cluster, and the rule (agent + stimulus key, `ruleStimulus`) has no arm in that cluster yet,
  and the step's task is admitted (`open` or `started`) and now < `admission_ends`: write
  `rule_eligible` with `arm` from `assign(seed, cluster id, agent+"\x00"+stimulus, withhold_p)`
  (true = withheld), `withhold_p`, `draw`, `period`, `level: "full"`, `watched: true`, `cohort`
  = the cluster's admitted tasks currently open, and `task`. Store the arm and
  `eligible_at` in the cluster state; extend the cluster's `window_ends` to eligibility + H.
  A stimulus outside those conditions leaves the rule without an arm in that cluster: it still
  runs and its notes are delivered (not part of the comparison).
- The job (`job.json`, `started` row, `noteRecord`) carries `cluster` and `arm`.
- `deliver`: a note whose rule is in the withheld arm of its cluster is never shown and never
  enters a binding group; write `withheld` once (with `cluster`, no `withhold_p` re-read). All
  other notes are delivered. Remove `withhold`, `withholdRate`, `withholdMax` (`value.go`).
- Remove learned wake shares: `wakes`, `policy`, `rulePolicy`, `wakeFloor`, `rules.json`
  writing in `learn`. Every stimulus wakes (full wake share), subject to the existing parallel
  limit and locks.
- Remove the automatic `vary` call in `refreshLearning` and value-driven retirement in
  `syncRetirements` (`selected_by: value`). Existing `retired.json` entries stay in force;
  `revive` and manual `tune` stay. `vary.go` stays in the tree but nothing calls it; say so in a
  comment. `learn` keeps writing `value.json` for the old report until S9.
- Follow-up judging: do not schedule follow-ups for withheld notes (`checked` events stop).

## Switch

`SUBCONSCIOUS_LEARNING=0` (and, for one release, `SUBCONSCIOUS_WITHHOLD=0`, which must print
nothing and behave identically): `experiment.json.learning` flips to false at the first hook
that sees it, with a `learning_switched` row (`on: false`). From then: no holdout or arm draws,
research runs in every context including open holdout clusters, every note is deliverable.
Clusters started while off are marked unmeasured (`cluster_started` with `learning: false`).
When the variable is gone: `learning_switched` (`on: true`) and a new period at once.
`SUBCONSCIOUS_VARY` is no longer read.

## Acceptance tests

- Test vectors reproduce; the same seed and inputs give the same arm; a different seed differs.
- Over 10,000 simulated cluster ids the holdout share is within the 99.9% binomial band of 0.10,
  and withheld share within that of 0.30; `auditShares` agrees.
- Hook sequence, non-holdout: first prompt writes one `rule_eligible` per waking rule; a second
  prompt in the same cluster writes none and reuses the arms; a withheld rule's two notes are
  both withheld and neither appears in hook output nor in a binding group; a delivered rule's
  note appears.
- Holdout cluster: no `started` rows, no worker spawned, empty hook output.
- A stimulus after `admission_ends`, or on a `late` task, draws no arm and the note is delivered.
- Period rollover: a hook after 7 days spawns `period` without waiting; arms drawn afterwards
  record period 2 and its seed; arms already drawn in an open cluster are unchanged.
- Switch off mid-cluster: `learning_switched`, withheld notes become deliverable, no new draws;
  back on: new period.
- A withheld research run writes nothing outside the state directory (run the worker with a fake
  research command in a temp HOME and diff the tree).
- The hook path reads no ledger and waits for no process (reuse the S2/S3 tests).
- `go vet` clean after the removals; no dead references to `rules.json`.

## Live check (orchestrator)

Isolated state dir and a real headless Claude Code session: `holdout_p` 1 gives no research;
`holdout_p` 0 with `withhold_p` 1 gives research whose notes never reach the session;
`withhold_p` 0 delivers. `experiment show` lists draws with period and seed.

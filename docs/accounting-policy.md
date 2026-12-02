# Accounting research policy

Run the offline benchmark from this checkout.

```sh
go run ./cmd/subconscious policy benchmark
```

The command uses Go's standard library and returns a deterministic JSON report. It reads no state
directory and makes no model or network calls. Every price, outcome and savings figure in this
benchmark is synthetic. The current utility ledger has no paired controls or logged skips from
which to estimate production savings.

## Shadow observations

Set `SUBCONSCIOUS_ACCOUNTING_SHADOW=1` for the process running hooks, with an active
`accounting-practice.md` mind in `SUBCONSCIOUS_AGENTS`. Existing wakes and relevant configured
term repeats are opportunities. The deployed incumbent still decides, including cadence, capacity,
global off and lock checks. The shadow proposes a skip for an explicit UI term match. Other
opportunities get the incumbent proposal. This deterministic rule supplies a hypothesis to compare
in replay. It can misclassify tasks, and it has no authority over live accounting decisions.

The hook writes at most one row per invocation to the private
`$SUBCONSCIOUS_STATE/accounting-shadow.jsonl`, capped at 512 KiB. It records version hashes,
random observation IDs, a persistent local session pseudonym, and the local job ID on a successful
launch. It also records origin, prompt or tool phase, keyword-derived scope, prior term exposure,
context (unknown in the hook), and predecision capacity. Prior term exposure says nothing about
whether research was correct or delivered. The hook saves no raw session IDs, prompts, terms,
paths, tool data or notes in this file. It does no extra ledger, model or transcript reads.

Ready observations have a feasible action list, a proposal distribution and the actual action.
The behavior field records the incumbent's deterministic assignment when available. It provides
zero overlap for the opposite arm. Disabled, busy and failed launches are unavailable, with no
behavior propensity for them. A failed launch retains its predecision features and proposal.
Disabled prompts bypass agent loading. Disabled tool hooks can still log an unavailable term match.
Extra prompt matching is bounded to 20,000 runes. Extra tool matching uses the incumbent's
already-computed match or a combined raw payload of at most 20,000 bytes. Without an existing
capacity snapshot a term repeat gets a read-only check of at most 33 running directory entries.
Overflow, unreadable state and stale locks can conservatively mark capacity unavailable.
Logging stops at the size cap and preserves the existing file.

## Policies and simulator

The cadence proxy runs on prompt and cadence opportunities or a first term mention. It skips
repeats and supplies the benchmark control. Real cadence, delivery and follow-up are richer.
Always-run and always-skip select their named actions wherever feasible. All policies respect the
same capacity, protected-correction override and research budget. The live hook therefore makes
no randomized withholding decisions, even if a simulation ranks a skip policy highly.

- The bandit uses the mean paired advantage `run USD − skip USD` in a bucket of predecision
  features, shrunk toward zero with 0 or 32 zero-advantage pseudo-pairs. A policy change needs at
  least three verified pairs and an advantage above $0.005. Any failed or unknown arm in training
  vetoes a switch in that bucket. Exploration mixes the greedy decision with a uniform draw in
  simulation only.
- Q-learning uses epsilon-greedy selected transitions and `Q ← Q + α(reward + max Q(next) − Q)`
  with gamma 1 and at most two steps. The first state contains only predecision features and a
  feasible-action mask. `check_local` pays the local-read price and reveals resolved, unresolved
  or unknown. Only a verified resolved result permits `stop`. The check reserves enough budget
  to `escalate`, which then pays the same incremental research and verification as direct run.
  Verified failures and unknowns of selected terminal arms veto those state/action cells. Evaluation
  is greedy. The simulator supplies the local read. A live read would require its own price
  calibration and correctness evidence.

Each simulated family has eight related decisions and a shared research price. Two prompt
families use the same configured phrase, `matching pair`. The text
`invoice reconciliation matching pair` puts a real matching decision in the accounting scope.
The text `layout button matching pair` puts the same term in the UI scope. Some accounting skips
need rework or fail the acceptance check. UI skips are safe by construction in this fixture.
That assumption favors explicit UI skips. The other families cover repeated terms, a cadence
check with a more informative local record, and a protected accounting correction. Research
runs always pass the fixture's acceptance check. The chance of a resolving local read is 25%
for a new matching decision, 55% for a repeat and 74% for a cadence check. Local signal uncertainty
and the chance of failed or unknown skips are generated before any policy is scored, independently
of its actions.

Prices are incremental USD. Research is $0.10–$0.26 at base prices, local reads $0.013–$0.025,
verification $0.009–$0.029 and a successful repair $0.09–$0.34 when it occurs. The base research
and local-read budget is $0.60, with 8% of episodes offering only enough for direct research.
Verification and rework are charged separately. Capacity is busy on about 4% of opportunities.
Costs enter the reward as negative increments and each step is charged once. Reported net
savings equal the control's total spend minus the candidate's, scaled to 100 eligible decisions.
Any failed, unknown or incomplete arm vetoes the dollar comparison. Spend on those arms remains
visible. Capacity-blocked opportunities are reported separately.

Each of seeds 11, 29, 47, 83 and 101 has 60 training, 40 validation and 40 test families.
The family IDs and RNG streams are disjoint between splits. Each seed fits its own policy from
training families. Validation ranks configurations by USD saved at equal, fully verified
correctness. A choice needs the lower end of the paired 95% bootstrap interval above zero.
Exact score ties keep the fixed heuristic first. Only the chosen policy and the three simple
baselines are evaluated on test. The trained tables and prices used to fit them stay frozen
during test and sensitivity replay. Intervals use 1,000 draws resampling whole families within
resampled seeds. The JSON includes per-seed deltas. Intervals describe sampling variation under
this fixture and its assumptions.

## Reproduced results

Validation had 1,542 eligible decisions and 58 unavailable opportunities. Spend and savings below
are synthetic USD per 100 eligible decisions. All rows completed with priced costs.

| Validation order | Configuration | Spend | Saved vs cadence proxy | 95% interval | Failed / unknown |
| --- | --- | ---: | ---: | --- | ---: |
| 1 (tie) | UI term shadow rule, deterministic | 13.84 | +3.21 | [1.79, 4.64] | 0 / 0 |
| 1 (tie) | Bandit, prior 0, exploration 0 | 13.84 | +3.21 | [1.79, 4.64] | 0 / 0 |
| 1 (tie) | Bandit, prior 32, exploration 0 | 13.84 | +3.21 | [1.79, 4.64] | 0 / 0 |
| 4 (tie) | Bandit, prior 0, exploration 0.10 | 14.33 | +2.72 | [1.47, 3.98] | 0 / 0 |
| 4 (tie) | Bandit, prior 32, exploration 0.10 | 14.33 | +2.72 | [1.47, 3.98] | 0 / 0 |
| Vetoed | Q, α 0.12, exploration 0.15 | 12.52 | — | — | 0 / 1 |
| Vetoed | Q, α 0.12, exploration 0.35 | 12.23 | — | — | 2 / 1 |
| Vetoed | Q, α 0.40, exploration 0.15 | 12.17 | — | — | 1 / 1 |
| Vetoed | Q, α 0.40, exploration 0.35 | 12.29 | — | — | 5 / 2 |
| Baseline | Cadence proxy | 17.05 | 0.00 | [0.00, 0.00] | 0 / 0 |
| Baseline | Always run | 20.34 | −3.29 | [−4.64, −2.17] | 0 / 0 |
| Baseline | Always skip when feasible | 9.11 | — | — | 105 / 56 |

The validation choice is the fixed UI term rule, with no training hyperparameters and exploration
zero. Both greedy bandits tied it. Every Q configuration traded quality for lower raw spend in
validation, so none earned a test comparison. The validation Q policies took 552–653 paid local
checks and stopped on 248–321 of them.

The base test had 1,541 eligible decisions, all priced, and 59 unavailable opportunities.
The choice saved **$3.52 per 100** versus the cadence proxy, with a 95% interval of **$2.46 to
$4.69**. Its five seed deltas were $2.62, $3.90, $3.33, $3.24 and $4.48. It saved **$6.00 per
100** versus always-run at equal correctness, with a 95% interval of **$4.70 to $7.38**.
Always-skip failed or left unknown 205 decisions, so it has no comparable dollar score.

| Base test policy | Research | Local | Verification | Rework | Total | Correct / failed / unknown |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| UI term rule | 12.03 | 0.00 | 1.98 | 0.27 | 14.28 | 1541 / 0 / 0 |
| Cadence proxy | 15.55 | 0.00 | 2.11 | 0.14 | 17.80 | 1541 / 0 / 0 |
| Always run | 18.07 | 0.00 | 2.21 | 0.00 | 20.28 | 1541 / 0 / 0 |
| Always skip when feasible | 3.36 | 0.00 | 1.68 | 3.61 | 8.65 | 1336 / 134 / 71 |

| Test assumption | Choice saved vs cadence proxy | 95% interval |
| --- | ---: | --- |
| Research prices ×0.30 | +1.06 | [0.72, 1.42] |
| Research prices ×2.20 | +7.74 | [5.44, 10.34] |
| Rework occurrence ×0.08 | +3.63 | [2.55, 4.87] |

The winner is supported under these simulation assumptions. Production still runs its incumbent,
and the opt-in rule still only proposes.

## Move a shadow observation into paired evidence

`subconscious policy pair FILE` joins a ready shadow decision ID to two operator-verified outcomes.
Supply one JSON object with `schema: 1`, `decision_id` and `run` and `skip` objects. For each
outcome supply `outcome: "correct"`, `verified: true`, `all_spend: true`, explicit `usd`,
`basis` (`api` or `quota_estimate`), and matching `acceptance_ref`, `horizon` and
`evidence_ref` IDs. The references point to evidence kept separately. Totals cover all priced
work through the common horizon, including verification and repairs. Use zero only for an
evidenced zero. The CLI checks the receipt fields and join. The operator verifies the sources.

The command atomically saves a copy at `$SUBCONSCIOUS_STATE/policy-pairs/<decision_id>.json`.
An identical retry returns the saved receipt. A conflicting retry or an unavailable decision is
rejected. The shadow log remains intact. Pairing neither admits a policy nor starts a job.

For comparable external replay, collect the full eligible denominator and record failed, unknown
and unpriced cases alongside accepted receipts. Freeze the same predecision features, population,
acceptance and billing basis. Pair run and skip on the same input and support both arms with
evidence. Train, validate and test on disjoint decision families and sessions. Sequential replay
also needs the price and result of a real local read and priced stop/escalation outcomes through the
same horizon. Hide the result before the check and subtract any costs already charged at previous
steps. A single incumbent trace or zero-propensity alternate cannot supply that evidence. The
benchmark CLI currently runs the documented synthetic fixture.

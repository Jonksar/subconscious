# Shadow utility and the inventor

Utility estimates the model spend needed to reach a correct decision. It runs in shadow mode. The
ordinary used-rate rule still controls agent retirement and revival. The inventor is a separate worker
with a versioned identity. Its trials never enter the agent fitness selection paths, including ledger
recovery. There is no expiry date or automatic switch to fitness selection.

## Price cards

Set `SUBCONSCIOUS_PRICE_CARD` to an absolute path to a JSON file. Supply one row per model and effective date. Give
each row a durable version and use the exact model identifier reported by the harness. Each call
retains a snapshot of the rate in effect on the UTC date of the call. All four categories are required.
Explicit zero is valid for an unbilled cache category. Use `quota_estimate` for estimated subscription
quota consumption and `api` for API token prices. These sample rates are illustrative.

```json
{
  "schema": 1,
  "rates": [{
    "model": "claude-fable-5-2",
    "version": "example-quota-2026-12",
    "effective": "2026-12-01",
    "basis": "quota_estimate",
    "uncached_input_per_million": 15,
    "cache_read_per_million": 1.5,
    "cache_write_per_million": 18.75,
    "output_per_million": 75
  }]
}
```

Codex input totals include cache reads. Billing subtracts them from total input before applying
the uncached rate. Claude reports disjoint categories. Reasoning tokens already included in output are
charged once. Use a price card only when the reported categories support its rates.

Research, manual research, follow-up, manual review and tuning all record attempts. Failed or
declined runs are priced when model, usage and rates can be established. Old ledger rows, unfinished
calls, Codex logs that identify only the requested model, and unpriced calls remain unknown. A dry
run of `tune` records inference spend without applying the prompt.

For an unfinished attempt, stop its worker and reconcile the provider's final billing before running
`subconscious utility resolve FILE`. Find attempt IDs in `utility show` or `inventor status` under
`unresolved_attempts`. Supply one strict JSON record:

```json
{
  "schema": 1,
  "attempt_id": "ATTEMPT_ID",
  "basis": "api",
  "usd": 0.12,
  "evidence_ref": "provider-billing-reconciliation-0042",
  "worker_stopped": true
}
```

The operator confirms that the worker has stopped and the amount is verified. Explicit zero is
allowed only for evidenced no-spend. Missing amounts remain unknown; resolution never retries a
call or estimates its cost. It appends one ordinary finish record, preserves the start's attribution,
and rejects missing, ambiguous or already finished attempts. An active inventor worker blocks its
resolution. The first terminal record wins if a stopped worker later writes a duplicate finish.
Verified aggregate spend retains unknown model, token usage and token rates; only its cost is known
on the supplied billing basis. Inventor resolution must match the reservation's basis. It replaces
the reservation with verified spend, while an over-cap amount still pauses invention.

## Record and replay comparable decisions

Run `subconscious utility show [api|quota_estimate]` for active version IDs, population and cohort
totals, known subtotals, and coverage. Run `subconscious utility record FILE` to import one pair.
A recording is an immutable attribution to one primary version for one decision. Reuse its canonical
decision ID across notes about that opportunity. List all its research jobs, including declines and
failures. A genuinely silent opportunity has an empty list. Reserve a unique control ID for each
paired replay and use one stable evidence reference per decision and session. The ledger rejects
reuse of those identifiers or research jobs. Identifiers are local references. Keep private text in
the original evidence.

```json
{
  "schema": 1,
  "decision_id": "decision-0042",
  "control_id": "paired-control-0042",
  "session": "local-session-1",
  "cohort": "cache-expiry",
  "control_population": "incumbent-set-v1",
  "version_id": "VERSION_ID_FROM_UTILITY_SHOW",
  "jobs": [],
  "resolved_at": "2026-12-02T10:00:00Z",
  "acceptance_ref": "case-0042-acceptance",
  "horizon": "24h after decision",
  "control_outcome": "correct",
  "candidate_outcome": "correct",
  "basis": "quota_estimate",
  "evidence_ref": "case-0042-measurements",
  "paired": { "control_usd": 1.20, "candidate_usd": 0.40 }
}
```

For `paired`, enter metered main-agent and incumbent totals through acceptance for both arms. Use
the same task, incumbent population, acceptance test and observation horizon. The candidate's own
research and judging spend is linked from `jobs`, so leave it out of the entered totals. Main-agent
note reading and verification already count in the metered candidate arm. If either arm's totals
include incumbent research and judging from this ledger, list those fully accounted jobs under
`included_incumbent_jobs`. Use the same session and wait for their judging to settle. The report
shows their token spend but applies it to the paired comparison only once.

When the counterfactual is an estimate, supply `estimated` in place of `paired`. Use
`avoided_research_usd`, `avoided_rework_usd`, `extra_verification_usd` and `extra_harm_usd`.
Use the evidence reference to support the estimates. Count research that was part of rework only in
rework. Use an explicit zero for an evidenced zero and JSON null for an unknown. Use `failed` or
`unknown` when an arm did not reach verified correctness. A used note is uptake evidence and earns no
automatic savings.

`subconscious utility replay [BASIS]` applies the calculation to stored decisions and frozen rates,
including the per-decision outcome. It is a read operation. Matched trials and metered inputs are
provided by the operator. The report shows observed min and max for scored decision nets, counts
paired and estimated results separately, and leaves the proposed net and net per 100 null where
coverage is incomplete. An attempt priced on a different billing basis cannot fill a cost gap.
Unassigned historical spend is retained. Cost on a retired version remains in its cohort and in
its parent inventor's results.

```text
for each unique decision:
    if both arms reached the same acceptance bar:
        paired difference = control main/incumbents - candidate main/incumbents
        OR estimated difference = avoided research + avoided rework - extra verification - extra harm
    else:
        leave the difference unknown
    charge linked research and judging from the ledger once

for each version:
    sum eligible decision differences
    subtract every attempt for that version, including silent and failed attempts
    show proposed net per 100 when eligible count and costs are known

inventor fitness = sum of inventor children’s net utilities - inventor discovery/writing/evaluation
population net = unique decision differences - unique background and inventor calls
```

For example, one child nets **+$0.70** and another **−$0.20**. The inventor spent **$0.10**.
Inventor fitness is **+$0.40**. These same entries already contribute **+$0.40** to population net.
There is no second contribution from the rollup.

## Dashboard

Run `subconscious dashboard` and open the printed URL, normally `http://127.0.0.1:7843/`.
Use `--addr HOST:PORT` to choose another loopback address or port. The dashboard is read-only
and refreshes every five seconds while visible. Press Ctrl-C to stop it.

Choose a local calendar range (including today), sub-mind, project, and billing basis above the
charts. Selections stay in the URL fragment. Project is the last component of the run's working
directory, or `unknown` when absent. Each chart has a table view with its exact values.

- **Headline tiles** show priced spend, used notes, spend per used note, and measured net savings, with daily sparklines.
- **Funnel** follows wakes through trigger fit, note writing, delivery, judgment, and use, with the conversion from each previous stage.
- **Daily outcome trend** stacks declined, silent, unused-note, and used-note runs by finish date.
- **Used rate over time** plots each sub-mind's cumulative share of settled verdicts against the 20% retirement threshold.
- **Probation and persistence** shows selected verdict counts and used rates against both thresholds, alongside each sub-mind's current status.
- **Daily spend** shows priced background spend by day, with unpriced runs counted separately.
- **Spend per used note** compares priced spend per used note by sub-mind and reports spend for sub-minds with zero uses.
- **Stimulus yield** compares wakes, notes, and used notes for prompt, word, and turns triggers, with uses per 100 wakes.
- **Wake words** ranks the top 15 by wakes and splits them into used notes, unused notes, and wakes with no note.
- **Ignored note causes** shows delivery and research causes with a subtotal for each group.
- **Delivery lag** buckets time from research finish to delivery by used and unused notes, with a separate bucket for notes that expired undelivered.
- **Research cost per run** compares median and interquartile priced cost by sub-mind, with a thinner range for declines.
- **When research happens** shows runs by local weekday and hour, using wake time or finish time for older entries without a wake.
- **Learned intervals** shows recorded turns changes as steps, with reference lines at 25 and 1,000 turns.
- **Projects** ranks the top 10 by completed runs and splits them by the same four outcomes as the daily trend.
- **Utility evidence** shows decision coverage and a waterfall of known benefit, costs, and net using frozen accounting.
- **Sub-minds** is the sortable detail view for wakes, delivery, verdicts, learned intervals, and spend.

Paired main-and-incumbent cost differences have their own waterfall step because those records
store a single difference. The inventor lineage is already included in the population total.
The accounting shadow panel shows proposals and capacity for the whole 512 KiB log.
The footer shows ledger coverage, the latest event, and the state directory.

## Run the inventor

With no config, invention is off. Point `SUBCONSCIOUS_INVENTOR_CONFIG` at an absolute path to a
local JSON file. For example, with a matching price card and recent evidence:

```json
{
  "schema": 1,
  "enabled": true,
  "background": false,
  "scope": "local-research",
  "sessions": ["local-session-1"],
  "cohort": "cache-expiry",
  "public_topic": "Verifying cache expiry behavior",
  "incumbent_version": "VERSION_ID_FROM_UTILITY_SHOW",
  "public_incumbent_summary": "The incumbent checks for existing work on the task.",
  "model": "claude-fable-5-2",
  "budget_usd": 1,
  "call_cap_usd": 0.2,
  "cooldown_minutes": 60,
  "public_sources": [
    {
      "lens": "authoritative",
      "public_reference": "https://example.com/official-spec",
      "public_finding": "Replace this with a verified vendor specification and finding."
    },
    {
      "lens": "outside_practice",
      "public_reference": "https://example.org/case-study",
      "public_finding": "Replace this with a verified comparable implementation and finding."
    }
  ],
  "held_out": [
    {"sanitized_context": "We will change the expiry policy for cached lookup results.",
     "want_wake": true, "incumbent_woke": false},
    {"sanitized_context": "We will fix a typo in a cache field description.",
     "want_wake": false, "incumbent_woke": false}
  ]
}
```

- `subconscious inventor status` shows permanent protection, budget and pause status, publications
  and trial failures with check reasons.
- `subconscious inventor run` considers fresh evidence. Set `background` to true to queue a detached
  worker when `utility record` commits a fresh, scoped comparison. Duplicate imports, utility replay
  and ordinary hooks do not launch inference. A decision received while a worker is busy remains in
  the ledger for the next eligible run. There is no timer.
- `subconscious inventor inspect CHILD_ID` shows the exact draft and replay results. Review them
  before `subconscious inventor admit CHILD_ID`. Admission requires unchanged scope, an active
  incumbent, the original replay set and a spare loader slot. Legacy configured agents and built-ins
  retain priority. `subconscious inventor withdraw CHILD_ID` reverses the admission and retains history.
- Set `enabled` to false to pause invention, or use the existing global `subconscious off`. Operator
  pause, budget and cooldown are independent of fitness. Children start on ordinary probation and
  remain subject to normal retirement. A published child prompt is immutable.

The operator approves public source references, summaries, and sanitized replay contexts in the config.
Use actual public findings and observed incumbent trigger results. The worker does not fetch arbitrary
URLs. It mines recent eligible, resolved comparisons for aggregate success and failure counts and
does not send session IDs, prompts, notes, transcripts or local ledger references to the inventor
model. Optional `control_approach` and `candidate_approach` fields classify evidenced approaches
as `direct`, `authoritative`, `outside_practice` or `prior_local`. The inventor receives only
the aggregate correct and failed counts for these categories. Held-out contexts go only to evaluation. The isolated Claude invocation uses a scratch
working directory, disables tools, and requires credentials that work with Claude's bare mode.
Use the exact Fable 5.2 or Opus 5.5 ID reported in its usage result. Missing or unexpected identity
halts the trial.

```text
on an opted-in fresh decision:
    queue a detached worker if a slot is available

worker:
    acquire inventor guard; check enabled, price, budget, cooldown and candidate limits
    resume the scope cursor and tally bounded, recent resolved comparisons
    reserve and record spend before each call
    discover using public authoritative evidence, outside examples and local outcomes
    choose new, improve an ordinary incumbent, or do nothing
    have the approved model write bounded plain Markdown
    replay its semantic trigger on held-out positives and negatives
    publish only if all pass and at least one improves on the incumbent
    admit only on explicit request, without overwriting an agent file
```

An exploration budget is cumulative for the state directory and uses one billing basis. Before calls
the worker reserves the configured per-call cap, uses Claude's one-turn budget option and reconciles
reported usage. The provider can report an overrun after a call. Overrun, missing metering or an
unfinished reservation pauses further invention. The worker considers at most 24 fresh scoped
observations, proposes one candidate per run and publishes at most 16 per state directory. It allows
one publication for a given cohort, incumbent and held-out set. It stores a scoped cursor and reads
the ledger to rebuild its index. This suits a local ledger.

Held-out passage tests the semantics of the trigger in a closed replay. It does not measure live
delivery timing, an actual main-agent correction, or realized savings. Record those outcomes with
comparable evidence during probation.

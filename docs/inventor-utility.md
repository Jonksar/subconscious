# Utility and the inventor

Utility estimates the model spend needed to reach a correct decision. The rule value report determines
wake shares and retirement under the [persistence rules](how-it-works.md#persistence). The inventor is
a separate worker with a versioned identity. Its trials do not count as live evidence in the rule value
report, including during ledger recovery.

## Price cards

Put the price card at `~/.config/subconscious/prices.json`, or set `SUBCONSCIOUS_PRICE_CARD` to an
absolute path to another JSON file (set it empty for no card). The default location makes every
session price alike, whatever project it runs in. Supply one row per model and effective date. Give
each row a durable version and use the exact model identifier reported by the harness. Each priced call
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

Codex input totals include cache reads and, when Codex reports `cache_write_input_tokens`, cache
writes. Billing subtracts both from total input before applying the uncached rate, and charges writes
at `cache_write_per_million`. Usage is invalid if cache writes exceed the input remaining after cache
reads. Codex reports one write count with no duration, so use the rate of the provider's default cache
retention there. Claude reports disjoint categories. Reasoning tokens already included in output are
charged once. Use a price card only when the reported categories support its rates.

Codex calls without a reported serving model stay unknown in dollars by default. Set
`"price_unreported_as_requested": true` on a rate row to price them as the requested model instead.
This fallback requires a complete log scan with no named model on any line. With this opt-in, any
different named model leaves the call unpriced, even if the price card has a rate for it. Calls priced
by the fallback carry `"identity": "requested"`.

Research, manual research, binding, follow-up, manual review and tuning all record attempts. Failed or
declined runs are priced when model, usage and rates can be established. A dry run of `tune` records
inference spend without applying the prompt.

`subconscious value` and dashboard spend can price stored unpriced research, binding and judging calls
from retained usage and the current card. Older research rows can supply usage from valid input,
cached-input and output totals. Requested-model fallback requires an opted-in rate effective at the call's start, an empty or
matching stored model, and no rejected or differing identity evidence. Retained research and binding
Codex logs must scan completely without a differing model or unverified identity. A missing log counts
as unreported and is covered by the opt-in; an unreadable log leaves the cost unknown.

Rate selection uses the stored `priced_at` call start, or the research job or attempt start for older
calls. An older attempt without its own start uses its job's start. Already priced calls keep their
recorded cost and rate, and measurement does not rewrite the ledger. Missing usage, start times or
eligible rates, and unfinished calls, remain unknown in dollars, never zero.

Unfinished attempt IDs appear under `unresolved_attempts` in `subconscious utility show` and
`subconscious inventor status`. Their cost remains unknown. An unfinished inventor call retains
its reservation and pauses further invention.

## Record and replay comparable decisions

For API pricing of a replay, run `subconscious utility price USAGE.json` with
`SUBCONSCIOUS_PRICE_CARD` set. A usage manifest is `{"schema":1,"control":[...],"candidate":[...]}`.
Each array contains the main-agent calls through verification, each with its exact `billed_model`,
UTC or offset timestamp `at`, and disjoint integer counts: `uncached_input`, `cache_read`,
`cache_write_5m`, `cache_write_1h`, and `output`. Explicit zero means the provider reported no
usage in that class. Don't infer a duration from an aggregate cache write count. A card's
`cache_write_per_million` supplies the five-minute rate for this quote; optional
`cache_write_1h_per_million` supplies the one-hour rate. The quote refuses missing usage or prices
and prints each arm's main-agent total and the dated rates used. It neither writes the ledger
nor verifies correctness. When importing a comparison, add any incumbent work to the arm totals
and link the candidate's separate background jobs as described below; do not treat the quote
alone as net savings.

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
research, binding and judging spend is linked from `jobs`, so leave it out of the entered totals.
Main-agent note reading and verification already count in the metered candidate arm. If either arm's totals
include incumbent research, binding and judging from this ledger, list those fully accounted jobs under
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
    charge linked research, binding and judging from the ledger once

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

## Rule value

`subconscious value` estimates what each rule is worth from the last 7 days of logs and publishes
the policy and report described below. `subconscious value DAYS` measures an explicit window of
1 to 365 days without changing policy, the saved report or history. A rule
is one sub-mind under one stimulus: `prompt`, `turns`, or one trigger word (`word:deprecated`), so a
word that does not pay can be dropped on its own. Detached workers also refresh the standing report
as described below. Measurement calls no model and re-runs nothing. The method does not assume a
task domain: it reads the host's transcripts by shape (messages, tool calls, human turns).

```text
utility per wake = P(note) × (P(used | note) × G − attention − judging) − research
break-even       = (research / P(note) + attention + judging) / P(used | note)
```

| Term | Source |
|---|---|
| `P(note)`, `P(used \| note)` | Ledger counts per rule, as Beta posteriors shrunk toward the population rate (4 pseudo-observations), with 90% intervals |
| research | Research calls plus every recorded binding attempt attributed to the waking job, per wake. All research runs and recorded binding attempts must be finished and priced |
| judging | Priced judging calls in the ledger, per observed note |
| attention | The note's tokens at the next main-agent step's observed cache-write duration, or its uncached input rate when creation is explicitly zero. Absent or ambiguous creation usage leaves initial attention unknown. Every later step uses its model's cache-read rate |
| `G`, the worth of a used note | One population-wide number: dollars of discarded work in the 30 minutes after a *missed* note (expired, late or unseen) minus the same after a *used* note |

`G` needs at least two priced notes in each arm of the selected contrast. With enough notes but
no discarded work in any note's 30-minute window in either arm, its `mean`, `lo` and `hi` stay JSON
null, and the report's `unknown` list explains the absent outcome. Rule utility stays unknown and
rules remain `explore`. This applies to both missed-versus-used and withheld-versus-delivered notes.

Discarded work is main-agent spend whose result was thrown away. Two markers are counted, both
independent of what the task is: the next human message rejects the turn (`corrected`), or a later
write exactly reverses an earlier write to the same target (`undone`). Claude Code's host-written
messages with model `<synthetic>` are excluded from agent steps because no model call occurred.
Each main-agent message is priced once from its own usage with the card in `SUBCONSCIOUS_PRICE_CARD`.
A message with an unknown model or a non-standard tier, region or speed has no price, and anything it
touches is reported as unknown, never zero. Research, binding and judging calls must also have an
`api` rate to combine with these API-priced gains, either recorded with the call or established under
the [stored-call pricing rules](#price-cards). Quota estimates and calls without an eligible rate stay
unknown for their rule.

Aggregate session spend and discarded work count only steps inside the reporting window. Missing
timestamps exclude a session from priced aggregates; missing or out-of-order timestamps leave note
attribution unknown. Subagent sidechains are excluded. Missing delivery observations or unknown
attention costs leave the rule's mean attention cost unknown.

Binding cost stays with the job recorded by the binder, including failed and retried attempts,
whether its note is delivered, withheld, expired or merged. Each attempt is charged once; batch
siblings do not share or repeat that charge. The `research` term includes this cost outside the
note-probability term, so a note's delivery outcome cannot erase its binding spend.

Each rule gets a call. `retire`: at least 20 wakes and utility is below zero even at the optimistic
end of every interval. `keep`: utility is above zero at the pessimistic end. `explore`: everything
else. These calls are the only selection rule: the learning loop below acts on them.

### The learning loop

Without a window, `subconscious value` measures the last 7 days and then does three things. It
writes `rules.json`, the policy the hook follows. It saves the report as `value.json`. It appends
the report to `value-history.jsonl`. Detached research and follow-up workers do the same after their
work completes whenever the last report is at least six hours old. Hooks do not run this measurement.

The policy holds two numbers per rule. `wake_share` is the share of a rule's stimuli that wake it:
1 for a `keep` rule or one that cannot be valued yet, the fraction of its utility interval above
zero with a 0.05 floor for an `explore` rule, and 0.05 for a `retire` rule, so a retired rule still gathers the
evidence that could bring it back. `need_for_learning` scales withholding (below). The hook draws
both from a hash of the wake or job ID and reads only this file, never the ledger.

A sub-mind retires only when `prompt`, `turns`, and each currently configured trigger word all have a
`retire` call. Missing rules prevent retirement; removed words do not count. Variants follow the same
rule, and a revived sub-mind gets seven days before a new report can retire it again.
Automatic variation uses the same value report. See [Persistence](how-it-works.md#persistence) for
writer models, eligibility, limits and settings.

See [Dashboard](#dashboard) for the value report's headline, trend and rule table.

### Withheld notes

Notes are not missed at random, so the missed-versus-used contrast can be biased. To get an unbiased
one, the hook holds back a small random share of finished notes: the note is written, logged as
`withheld` and never shown. The same follow-up that checks delivered notes checks withheld ones,
asking whether the agent did on its own what the note said, and records a `checked` row that never
counts toward a sub-mind's used rate or retirement. Once 20 withheld and 20 delivered
notes sit in priced sessions, `G` becomes discarded work after withheld notes minus after delivered
ones, per delivered note, weighted by the logged probabilities.

Set `SUBCONSCIOUS_WITHHOLD=0` to disable withholding. Unset or any other value keeps the fixed
policy below; the variable does not set a probability.

Withholding costs the value of the note, so it follows the need for learning. The share for a rule
is the fixed ceiling of 0.5 times that rule's need: 1 while zero sits
in the middle of its utility interval or nothing is known, falling to 0 as the interval moves off
zero and the keep-or-retire call is made. An even split is the fastest way to the first 20 withheld
and 20 delivered notes, so a rule starts there. The draw
depends only on the job ID, and the hook reads only the policy file, never the ledger. Retrying a
note under the same policy keeps both its probability and its withholding decision unchanged.

Limits. `G` rests on rare discarded work, so its interval is wide. The used verdict comes from the
judge model. The markers are a lower bound on discarded work.

## Dashboard

Run `subconscious dashboard` and open the printed URL, normally `http://127.0.0.1:7843/`.
Use `--addr HOST:PORT` to choose another loopback address or port. The dashboard is read-only
and refreshes every five seconds while visible. Press Ctrl-C to stop it.
Dollar totals keep recorded costs and rates. Stored unpriced calls can gain a price under the
[stored-call pricing rules](#price-cards), without rewriting the ledger.
When no selected call has a dollar price, spend charts use reported tokens, including older runs with
usage but no confirmed model identity. Tokens do not establish dollar cost or savings. Calls without
usage remain unknown.

Choose a local calendar range (including today), sub-mind, project, and billing basis above the
charts. Selections stay in the URL fragment. Project is the last component of the run's working
directory, or `unknown` when absent. The utility headline, trend and rule table use the saved value
reports for the state directory, independent of these activity filters. Activity charts have table
views with their exact values.

- **Headline tiles** lead with the latest value report's wake-weighted utility per 1,000 wakes among valued rules and how many rules are valued. Background spend, used notes and cost per used note follow, each with a daily sparkline. Positive amounts include `+`. The utility verdict and amount are green for `▲ Saving money`, red for `▼ Costing money`, and neutral for `Break-even`, `No rule valued yet` or `Not measured yet`.
- **Rule utility over time** plots that utility across reports on the latest report's note-value basis only, since a basis change measures a different note value. The summary and chart tooltips retain rule coverage and unknown-cost warnings. Its table lists every rule in the latest report with wakes, notes, break-even, utility interval, call, wake share and learning need. **Blocked by** names the missing research, attention or judging costs for an unvalued rule, or `note value` when those costs are known. Valued rules show `—`.
- **Funnel** follows wakes through trigger fit, note writing, delivery, judgment, and use, with the conversion from each previous stage.
- **Daily outcome trend** stacks declined, silent, unused-note, and used-note runs by finish date.
- **Used rate over time** plots each sub-mind's cumulative share of settled verdicts.
- **Daily spend** shows priced background spend by day, or token categories when prices are unavailable, with unpriced runs counted separately.
- **Spend per used note** compares cost per used note by sub-mind in dollars or tokens and reports spend for sub-minds with zero uses.
- **Stimulus yield** compares wakes, notes, and used notes for prompt, word, and turns triggers, with uses per 100 wakes.
- **Wake words** ranks the top 15 by wakes and splits them into used notes, unused notes, and wakes with no note.
- **Ignored note causes** shows delivery and research causes with a subtotal for each group.
- **Delivery lag** buckets time from research finish to delivery by used and unused notes, with a separate bucket for notes that expired undelivered.
- **Research cost per run** compares median and interquartile cost by sub-mind in dollars or tokens, with a thinner range for declines.
- **When research happens** shows runs by local weekday and hour, using wake time or finish time for older entries without a wake.
- **Projects** ranks the top 10 by completed runs and splits them by the same four outcomes as the daily trend.
- **Sub-minds** is the sortable detail view for wakes, delivery, verdicts, configured intervals, and spend.

Paired replay evidence is reported by `subconscious utility`, not the dashboard.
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
  pause, budget and cooldown are independent of fitness. Children are valued like any other
  sub-mind and remain subject to normal retirement. A published child prompt is immutable.

The operator approves public source references, summaries, and sanitized replay contexts in the config.
Use actual public findings and observed incumbent trigger results. The worker does not fetch arbitrary
URLs. It mines recent eligible, resolved comparisons for aggregate success and failure counts and
does not send session IDs, prompts, notes, transcripts or local ledger references to the inventor
model. Optional `control_approach` and `candidate_approach` fields classify evidenced approaches
as `direct`, `authoritative`, `outside_practice` or `prior_local`. The inventor receives only
the aggregate correct and failed counts for these categories. Held-out contexts go only to evaluation.
The isolated Claude invocation uses a scratch working directory, disables tools, and requires
credentials that work with Claude's bare mode. Bare mode ignores your Claude login.

Optionally set `SUBCONSCIOUS_CLAUDE_TOKEN_COMMAND` to the absolute path of an executable that prints
one API token to stdout. Subconscious runs it without a shell or arguments before each discovery,
writing and evaluation call. Only these isolated inventor calls receive its token as
`ANTHROPIC_AUTH_TOKEN`. The token is never saved to the ledger, state or logs, or included in errors.
Relative paths, failed helpers, and empty or multi-word output stop the trial with a token-free
reason naming the setting, without reserving that call's budget. Leaving the setting unset preserves
existing credential handling. Ordinary
`subconscious tune` calls do not use the helper.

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
comparable evidence while the child is being valued.

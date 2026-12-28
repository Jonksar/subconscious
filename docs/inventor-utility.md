# Utility and the inventor

Utility estimates the model spend needed to reach a correct decision. A rule's value comes from the
experiment's [estimate](#rule-value) under the [persistence rules](how-it-works.md#persistence). The
inventor is a separate worker with a versioned identity. Its trials do not count as live evidence in
the estimate, including during ledger recovery.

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
    "version": "example-api-2026-12",
    "effective": "2026-12-01",
    "basis": "api",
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

Fallback, tuning and inventor calls run on Claude Code and record the cost it reports for each model,
with basis `api`. They need no rate row, and a call without a reported cost, or whose
cost Claude Code marks as `unknown`, stays unknown. The inventor
still needs an `api` row for its model before it reserves budget. A state directory with inventor calls
recorded under `quota_estimate` stays paused, because its budget cannot change basis. Reports and
comparisons under `quota_estimate` count these Claude calls as unknown spend.

Codex calls without a reported serving model stay unknown in dollars by default. Set
`"price_unreported_as_requested": true` on a rate row to price them as the requested model instead.
This fallback requires a complete log scan with no named model on any line. With this opt-in, any
different named model leaves the call unpriced, even if the price card has a rate for it. Calls priced
by the fallback carry `"identity": "requested"`.

Research, manual research, binding, follow-up, manual review and tuning all record attempts. Failed or
declined runs are priced when model, usage and rates can be established. A dry run of `tune` records
inference spend without applying the prompt.

Settlement, the estimate and dashboard spend can price stored unpriced research, binding and judging calls
from retained usage and the current card. Older research rows can supply usage from valid input,
cached-input and output totals. Requested-model fallback requires an opted-in rate effective at the call's start, an empty or
matching stored model, and no rejected or differing identity evidence. Retained research and binding
Codex logs must scan completely without a differing model or unverified identity. A missing log counts
as unreported and is covered by the opt-in; an unreadable log leaves the cost unknown.

`subconscious estimate` warns first when the card cannot be read or a model in recent transcripts has
no rate. Add the rate to the card in use, which is the one `SUBCONSCIOUS_PRICE_CARD` names if it is
set, with an effective date no later than the model's first use. Earlier calls stay unpriced otherwise.

Rate selection uses the stored `priced_at` call start, or the research job or attempt start for older
calls. An older attempt without its own start uses its job's start. Already priced calls keep their
recorded cost and rate, and measurement does not rewrite the ledger. Unfinished calls and calls
without a start time or eligible rate have unknown cost. Missing usage also leaves cost unknown
unless a [binding proof](#recovering-historical-price-evidence) shows the call never started.

#### Recovering historical price evidence

`subconscious utility recover-prices` is a local dry run. Add `--apply` to save a private
`billing-proofs.json` beside the ledger, then run `subconscious estimate --refresh`. This does
not send a prompt, retry research, edit the ledger or reopen settled outcomes. It affects
reconciliation, newly settled bills and dashboard spending. A previously settled missing sub-mind bill
remains missing for the original experiment, unless its main bill is settled again. Raw ledger exports do not include these proofs.

The former 256 KiB line limit rejected complete Codex tool results. The reader now inspects
structured `item.completed` lines up to an 8 MiB scanner limit, including nested model names.
An incomplete scan still blocks requested-model fallback. A separate bounded reader can retain
the final usage even when a tool result is too large to price.

Creating either proof requires the original job, matching log timestamps and an API rate that
opts into requested-model pricing at the call's start. Historical research also requires complete
JSON events, an oversized event, matching usage and no model evidence.

For binding without usage, the entire log must match the `cua_repl` plugin transport error
that proves no call started. The call counts as zero spend only while the dated API rate opts
into requested-model pricing, and it does not count
as a run with reported tokens. Other failures and timeouts without usage stay unpriced. The file
holds fingerprints and log metadata, never log text.
Changed logs invalidate their proof; rerun with `--apply` before pruning to persist revocations.
Proofs can outlive routine run-directory cleanup. Move the file aside and refresh to disable them.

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

A rule is one sub-mind under one stimulus: `prompt`, `turns`, or one trigger word
(`word:deprecated`). `subconscious estimate` fits [settled outcomes](how-it-works.md#persistence)
into the rule's saving G, its operating cost C and its utility U = G − C, per eligible cluster with
90% intervals, beside the system saving N. A number is trusted only when every check of
[Trusting the Estimate](design/goal.md#trusting-the-estimate) that blocks it has passed; otherwise it
is reported unknown with the blocking check. Any unknown cost makes the quantity built on it unknown,
never zero.

Cost fitting waits for [uncensored support](plans/goal-delivery.md#s6-the-model). Without it,
the affected cost quantities stay unknown with a support reason rather than a model error.

Outcomes proven [unanswered](design/goal.md#missing-data) are left out of the fit, learning cost,
wake rate and displayed cluster counts. The arm balance check reports them.

C carries U's checks, including spend support; learning cost carries G's checks. Utility per wake
divides U by the rule's observed wakes per eligible cluster in its latest assignment period with
complete, answered rule-cost windows. Both counts use only those windows and exclude failed launches.
The report names that wake-rate period. Without complete windows or any wakes, utility per wake stays
unknown; displayed cluster counts still cover all periods.

### Continuous randomized comparison

The separate `continuous` report includes the policy comparison below, a
[permission-to-deliver comparison](policy-inference.md#permission-to-deliver-holding-research-available)
and, as `typical`, the [typical-session comparison](design/goal.md#typical-session).
The policy comparison measures the deployed policy against switching research off.
It is exploratory. It is not the predictive, uncapped N, a decision to retire a rule or evidence of
unchanged task quality. Every measured cluster in the ledger past its full horizon enters, even when
it cost nothing, produced no note, closed early or still lacks a final bill. Pending horizons stay separate.
The rolling display window and Activity filters do not narrow this comparison.

For holdout probability h, cap main plus linked background spend at $100 per cluster, including
linked learning. This limits the influence of large bills and makes missing-cost sensitivity finite.
It also discards real dollars above that threshold. For an off assignment count (1−h)/h times the
capped main cost; for enabled count minus the capped combined bill. Average over **all** mature
assignments. Positive favors research. Weighting follows the recorded probabilities, not the observed
arm split. An inconsistent draw or a missing arm prevents publication. For incomplete bills use both
the known floor and the cap, reversing endpoints for deductions. Never infer the sign of the true
effect from this missing-data range alone.

The uncapped experimental score applies the same assignment weights without clipping. A genuine
zero contributes zero and counts in the denominator. A missing enabled charge opens the lower
endpoint; a missing off charge opens the upper endpoint. With complete bills, both endpoints give
the same score. Both the capped and uncapped scores use main and background spend recorded in the
settled rows. Later price recovery does not change those amounts or fill in missing charges. The one
exception is a main bill missing only for want of a model's rate: adding the rate settles the whole
outcome again, background spend included, if its
[transcript steps are still there](plans/tasks/s5-settlement.md#outcomes-outcome_settled-idempotent-per-logic-version). The
endpoints describe the realized score before sampling uncertainty, not bounds on the population
effect. Neither comparison overrides quality checks or the predictive model's trust requirements.

At one prespecified look, with independent clusters and fixed probabilities, each complete score
has range width 100/h. The displayed conservative radius is sqrt(log(40) × sum((100/h)²) / 2) / n
by Hoeffding's inequality. It is not valid for repeated testing, dependent work or adaptive stopping.
The CLI keeps this fixed-look radius as a precision diagnostic alongside the
[repeated-look intervals](policy-inference.md). The dashboard uses the latter for new reports;
older reports retain their single-look label. Keep checking the original acceptance,
coverage, drift and concentration diagnostics separately.

The same comparison runs separately on lookup, verification, correction, disputed-advice and
residual response bills. These are proxies, not individual causal effects or evidence of quality.
Markers are applied identically in both arms before discarding text. Each response enters one bucket,
with disputes first, then self-corrections, checks, lookups and other work. Each comparison has its own
cap; do not add them. New complete system-cost settlements retain aggregate `work_v1` dollars without
response text. Existing v4 outcomes stay unchanged; legacy labels use the lifetime transcript scan
only if their sum matches the settled main bill.
The separate first-insertion estimate uses one token per four bytes, rounded up per message,
at the first main response's input or cache-write rate within an hour. Neither that allocation
nor a quoted response is an additional bill. Legacy deliveries may lack text or omit the wrapper.

### Adaptive exploration

At each normal period boundary the detached worker takes the eligible rules seen since the last
learning switch and sets the next period's [watch assignments](how-it-works.md#assignment).
A silent watched rule still enters the comparison.
This tests the marginal effect of watching one rule in the current mix, not the sum of rule effects.

Start at 50%, keep shares between 10% and 90%, and require five mature assignments on each side
before adjusting. Use total cluster
loss bounded to [0,1] by dividing the capped bill by $100. A documented acceptance failure gets
loss 1. Incomplete quality or cost evidence spans the known floor to 1. Compute separate weighted
means in each arm with weights inverse to its draw probability. For the skip-minus-watch loss
interval choose the endpoint nearest zero, or zero when it spans both signs. Divide by the square
root of the sum of reciprocal effective sample sizes (each size is squared sum of weights divided
by sum of squared weights). The next share is 0.1 + 0.8 times the logistic of this score. Consistent
advantages concentrate assignments; ambiguity restores exploration. This allocation heuristic is
not a confidence test, a monetary spending guarantee or a substitute for the system holdout.

### Refreshing estimates

`subconscious estimate --refresh` writes the result to `estimate.json` in the state directory; the
detached settle run does the same after it writes an outcome or a proof that one was unanswered. The
estimate also counts, for each arm, the clusters past their window that have no cost row yet.
A collision or a learning switch ends the window early. Clusters started while learning was off are
not counted. `subconscious estimate --json` prints
the payload without writing it, and `--checks` prints the checks alone.

Retirement state and retained manual commands follow [Persistence](how-it-works.md#persistence).

## Dashboard

Run `subconscious dashboard` and open the printed URL, normally `http://127.0.0.1:7843/`.
Use `--addr HOST:PORT` to choose another loopback address or port. The dashboard is read-only.
Estimate and Activity refresh every five seconds while visible. Press Ctrl-C to stop it.
Dollar totals keep recorded costs and rates. Stored unpriced calls can gain a price under the
[stored-call pricing rules](#price-cards), without rewriting the ledger.
When no selected call has a dollar price, spend charts use reported tokens, including older runs with
usage but no confirmed model identity. Tokens do not establish dollar cost or savings. Calls without
usage remain unknown.

Choose a local calendar range (including today), sub-mind, project, and billing basis above the
charts. Selections stay in the URL fragment. Project is the last component of the run's working
directory, or `unknown` when absent. Activity charts have table views with their exact values.

The **Notes** tab loads a private snapshot when you first open it. It pairs each note with its recorded
request or recent work excerpt, trigger, delivery status and any review, where available. Expand the
trigger rule, sources or review evidence for detail. Search and filter locally across all dates;
**Show older notes** appends older matches. **Not reviewed** is separate from **Ignored**.
Use **Refresh notes** to reload the snapshot; automatic updates leave the list alone. A review records
a judgment about use, not proof of savings. Notes and context may contain sensitive text. Keep this
tab out of screen shares. Private excerpts stay out of the default dashboard response. The Notes
request reads the ledger and the optional historical assessments described below, without reading
original transcripts or calling a model.

The **Estimate** tab, shown first, reads `estimate.json` and shows its age separately from the live
record updates. It validates the cached report against current inputs in the background.
Successful validation restores only
the trust allowed by the report's checks. Changed report inputs or an expired report window leave the
cache `stale` until it is refreshed; a missing cache is reported too. The dashboard never fits a model.

Rows from segments and clusters that began after estimate generation do not by themselves make
the cache stale. Later evidence that changes what was measured still does. Validation includes
spend and recording coverage for the [unmeasured-spend guard](design/goal.md#trusting-the-estimate),
even outside the rolling display window.

A data request waits up to two seconds for validation, with one shared wait budget per request.
If validation is still running or its input signature has changed, the response marks the estimate
`checking` with nothing trusted; a later poll shows the result. Trust is served only for a validation
completed for the current input signature. After a scan longer than ten seconds, validation rests
for the scan duration (at most one minute). Changed inputs remain untrusted during that pause.
If records keep changing while a response is assembled, `/data.json` returns 202 without a body
or ETag and asks the browser to retry in five seconds. The dashboard labels any previous records
and removes the earlier estimate until a consistent response arrives. Read failures still return 503.

The [continuous randomized comparison](#continuous-randomized-comparison) appears under
**What makes up net utility**. A current cache shows the capped missing-cost range and a separate
interval for sampling uncertainty, plus proxy work comparisons and watch shares. It also shows the
uncapped realized score per cluster before sampling uncertainty. Incomplete bills can leave it
unbounded on one or both sides. New reports include a separate cohort-acceptance interval and
counts of zero, positive and incomplete main bills by arm, plus incomplete background totals.
Once both arms have clusters past their horizon that were assigned at a holdout of 0.5, the typical-session interval appears too.
The expanded **Randomized comparison and exploration** details also show the delivery comparison and
[missing-charge sensitivity](policy-inference.md#sensitivity-of-the-uncapped-score) when available.
See [policy inference](policy-inference.md) for their interpretation. While `checking`, all displayed
comparison details are labelled as saved snapshots pending validation. A stale cache hides the comparison.
If the last completed input check matched exactly the same unexpired report but live files changed,
`last_match` marks that historical result. The dashboard can then show saved work and first-insertion
amounts while rechecking. A different report, an expired report or a failed check loses that marker.
The marker never authorizes trusted savings, rule decisions or a claim that the latest inputs match.

Net savings per cluster shows N and its 90% interval only when the cache is current and the system
and N are trusted. Otherwise the dashboard explains what prevents a savings claim. When complete
system costs exist, it shows the observed average main-agent cost and sample size across the ledger
for the **Off** holdout group and the **Enabled** group assigned research. These table averages exclude
background costs and incomplete observations. Missing background prices are counted separately for Enabled clusters
and do not exclude their known main-agent costs. A group with no complete costs shows
**No complete costs**, not $0. The difference between the averages is not an estimate of savings.

The observed enabled cost per cluster adds all complete enabled clusters' main-agent costs and
known background costs recorded at settlement, then divides by the number of complete enabled
clusters. A cluster with only partially priced background work contributes its main-agent cost and
recorded background subtotal and stays in the denominator. Earlier incomplete bills may have no
subtotal. They contribute only their main-agent cost: the dashboard never reopens settled outcomes
to fill a display field when the original transcript may have expired.
The dashboard shows how many complete enabled clusters have a fully priced background total,
the number missing a total, and the main-agent subtotal for those missing a total. With any background
totals missing, the combined average is a lower bound. A recorded $0 background total counts as priced.

Failed checks from the saved report show explanations, including rule scope where applicable.
Workspace checks follow the
[deployment-scoping rules](design/goal.md#trusting-the-estimate). Checks without evidence share
one sentence. When the report provides deployment-only scope, the page states that limit.
The rule table appears only for current, trusted rule utilities. Its other quantities show
**Not trusted** unless individually trusted. Per-wake utility, check evidence and acceptance
diagnostics remain in `subconscious estimate` and `subconscious estimate --checks`.

Recorded activity counts cluster starts, closures and closures caused by overlapping work across
the whole ledger, independently of the saved estimate and Activity filters. It shows the first
scheduled end date among open clusters when known, and settled outcome records by status.
Outcome records are not cluster counts: one cluster can produce several system and rule cost and
acceptance records. Replay evidence is separate.

**What makes up net utility** shows the [seven components](design/goal.md#net-utility-visibility).
The first four rows show review evidence in dollars across all recorded deliveries. With a current
cache, they also show available [activity comparisons](#continuous-randomized-comparison) per mature
cluster. Activity filters affect neither. **Review coverage and pricing** gives the signal counts
and coverage. Review prices are descriptive, not component estimates to add to net.
In particular, a review that identifies a course correction
cannot tell whether the agent would otherwise have repeated the work.

For verification or harm the dollar amount is the subtotal of unique main-agent responses containing
the supporting quotes. The existing judge pass matches normalized whitespace within one message in
its excerpt. Matching multiple messages or crossing a message boundary gives no price. The worker
uses that message's recorded usage and dated API rates, not a model-generated amount, and records
the USD value and hashed message ID in `quote_cost`. The whole call may include unrelated work and
exclude later checks. A shared response counts once for the same effect and price; conflicting
effects or prices exclude it. These bills are already in main-agent spend. Dollar evidence in polling
contains only aggregate counts and dollars, without quotes or call hashes.

For avoided work, only independently priced comparable work is shown as a repeat benchmark. This
is a full-repeat scenario, not an estimate of the probability of repetition or the saving. Missing
comparisons and missing bills do not display as $0. A recorded zero price remains $0. Repeat
benchmarks use the same rule for duplicate and conflicting attributions. For each effect, multiple
distinct benchmarks display as a total with their count, alongside the total number of recorded cases.
The optional private `dashboard-effect-prices.json` in the state directory maps the historical
fingerprint below, with the effect string appended as the fifth array element, to an object.
Each value may contain a `quote`
for an older matched response, a `benchmark` for comparable research or rework, or both.
Each price is an object with `call_hash` (a stable digest identifying the priced call or comparison) and
`usd` (nonnegative API dollars). Native quote prices take precedence. Removing this file removes
only these supplemental prices. An unreadable or malformed file shows **Historical dollar evidence
could not be read.** Native quote prices remain available. Do not commit this file or include it in
evidence shared publicly.

Each note uses its latest recorded review. A review of a used note can identify one primary effect
supported by a quote from the following messages, or explicitly find none.
Automatic follow-ups classify new used notes during the existing review call. Reviews without a
classification, including older ones, are not zero-effect observations. To display previously
assessed evidence without rewriting the ledger, the dashboard also reads the optional local file
`dashboard-effects.json` in the state directory. It maps `contentID([]string{job, note, evidence, reason})`
(SHA-256 of the bytes returned by Go's `json.Marshal`, lowercase hex) to `research`, `rework`,
`verification`, `harm` or `none`. Hash the compact four-string JSON array in that order, with no
trailing newline. Use `json.Marshal`'s default HTML escaping: `<`, `>` and `&` become `\u003c`,
`\u003e` and `\u0026`. U+2028 and U+2029 become `\u2028` and `\u2029`; other non-ASCII characters
remain UTF-8. Only use `none` for a reviewed passage without a clear signal. Omit unassessed entries.
Use the job ID, original finished note text, and the latest review's exact evidence and reason.
Changing any of these invalidates the historical match. Only delivered, used notes with a quote
qualify, and the map only fills an empty native classification. Keep this file and its fingerprints
private. Estimate picks up file changes on its next refresh; Notes requires **Refresh notes**.
The dashboard labels retrospective assessments separately and, when any are present, shows their
count alongside the automatic count. Removing the file hides these assessments without affecting
the experiment, review queue or automatic review results. An unreadable or malformed file shows
**Historical assessments could not be read.** Automatic classifications remain available.
The coverage count includes explicit findings of no effect and reports how many had no clear effect.
Without assessments, the first four rows show **Not assessed** for review evidence even when an
activity comparison is available. Otherwise, a row without priced review evidence shows
**No priced comparison** for avoided work or **No priced calls** for verification
and harm, even when its signal count is zero. Signal counts remain in **Review coverage and pricing**.
Filter **Notes** by one of the four signals to read the evidence. Review coverage shows the character
count of available original note texts, not billed tokens or proof of reading. Missing text is counted separately.
The operating and learning rows use saved-window priced totals, not per-cluster costs.
Neither these signals nor replay valuations enter the randomized estimate. The main-agent saving
and the background deduction use independent trust checks and 90% intervals per cluster, and require
a current cache. The net comes directly from the model, not from subtracting interval endpoints.

The cost breakdown uses the saved estimate's window, not the live cluster sample. Indented rows
split main-agent steps into measured and outside work, and sub-mind calls into operating,
learning and unassigned costs. Indented rows are included in their parent totals, not added to them.
Unpriced records are counted but excluded from dollar subtotals. A row with only unpriced records
shows **Unknown**; an empty row shows **No records**. A priced zero remains $0. Missing rates and
unreadable transcript data are reported beside the table. A reconciliation error hides the cost
rows and reports that coverage is unknown.
Expand **How costs affect savings** for the [cost boundary](design/goal.md#cost-boundary).
Reading notes, checking them and correcting mistakes are already part of main-agent work.
The rule table separates main-agent savings, operating cost, utility and learning per eligible
cluster. Cluster-linked learning counts against system savings but is not subtracted from rule
utility. Unassigned spend, including variant writing and discovery, remains in recorded totals and
is not allocated to system savings.

The **Activity** tab holds the filters and the panels below.

- **Headline tiles** show priced background spend or metered tokens, notes judged used, and spend or tokens per used note, each with a daily sparkline. Unpriced runs remain separate; runs without usage data have unknown cost. Used notes are counted by review date regardless of start date.
- **Funnel** follows runs started in the selected range through trigger fit, note writing, delivery, judgment, and use, with the conversion from each previous stage.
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
- **Sub-minds** is the sortable detail view for wakes, delivery, verdicts and spend, grouped as configured, retired or ledger only. Retirement comes from the ledger; retained `value.json` statuses do not drive this view.

Paired replay evidence is reported by `subconscious utility`, not the dashboard.
The footer shows ledger coverage, the latest event, and the state directory.

## Run the inventor

For a no-spend check of hypothetical prompt ownership, use
[specialist overlap replay](how-it-works.md#try-a-specialist-without-adding-a-second-investigation).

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
reason naming the setting, without reserving that call's budget. With the setting unset, these calls use
the credentials in the environment. Inside a hosted Claude app they need the setting, or a
`SUBCONSCIOUS_CLAUDE_BIN` wrapper that supplies credentials, because that app's `CLAUDE_*` and
`ANTHROPIC_*` variables, apart from `CLAUDE_CONFIG_DIR`, are not passed on. Ordinary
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

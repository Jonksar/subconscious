# Status and implementation notes

Companion to [goal.md](goal.md). goal.md describes the target design; this file records what the
code does today, the measured state, and draft implementation notes for the estimator. Everything
here is expected to change.

## Measured state (7 December 2026)

- One rule of 38 valued; utility of valued rules −$0.0055 per wake.
- G reads $0 [$0, $0]: only 8 discard events in 7 days across 840 priced sessions (7 corrected
  turns, 1 reversed edit, 0.27% of spend), none inside a note's 30-minute window, so all 69
  withheld and 79 delivered notes scored $0. About 45% of 440 settled verdicts are "used".
- Of 75 sessions that received notes, the main agent's model was claude-opus-5-5 in 31,
  gpt-6.2-sol in 21, claude-fable-5-2 in 20 and claude-sonnet-5-5 in 3. gpt-6.2-sol has no
  verified price row, so its sessions' costs are unknown.

## Work items toward goal.md

- Price every main-agent model at its own verified rates (gpt-6.2-sol first); it shrinks the
  missing share that blocks the estimate.

## How today's code differs from goal.md

- Valuation runs as a batch over the last 7 days, at most every 6 hours, from the detached worker.
- The follow-up judge runs after about 10 main-agent tool calls; quiet sessions have no timeout.
- Withholding is drawn per note with p = 0.5 × the rule's own need (`withhold_p`), not per task
  and rule. Separate `SUBCONSCIOUS_WITHHOLD=0` and `SUBCONSCIOUS_VARY=0` switches exist instead of
  one `SUBCONSCIOUS_LEARNING` switch.
- G is the inverse-probability-weighted difference of discarded work in the 30 minutes after a
  note (corrected turns matched by an English phrase list, exactly reversed edits). It switches
  from the missed-minus-used contrast at 20 withheld and 20 delivered notes. Each arm is
  bootstrapped separately (2,000 samples, seed 1); G's interval is low minus high, about 1.4× too
  wide. A G from zero events in both arms is reported as $0, not unknown.
- G is one population number applied to every rule; there is no per-rule G.
- Utility multiplies P(note) by (G − attention − judging) and subtracts research; attention is
  note characters ÷ 4 at the next step's cache-write rate plus cache reads on every later step.
  Attention is unknown when cache creation is absent or mixes 5-minute and 1-hour writes.
- Rule calls: keep / retire after 20 wakes / explore; wake share floor 5%; Beta shrinkage with 4
  pseudo-observations.
- Notes carry claim (≤600 characters), an `action` field ("the main agent should …") and sources.
- Built-in sub-minds: existing-work, premise, known-failure, external-fact. Trigger words are
  written by hand.
- Stimuli: prompt, trigger words, turns counter; variants split stimuli by a hash of the wake and
  are written by Claude Fable 5.2 (Opus 5.5 fallback), at most one per report, each at most once a
  week.
- Retired rules keep a 5% wake share; a sub-mind with all rules retired gets no wakes.
- The binder's Codex runs failed on two config overrides until PR 27 (7 December).

## Draft estimator notes (coding host)

### Arm cost through acceptance

G is estimated once, as the difference in total main-agent cost between the arms. The buckets
below describe where that difference comes from; none is estimated on its own and added.

**The unit is the task, not the note.** A task often gets several notes, and measuring a task's
cost once per note would put the same dollars in both arms and pull G toward 0. So the arm is
drawn once per task, with one $p$ recorded at the task's first note, and every note on the task
is delivered or withheld together. A task is the repository and branch recorded in the ledger at
the first note (sessions on the default branch or outside git fall back to the session). Fixing
it at that moment matters: a note can make the agent switch or create a branch.

**The outcome is 7-day spend.** The clock starts at the task's first note in both arms and stops
at the merge or after 7 days. Cost up to that point counts even if the task never merges; the
merge-rate difference is always reported beside G, since a note that makes the agent give up
would otherwise read as a saving. A task enters only once it is 7 days old, so the learning
window must hold at least 14 days of logs.

```text
for task in tasks whose first note is at least 7 days old:   # arm drawn once per task
    start = task.first_note.ready_at;  end = min(merge into task.base (squash-aware), start + 7 days)
    steps = main-agent messages on task in [start, end), subagents included, priced from usage
    for segment in steps split after each write:
        s = share of the segment's substantive added lines present at end   # none -> Unverifiable
        for step in segment:
            if step writes nothing and its input or result has a new note identifier: Lookup += price
            else: Rework += price × (1 − s);  Other += price × s
G_task = mean_w(withheld, 1/p) − mean_w(delivered, 1/(1−p)) of winsorised totals, bootstrap by task
G_note = G_task ÷ notes per task;  report merge-rate Δ, unknown-rate Δ and each bucket's Δ beside it
```

Definitions the pseudocode relies on:

- **Survival share `s`.** For each write, the added lines are the new text minus the old, trimmed,
  dropping lines under 8 non-space characters, lines with no letters or digits, and lines already
  in the file at the merge base. `s` is the share of them present in the file at the end commit
  (the squash commit on the base branch, or the branch head if censored), following renames. A
  deletion survives if the removed lines are still gone. Writes with no eligible lines, and
  binary, generated, ignored or out-of-repo writes, go to an **Unverifiable** bucket instead of
  being guessed.
- **Writes.** Every tool call that changes files counts, recognised by shape: edit and write tools,
  notebook edits, and shell commands that write or commit.
- **New note identifiers.** The URLs, full file paths and code symbols in the task's notes,
  extracted when each note is written and before its arm is known, minus any that already appeared
  in the session's tool inputs before the note. Matched on token boundaries, in tool inputs and
  results. A task whose notes have no identifiers has unknown Lookup.
- **Merge, squash-aware.** The branch counts as merged when its commits are on the base (`git
  cherry` shows none missing) or a base commit carries the same patch as merge-base..tip. Refs are
  fetched first.
- **Unknown stays unknown.** One unpriced step makes the task's cost unknown; the unknown rate is
  reported per arm, because dropping more tasks in one arm would bias G.
- **Winsorising** applies to the task total only, at a cut fixed in advance, so the buckets still
  add up to G.

What the buckets identify:

$$
G = \Delta \mathrm{Lookup} + \Delta \mathrm{Rework} + \Delta \mathrm{Other} + \Delta \mathrm{Unverifiable}
$$

- Only the total is a clean randomised contrast. The buckets are descriptive: a delivered note
  puts its identifiers into the agent's context, so ordinary steps match Lookup more often in that
  arm, while the withheld arm can reach the same fact by a route that doesn't match.
- $\Delta \mathrm{Lookup}$ is best read as "identifier-touching read spend". It approximates
  $R_M^{+} - V_M^{-}$ but is biased low.
- $\Delta \mathrm{Rework}$ approximates $W_M^{+} - H_M^{-}$. The judge's "misleading" cause, which
  exists only for delivered notes, explains harm but is not a term.
- $\Delta \mathrm{Other}$ should be near zero; a large value means the note changed the work
  itself and is reported, not hidden.
- Per-rule G can only come from regressing task outcomes on how many notes each rule wrote, which
  is weaker evidence than the task-level G.

Nothing is forecast: rework three days later is priced at what those later steps actually cost.
Failed gate, review and CI rounds need no special case, since the writes they force replace
earlier ones.

**Needed before it can be built:**

- The ledger records, at each task's first note and before the arm is drawn: repository root,
  branch, HEAD, base branch, merge base, task ID, $p$ and note identifiers. The base branch can't
  be recovered from git afterwards.
- Transcript parsing reads each line's working directory, branch and session, and subagent
  messages.
- Transcripts, branches and git objects are kept for at least horizon plus window (14 days).
- The smallest detectable G is computed from current variance before building, since tasks are far
  fewer than notes.

**Today** none of this is built. Arms are drawn per note, and only part of Rework is measured:
[[#Discarded Work|discarded work]] in the 30 minutes after a note.

**Out of scope for now:** spend by agents other than the main agent on the task, such as gate or CI
fixers. Including it would raise Rework, which is why main-agent G is a lower bound.


## Earlier per-component notes

### Estimating the Components

[[#Utility|Utility]] is only as good as the estimate of each term in it, so each one states what is
measured today, how sure we are, and what replaces it. Line references are to `value.go`.

Shared rules:

- **Unknown stays unknown.** A term missing a price, a timestamp or an observation is unknown,
  never zero, and its [[#Rule|rule]] is not valued.
- **Logs only.** Everything comes from the [[#Ledger|ledger]] and the main agent's transcripts,
  over the last seven days. No main-agent rerun; the only model call is the judge.
- **Deterministic code first.** Each estimate is computed by deterministic code wherever possible:
  counting, matching identifiers, pricing usage, bootstrapping with a fixed seed. The same logs
  always give the same numbers, which makes estimates cheap, testable and reproducible. A model is
  used only where no rule can decide (the verdict, or matching a claim that shares no identifier),
  and its output is recorded so reruns reuse it.
- **Intervals.** $P(\text{note})$, $P(\text{used})$ and $G$ carry 90% intervals. The cost terms are
  point means today. Calls use the pessimistic end of utility for keep and the optimistic end for
  retire.

#### $P(\text{note})$: how often a wake produces a note

- **Today.** Notes over wakes per rule, as a Beta posterior shrunk toward the population rate with
  4 pseudo-observations; the 5th and 95th percentiles give the interval.
- **Certainty: high.** Both counts are ledger rows; shrinkage keeps small rules from extremes.
- **Target.** Unchanged.

#### $R^{S}$: research and binding per wake

- **Today.** Mean over the rule's wakes of every research call and binding attempt charged to the
  waking job, declines and failures included, priced from recorded usage and the dated price card.
- **Certainty: high once priced.** The gap is coverage: one unpriced run or usage-less binding
  attempt in the window leaves the rule unknown.
- **Target.** Every call records usage and price at run time. Add an interval.

#### $T^{S}$: trigger cost per wake

- **Today.** Zero: today's triggers are string and counter checks. The sub-mind's "worth
  researching?" check runs inside the research call and is already in $R^{S}$.
- **Certainty: high.**
- **Target.** When a trigger calls a model, record each evaluation's usage with its rule and charge
  all evaluations, woken or not, divided by the rule's wakes.

#### $J^{S}$: judging per note

- **Today.** Mean priced cost of judge calls over notes that have judge attempts.
- **Certainty: high once priced.** Same coverage gap as research.
- **Target.** Unchanged, plus an interval.

#### $A_M^{-}$: attention

- **Today.** Note tokens (estimated as characters ÷ 4) at the next main-agent step's cache-write
  rate, or its uncached input rate when that step reports zero cache creation, plus the cache-read
  rate on every later step in the session. Unknown when cache creation is absent or mixes 5-minute
  and 1-hour writes. A rule with unknown attention gets no utility, which is why most rules are
  unvalued today.
- **Certainty: medium.** Exact arithmetic on an approximate token count; it charges the rest of the
  session even after context compaction. The main gap is coverage: of the 75 sessions that received
  notes in the last week, 21 run mainly on `gpt-6.2-sol`, which has no row on the price card, so
  every attention cost there is unknown.
- **Target.** Price each read at the main agent's own model, step by step:
  - Each step is priced at the rates of the model that step actually ran on (`message.model`), for
    the date of the step. A session that switches model mid-way switches rates at that step.
  - The price card needs a verified row for every main-agent model seen in the window, including
    `gpt-6.2-sol`. A model without a verified row stays unknown; no rate is guessed.
  - The first read is a cache write at the duration the session actually reports. Claude Code
    sessions report 1-hour writes (`ephemeral_1h_input_tokens`), so that rate applies; a step that
    reports no split uses the duration the same session reported elsewhere.
  - Later reads are cache reads at each later step's model rate, until the note leaves the context
    (compaction or session end).
  - The token count is exact: the growth in the next step's input tokens, not characters ÷ 4.


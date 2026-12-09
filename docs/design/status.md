# Status and implementation notes

Companion to [goal.md](goal.md). goal.md describes the target design; this file records what the
code does today and the measured state as of 7 December 2026. Everything here is expected to
change. The [delivery plan](../plans/goal-delivery.md) owns implementation work toward the design.

## Measured state (7 December 2026)

- Last report of the removed discard-window estimator: one rule of 38 valued; utility of valued
  rules −$0.0055 per wake. Its G read $0 [$0, $0]: only 8 discard events in 7 days across 840 priced sessions (7 corrected
  turns, 1 reversed edit, 0.27% of spend), none inside a note's 30-minute window, so all 69
  withheld and 79 delivered notes scored $0. About 45% of 440 settled verdicts are "used".
- Of 75 sessions that received notes, the main agent's model was claude-opus-5-5 in 31,
  gpt-6.2-sol in 21, claude-fable-5-2 in 20 and claude-sonnet-5-5 in 3. gpt-6.2-sol has no
  verified price row, so its sessions' costs are unknown.

## Work items toward goal.md

- Price every main-agent model at its own verified rates (gpt-6.2-sol first); it shrinks the
  missing share that blocks the estimate.

## How today's code differs from goal.md

- Stage 1 only: the estimate reports N, G, C and U with their checks, and makes no calls. Every rule
  wakes on every stimulus at the full level; nothing is kept, retired or varied automatically.
- The estimate is computed offline: the detached settle run rewrites `estimate.json` after it writes
  an outcome, and `subconscious estimate --refresh` does so on demand. The dashboard shows the cache
  and its age and never fits a model in a request.
- The report's holdout and non-holdout means are observed means of complete system outcomes, beside
  the model's N; the model's posterior arm means are not reported separately.
- A rule's operating cost C and its learning cost carry the same checks as its G; utility per wake
  divides U by the rule's research jobs per settled cluster.
- The workspace dependence check reads its residual correlation from the fitted cost model's cell
  terms, so it is not shown until the model has been fitted.
- The old discard-window estimator (`subconscious value`, `value.json`, `value-history.jsonl`) is
  removed. Sub-mind statuses, retirement and `vary` still read per-rule calls from `value.json`, which
  nothing writes until the stage-2 learning policy does.
- The follow-up judge runs after about 10 main-agent tool calls; quiet sessions have no timeout.
- Notes carry claim (≤600 characters), an `action` field ("the main agent should …") and sources.
- Built-in sub-minds: existing-work, premise, known-failure, external-fact. Trigger words are
  written by hand.
- The binder's Codex runs failed on two config overrides until PR 27 (7 December).

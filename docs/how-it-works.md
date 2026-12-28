# How it works

## The loop

1. Claude Code calls `subconscious hook prompt` on a user prompt and `subconscious hook tool` after a
   tool call. The hooks deliver ready notes once, label each by sub-mind, and start detached jobs when a
   stimulus wakes a sub-mind. Subagent tool calls only record a task sighting for the parent session;
   they do not research or deliver notes. `SessionStart` calls `subconscious hook session` to record a
   new context segment. Notes older than two hours expire.
2. Each research job uses Codex with `gpt-6-luna`, medium effort, a read-only sandbox and web search, or
   [Claude when Codex cannot answer](#when-codex-cannot-answer). The
   sub-mind sees the request or recent work. If it has a trigger, it decides whether to research before
   using tools. Only prompt wakes get an initial `hs recall` lookup.
3. A sub-mind sends a note when it finds a sourced fact that could change the main agent's next action.
   Declines, failed runs and runs without a useful finding send nothing.
4. After delivery, the sub-mind follows up on its note using the main agent's later transcript. The
   verdict goes into the ledger for the sub-mind's record.

Hooks return without waiting for research, binding or follow-up. Each research job stores its task,
model output and answer in `runs/<job>/` under the state directory. Run directories become eligible for
cleanup after three days. Cleanup keeps directories still needed by a reserved or running follow-up.

## Sessions, segments and tasks

These observations record which work each hook sees; the [assignment](#assignment) is built on them.
Each `SessionStart` opens a numbered segment in the session, including `startup`,
`resume`, `clear` and `compact`. Its `segment_started` ledger row records the source and, when supplied,
the model. A prompt or tool hook without a prior segment opens segment 1 with cause `first-seen`.

A task on a non-default Git branch is normally keyed by the repository's common Git directory and branch.
Linked worktrees on the same branch share a task. On the default branch, a detached HEAD or outside
Git, the task is keyed by the session instead. Resolution reads `.git`, `HEAD`, `commondir`, loose refs
and `packed-refs` without running Git. The default branch comes from `origin/HEAD`, falling back to an
existing `main`, then `master`. If none resolves, any named branch is a branch task. Task IDs are
SHA-256 hashes of those keys. The [shared-checkout rule](design/goal.md#assignment) can resolve a sighting
to the context task instead. A linked worktree is identified by its `commondir` metadata, not merely a
`.git` file, which separate Git directories and absorbed submodules also use. Expired cluster ownership
is resolved before applying that rule. Eligibility uses the task resolved for the sighting without
resolving it again when the clock advances.

The workspace is the common Git directory, or the absolute working directory outside Git.
`SUBCONSCIOUS_WORKSPACE_GROUP` overrides this label without changing task identity. The ledger records
`task_started` once per task and `task_seen` once per task per segment, with the cluster the step belongs to.
Observation follows the [off control](#which-prompts-are-researched) and skips gate worktrees. Prompt
and tool events without a working directory record nothing.

Settlement starts from each main or subagent step's recorded `cwd` and `gitBranch`. Recorded context-task
sightings can override a branch label when no branch sighting applies to the step. A sighting applies
only in the same segment, at or before the step, unless it names the step's tool use. This preserves
context attribution even if another session registered the branch task after the step's timestamp.
Unregistered tasks and work before a task's established start still follow the design's
[Task](design/goal.md#task) contract.

Replay-created coverage clusters from before period 1 cannot claim tasks or contexts in the
experiment. If the first actual assignment occurs within the same segment, spend before its
sighting stays with the pre-experiment owner.

Transcript intake reads main and subagent files. Forked files can contain copied parent lines that
still name the parent's `sessionId`. When that parent's main transcript file exists, intake skips
those lines and reports assistant lines as `copied_from_parent_session`; without the parent file,
it keeps the copies. Missing usage or prices leave cost unknown.

Observation state lives in `contexts/<session>.json` and `tasks/<task-id>.json` under the state
directory. A pending publication in `contract-pending.json` lets an interrupted write replay its ledger
rows and finish the state files without reading the ledger in a hook. Failure to finish a context or
task state file does not block ordinary ledger writes or note delivery.

`subconscious experiment show [SESSION]` reads the ledger outside the hooks and prints the assignment
periods with their seeds, then each session's segments, distinct tasks, clusters with their holdout
draws and rules with their arms. Without a session argument, it shows the ten most recently observed
sessions.

`subconscious experiment show --audit` replays cluster formation from the ledger, reports session
and segment coverage, and returns an error if replayed clusters differ from the recorded ones.

## Assignment

A randomised experiment measures what notes are worth ([design](design/goal.md#assignment)).
`experiment.json` in the state directory holds the assignment period in force: its number, start,
seed (32 random bytes), evidence series, whether learning is on, per-rule `watch` probabilities
when allocated, and the settings `holdout_p` (0.10 until changed), `withhold_p` 0.30, `admission_hours` 24,
`horizon_days` 7 and `period_days` 7. The first hook with a
working directory creates period 1 and logs `period_started`. When a hook finds the period over, it
starts the detached `subconscious period` command without waiting; that command writes the next period
with a fresh seed under the state lock. Each draw is HMAC-SHA256 of the seed over the cluster and
factor, read as a number in [0, 1), so the ledger reproduces every assignment.

- **Holdout.** A cluster that starts while learning is on is a holdout with probability `holdout_p`
  (`cluster_started` records `holdout`, `holdout_p`, `draw` and `period`). In a holdout the hooks
  evaluate no stimulus, start no research and deliver nothing. `subconscious experiment holdout P`
  starts a new period with another probability, from 0.01 to 0.5; clusters already started keep theirs.
  It cuts the current period short, so run it shortly before a period is due to end. The watch shares
  below then carry over; if the period is already over, they are updated as at any rollover. A past period with only
  a few paid enabled clusters keeps N at "not shown". If a new period has just started, wait until it has well over 15. Checks that compare the arms
  use only the latest periods that share one probability. Observed arm totals on the dashboard are not adjusted for it.
  Clusters assigned at 0.5 also answer the [typical-session question](design/goal.md#typical-session).
- **Arms.** In an enabled cluster, a watched rule (a sub-mind under one stimulus) draws its arm
  the first time its stimulus occurs on an admitted task inside the admission period: withheld with probability
  `withhold_p`. `rule_eligible` records the arm, draw, period and cohort, and the cluster state keeps
  the arm for the rest of the cluster. A withheld rule still researches, but its notes are never
  shown, never bound with other notes and never judged; each gets one `withheld` row. A stimulus
  outside those conditions draws nothing and its notes are delivered.
- **Watch or skip.** At period rollover, previously eligible rules enter a two-arm experiment.
  Each new enabled cluster draws once per rule before stimuli occur. The `watch` probabilities
  in `period_started` and the `watch_draws` in `cluster_started` reproduce the decisions. A skipped
  rule starts no research; only watched rules enter the delivery experiment. Unseen rules run as
  before until the next period. Parallel limits, locks and existing retirements still apply.
  The allocation calculation is in [Adaptive exploration](inventor-utility.md#adaptive-exploration).
- **The switch.** `SUBCONSCIOUS_LEARNING=0` turns learning off at the next hook that sees it
  (`learning_switched`). Then nothing is drawn, holdouts receive research and every note is delivered.
  Clusters started while off are never measured. When the variable is removed, learning turns on with a
  new period, and only clusters that start afterwards draw.

`experiment.override.json` beside `experiment.json` replaces its settings. It exists for tests and live
checks only; nothing writes it.

## Notes, awareness and binding

A useful answer has a `kind`, a `claim`, an `action` and `sources`. The kind is `premise`, `existing-work`,
`known-failure` or `external-fact`. The claim is a sourced fact of up to 600 characters. The action is up
to 200 characters and completes "Because of this, the main agent should ...". When `useful` is false,
`kind`, `claim` and `action` are empty strings and `sources` is an empty array.
The `finished` row and the note file hold these fields and the rendered `note`. For older records, the
rendered note supplies the claim and the kind is unknown.

Before research begins, the worker builds a shared-context snapshot from one ledger read. The task's
**Already in the main agent's awareness** section includes notes from the same session: useful notes
finished in the last two hours and waiting for delivery, plus notes delivered in the last two hours.
Entries are newest first, with the sub-mind, kind and every eligible claim in full. If there are at least three
settled verdicts in the working directory, the section also includes up to eight recent settled
verdicts across all sub-minds, with claim excerpts.
Merged notes are excluded from both the current notes and settled verdicts in this snapshot.

A separate **Research already in flight** section includes the requests, wake reasons and triggers of
other unfinished jobs in the session. A job is listed for the research timeout plus two minutes, and for
longer while its worker is still running. Sub-minds use it to avoid duplicating research. Neither
section refreshes during the run. Their text is data for deciding whether the finding adds anything. An
answer with `repeats` set to true sends no note, even if it also sets `useful` to true.

If an interrupted delivery leaves a claimed note without a receipt, a detached recovery command checks
the ledger before that note becomes eligible again. The same detached command expires stale notes;
hooks never read the ledger or call a model.

Jobs woken by one hook share a group ID. The hook holds their notes while another job in that group is
running. Other notes can still be delivered. The wait starts when the first note in the group is saved.
If at least two notes are ready when the last running job finishes, its worker starts the binder only
when at least 20 seconds remain. With less time, the notes are released without binding. The binder
uses the same model and effort, with search and tools disabled and a 90-second timeout. It can fold
duplicate facts or flag contradictions. Claims and actions stay as written. A failed, timed-out or
invalid result leaves the notes intact.

If the wait expires, the notes ready by then are eligible for delivery together without binding,
even while a binder is running. A result that arrives after the deadline is ignored. Notes saved
after the deadline arrive individually. After a successful binding, notes outside the binder's
input also arrive individually.
A single unbound note uses the original delivery format. Bound notes share a header and
source list, with a label for each kept note and any contradictions shown beside the claims. Hooks use
note files and running locks to decide what is ready.

The `started` row and note file carry the group ID. A valid binder result writes a `bound` row with
its kept, merged and conflict counts. A failed, timed-out, invalid or overdue attempt writes a
`bind-failed` row. Each kept note gets its own `delivered` row and can be checked; the judge sees
the combined message and evaluates only that note. A [withheld](#assignment) note never enters a group. A duplicate gets a `merged` row pointing
to the kept job and is excluded from follow-up.

Binding state lives in `groups/<session>/<group>.json`. During routine delivery, hooks prune files
older than three days, even when no note files remain. They keep unreadable files and completed
binding states whose ledger publication is still pending. Detached recovery publishes those outcomes
before expiring stale notes. Recovery preserves existing receipts and repairs receipts from the ledger
only for pending binding publication. It does not rebuild receipts for unrelated historical rows or
refresh run directories whose receipts already exist.

## Sub-minds

Sub-mind files live in `~/.config/subconscious/agents` or the directory set by `SUBCONSCIOUS_AGENTS`.
Use an absolute or `~/` path. Names use 1 to 32 lowercase letters, digits or hyphens followed by `.md`.
You can write any number of files. The loader selects non-retired valid files in alphabetical order
up to the `SUBCONSCIOUS_MAX_AGENTS` limit in [Settings](#settings). Admitted inventor candidates fill
spare roster slots. Check `subconscious agents` before enabling a larger roster.

### Try a specialist without adding a second investigation

Run `subconscious inventor overlap "$PWD/evals/ownership.json"` from the repository. This reads
seven days of recorded prompt starts locally. It never runs researchers, calls a model, changes
admission or spends the inventor budget. It prints aggregate JSON without writing state.
Each route has `parent`, `specialist` and `terms` fields, as in the
[example file](../evals/ownership.json). Use the example as a hypothesis, not a list of installed agents.

`prompt_starts` counts all recorded prompt starts in the window. `reassigned` counts parent starts
that would change hands assuming all candidates were available; `routed` breaks those counts down
by specialist.
`multiple_matches` counts starts claimed by several siblings; the first matching route wins.
`used_at_risk` counts replaced starts whose original notes were judged used. These are counts of
jobs, not unique requests, avoided calls or predicted savings. The replay cannot see opportunities
lost to capacity, predict new verdicts or identify equivalent searches with different wording.

To opt in, set `SUBCONSCIOUS_ROUTES` to the absolute path of a reviewed JSON file in the hook
environment. Keep it unset for normal dispatch. Each specialist belongs to one parent and cannot
be a parent itself. Use 1–32 routes with 1–20 terms each. Terms must contain 2–40 characters after
trimming, with no line breaks. Keep active variants out of these families.
Invalid configuration stops new hook research dispatch; it does not enable a second researcher.

A [long prompt](#which-prompts-are-researched) selects the first **loaded** matching specialist in
the parent's scheduling position, before experiment eligibility. Terms match whole phrases ignoring
case in the first 4,000 characters.
No match means the parent runs. No parent means its specialists stay dormant. A route cannot load
an agent or bypass inventor admission. Specialists have no independent word or periodic wakes;
the parent keeps those. Starting a family member resets the whole family's periodic counters.
While a family member runs in a session, no sibling starts there. Selection precedes the concurrency
and family-lock checks; a busy family does not fall back to another matching specialist or the parent.
Unrelated families and other sessions remain independent. Remove specialist files or withdraw
admitted children before unsetting routing, otherwise they become ordinary independent researchers.

### Sub-mind file format

```markdown
---
words: deprecated, breaking change
when: The request depends on the current behaviour of an external API.
---
Check the API version in the project and read the current official documentation.
```

The optional front matter starts on the first line and ends at the next `---` line. `words` accepts
up to 20 comma-separated literal terms of 2 to 40 characters each. Matching ignores case. `when` is
the sub-mind's trigger, one sentence of up to 400 characters. Put the research instructions in the
body. Independently scheduled sub-minds have a fixed periodic interval of 50 main-agent tool calls
by default, configurable with `SUBCONSCIOUS_EVERY` and bounded to 25–1000. Watched rules run on due stimuli,
subject to [assignment](#assignment) and available slots. [Routed specialists](#try-a-specialist-without-adding-a-second-investigation)
follow their family's scheduling rules. Plain Markdown files have no trigger or words.

With no valid files, four built-ins check for existing work, a mistaken premise, known failures and
changed external facts. `subconscious agents init` writes all four as Markdown files and reports the
files it wrote. It leaves existing files in place. A file named `research.md` loads like any other
sub-mind.

### Persistence

A rule is one sub-mind under one stimulus: `prompt`, `turns`, or one trigger word (`word:deprecated`).
A rule's value comes from the [experiment](#assignment): settlement writes each measured closed cluster's
outcomes, and `subconscious estimate` fits them into the system saving N and each rule's G, C and U
with 90% intervals. Learning cost also has a seeded Bayesian-bootstrap 90% interval over
answered settled rule clusters; an unknown cluster value keeps it unknown. A number is labelled trusted only when every
check that blocks it has passed; otherwise it is unknown and the report names the blocking check. The report is
cached as described in [Refreshing estimates](inventor-utility.md#refreshing-estimates). The
dashboard's Estimate tab shows that cache and its age; it never fits a model itself.

The old estimator, which valued rules from discarded work in the 30 minutes after a note and wrote
`value.json` and `value-history.jsonl`, is removed with `subconscious value`. Watch allocation follows
[Adaptive exploration](inventor-utility.md#adaptive-exploration). Automatic keep and retire
classifications remain planned. Retirements already in the ledger (`retired` rows,
for example with `selected_by: value`) stay in force until a `revived` row. Retirement stops prompt,
word and turns wakes and keeps the sub-mind's file, notes and record. Pending follow-ups can still settle.

Automatic variation is off until variants return in a later stage. Manual `subconscious tune`
remains available. `agents`, `record`, `stats` and `tune` still read status and call information from
a retained `value.json` when present; stage 1 never writes that file. Existing stored variants can
still compete with their parent: each shared stimulus goes to one of the two by a hash of the wake,
and trigger words configured on only one remain with that sub-mind. If several stored variants are
active, only the first by name participates; all remain available for inspection and revival.

The ledger is the source of retirement state. The state directory caches retired names in `retired.json`,
such as `{"NAME": true}`. Every new verdict and revival marks `.retired-cache-ready` false before
appending its ledger event. Reconciliation republishes the ledger's existing retirement state before
marking the cache ready under the state lock. Hooks read only the cache and its readiness
marker. An incomplete publication, a missing marked cache or corrupt cache stops new wakes and reports
an error on stderr. Run `subconscious review` to rebuild it from the ledger. An older state directory
with neither the marker nor the cache keeps every sub-mind eligible until its first review or transition.

`subconscious agents` lists each sub-mind's status, with retired sub-minds last. `subconscious record
[NAME]` includes the status with the record. Both `tune NAME` and `research --agent NAME` refuse retired
sub-minds. `subconscious revive NAME` brings a configured, retired sub-mind back. `record` also includes
historical sub-minds, except the old default `research` unless it is configured.

## Which prompts are researched

These are the independent wake rules, subject to [watch assignments](#assignment) and opt-in
[specialist routing](#try-a-specialist-without-adding-a-second-investigation).

- A `prompt` stimulus wakes all eligible
  sub-minds and needs at least 40 characters and five words. Bare slash commands, leading tagged blocks and
  automation prefixes such as `issue-watch report` are skipped. Add prefixes with
  `SUBCONSCIOUS_SKIP_PREFIXES`, one per line.
- A `word` stimulus wakes a sub-mind when a literal word or phrase appears in a tool name, input or
  response. A short prompt can also wake it this way if it passes the other prompt rules. Letters
  and digits mark the edges of a match. Each word wakes its sub-mind at most once per session.
- Each main-agent tool call increments each eligible sub-mind's counter. A sub-mind wakes with a `turns`
  stimulus when its counter reaches the interval. Starting research (prompt, word or turns) resets
  that sub-mind's counter and its paired rival's counter, if any, subject to the linked family rules.
  Skipped prompts, notifications and failed launches leave it alone. An unwatched turns rule does not block a watched word.
  If a slot is busy, a due check stays due for the next main-agent tool call. A watched, due turns wake takes
  precedence over a word match.


Word jobs started by a prompt hook get that prompt as the request and retain the transcript as recent
conversation. Tool-hook word and turns jobs get the most recent 15 main-agent assistant messages as
the request, up to 6,000 characters.
Gate worktrees and the researcher's own thread are skipped. Gate worktrees are those under
`~/.no-mistakes/worktrees`, `~/.asw-worker/nm/worktrees` and, if `NM_HOME` is set,
`$NM_HOME/worktrees`. Each session can run one job per sub-mind at a time. Research and follow-ups share the parallel limit in [Settings](#settings). An aged
follow-up reservation can still block another follow-up for the same session and sub-mind after
it stops counting toward that limit.

`subconscious off` stops new research and session/task observation.
`subconscious on` enables them again. Ready notes can still be delivered and followed up while off.

## Checking that it earns its cost

- A follow-up runs after 10 subsequent main-agent tool calls in the delivery session by default.
  Launching the worker leaves the entry in `followups/<session>.json` until the worker takes it for
  review. A follow-up can retry once when the transcript is short or the verdict is unclear.

  A session is quiet after more than a day without prompt or tool activity. Older session files
  without an activity timestamp use their modification time. A resumed prompt or tool hook checks
  for expiry before recording new activity. Manual review checks before judging a queued note.
  If the activity file is gone, the session counts as last active at the newest delivery still in its
  queue, because every main-agent prompt or tool hook writes the file again, unless it could not read
  the task contract or experiment before checking for expiry. The same applies when a hook wrote the
  file again without being able to read or update the queue. While learning is enabled, a queued
  follow-up can hold settlement until it resolves or the session is known to be quiet. An unreadable
  activity file leaves that wait in place. A hook that cannot open or read the file starts no
  follow-up and, if a shown note would be queued for review, keeps the note for a later hook until it
  expires; corrupt content stops neither.

  Worker cleanup checks the follow-up queue before removing a session activity file older than
  three days. If readable activity confirms the session is quiet, cleanup uses the state journal
  to publish `followup_expired` and the queue update for eligible entries. It removes the activity
  file only after the queue is empty and any drained queue file has been removed. Cleanup keeps
  the activity file if a follow-up is reserved or running, the queue is unreadable, or expiry
  cannot be published. A queue whose activity file is already gone is expired by the same rules.
- `subconscious review` manually judges up to 20 delivered notes from the past seven days against what
  the main agent did next. Both judges record a verdict and reason. A used verdict needs a quote from
  the transcript with matching case, allowing whitespace differences. An ignored verdict has a cause.
  The same judge call also classifies [review signals](inventor-utility.md#dashboard), without an
  additional model call.
- `subconscious stats` shows run and note rates, time, tokens, wakes by stimulus, declines and verdicts
  by judge. Historical runs and verdicts still count in these totals. Its sub-mind line separately
  counts sub-minds with a recorded call, those not yet valued, and retired sub-minds. Stage 1 writes
  no policy calls; without a retained `value.json`, every active sub-mind is not yet valued. Its binding line
  counts groups bound, notes merged, conflicts and failed binder attempts in the seven-day stats window.
- `subconscious record [NAME]` shows each sub-mind's totals, including merged notes, and configured
  fixed interval. A named record also shows a breakdown by stimulus, word and ignored
  cause, with recent verdicts. Research jobs see a short record from the first verdict, including verdicts for the
  current working directory.
- `subconscious tune NAME` uses the `claude` CLI to propose file edits after ten verdicts. It prints a
  diff and the reasons for the changes. Its analysis includes the configured interval. It uses
  `claude-fable-5-2`, retrying a failed call with `claude-opus-5-5`. Add `--apply` to back up the old
  file under `tuned/` and write the new one.
- `subconscious eval FILE` runs the decision bar in a closed run with search, memory, shell and hooks
  disabled. It uses no sub-mind files or record.
- `subconscious settle` writes outcomes whose windows have ended, and proofs of
  [unanswered outcomes](design/goal.md#missing-data). `--dry-run` prints the proposed
  rows and any waiting reasons without publishing them. `--reconcile DAYS` prints JSON coverage
  buckets for main-agent steps and sub-mind spend over that many days, with unknown costs counted
  separately, without writing outcomes. Hooks start settlement in the background at most every three
  hours, since each run rereads all transcripts. It uses at most two threads and refreshes the estimate
  at low priority. On Linux the low priority may not reach every thread. To update sooner, run
  `subconscious settle`, then `subconscious estimate --refresh`. See [acceptance lookup and fork limitations](plans/tasks/s5-settlement.md#acceptance).

### Utility and invention

`subconscious utility show` reports recorded spend and comparable decision evidence.
The optional inventor worker tests candidate triggers before publication. Review and admit a candidate
explicitly to admit it. See the [utility and inventor runbook](inventor-utility.md) for
price cards, evidence JSON, replay and budget settings.


## When Codex cannot answer

Research, binding and judging run on Codex. If Codex reports a usage limit, exits with an error or does
not start, the same task goes to `claude -p` with Claude Sonnet 5.6, inside the same time limit.

- A usage limit is acted on at once, and a 429 after five seconds without progress, instead of waiting out
  Codex's retries. For the next ten minutes calls go straight to Claude; then one call tries Codex again.
  If that call does not reach the model, Codex is skipped for another ten minutes.
- A timeout, a stopped run or an unusable answer does not start Claude.
- Claude uses your own Claude login, not the session that started the hook. It loads no settings, hooks,
  memory files or other MCP servers. It can read the project, run read-only commands and search the web, but
  not open files elsewhere, fetch URLs or write. The `hindsight` server is limited to `recall`;
  it is read from `mcpServers` in `~/.claude.json`, so add it there if you have it only in Codex.
- Sonnet costs far more per run than `gpt-6-luna` and draws on your Claude plan. Each `finished` ledger row
  names its model and the reason for a fallback. See [price cards](inventor-utility.md#price-cards) for how
  Claude calls are priced.
- `subconscious eval` never falls back, because it measures the configured model.

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `SUBCONSCIOUS_MODEL` | `gpt-6-luna` | Codex model of the researcher |
| `SUBCONSCIOUS_FALLBACK_MODEL` | `claude-sonnet-5-6` | Claude model that takes over when [Codex cannot answer](#when-codex-cannot-answer); `off` disables it |
| `SUBCONSCIOUS_CLAUDE_BIN` | `claude` | Executable for every Claude call. Point it at a wrapper to send them through your own gateway |
| `SUBCONSCIOUS_EFFORT` | `medium` | Reasoning effort, for Codex and the fallback |
| `SUBCONSCIOUS_AGENTS` | `~/.config/subconscious/agents` | Directory of sub-mind Markdown files |
| `SUBCONSCIOUS_MAX_AGENTS` | `8` | Roster limit, clamped to 8–10; does not change the parallel limit |
| `SUBCONSCIOUS_ROUTES` | unset | Absolute JSON path for opt-in [specialist routing and replay](#try-a-specialist-without-adding-a-second-investigation) |
| `SUBCONSCIOUS_TIMEOUT` | `300` | Default timeout in seconds for a job, fallback included; binding uses 90 seconds |
| `SUBCONSCIOUS_BIND_WAIT` | `45` | Maximum seconds from the first saved note to wait for the other jobs and the binder. Zero disables waiting. |
| `SUBCONSCIOUS_MAX_PARALLEL` | `4` | Shared scheduling limit for research and follow-up slots across sessions |
| `SUBCONSCIOUS_EVERY` | `50` | Fixed periodic interval in main-agent tool calls, clamped to 25–1000. |
| `SUBCONSCIOUS_FOLLOWUP` | `10` | Tool calls after delivery before follow-up. Zero or less disables it. |
| `SUBCONSCIOUS_LEARNING` | | Exact `0` turns the [experiment](#assignment) off: no holdouts or arms, every note delivered. `SUBCONSCIOUS_WITHHOLD=0` is read the same way for one release. |
| `SUBCONSCIOUS_SKIP_PREFIXES` | | Extra prompt prefixes to skip, one per line |
| `SUBCONSCIOUS` | | Set `off` to apply the [off control](#which-prompts-are-researched) for that process |
| `SUBCONSCIOUS_WORKSPACE_GROUP` | | See [workspace labels](#sessions-segments-and-tasks) |
| `SUBCONSCIOUS_PRICE_CARD` | `~/.config/subconscious/prices.json` | JSON price schedule for Codex and main-agent usage and inventor reservations; set empty for no card |
| `SUBCONSCIOUS_INVENTOR_CONFIG` | | Absolute path to the optional inventor scope, budget and held-out cases |
| `SUBCONSCIOUS_CLAUDE_TOKEN_COMMAND` | | Optional token executable for isolated inventor calls; see the [inventor runbook](inventor-utility.md#run-the-inventor). |
| `SUBCONSCIOUS_STATE` | `~/.cache/subconscious` | Ledger, session state, experiment and cluster state, retirement cache, the estimate cache, variants, notes, binding groups, run directories and tune backups |
| `SUBCONSCIOUS_AUTO_UPDATE` | | `off` disables automatic updates |
| `SUBCONSCIOUS_UPDATE_URL` | `https://github.com/Jonksar/subconscious/releases/latest/download` | Release asset base URL for the updater and installers |

`~` is the home directory on every OS, so on Windows the defaults are under `%USERPROFILE%`.

`subconscious research "TEXT"` defaults to the first active sub-mind and current directory. It also
takes `--agent NAME` and `--cwd DIR`.

## Updates

Release builds check for updates when prompt or tool hooks run. Either hook starts a detached
`subconscious auto-update` worker at most once every 24 hours, using the modification time of
`update-check` in the state directory.
Scheduling adds no network calls or output to the hook. The session hook never schedules updates.
Without prompt or tool hook activity, no automatic check runs.

The worker reads the release's `VERSION`. When it is newer, the worker downloads this OS and architecture's
binary, verifies its SHA-256 against `checksums.txt`, checks the binary's version and replaces the installed
binary. On macOS and Linux, a single rename replaces it. On Windows, the running `.exe` moves to `.exe.old`
first; the next start removes it. Successful updates record an `updated` ledger row. Failures are silent,
leave the current binary in place and record `update-failed` with the error. An up-to-date check records
no row.

`subconscious update` checks and installs in the foreground, reporting errors to the terminal.
`subconscious update --check` only reports whether a newer release is available. The updater never
downgrades. Builds from source report `dev` from `subconscious version` and never update automatically;
a manual `subconscious update` installs the latest release over a `dev` build. Both installers fetch the
platform binary and `checksums.txt` directly, without reading `VERSION`.

## Layout

| Path | What is there |
|---|---|
| `cmd/subconscious` | The command's entry point |
| `internal/subconscious` | Hooks, worker, ledger, check-in and eval code, with their tests |
| `evals` | The eval set and its results |
| `docs` | These pages, the banner and the demo clip |

Run the tests with `make test`.

# How it works

## The loop

1. Claude Code calls `subconscious hook prompt` on a user prompt and `subconscious hook tool` after a
   tool call. The hooks deliver ready notes once, label each by sub-mind, and start detached jobs when a
   stimulus wakes a sub-mind. Subagent tool calls only record a task sighting for the parent session;
   they do not research or deliver notes. `SessionStart` calls `subconscious hook session` to record a
   new context segment. Notes older than two hours expire.
2. Each research job uses Codex with `gpt-6-luna`, medium effort, a read-only sandbox and web search. The
   sub-mind sees the request or recent work. If it has a trigger, it decides whether to research before
   using tools. Only prompt wakes get an initial `hs recall` lookup.
3. A sub-mind sends a note when it finds a sourced fact that could change the main agent's next action.
   Declines, failed runs and runs without a useful finding send nothing.
4. After delivery, the sub-mind follows up on its note using the main agent's later transcript. The
   verdict goes into the ledger for the sub-mind's record.

Hooks return without waiting for research, binding or follow-up. Each research job keeps its task, Codex log and
answer in `runs/<job>/` under the state directory for three days.

## Sessions, segments and tasks

These observations record which work each hook sees. They do not change research, note delivery or
withholding. Each `SessionStart` opens a numbered segment in the session, including `startup`,
`resume`, `clear` and `compact`. Its `segment_started` ledger row records the source and, when supplied,
the model. A prompt or tool hook without a prior segment opens segment 1 with cause `first-seen`.

A task on a non-default Git branch is keyed by the repository's common Git directory and branch.
Linked worktrees on the same branch share a task. On the default branch, a detached HEAD or outside
Git, the task is keyed by the session instead. Resolution reads `.git`, `HEAD`, `commondir`, loose refs
and `packed-refs` without running Git. The default branch comes from `origin/HEAD`, falling back to an
existing `main`, then `master`. If none resolves, any named branch is a branch task. Task IDs are
SHA-256 hashes of those keys.

The workspace is the common Git directory, or the absolute working directory outside Git.
`SUBCONSCIOUS_WORKSPACE_GROUP` overrides this label without changing task identity. The ledger records
`task_started` once per task and `task_seen` once per task per segment. No cluster is assigned yet.
Observation follows the [off control](#which-prompts-are-researched) and skips gate worktrees. Prompt
and tool events without a working directory record nothing.

Observation state lives in `contexts/<session>.json` and `tasks/<task-id>.json` under the state
directory. A pending publication in `contract-pending.json` lets an interrupted write replay its ledger
rows and finish the state files without reading the ledger in a hook. Failure to finish a context or
task state file does not block ordinary ledger writes or note delivery.

`subconscious experiment show [SESSION]` reads the ledger outside the hooks and prints segments and
the distinct tasks seen in each session. Without a session argument, it shows the ten most recently
observed sessions.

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
other unfinished jobs in the session, within the research timeout plus two minutes. Sub-minds use it to
avoid duplicating research. Neither section refreshes during the run. Their text is data for deciding
whether the finding adds anything. An answer with `repeats` set to true sends no note, even if it also
sets `useful` to true.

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
`bind-failed` row. Each kept note gets its own `delivered` or
[`withheld`](inventor-utility.md#withheld-notes) row and can be checked. For delivered notes, the
judge sees the combined message and evaluates only that note. A duplicate gets a `merged` row pointing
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
You can write any number of files. subconscious loads up to eight non-retired valid files in
alphabetical order.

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
body. All sub-minds have a fixed periodic interval of 50 main-agent tool calls by default, configurable
with `SUBCONSCIOUS_EVERY` and bounded to 25–1000. How often a periodic wake actually runs is the
rule's learned wake share (see [Persistence](#persistence)). Plain Markdown files have no trigger or
words.

With no valid files, four built-ins check for existing work, a mistaken premise, known failures and
changed external facts. `subconscious agents init` writes all four as Markdown files and reports the
files it wrote. It leaves existing files in place. A file named `research.md` loads like any other
sub-mind.

### Persistence

A rule is one sub-mind under one stimulus: `prompt`, `turns`, or one trigger word (`word:deprecated`).
After research or follow-up completes, the detached worker measures each observed rule from the ledger
and the agents' own transcripts over the last seven days when the last report is at least six hours old.
`subconscious value` publishes the same seven-day policy, report and history on demand.
`subconscious value DAYS` reads an explicit 1-to-365-day window without publishing changes
([model](inventor-utility.md#rule-value)). The report makes one of three calls:

- **keep**: utility per wake is above zero even at the pessimistic end of its interval.
- **retire**: after at least 20 wakes, utility is below zero even at the optimistic end.
- **explore**: anything in between.

Each rule then wakes on a share of its stimuli: all of them when kept or not yet valued, the share of its
utility interval above zero while exploring with a 5% floor, and 5% when retired, so a retired rule can still recover.
A sub-mind retires as a whole only when every currently configured rule is retired: `prompt`, `turns`,
and each trigger word separately. A configured rule missing from the report is undecided and prevents
retirement; a removed word no longer counts. This applies to variants too. The report writes a `retired`
ledger row with `selected_by: value`. A sub-mind stays retired until a later `revived` row, then gets
seven days before a new report can retire it again. Retirement stops prompt, word and turns wakes and
keeps the sub-mind's file, notes and record. Pending follow-ups can still settle.

When a report cannot keep a configured sub-mind that has at least 20 wakes and 10 judged notes, even
if it has retired, a writer model (Claude Fable 5.2, falling back to Opus 5.5) rewrites it from its
record, as `subconscious tune` does.
The variant is stored in `variants/NAME-vN.json` in the state directory and competes with its parent:
while both are active, each shared stimulus goes to one of the two by a hash of the wake.
Trigger words configured on only one remain with that sub-mind. The value report keeps or retires
each like any other sub-mind. If several stored variants are active, only
the first by name participates, including after parent retirement; all remain available for inspection
and revival. At most one sub-mind is varied per report,
each at most once per week. Set `SUBCONSCIOUS_VARY=0` to turn variation off.

The ledger is the source of retirement state. The state directory caches retired names in `retired.json`,
such as `{"NAME": true}`. Every new verdict and revival marks `.retired-cache-ready` false before
appending its ledger event. Reconciliation appends all pending retirement events before publishing the
complete cache and marking it true under the state lock. Hooks read only the cache and its readiness
marker. An incomplete publication, a missing marked cache or corrupt cache stops new wakes and reports
an error on stderr. Run `subconscious review` to rebuild it from the ledger. An older state directory
with neither the marker nor the cache keeps every sub-mind eligible until its first review or transition.

`subconscious agents` lists each sub-mind's status, with retired sub-minds last. `subconscious record
[NAME]` includes the status with the record. Both `tune NAME` and `research --agent NAME` refuse retired
sub-minds. `subconscious revive NAME` brings a configured, retired sub-mind back. `record` also includes
historical sub-minds, except the old default `research` unless it is configured.

## Which prompts are researched

- A `prompt` stimulus wakes all eligible
  sub-minds and needs at least 40 characters and five words. Bare slash commands, leading tagged blocks and
  automation prefixes such as `issue-watch report` are skipped. Add prefixes with
  `SUBCONSCIOUS_SKIP_PREFIXES`, one per line.
- A `word` stimulus wakes a sub-mind when a literal word or phrase appears in a tool name, input or
  response. A short prompt can also wake it this way if it passes the other prompt rules. Letters
  and digits mark the edges of a match. Each word wakes its sub-mind at most once per session.
- Each main-agent tool call increments each eligible sub-mind's counter. A sub-mind wakes with a `turns`
  stimulus when its counter reaches the interval. Starting research (prompt, word or turns) resets
  that sub-mind's counter and its paired rival's counter, if any. A learned-share skip resets a due
  turns counter too, including its rival's for a shared stimulus. Skipped prompts, notifications and
  failed launches leave it alone.
  If a slot is busy, a due check stays due for the next main-agent tool call. A due turns wake takes
  precedence over a word match.


Word jobs started by a prompt hook get that prompt as the request and retain the transcript as recent
conversation. Tool-hook word and turns jobs get the most recent 15 main-agent assistant messages as
the request, up to 6,000 characters.
Gate worktrees and the researcher's own thread are skipped. Each session can run one job per sub-mind
at a time. Four jobs can run across sessions by default. Follow-ups share those slots.

`subconscious off` stops new research, automatic variation and session/task observation.
`subconscious on` enables them again. Ready notes can still be delivered and followed up while off.

## Checking that it earns its cost

- A follow-up runs after 10 subsequent main-agent tool calls in the delivery session by default.
  Pending entries live in `followups/<session>.json`, which is removed when its queue empties. Quiet
  sessions wait for more tool calls; their notes remain available for manual review. A follow-up can
  retry once when the transcript is short or the verdict is unclear.
- `subconscious review` manually judges up to 20 delivered or withheld notes from the past seven days against what
  the main agent did next. Both judges record a verdict and reason. A used verdict needs a quote from
  the transcript with matching case, allowing whitespace differences. An ignored verdict has a cause.
- `subconscious stats` shows run and note rates, time, tokens, wakes by stimulus, declines and verdicts
  by judge. Historical runs and verdicts still count in these totals. Its sub-mind line separately
  counts sub-minds the value report has valued, those not yet valued, and retired sub-minds. Its binding line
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

### Utility and invention

`subconscious utility show` reports recorded spend and comparable decision evidence.
The optional inventor worker tests candidate triggers before publication. Review and admit a candidate
explicitly to admit it. See the [utility and inventor runbook](inventor-utility.md) for
price cards, evidence JSON, replay and budget settings.


## Settings

| Variable | Default | Meaning |
|---|---|---|
| `SUBCONSCIOUS_MODEL` | `gpt-6-luna` | Codex model of the researcher |
| `SUBCONSCIOUS_EFFORT` | `medium` | Reasoning effort |
| `SUBCONSCIOUS_AGENTS` | `~/.config/subconscious/agents` | Directory of sub-mind Markdown files |
| `SUBCONSCIOUS_TIMEOUT` | `300` | Default timeout in seconds for Codex jobs; binding uses 90 seconds |
| `SUBCONSCIOUS_BIND_WAIT` | `45` | Maximum seconds from the first saved note to wait for the other jobs and the binder. Zero disables waiting. |
| `SUBCONSCIOUS_MAX_PARALLEL` | `4` | Research and follow-up jobs at once across all sessions |
| `SUBCONSCIOUS_EVERY` | `50` | Fixed periodic interval in main-agent tool calls, clamped to 25–1000. |
| `SUBCONSCIOUS_FOLLOWUP` | `10` | Tool calls after delivery before follow-up. Zero or less disables it. |
| `SUBCONSCIOUS_WITHHOLD` | | Exact `0` disables withholding. Unset or any other value uses 0.5 times the rule’s learning need. |
| `SUBCONSCIOUS_SKIP_PREFIXES` | | Extra prompt prefixes to skip, one per line |
| `SUBCONSCIOUS` | | Set `off` to apply the [off control](#which-prompts-are-researched) for that process |
| `SUBCONSCIOUS_WORKSPACE_GROUP` | | See [workspace labels](#sessions-segments-and-tasks) |
| `SUBCONSCIOUS_PRICE_CARD` | `~/.config/subconscious/prices.json` | JSON price schedule for model usage and inventor reservations; set empty for no card |
| `SUBCONSCIOUS_INVENTOR_CONFIG` | | Absolute path to the optional inventor scope, budget and held-out cases |
| `SUBCONSCIOUS_CLAUDE_TOKEN_COMMAND` | | Optional token executable for isolated inventor calls; see the [inventor runbook](inventor-utility.md#run-the-inventor). |
| `SUBCONSCIOUS_VARY` | | `0` stops the learning loop from writing variants of sub-minds it cannot keep |
| `SUBCONSCIOUS_STATE` | `~/.cache/subconscious` | Ledger, session state, retirement cache, value reports and learned wake shares, variants, notes, binding groups, run directories and tune backups |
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

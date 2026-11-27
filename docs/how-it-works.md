# How it works

## The loop

1. `UserPromptSubmit` runs `subconscious hook prompt`. It delivers ready notes together, labelled by agent,
   then starts detached research jobs when eligibility and concurrency limits allow.
2. Each job runs a Codex thread with `gpt-6-luna`, medium effort, a read-only sandbox and web search on. The
   thread uses the session's working directory when it is given and exists, and an empty directory
   otherwise. It can read project files, run read-only commands, and use configured tools and memory. It is
   instructed to use tools only for reads. It gets the prompt, the last few conversation turns and an
   `hs recall` lookup for the prompt, so it can avoid
   repeating that context.
3. Each thread answers in a fixed JSON schema with `useful`, `note` and `sources`. A timeout, a failed run or
   a malformed answer counts as nothing.
4. Useful notes are delivered once, by `PostToolUse` on the main agent's next tool call
   (`subconscious hook tool`) or with the next prompt, whichever comes first. Tool calls inside subagents are
   skipped. A note older than two hours is dropped.

Hooks do not wait for research results. Each job keeps its task, Codex log and answer in
`runs/<job>/` under the state directory for three days.

## Agents

Agent files live in `~/.config/subconscious/agents`, or the directory set by `SUBCONSCIOUS_AGENTS`. Use an
absolute or `~/` path; an empty value uses the default. A relative value fails the `agents` and `research`
commands and stops hooks from starting new jobs.

A file counts when its name matches `[a-z0-9-]{1,32}` before the `.md` extension and its body contains
text. subconscious loads up to four such files in alphabetical order.

- With no valid file, the built-in `research` agent runs.
- A `research.md` file replaces the built-in agent.
- Any valid file switches the built-in agent off, so include `research.md` if you want it beside your own.

The body controls what and where the agent researches. The role, the request and conversation, the recalled
context, the bar for what is worth sending, the answer schema and the safety rules stay fixed.
`subconscious agents init` writes the built-in body to `research.md` and refuses to overwrite an existing
file.

## Which prompts are researched

Skipped: prompts under 40 characters or 5 words, bare slash commands, prompts that are a tagged block
(scheduled tasks, harness events, messages from other sessions), untagged automated prompts (`issue-watch
report …`, `You are an issue-watch worker …`; add prefixes with `SUBCONSCIOUS_SKIP_PREFIXES`, one per line),
sessions in a no-mistakes gate worktree, and the researcher's own Codex thread.

Each session can have one job per agent at a time. Four jobs run at once across all sessions by default.
There is no daily limit.

`subconscious off` stops new research; ready notes are still delivered. `subconscious on` resumes it.

## Checking that it earns its cost

- `subconscious stats` shows runs, the share that sent a note, median seconds and input tokens per run.
- `subconscious review` judges up to 20 delivered notes from the last seven days against what the agent did
  next: used, ignored or unclear. It runs only when you call it, uses your Codex plan, skips transcripts that
  are gone, and waits for three following assistant messages or two hours before judging a note.
- `subconscious eval FILE` runs an eval set against the decision bar in a closed run: no search, no memory,
  no shell and no hooks. It does not depend on agent files.

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `SUBCONSCIOUS_MODEL` | `gpt-6-luna` | Codex model of the researcher |
| `SUBCONSCIOUS_EFFORT` | `medium` | Reasoning effort |
| `SUBCONSCIOUS_AGENTS` | `~/.config/subconscious/agents` | Directory of agent Markdown files |
| `SUBCONSCIOUS_TIMEOUT` | `300` | Seconds before a job is abandoned |
| `SUBCONSCIOUS_MAX_PARALLEL` | `4` | Jobs at once across all sessions |
| `SUBCONSCIOUS_SKIP_PREFIXES` | | Extra prompt prefixes to skip, one per line |
| `SUBCONSCIOUS` | | `off` disables research for that process |
| `SUBCONSCIOUS_STATE` | `~/.cache/subconscious` | Ledger, notes, run directories |

`subconscious research "TEXT"` defaults to the first active agent and current directory. It also takes
`--agent NAME` and `--cwd DIR`.

## Layout

| Path | What is there |
|---|---|
| `cmd/subconscious` | The command's entry point |
| `internal/subconscious` | Hooks, worker, ledger, check-in and eval code, with their tests |
| `evals` | The eval set and its results |
| `docs` | These pages, the banner and the demo clip |

Run the tests with `make test`.

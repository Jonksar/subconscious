![subconscious. Research in the background. Speaks only when it matters. A developer works at a laptop above ground while a researcher reads in a library below, and an orange thread carries one note back up to the laptop.](docs/banner.jpg)

# subconscious

**Research in the background. Speaks only when it matters.**

A second, smaller model reads along with your Claude Code session. On each prompt it searches your
[Hindsight](https://github.com/vectorize-io/hindsight) memory and the web. If it finds something that would
change what the agent does, it sends the session one short note. Otherwise the session never hears from it.

It never blocks a prompt, and it cannot edit anything.

## The loop

1. You send a prompt. A hook starts a detached worker and returns in about 10 ms.
2. The worker runs one read-only Codex thread that researches the prompt.
3. A note it marks useful reaches the main agent at its next tool call, or with your next prompt.

```mermaid
flowchart LR
  you["Your prompt"] --> hook["subconscious hook prompt"]
  hook -- "detached" --> worker["worker"]
  worker --> codex["Codex thread<br/>gpt-6-luna, read-only"]
  codex <--> memory[("Hindsight")]
  codex <--> web(("web"))
  codex -- "useful? one note" --> notes[("notes")]
  notes -- "next tool call or prompt" --> agent["Claude Code session"]
```

## Install

You need Go 1.27 or newer, the `codex` CLI with a `hindsight` MCP server in `~/.codex/config.toml`, and `hs`
on `PATH`.

```bash
git clone https://github.com/Jonksar/subconscious
cd subconscious
make install
```

`make install` builds the binary into `~/.local/bin`. Put that directory on `PATH`. Then add the two hooks
to `~/.claude/settings.json`:

```json
{
  "hooks": {
    "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "subconscious hook prompt", "timeout": 5}]}],
    "PostToolUse": [{"hooks": [{"type": "command", "command": "subconscious hook tool", "timeout": 5}]}]
  }
}
```

## Commands

| Command | What it does |
|---|---|
| `subconscious log [-n N]` | Recent jobs: time, duration, outcome, note. Notes judged not useful are listed too, so the bar can be audited. |
| `subconscious research "TEXT"` | Run the researcher in the foreground and print its outcome. |
| `subconscious off` / `on` | Stop or resume starting research. Delivery of ready notes keeps working. |
| `subconscious stats` | Last seven days: runs, share of research runs that delivered a note, median seconds, input tokens per measured run, and how many notes were used. |
| `subconscious review` | Judge up to 20 delivered notes from the last seven days against what the agent did next: used, ignored or unclear. |
| `subconscious eval FILE` | Run an eval set against the researcher's instructions. |

## Is it helping, or burning tokens?

A background researcher is easy to build and hard to justify. Three checks are built in:

- **`subconscious stats`** shows what it costs and how often it speaks. In its first 31 runs it sent a note on
  65% of runs, which was too many; the instructions were tightened after that.
- **`subconscious review`** reads what the agent did after each note and records whether the note was used.
- **[`evals/gate.jsonl`](evals/gate.jsonl)** is a set of 24 cases for the one decision that matters: given
  what the search found, speak or stay silent. 10 cases expect a note and 14 expect silence. The recorded
  result is in [`evals/README.md`](evals/README.md#results).

Review runs only when you call it. It uses your Codex plan even when research is off, without counting
against the daily research limit. It skips unavailable transcripts and waits for three following assistant
messages or two hours before judging a note.

We looked for a public benchmark first. None labels whether a note changed what a coding agent did; the
closest ones and what each covers are listed in [`evals/README.md`](evals/README.md).

## What is actually happening

1. `UserPromptSubmit` runs `subconscious hook prompt`. It delivers any note that is ready, then starts a
   detached worker for the new prompt.
2. The worker runs one Codex thread: `gpt-6-luna`, medium effort, read-only sandbox, web search on, empty
   working directory. The thread gets the prompt, the last few conversation turns and an `hs recall` lookup
   for the prompt, so it can avoid repeating that context.
3. The thread answers in a fixed JSON schema: `useful`, `note`, `sources`. A timeout, a failed run or a
   malformed answer counts as nothing.
4. A useful note is delivered once, by whichever comes first: `PostToolUse` on the main agent's next tool call
   (`subconscious hook tool`), or the next prompt. Tool calls inside subagents are skipped. A note older than
   two hours is dropped.

Over the first 31 jobs, run at low effort, the median job took 34 seconds and about 97k input tokens, 59% of
them cached. The default is now medium effort, which has not been measured yet.

## Prior art

The design follows [letta-ai/claude-subconscious](https://github.com/letta-ai/claude-subconscious): research
runs in a detached worker, and a later hook event delivers the result. The differences: the researcher is a
plain Codex thread instead of a Letta agent, memory lives in Hindsight, and silence is the default.

| Project | What it does | How subconscious differs |
|---|---|---|
| [letta-ai/claude-subconscious](https://github.com/letta-ai/claude-subconscious) | A persistent Letta agent watches the transcript and whispers into later prompts | Per-prompt research with an explicit speak-or-stay-silent decision; no Letta account |
| [Letta sleep-time agents](https://docs.letta.com/guides/agents/architectures/sleeptime) and [Sleep-time Compute](https://arxiv.org/abs/2504.13171) | A background agent rewrites shared memory between turns | Researches the current request and does not rewrite memory |
| [claude-mem](https://github.com/thedotmack/claude-mem) | Captures tool use, summarises it and injects it at session start | Nothing is injected unless it passes the bar; also searches the web |
| [Hindsight](https://github.com/vectorize-io/hindsight) | Agent memory with retain, recall and reflect | It is the memory subconscious reads, not a researcher |
| [Graphiti](https://github.com/getzep/graphiti) | Temporal knowledge graph for agent memory | A memory layer with no decision about when to speak |
| [Proactive Agent](https://arxiv.org/abs/2410.12361) | Research on when an assistant should offer help unasked, with accept and reject labels | The same question, asked for desktop activity instead of coding requests |
| [LangChain ambient agents](https://blog.langchain.com/introducing-ambient-agents) | Agents that act on background signals and ask for input only when needed | The same silence-by-default idea, applied to an inbox |

## Which prompts are researched

Skipped: prompts under 40 characters or 5 words, bare slash commands, prompts that are a tagged block
(scheduled tasks, harness events, messages from other sessions), untagged automated prompts (`issue-watch
report …`, `You are an issue-watch worker …`; add prefixes with `SUBCONSCIOUS_SKIP_PREFIXES`, one per line), sessions in a no-mistakes gate
worktree, and the researcher's own Codex thread.

Limits: one job per session at a time, 2 jobs at once across sessions, 80 jobs a day.

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `SUBCONSCIOUS_MODEL` | `gpt-6-luna` | Codex model of the researcher |
| `SUBCONSCIOUS_EFFORT` | `medium` | Reasoning effort |
| `SUBCONSCIOUS_WEB` | `on` | `off` researches Hindsight only |
| `SUBCONSCIOUS_TIMEOUT` | `300` | Seconds before a job is abandoned |
| `SUBCONSCIOUS_MAX_PARALLEL` | `2` | Jobs at once across all sessions |
| `SUBCONSCIOUS_MAX_PER_DAY` | `80` | Jobs started per day |
| `SUBCONSCIOUS` | | `off` disables research for that process |
| `SUBCONSCIOUS_STATE` | `~/.cache/subconscious` | Ledger, notes, run directories |

Each job keeps its task, Codex log and answer in `runs/<job>/` for three days.

## Before you leave it on

- **Web text reaches the main agent.** The note is framed as context, capped at 1500 characters and has angle
  brackets replaced, but a page can still mislead the researcher into passing on something false.
- **Web queries leave the machine.** The researcher is told to search on public terms only. That is an
  instruction to a model, not a filter.
- **The researcher can read local files.** The sandbox is read-only, not blind. It runs in an empty directory
  and is told not to open files.
- **Every job uses your Codex plan.** Run `subconscious log` now and then to check the notes are worth it.

## Contributing

The most useful contribution is an eval case from your own use: a note that should not have been sent, or a
silence that cost you time. Changes to the researcher's instructions need before and after eval results.
[CONTRIBUTING.md](CONTRIBUTING.md) has the rest, including what agents must do before opening a pull request.

## Tests

```bash
make test
```

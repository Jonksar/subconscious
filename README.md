![subconscious. Research in the background. Speaks only when it matters. A developer works at a laptop above ground while a researcher reads in a library below, and an orange thread carries one note back up to the laptop.](docs/banner.jpg)

# subconscious

**Research in the background. Speaks only when it matters.**

Background agents read along with your Claude Code session. For each eligible prompt, they research their
assigned topics using project files, configured tools, Hindsight memory and the web. An agent sends one
short note labelled with its name if it finds something that would change what the main agent does.

Research runs in the background in a read-only Codex sandbox.

## The loop

1. You send a prompt. A hook starts a detached worker for each active agent, within the parallel limit.
2. Each worker runs a read-only Codex research job.
3. Useful notes reach the main agent at its next tool call, or with your next prompt. Ready notes arrive together.

```mermaid
flowchart LR
  you["Your prompt"] --> hook["subconscious hook prompt"]
  hook -- "detached" --> worker["worker per agent"]
  worker --> codex["Codex jobs<br/>gpt-6-luna, read-only"]
  codex <--> memory[("Hindsight")]
  codex <--> web(("web"))
  codex <--> project["project files and tools"]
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
| `subconscious agents` | List active agent names and their file paths, or mark the built-in agent. |
| `subconscious agents init` | Write the built-in `research.md` to the agents directory. Refuse to overwrite an existing file. |
| `subconscious log [-n N]` | Recent jobs with time, duration, outcome and note. Notes judged not useful are listed too, so the bar can be audited. |
| `subconscious research "TEXT" [--agent NAME] [--cwd DIR]` | Run an agent in the foreground and print its outcome. Defaults to the first active agent and the current working directory. `--cwd` selects a different project directory. |
| `subconscious off` / `on` | Stop or resume starting research. Delivery of ready notes keeps working. |
| `subconscious stats` | Last seven days of runs, share that delivered a note, median seconds, input tokens per measured run, and how many notes were used. |
| `subconscious review` | Judge up to 20 delivered notes from the last seven days against what the agent did next: used, ignored or unclear. |
| `subconscious eval FILE` | Test the fixed decision bar against supplied findings in a closed run, independent of agent files. |

## Agents

Agent files live in `~/.config/subconscious/agents`, or the directory set by `SUBCONSCIOUS_AGENTS`.
Use an absolute or `~/` path. An empty value uses the default. Relative values fail `agents` and `research` commands and
prevent hooks from starting new research jobs.
Create a Markdown file whose name matches `[a-z0-9-]{1,32}` before the `.md` extension. Its body must
contain text. For example, `dependencies.md` could contain these two lines.

```markdown
Research the libraries and APIs mentioned in the request.
Check the project's installed versions and upstream documentation for relevant constraints.
```

subconscious loads up to four valid files in alphabetical order. If it finds no valid files, it uses the
built-in `research` agent. A `research.md` file overrides that agent. Any valid custom agent suppresses the
built-in fallback, so include `research.md` if you want it alongside other agents.

The body controls what and where the agent researches. The role, request and conversation input, recalled
context, decision bar, answer schema and safety rules stay fixed. Run `subconscious agents init` to write
the built-in body as `research.md`, then edit it. The command refuses to overwrite an existing file.

## Is it helping, or burning tokens?

A background researcher is easy to build and hard to justify. Three checks are built in:

- **`subconscious stats`** shows what it costs and how often it speaks. In its first 31 runs it sent a note on
  65% of runs, which was too many; the instructions were tightened after that.
- **`subconscious review`** reads what the agent did after each note and records whether the note was used.
- **[`evals/gate.jsonl`](evals/gate.jsonl)** is a set of 24 cases for the one decision that matters: given
  what the search found, speak or stay silent. 10 cases expect a note and 14 expect silence. The recorded
  result is in [`evals/README.md`](evals/README.md#results).

Review runs only when you call it. It uses your Codex plan even when research is off. It skips unavailable
transcripts and waits for three following assistant messages or two hours before judging a note.

We looked for a public benchmark first. None labels whether a note changed what a coding agent did; the
closest ones and what each covers are listed in [`evals/README.md`](evals/README.md).

## What is actually happening

1. `UserPromptSubmit` runs `subconscious hook prompt`. It delivers ready notes together, labelled by agent,
   then starts detached research jobs for the new prompt.
2. Each research job runs a Codex thread with `gpt-6-luna`, medium effort, a read-only sandbox and web search
   enabled. The thread uses the session's working directory when it is given and exists, with an empty
   directory as fallback. It can read project files, run read-only commands, and use configured tools and
   memory. It gets the prompt, the last few conversation turns and an `hs recall` lookup for the prompt,
   so it can avoid repeating that context.
3. Each thread answers in a fixed JSON schema with `useful`, `note` and `sources`. A timeout, a failed run or a
   malformed answer counts as nothing.
4. Useful notes are delivered once, by `PostToolUse` on the main agent's next tool call
   (`subconscious hook tool`) or the next prompt, whichever comes first. All ready notes share that event.
   Tool calls inside subagents are skipped. A note older than two hours is dropped.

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

Each session can have one job per agent at a time. The global default is four jobs at once, set by
`SUBCONSCIOUS_MAX_PARALLEL`. There is no daily job limit.

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `SUBCONSCIOUS_MODEL` | `gpt-6-luna` | Codex model of the researcher |
| `SUBCONSCIOUS_EFFORT` | `medium` | Reasoning effort |
| `SUBCONSCIOUS_AGENTS` | `~/.config/subconscious/agents` | Absolute or `~/` path containing agent Markdown files; empty uses the default |
| `SUBCONSCIOUS_TIMEOUT` | `300` | Seconds before a job is abandoned |
| `SUBCONSCIOUS_MAX_PARALLEL` | `4` | Jobs at once across all sessions |
| `SUBCONSCIOUS` | | `off` disables research for that process |
| `SUBCONSCIOUS_STATE` | `~/.cache/subconscious` | Ledger, notes, run directories |

Each job keeps its task, Codex log and answer in `runs/<job>/` for three days.

## Before you leave it on

- **Web text reaches the main agent.** The note is framed as context, capped at 1500 characters and has angle
  brackets replaced, but a page can still mislead the researcher into passing on something false.
- **Web queries leave the machine.** The researcher is told to search on public terms only. That is an
  instruction to a model, not a filter.
- **Agents can read local files and use configured tools.** Each job uses the session's project directory
  when available. The sandbox is read-only. Agents are instructed to use configured tools for reads only.
- **Every job uses your Codex plan.** Run `subconscious log` now and then to check the notes are worth it.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for contribution ideas, requirements and the rules for AI agents.

## Tests

```bash
make test
```

## License

[MIT](LICENSE)

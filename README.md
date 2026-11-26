# subconscious

A background researcher for Claude Code sessions. When you send a prompt, a read-only Codex thread researches
the Hindsight memory bank and the web. It sends the session a note only when it finds something that would
change what the agent does; otherwise the session never hears from it.

The design follows [letta-ai/claude-subconscious](https://github.com/letta-ai/claude-subconscious): research
runs in a detached worker, and a later hook event delivers the result. The differences: the researcher is a
plain Codex thread instead of a Letta agent, memory lives in Hindsight, and silence is the default.

## How it works

1. `UserPromptSubmit` runs `subconscious hook prompt`. It returns in milliseconds: it delivers any note that
   is ready, then starts a detached worker for the new prompt.
2. The worker runs one Codex thread (`gpt-6-luna`, low effort, read-only sandbox, web search on, empty working
   directory). The thread gets the prompt, the last few conversation turns and the `hs recall` output the
   session already received, so it judges only what it can add.
3. The thread answers in a fixed JSON schema: `useful`, `note`, `sources`. A timeout, a failed run or a
   malformed answer counts as nothing.
4. A useful note is delivered once, by whichever comes first: `PostToolUse` on the main agent's next tool call
   (`subconscious hook tool`), or the next prompt. Tool calls inside subagents are skipped. A note older than
   two hours is dropped.

A typical job takes about 30 seconds and 110–130k input tokens, most of them cached.

## Install

With Go 1.27 or later, run from the checkout:

```bash
make install
```

This builds the binary in `~/.local/bin`. Put that directory on `PATH`.

`~/.claude/settings.json`:

```json
{
  "hooks": {
    "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "subconscious hook prompt", "timeout": 5}]}],
    "PostToolUse": [{"hooks": [{"type": "command", "command": "subconscious hook tool", "timeout": 5}]}]
  }
}
```

It needs the `codex` CLI with a `hindsight` MCP server in `~/.codex/config.toml`, and `hs` on `PATH`.

## Commands

| Command | What it does |
|---|---|
| `subconscious log [-n N]` | Recent jobs: time, duration, outcome, note. Notes judged not useful are listed too, so the bar can be audited. |
| `subconscious research "TEXT"` | Run the researcher in the foreground and print its outcome. |
| `subconscious off` / `on` | Stop or resume starting research. Delivery of ready notes keeps working. |

## Which prompts are researched

Skipped: prompts under 40 characters or 5 words, bare slash commands, prompts that are a tagged block
(scheduled tasks, harness events, messages from other sessions), untagged automated prompts (`issue-watch
report …`; add prefixes with `SUBCONSCIOUS_SKIP_PREFIXES`, one per line), sessions in a no-mistakes gate
worktree, and the researcher's own Codex thread.

Limits: one job per session at a time, 2 jobs at once across sessions, 80 jobs a day.

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `SUBCONSCIOUS_MODEL` | `gpt-6-luna` | Codex model of the researcher |
| `SUBCONSCIOUS_EFFORT` | `low` | Reasoning effort |
| `SUBCONSCIOUS_WEB` | `on` | `off` researches Hindsight only |
| `SUBCONSCIOUS_TIMEOUT` | `300` | Seconds before a job is abandoned |
| `SUBCONSCIOUS_MAX_PARALLEL` | `2` | Jobs at once across all sessions |
| `SUBCONSCIOUS_MAX_PER_DAY` | `80` | Jobs started per day |
| `SUBCONSCIOUS` | | `off` disables research for that process |
| `SUBCONSCIOUS_STATE` | `~/.cache/subconscious` | Ledger, notes, run directories |

Each job keeps its task, Codex log and answer in `runs/<job>/` for three days.

## Risks

- **Web text reaches the main agent.** The note is framed as context, capped at 1500 characters and has angle
  brackets replaced, but a page can still mislead the researcher into passing on something false.
- **Web queries leave the machine.** The researcher is told to search on public terms only. That is an
  instruction to a model, not a filter.
- **The researcher can read local files.** The sandbox is read-only, not blind. It runs in an empty directory
  and is told not to open files.

## Tests

```bash
make test
```

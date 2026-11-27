<div align="center">

![subconscious. Research in the background. Speaks only when it matters. A developer works at a laptop above ground while a researcher reads in a library below, and an orange thread carries one note back up to the laptop.](docs/banner.jpg)

[How it works](docs/how-it-works.md) • [Results](#results) • [Evals](evals/README.md) • [Prior art](docs/prior-art.md) • [Contributing](CONTRIBUTING.md)

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

</div>

---

## What is subconscious?

subconscious runs read-only research agents behind your Claude Code session. On each prompt they look
through your project, your [Hindsight](https://github.com/vectorize-io/hindsight) memory and the web, and send
the session one short note only when they find something that would change what it does.

![Two terminal sessions side by side. Without subconscious the agent adds a Redis cache and commits it. With subconscious the agent also reports that the team rejected Redis earlier and says to check before opening a pull request.](docs/demo.gif)

The clip replays two real sessions, sped up: the same model, repository and prompts, with and without
subconscious. The memory is a demo bank holding four made-up team facts.
[How the clip was made](docs/demo/README.md).

## Results

It helps when the answer is in your own history, and does little for facts the model already knows.

| Measure | Result | Reproduce |
|---|---|---|
| Speak-or-stay-silent decision, 24 cases | 23 correct; 1 false alarm in 14 silent cases; 0 misses in 10 note cases | `subconscious eval evals/gate.jsonl` |
| Notes that changed what the agent did | 13 of 40 reviewed (33%); 23 ignored, 4 unclear | `subconscious review` |
| Prompts that got a note | 43 of 74 runs (57%) | `subconscious stats` |
| Cost per run | about 99,000 input tokens, 63% cached; median 32 s | `subconscious stats` |

- **Self-reported.** All figures are from the author's machine in the week to 2026-11-27, with `gpt-6-luna`
  at medium effort. Nobody has reproduced them independently.
- **Measured before agents could read project files.** The usage figures are from the single built-in agent
  without project access. They have not been re-measured since.
- **The judge is a model.** `review` decides used or ignored from what the agent did next, and it errs
  towards "used".
- **Where it showed no gain.** On a request built on a retired public API, Claude Sonnet and Haiku both got
  it right without subconscious.

The eval set, its fields and the public benchmarks we considered are in [`evals/README.md`](evals/README.md).

## Install

You need Go 1.27 or newer, the `codex` CLI with a `hindsight` MCP server in `~/.codex/config.toml`, and `hs`
on `PATH`.

```bash
git clone https://github.com/Jonksar/subconscious
cd subconscious
make install
```

`make install` builds the binary into `~/.local/bin`. Put that directory on `PATH`, then add the two hooks
to `~/.claude/settings.json`:

```json
{
  "hooks": {
    "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "subconscious hook prompt", "timeout": 5}]}],
    "PostToolUse": [{"hooks": [{"type": "command", "command": "subconscious hook tool", "timeout": 5}]}]
  }
}
```

## Agents

Each agent is a Markdown file in `~/.config/subconscious/agents`. The file says what to research; up to four
run on every prompt, and each note carries its agent's name.

```markdown
Research the libraries and APIs mentioned in the request.
Check the project's installed versions and upstream documentation for relevant constraints.
```

With no files, one built-in agent named `research` runs. `subconscious agents init` writes it to
`research.md` so you can edit it. The bar for what is worth sending is the same for every agent and is not
configurable. Details are in [How it works](docs/how-it-works.md#agents).

## Commands

| Command | What it does |
|---|---|
| `subconscious agents [init]` | List the agents in use, or write the built-in one to a file |
| `subconscious log [-n N]` | Recent jobs with outcome and note, including notes judged not useful |
| `subconscious research "TEXT"` | Run an agent in the foreground and print its outcome |
| `subconscious off` / `on` | Stop or resume starting research |
| `subconscious stats` | Runs, note rate, time and tokens for the last seven days |
| `subconscious review` | Judge recent notes against what the agent did next |
| `subconscious eval FILE` | Run an eval set against the decision bar |

Settings and limits are in [How it works](docs/how-it-works.md#settings).

## Before you leave it on

- **Agents read your project.** Each job runs in the session's directory in a read-only sandbox and can run
  read-only commands.
- **Web queries leave the machine.** Agents are told to search on public terms only. That is an instruction
  to a model, not a filter.
- **Web text reaches the main agent.** A note is framed as context and capped at 1500 characters, but a page
  can still mislead an agent into passing on something false.
- **Every job uses your Codex plan.** Cost grows with the number of agent files, and there is no daily limit.

## License

[MIT](LICENSE)

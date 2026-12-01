<div align="center">

![subconscious. Research in the background. Speaks only when it matters. A developer works at a laptop above ground while a researcher reads in a library below, and an orange thread carries one note back up to the laptop.](docs/banner.jpg)

[How it works](docs/how-it-works.md) • [The model behind it](docs/model.md) • [Evals](evals/README.md) • [Contributing](CONTRIBUTING.md)

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

</div>

---

## The problem

A coding agent rarely stops to look things up. It does not check the team's memory, earlier sessions or
current practice outside the codebase before it acts, so it can spend a long time going the wrong way.
Telling it to research every step is slow, and spends your most expensive model on searches that mostly
find nothing.

## What subconscious does

It moves that research into the background. On each prompt, and as the work goes on, cheap models (Codex
with `gpt-6-luna`) run small researchers called sub-minds beside Claude Code. Each one looks in your project,
your team's [Hindsight memory](https://github.com/vectorize-io/hindsight) and the web for anything that would
change the current work. It never blocks the agent. If it finds nothing, it says nothing. If it finds
something, the agent gets a short note on its next step:

> Subconscious note (existing-work): PR 214 already added `tools/retry-upload`, a wrapper with exponential
> backoff, and the nightly job uses it. Because of this, the main agent should reuse it instead of writing
> a new retry script.

So you do not have to tell the main agent to research. It spends its tokens on the work, and the searching
runs on a cheaper model and your Codex plan.

Notes that changed the work in real use:

- an unmerged branch already did the task, so it was reused instead of rebuilt;
- the official business register had an API, so the lookup used it instead of scraping;
- invitation emails were not being delivered, so the person was contacted directly;
- a payment provider's fee report exists only in its older API, so the key was given that permission.

![Two terminal sessions side by side. Without subconscious the agent adds a Redis cache and commits it. With subconscious the agent also reports that the team rejected Redis earlier and says to check before opening a pull request.](docs/demo.gif)

## Only sub-minds that prove useful keep running

![The main agent's steps run through the centre. Sub-minds whose trigger fits the current step are woken and send a note in; the rest stay asleep, and retired ones sit at the edge.](docs/mind-system.svg)

A sub-mind is a Markdown file. Its `words` wake it when they appear in the work, its `when` sentence says
when its research is worth doing, and the body says what to look for:

```markdown
---
words: deprecated, breaking change
when: The request depends on the current behaviour of an external API.
---
Check the API version in the project and read the current official documentation.
```

After sending a note, the sub-mind watches the agent's next ten tool calls and records whether the note
changed what the agent did. Once 20 of its notes are judged, a sub-mind with fewer than 20% used retires
itself and stops waking; `subconscious revive NAME` brings it back. Write as many as you like: the ones that
stay are the ones that change the work.

Four sub-minds are built in: `existing-work`, `premise`, `known-failure` and `external-fact`. Once you add a
file of your own, only files run; `subconscious agents init` writes the four built-ins as files so you keep
them.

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

## Use

| Command | What it does |
|---|---|
| `subconscious agents [init]` | List sub-minds and their status, or write the built-ins to edit |
| `subconscious stats` | Runs, notes, cost and verdicts for the last seven days |
| `subconscious tune NAME [--apply]` | Rewrite a struggling sub-mind from its record |
| `subconscious off` / `on` | Stop or resume research |

Every command and setting is in [How it works](docs/how-it-works.md).

## Results

On the author's machine to 2026-12-01, a model reading what the agent did next judged 146 notes: 52 changed
the work (about one in three), and that judge leans towards "used". 42% of research runs sent a note at
all. A run takes about 30 seconds in the background and about 114,000 input tokens, 70% cached, on the Codex
plan. The speak-or-stay-silent eval scores 23 of 24. [Evals](evals/README.md)

## Before you leave it on

- Sub-minds read your project in a read-only sandbox and send web queries off the machine.
- A note can carry something false from a web page; it is framed as context, not instruction.
- Every run uses your Codex plan, and cost grows with the number of sub-minds.


## License

[MIT](LICENSE)

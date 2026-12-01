<div align="center">

![subconscious. Research in the background. Speaks only when it matters. A developer works at a laptop above ground while a researcher reads in a library below, and an orange thread carries one note back up to the laptop.](docs/banner.jpg)

[How it works](docs/how-it-works.md) • [Results](#results) • [Evals](evals/README.md) • [Prior art](docs/prior-art.md) • [Contributing](CONTRIBUTING.md)

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

</div>

---

## What is subconscious?

subconscious runs read-only research sub-minds behind Claude Code. A prompt, a word in the work or
a stretch of tool calls can wake one. Sub-minds search your project, the web and your team's
[Hindsight memory](https://github.com/vectorize-io/hindsight). They send a short note only when a
finding could change what the main agent does.

**Only useful sub-minds persist.** Write as many as you like. Each starts on probation, and after each of
its notes it checks whether the main agent acted on it. Once 20 notes are judged, a sub-mind whose notes
were used less than one time in five retires itself and stops waking. The ones that stay are the ones that
change what the agent does.

```mermaid
flowchart TB
  S["<b>Stimulus</b><br/>user prompt · wake word in the work · every N tool calls"]
  M["<b>Sub-minds</b> (unconscious, in parallel)<br/>existing-work · premise · known-failure · external-fact · your own"]
  S --> M
  M -.->|"trigger does not fit"| Q(["stays silent"])
  M -->|"trigger fits: research"| N["Note"]

  subgraph C["Main agent (conscious mind)"]
    direction LR
    AW["<b>Awareness</b><br/>note is in context"] -->|"taken up"| AT["<b>Attention</b><br/>agent acts on it"]
  end

  N --> AW
  AT -->|"used"| F["<b>Follow-up</b><br/>the sub-mind reads what the agent did next"]
  AW -.->|"passed over: ignored"| F
  F --> R["<b>Record</b> of verdicts per sub-mind"]
  R -->|"used 1 in 5 or more: persists"| M
  R -.->|"used under 1 in 5: retires"| X(["Retired: stops waking"])
```

The shape follows the mind-system model in Culadasa's *The Mind Illuminated*: sub-minds work out of sight,
push what they find into awareness, and learn from whether attention takes it up.
[The model and its vocabulary](docs/model.md)

![Two terminal sessions side by side. Without subconscious the agent adds a Redis cache and commits it. With subconscious the agent also reports that the team rejected Redis earlier and says to check before opening a pull request.](docs/demo.gif)

The clip replays two real sessions, sped up: the same model, repository and prompts, with and without
subconscious. The memory is a demo bank holding four made-up team facts.
[How the clip was made](docs/demo/README.md).

## Results

It helps when the answer is in your own history, and does little for facts the model already knows.

| Measure | Result | Reproduce |
|---|---|---|
| Speak-or-stay-silent decision, 24 cases | 23 correct; 1 false alarm in 14 silent cases; 0 misses in 10 note cases | `subconscious eval evals/gate.jsonl` |
| Notes judged used | 13 of 40 reviewed (33%); 23 ignored, 4 unclear | `subconscious review`, then `subconscious stats` |
| Runs that sent a note | 43 of 74 runs (58%) | `subconscious stats` |
| Cost per run | about 99,000 input tokens, 63% cached; median 32 s | `subconscious stats` |

- **Self-reported.** Author's machine, week to 2026-11-27, `gpt-6-luna`. Evals used medium effort;
  usage includes early low-effort runs. Not independently reproduced.
- **Measured before sub-minds could read project files.** The usage figures are from the single built-in
  sub-mind without project access. They have not been re-measured since.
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

## Sub-minds and how they persist

Each sub-mind is a Markdown file in `~/.config/subconscious/agents`. The trigger says when to research.
Words can wake the sub-mind during work or on a short prompt. The body says what to research.

```markdown
---
words: deprecated, breaking change
when: The request depends on the current behaviour of an external API.
---
Check the API version in the project and read the current official documentation.
```

A sub-mind has to keep earning its place:

| Status | When | What it does |
|---|---|---|
| Probation | Fewer than 20 settled verdicts | Runs normally |
| Persists | 20 or more settled verdicts, at least 20% used | Runs normally |
| Retired | 20 or more settled verdicts, under 20% used | Stops waking; its file and record stay |

- **Verdicts come from the sub-mind itself.** Ten main-agent tool calls after a note is delivered, the
  sub-mind reads what the agent did next and records `used`, `ignored` or `unclear`. `subconscious review`
  adds verdicts too.
- **Only fair verdicts count.** A settled verdict is `used`, or `ignored` for a reason other than arriving
  `late`. `unclear` and `late` say nothing about whether the research was worth doing, so they are left out.
- **Recent work decides.** The rate is taken over the last 30 settled verdicts.
- **A struggling sub-mind can be rescued.** `subconscious tune NAME` rewrites its trigger and instructions
  from its record before it retires.
- **A retired one can return.** `subconscious revive NAME` puts it back on probation with a fresh window.

With no valid files, four built-in sub-minds run. `subconscious agents init` writes them for you to edit.
You can write any number of files. Up to eight non-retired files load, and up to four jobs run in parallel
by default. Plain Markdown files still work. Notes carry the sub-mind's name, and the follow-up checks
whether the main agent used the note. [How it works](docs/how-it-works.md#sub-minds)

## Commands

| Command | What it does |
|---|---|
| `subconscious agents [init]` | List sub-minds with probation, persists or retired status, or write the four built-in files |
| `subconscious log [-n N]` | Show recent jobs and their outcomes |
| `subconscious research "TEXT"` | Run a sub-mind in the foreground and print its outcome |
| `subconscious off` / `on` | Stop or resume starting research |
| `subconscious stats` | Show runs, note rate, time, tokens and verdicts for the last seven days |
| `subconscious review` | Judge recent notes against what the main agent did next |
| `subconscious record [NAME]` | Show the ledger record for one or all sub-minds |
| `subconscious tune NAME [--apply]` | Propose edits to a sub-mind file and optionally apply them |
| `subconscious revive NAME` | Reset a sub-mind's window and start probation again |
| `subconscious eval FILE` | Run an eval set against the decision bar |

Settings and limits are in [How it works](docs/how-it-works.md#settings).

## Before you leave it on

- **Sub-minds read your project.** Each job runs in the session's directory in a read-only sandbox and can run
  read-only commands.
- **Web queries leave the machine.** Sub-minds are told to search on public terms only. That is an instruction
  to a model, not a filter.
- **Web text reaches the main agent.** A note is framed as context and capped at 1500 characters, but a page
  can still mislead an agent into passing on something false.
- **Every job uses your Codex plan.** Cost grows with the number of sub-minds, and there is no daily limit.

## License

[MIT](LICENSE)

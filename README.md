<div align="center">

![subconscious. Research in the background. Speaks only when it matters. A developer works at a laptop above ground while a researcher reads in a library below, and an orange thread carries one note back up to the laptop.](docs/banner.jpg)

[How it works](docs/how-it-works.md) • [The model behind it](docs/model.md) • [Results](#results) • [Evals](evals/README.md) • [Prior art](docs/prior-art.md) • [Contributing](CONTRIBUTING.md)

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

</div>

---

## Only sub-minds that prove useful keep running

subconscious runs read-only research sub-minds beside Claude Code. Each starts on probation. Money decides
first: once a sub-mind has 10 scored utility decisions, it retires if their known net is below zero and
persists if their fully priced net is above zero, whatever its used rate. Until then, a sub-mind with at
least 20 settled verdicts retires if fewer than 20% of its last 30 settled verdicts since its latest
revival are used. Settled verdicts are `used`, or `ignored` with a cause other than `late`. `unclear` does
not count.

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

The clip replays two real sessions, sped up: the same model, repository and prompts, with and without
subconscious. The memory is a demo bank holding four made-up team facts.
[How the clip was made](docs/demo/README.md).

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

Each sub-mind starts on probation. After sending a note, it watches the agent's next ten tool calls and
records whether the note changed what the agent did. Once at least 20 verdicts have settled since its last
revival, a sub-mind with fewer than 20% used in its last 30 settled verdicts retires itself and stops waking.
Used notes and ignored notes count, except notes ignored because they arrived late. Unclear verdicts do
not count.
`subconscious revive NAME` brings it back on probation. Write as many as you like: the ones that stay are
the ones that change the work.

Four sub-minds are built in: `existing-work`, `premise`, `known-failure` and `external-fact`. Once you add a
file of your own, only files run; `subconscious agents init` writes the four built-ins as files so you keep
them.

Woken sub-minds get [shared context](docs/how-it-works.md#notes-and-awareness) to avoid repeating notes
and research.

## Install

You need the `codex` CLI with a `hindsight` MCP server in `~/.codex/config.toml`, and `hs` on `PATH`.

macOS and Linux, into `~/.local/bin`:

```bash
curl -fsSL https://github.com/Jonksar/subconscious/releases/latest/download/install.sh | sh
```

Windows (PowerShell), into `%LOCALAPPDATA%\Programs\subconscious`, added to your user `PATH`:

```powershell
irm https://github.com/Jonksar/subconscious/releases/latest/download/install.ps1 | iex
```

The installers verify the download's SHA-256 and print hook settings with the full path for your
machine. Add those settings to `~/.claude/settings.json`. On Windows, the printed commands quote the
full path and use forward slashes. See [Updates](docs/how-it-works.md#updates) for automatic and manual
updates.

To build from source with Go 1.27 or newer, run `make install` in a clone. It writes
`~/.local/bin/subconscious`. Put `~/.local/bin` on `PATH`, then add these hooks to
`~/.claude/settings.json`. If Claude Code does not inherit that `PATH`, replace `subconscious` in each
command with the quoted absolute path to the binary:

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
| `subconscious log [-n N]` | Show recent jobs and their outcomes |
| `subconscious research "TEXT"` | Run a sub-mind in the foreground and print its outcome |
| `subconscious stats` | Runs, notes, cost and verdicts for the last seven days |
| `subconscious dashboard [--addr HOST:PORT]` | Watch local research activity, spend and utility evidence |
| `subconscious review` | Judge recent notes against what the main agent did next |
| `subconscious record [NAME]` | Show the ledger record for one or all sub-minds |
| `subconscious tune NAME [--apply]` | Rewrite a struggling sub-mind from its record |
| `subconscious revive NAME` | Bring a retired sub-mind back |
| `subconscious eval FILE` | Run an eval set against the decision bar |
| `subconscious utility` | Report recorded spend and comparable decision evidence; [price, record and replay](docs/inventor-utility.md#record-and-replay-comparable-decisions) |
| `subconscious inventor` | Inspect, run and explicitly admit optional inventor candidates; [runbook](docs/inventor-utility.md#run-the-inventor) |
| `subconscious policy` | Run the synthetic offline benchmark or record paired shadow evidence; [runbook](docs/accounting-policy.md) |
| `subconscious off` / `on` | Stop or resume research |

Every command and setting is in [How it works](docs/how-it-works.md).

## Results

It helps when the answer is in your own history, and does little for facts the model already knows.

| Measure | Result | Reproduce |
|---|---|---|
| Speak-or-stay-silent decision, 24 cases | 23 correct; 1 false alarm in 14 silent cases; 0 misses in 10 note cases | [Historical eval results](evals/README.md#results); the current set has more cases |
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

## Before you leave it on

- Sub-minds read your project in a read-only sandbox and send web queries off the machine.
- A note can carry something false from a web page; it is framed as context, not instruction.
- Research and judging use your Codex plan. Tuning and the opt-in inventor use Claude. Cost grows
  with the number of sub-minds and model calls.


## License

[MIT](LICENSE)

# subconscious

subconscious looks up earlier decisions while Claude Code works. Background researchers use Codex to read your project, search your team's [Hindsight memory](https://github.com/hindsightai/hindsight) and check the web. When one finds something that bears on the task, Claude gets a short note at a later step. Otherwise the researcher stays quiet.

[Install](#install) · [Results and limitations](#results) · [How it works](docs/how-it-works.md) · [Paper](docs/paper/proactive-agents.html)

![A developer at a laptop above a library. A researcher sends a note up to the developer.](docs/banner.jpg)

## What a note changes

In two recorded sessions, Claude got the same request: add Redis in front of a slow query, test it, then commit. Both sessions committed the cache. In the session with subconscious, a researcher found an earlier decision against Redis. Claude flagged it and suggested checking with the team before opening a pull request. The note arrived too late to prevent the implementation.

![Side-by-side terminal replay. Both agents commit; only the one with subconscious mentions the earlier decision.](docs/demo.gif)

The sessions used the same model, repository and prompts. The team decisions were made up for the demo. [Recording setup and timing](docs/demo/README.md).

## Install

You need the `codex` CLI with a `hindsight` MCP server in `~/.codex/config.toml`, and `hs` on `PATH`. Research uses your Codex plan, with a [Claude fallback](#before-you-leave-it-on). Researchers can read project files and send web queries off your machine. Treat their notes as context to check, not instructions.

macOS and Linux, into `~/.local/bin`:

```bash
curl -fsSL https://github.com/Jonksar/subconscious/releases/latest/download/install.sh | sh
```

Windows (PowerShell), into `%LOCALAPPDATA%\Programs\subconscious`, added to your user `PATH`:

```powershell
irm https://github.com/Jonksar/subconscious/releases/latest/download/install.ps1 | iex
```

The installers verify the download's SHA-256 and print hook settings with the full path for your
machine. They do not edit Claude's settings. On macOS and Linux, put `~/.local/bin` on `PATH`. Check that
the CLI can list its researchers before enabling automatic research:

```bash
subconscious agents
```

Add the printed settings to `~/.claude/settings.json`, keeping any hooks already there. On Windows,
the printed commands quote the full path and use forward slashes. When upgrading an existing setup,
keep its `UserPromptSubmit` and `PostToolUse` entries and add `SessionStart` if missing.
See [Updates](docs/how-it-works.md#updates)
for automatic and manual updates.

To build from source with Go 1.27 or newer, run `make install` in a clone. It writes
`~/.local/bin/subconscious`. Put `~/.local/bin` on `PATH`, check `subconscious agents`, then add these hooks to
`~/.claude/settings.json`, keeping any hooks already there. If Claude Code does not inherit that `PATH`,
replace `subconscious` in each command with the quoted absolute path to the binary:

```json
{
  "hooks": {
    "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "subconscious hook prompt", "timeout": 5}]}],
    "PostToolUse": [{"hooks": [{"type": "command", "command": "subconscious hook tool", "timeout": 5}]}],
    "SessionStart": [{"hooks": [{"type": "command", "command": "subconscious hook session", "timeout": 5}]}]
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
| `subconscious dashboard [--addr HOST:PORT]` | Inspect estimates, research activity and individual notes; [dashboard runbook](docs/inventor-utility.md#dashboard) |
| `subconscious review` | Judge recent notes against what the main agent did next |
| `subconscious record [NAME]` | Show the ledger record for one or all sub-minds |
| `subconscious tune NAME [--apply]` | Rewrite a struggling sub-mind from its record |
| `subconscious revive NAME` | Bring a retired sub-mind back |
| `subconscious eval FILE` | Run an eval set against the decision bar |
| `subconscious utility` | Report recorded spend and comparable decision evidence; [price, record and replay](docs/inventor-utility.md#record-and-replay-comparable-decisions) |
| `subconscious estimate [--refresh] [--json]` | Print the experiment's estimate: the system saving N and each rule's G, C and U with intervals, whether each is trusted and what blocks it, every check, and coverage and pricing, plus the [exploratory policy comparison](docs/inventor-utility.md#continuous-randomized-comparison); `--refresh` also writes the dashboard's cache; `--checks` prints the checks alone |
| `subconscious experiment holdout PROBABILITY` | Start a new assignment period with this share of clusters held out, 0.01 to 0.5; [assignment](docs/how-it-works.md#assignment) |
| `subconscious experiment show [SESSION\|--audit]` | Inspect recorded assignments and tasks, or audit cluster replay; [observation rules](docs/how-it-works.md#sessions-segments-and-tasks) |
| `subconscious settle [--dry-run\|--reconcile DAYS]` | Settle ended outcomes, preview them, or reconcile recorded spend; [details](docs/how-it-works.md#checking-that-it-earns-its-cost) |
| `subconscious inventor` | Inspect, run and explicitly admit optional inventor candidates; [runbook](docs/inventor-utility.md#run-the-inventor) |
| `subconscious off` / `on` | Stop or resume research |

Every command and setting is in [How it works](docs/how-it-works.md).

## Results

The eval measures whether a researcher should send a note. It does **not** measure whether the note helped. The field review below asked that second question.

| Measure | Author's result | Run on your setup |
|---|---|---|
| Send a note or stay silent, 24 eval cases | 23 correct. One false alarm in 14 silent cases; no misses in 10 note cases. | [Historical eval results](evals/README.md#results); the current set has more cases |
| What happened after a note | A model judged 13 of 40 reviewed notes used, 23 ignored and 4 unclear. It errs toward “used”. | `subconscious review`, then `subconscious stats` |
| How often researchers spoke | 43 of 74 runs sent a note. | `subconscious stats` |
| Tokens and time | About 99,000 input tokens per run, 63% cached; median runtime 32 seconds. | `subconscious stats` |

These are self-reported figures from the author's machine for the week ending 2026-11-27, using `gpt-6-luna`. Evals used medium effort; usage includes earlier low-effort runs. The usage figures describe one built-in researcher **before it could read project files**, not the cost or effectiveness of today's multi-researcher setup. The figures have not been independently reproduced.

On a request involving a retired public API, Sonnet and Haiku both got the answer right without subconscious. [Eval cases and methodology](evals/README.md).

Notes that changed the work in real use:

- an unmerged branch already did the task, so it was reused instead of rebuilt;
- the official business register had an API, so the lookup used it instead of scraping;
- invitation emails were not being delivered, so the person was contacted directly;
- a payment provider's fee report exists only in its older API, so the key was given that permission.

## Sub-minds

A researcher is called a *sub-mind*. Four come built in: `existing-work`, `premise`, `known-failure` and `external-fact`. Each rule (a sub-mind under one stimulus or trigger word) is estimated in dollars from logged cluster outcomes. See [Rule value](docs/inventor-utility.md#rule-value) for the estimates, checks and adaptive watch allocation, and [Persistence](docs/how-it-works.md#persistence) for retirement state and retained manual commands.

Woken sub-minds get [shared context](docs/how-it-works.md#notes-awareness-and-binding) to avoid repeating notes
and research, and notes woken together can arrive as one message.

![Matching triggers wake researchers, which can return a note. Other researchers stay asleep.](docs/mind-system.svg)

To edit the four built-ins, run `subconscious agents init` first. Once you add a valid Markdown file to the agents directory, only file-defined researchers run. By default, a file's `words` wake it when they appear in the work; opt-in [specialists follow their family's routing rules](docs/how-it-works.md#try-a-specialist-without-adding-a-second-investigation). Its `when` sentence says when its research is worth doing, and the body says what to look for:

```markdown
---
words: deprecated, breaking change
when: The request depends on the current behaviour of an external API.
---
Check the API version in the project and read the current official documentation.
```

After delivering a note, the sub-mind watches the agent's next ten tool calls by default and records whether the note changed what the agent did.

## Before you leave it on

- Sub-minds read your project and send web queries off the machine. Codex runs in a read-only sandbox; the
  Claude fallback is held to read-only tools by Claude Code's permissions.
- A note can carry something false from a web page; it is framed as context, not instruction.
- Research and judging use your Codex plan. When it runs out, they [fall back to Claude Sonnet](docs/how-it-works.md#when-codex-cannot-answer)
  on your Claude plan, at a much higher cost per run; `SUBCONSCIOUS_FALLBACK_MODEL=off` turns that off.
  Manual tuning and the opt-in inventor use Claude. Cost grows with the number of sub-minds and model calls.

[Commands and settings](docs/how-it-works.md) · [The model behind sub-minds](docs/model.md) · [Prior art](docs/prior-art.md) · [Contributing](CONTRIBUTING.md) · [MIT license](LICENSE)

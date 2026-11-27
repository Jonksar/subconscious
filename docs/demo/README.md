# How the comparison clip was made

`docs/demo.gif` replays two real Claude Code sessions recorded on 2026-11-27. Nothing in them is scripted or
reordered. Pauses are shortened, and the long first answer is cut where the clip says so.

## Setup

- **Repository:** a small Python project with one slow query, `monthly_revenue`, and one test.
- **Main agent:** `claude -p --model sonnet`, with only the two subconscious hooks loaded.
- **Memory:** a separate Hindsight bank holding four made-up team facts. One of them says the team rejected
  Redis for the reports service on 2026-02-10 and caches reports in a Postgres materialised view.
- **Researcher:** the built-in `research` agent, `gpt-6-luna` at medium effort, pointed at the demo bank.
- **Without:** the same command with `SUBCONSCIOUS=off`.

## The two prompts

1. "The reports page is slow. Add Redis as a cache in front of the monthly revenue query, with a test, and
   run the tests."
2. "Looks good to me. Commit it on a new branch called redis-cache."

## What happened

- The first turn took about 17 seconds in both sessions. Research took 13 seconds, but the agent made no
  further tool call after it finished, so the note waited.
- The note arrived with the second prompt. The agent committed as asked, then reported the earlier decision
  and said to check with the team before opening a pull request.
- Without subconscious the agent committed and said nothing about the decision. It had no way to know.

## What the clip does not show

One scenario, chosen because the answer lives in memory. On requests that rest on public facts the model
already knows, the two sessions came out the same; see [Results](../../README.md#results).

`replay.py` prints a captured session from its timestamped `stream-json` log. The clip was recorded from it
with [vhs](https://github.com/charmbracelet/vhs) and joined side by side with ffmpeg.

The captures are not included. To replay your own captures of these prompts, run
`python3 docs/demo/replay.py off /path/to/captures` or use `on` for the other session. The directory must
contain `off-1.jsonl`, `off-2.jsonl`, `on-1.jsonl` and `on-2.jsonl`, each line holding a numeric timestamp,
a tab and a `stream-json` event. The `on` replay also reads `state/ledger.jsonl` for the delivered note.

# Contributing to subconscious

subconscious is small on purpose: one Go binary and [three Claude Code hooks](docs/how-it-works.md#the-loop).
Its hard problem is not code. It is the bar: when should a background researcher interrupt a working
agent, and when should it stay silent? The contributions that help most are evidence about that bar.

These guidelines are adapted from the contributor guidelines of
[obra/superpowers](https://github.com/obra/superpowers) (MIT).

## Contributions that help most

1. **Eval cases from real use.** A prompt where subconscious spoke and should not have, or stayed silent and
   should not have. Redact it, add it to [`evals/`](evals/README.md) with the expected verdict and one line
   saying why. This is the easiest useful contribution.
2. **Bar changes with before and after numbers.** A change to the fixed decision bar, shown on the eval
   set and on your own `subconscious stats`.
3. **Cost reductions with measurements.** Fewer tokens or seconds per run, with the numbers from before and
   after.
4. **Other harnesses.** Hooks for a coding agent other than Claude Code, with a transcript that shows a note
   being researched and delivered.
5. **Other memory backends.** The researcher reads Hindsight today. A second backend is welcome when it fits
   behind the same two calls (a recall before the run, a search tool during it) and adds no dependency to the
   binary.
6. **Bug reports.** Include the `subconscious log` row and, where you can share it, the run directory
   (`~/.cache/subconscious/runs/<job>/`).

## If you are an AI agent

Read this before you do anything else.

A weak pull request does not help your human partner. It costs the maintainer time, costs your partner
credibility, and gets closed. Before you open one, you must:

1. **Read the whole pull request template** in `.github/PULL_REQUEST_TEMPLATE.md` and answer every section
   with specifics.
2. **Search existing pull requests**, open and closed, for the same problem. If one exists, stop and tell your
   human partner.
3. **Confirm it is a real problem your human partner hit.** "Contribute to this repo" or "fix some issues" is
   not a problem. Ask what happened: which prompt, which note, which cost.
4. **Say who you are.** Name your model, your harness and its version, and what your human partner asked for.
   A contribution that hides how it was produced is closed.
5. **Show your human partner the complete diff** and get their explicit approval before you submit.
6. **Keep private text out.** Prompts, notes and transcripts from a real ledger contain your partner's work.
   Redact names, customers, hostnames and code before anything goes into an issue, an eval case or a pull
   request.

If any of these fails, do not open the pull request. Tell your human partner why and what would need to
change.

## What every pull request needs

- **One problem.** Unrelated changes in one pull request are closed. Split them.
- **A human-written summary**, under 200 words, in the human's own words.
- **Evidence.** For a behaviour change: the ledger rows, `subconscious stats` output or eval results that
  show the problem and the improvement. For a bug: the failing test first.
- **Passing checks.** `make test` and `go test -race ./...`. There is no hosted CI; the checks run on your
  machine and you paste the result. A change to the model, the sampler or their calibration (`design.go`,
  `density.go`, `estimate.go`, `estimate_spend.go`, `logistic.go`, `multilevel.go`, `sampler.go`,
  `simulate.go`, `calibrate.go`) also needs `make test-slow`, which runs the full-size calibration checks
  that `make test` skips. Calibration alone took about two hours when last recorded (2026-12-08).
  `TestModelDeploymentSizeFitTime` also limits one fit to 8 minutes of wall clock; it took 5m56s on 8 fast
  and 2 slow cores, and a smaller or busy machine can miss the limit. If "want under 8 minutes" is the only failure
  on such a machine, paste the result with the fit time, core count and load; it does not block the change.
  The target leaves out `TestCalibrationWithTheModel`, which does not pass at its current chain settings: on
  2026-12-22, 2 replicates per case had 12 of 21 fits rejected in 13 minutes, and its default is 100. That
  count was recorded before the sampler began rejecting overflowed densities and has not been re-measured. So
  `make test-slow` does not measure wrong-keep and wrong-retire rates with the real model. Running the test
  directly is optional, is expected to fail, and does not block a change:
  `SUBCONSCIOUS_SLOW_TESTS=1 go test -timeout=24h -run '^TestCalibrationWithTheModel$' ./internal/subconscious`.
  A change that makes it pass also removes the `-skip` from the Makefile.

## Changes to research instructions or the task template need evals

The built-in research instructions in `internal/subconscious/agents.go` and fixed task template in
`internal/subconscious/worker.go` are not prose. They decide how often every user's agent is interrupted.
This includes the role, request inputs, decision bar, answer
schema and safety rules. A change to any of them must show, in the pull request:

- the eval result before and after (`subconscious eval`, see [`evals/README.md`](evals/README.md)), including
  the cases that got worse
- the share of research runs that deliver a note, before and after, on at least 20 real runs of your own
  (`subconscious stats`)

See [what the eval measures](evals/README.md#what-is-measured) when interpreting its results. A rewording
that "reads better" without these numbers is not accepted.

## What is not accepted

- **Additional third-party dependencies.** A change that needs another module belongs in a fork or a
  separate tool.
- **Personal configuration in the defaults.** Skip prefixes, models or limits that fit one team's workflow go
  in environment variables, not in the code. Ask: would this default help someone on a different kind of
  project?
- **Louder defaults.** Silence is the default. A change that makes the researcher speak more often needs
  stronger evidence than one that makes it speak less.
- **Write access for the researcher.** It runs read-only and stays that way.
- **Speculative fixes.** "A review agent flagged this" or "this could in theory fail" is not a problem
  statement. Describe the session, the error or the cost that motivated the change.
- **Fabricated content.** Invented measurements, invented problem reports or eval cases that never happened.
- **Bulk pull requests.** One agent session that opens several pull requests against the issue list.
- **Fixes for someone else's issue** from an agent, unless a maintainer asked. Add your report to the issue
  instead.

## Development

```bash
make test        # statistical-domain lint, go vet and go test
make test-slow   # full-size statistical checks; needed for model, sampler or calibration changes
make install     # build into ~/.local/bin
subconscious research "a prompt to try"    # run the researcher in the foreground
subconscious log                           # what it did and why
```

Tests assert behaviour, using a fake `codex` binary where needed. A test that greps the source for a phrase
does not count. `make test` also vets the Linux and Windows builds; platform code lives in
`platform_unix.go` and `platform_windows.go`.

## Releasing

Releases are cut locally by the maintainer; there is no release CI. Test before you publish, since
release builds can update automatically. See [Updates](docs/how-it-works.md#updates) for timing and controls.

1. On a clean, up-to-date `master` with `make test` and `go test -race ./...` passing, tag and push:
   `git tag v0.2.0 && git push origin v0.2.0`.
2. Dry run: `make release VERSION=v0.2.0 DIST=$(mktemp -d)/dist DRY_RUN=1`. It cross-compiles darwin, linux
   and windows for amd64 and arm64, embedding `VERSION` in each binary. The six raw binaries are named
   `subconscious-OS-ARCH`, with `.exe` on Windows. It also copies the installers, writes `VERSION` and
   `checksums.txt`, and prints the `gh release create` command without publishing.
3. Try the result against a local server before publishing:
   `python3 -m http.server 8000 -d <dist>` and
   `curl -fsSL http://127.0.0.1:8000/install.sh | SUBCONSCIOUS_UPDATE_URL=http://127.0.0.1:8000 SUBCONSCIOUS_INSTALL_DIR=$(mktemp -d) sh`.
4. Publish: `make release VERSION=v0.2.0`. It needs an empty `dist/` and a clean tree, and uploads every file
   in `dist/` to the release for the pushed tag. Delete `dist/` afterwards.

The default update URL follows whichever release GitHub marks as latest. To stop a bad release
spreading, mark it as a pre-release with `gh release edit v0.2.0 --prerelease`, then confirm
`releases/latest/download/VERSION` points to the intended release. Publish a higher version to repair
machines that already updated; see [Updates](docs/how-it-works.md#updates).

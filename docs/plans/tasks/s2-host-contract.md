# S2. Host contract events

Branch `feat/host-contract`. Plan sections "Host contract on the coding host", "Ledger events",
"S2". This slice only observes: research, delivery and withholding must behave exactly as before.

## Change

1. `contract.go`:
   - `gitHead(cwd string) (commonDir, branch, head string, ok bool)`: walk up from `cwd` to a
     `.git` entry. A directory: read `HEAD` there. A file (`gitdir: <path>`): read `<path>/HEAD`
     and `<path>/commondir` (relative to `<path>`). `branch` is empty for a detached HEAD.
     `commonDir` is the realpath. File reads only, no `git` subprocess.
   - `defaultBranch(commonDir)`: the target of `refs/remotes/origin/HEAD` if present (loose file or
     `packed-refs`), else `main` or `master` if that branch exists, else empty.
   - `workspaceOf(cwd)`: `SUBCONSCIOUS_WORKSPACE_GROUP` when set, else the common dir, else the
     absolute `cwd`.
   - `taskOf(session, cwd) task`: kind `branch` with key `<common dir>\x00<branch>` when there is
     a branch that is not the default branch; otherwise kind `context` with key `session\x00<session>`.
     `repo` is `commonDir`; `base` is the default branch; `head` the commit. `workspace` comes from
     `workspaceOf` and never enters the task key. Current sighting resolution and transcript
     attribution follow [Sessions, segments and tasks](../../how-it-works.md#sessions-segments-and-tasks).
2. State files, written with `writeJSONAtomic` under the state lock the hook already holds:
   `contexts/<session>.json` (current segment number, tasks seen in this segment) and
   `tasks/<sha256 of key>.json` (key, kind, first seen). `safeSession` names the context file.
3. Hooks:
   - New `hook session`, fed by Claude Code's `SessionStart` event. Payload fields: `session_id`,
     `cwd`, `transcript_path`, `source` (`startup`, `resume`, `clear`, `compact`), `model`. It
     increments the segment and writes `segment_started`. A context with no state yet starts at
     segment 1 on its first hook of any kind (cause `first-seen`).
   - `hook prompt` and `hook tool`: before anything else, resolve the task for the event's `cwd`.
     First sighting ever: `task_started`. First sighting in this segment: `task_seen` (the
     `cluster` field stays empty until S3).
   - Subagent tool events (`agent_id` or `agent_type` set) return early today at `hooks.go:106`.
     They now record the sighting against the parent `session_id` and then return as before.
   - Keep the existing early returns for `SUBCONSCIOUS_CHILD` and an empty session. When
     `disabled()` is true, or the event is in a gate worktree (`gateWorktree`), record nothing.
4. `install.sh` and `install.ps1` add a `SessionStart` hook running `subconscious hook session`
   with the same timeout as the others; `installer_test.go` covers it. An upgrade over an existing
   install must add it without duplicating the other two.
5. `subconscious experiment show [SESSION]`: from the ledger, print segments (number, cause, time)
   and tasks (kind, branch, workspace, first seen) for one session, or the last ten sessions.

## Acceptance tests

- `gitHead` in a normal repository, in a linked worktree, with a detached HEAD, and outside git.
  Checkout classification follows [Sessions, segments and tasks](../../how-it-works.md#sessions-segments-and-tasks).
  Build the directories by hand in `t.TempDir()`; do not run `git`.
- Default branch, detached HEAD and non-git each give a `context` task; a feature branch gives a
  `branch` task whose key is the same from the main checkout and from a worktree of it.
- Two repositories with the same feature branch name and `SUBCONSCIOUS_WORKSPACE_GROUP` have
  distinct task keys and `repo` fields, but the same workspace. Transcript branch labels survive a
  checkout HEAD change; sighting-based attribution follows the current contract linked above.
- `hook session` with `source: compact` after a first tool hook leaves two `segment_started` rows
  with segments 1 and 2.
- A task seen in two sessions in its linked worktree has one `task_started` and two `task_seen` rows.
- A subagent tool event writes `task_seen` for the parent session and starts no research.
- The hook path does not read the ledger: make `ledger.jsonl` unreadable (or assert through a test
  seam) and the hook still succeeds and appends.
- With `SUBCONSCIOUS=off`, none of the new rows are written.
- The existing hook tests pass unchanged.

## Live check (run by the orchestrator)

A Claude Code session in a worktree branch with one `/compact` and one subagent call, then
`subconscious experiment show`.

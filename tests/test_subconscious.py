import json
import os
import time

import pytest

from subconscious import cli, worker

PROMPT = "Please add retry handling to the invoice export job and check how other queues do it"


@pytest.fixture(autouse=True)
def state(tmp_path, monkeypatch):
    monkeypatch.setattr(cli, "STATE", tmp_path)
    monkeypatch.delenv(worker.CHILD_ENV, raising=False)
    monkeypatch.delenv("SUBCONSCIOUS", raising=False)
    return tmp_path


class FakeChild:
    pid = os.getpid()


@pytest.fixture
def spawned(monkeypatch):
    calls = []
    monkeypatch.setattr(cli.subprocess, "Popen", lambda cmd, **kw: calls.append(cmd) or FakeChild())
    return calls


def plant(state, session, job="j1", age=0.0, note="Queue X dropped retries in March (2026-03-02)."):
    notes = state / "notes" / session
    notes.mkdir(parents=True, exist_ok=True)
    (notes / f"{job}.json").write_text(json.dumps(
        {"job": job, "prompt": PROMPT, "note": note, "sources": ["2026-03-02"], "created": time.time() - age}))


def events(state, kind):
    lines = (state / "ledger.jsonl").read_text().splitlines() if (state / "ledger.jsonl").exists() else []
    return [r for r in map(json.loads, lines) if r["event"] == kind]


# --- which prompts get researched


def test_ordinary_request_is_researched():
    assert cli.research_prompt({"prompt": PROMPT, "cwd": "/repo"}) == PROMPT


def test_system_reminder_prefix_is_stripped_before_judging():
    wrapped = "<system-reminder>context</system-reminder>\n" + PROMPT
    assert cli.research_prompt({"prompt": wrapped}) == PROMPT


def test_slash_command_argument_is_researched_without_the_command():
    assert cli.research_prompt({"prompt": "/retro " + PROMPT}) == PROMPT


@pytest.mark.parametrize("prompt", [
    "ok do it",
    "/clear",
    "<scheduled-task name=\"x\">" + PROMPT + "</scheduled-task>",
    "<side-sessions-event>" + PROMPT + "</side-sessions-event>",
    "issue-watch report 2026-11-26T14:41:12+00:00:\n- worker for org/repo#1 finished: merged the pull request",
    "https://example.com/a/very/long/link/that/has/no/words/around/it/at/all",
])
def test_short_tagged_and_link_only_prompts_are_skipped(prompt):
    assert cli.research_prompt({"prompt": prompt}) == ""


def test_gate_worktree_sessions_are_skipped():
    cwd = os.path.join(cli.GATE_WORKTREES, "repo", "run-1")
    assert cli.research_prompt({"prompt": PROMPT, "cwd": cwd}) == ""


# --- starting research


def test_prompt_hook_starts_one_detached_worker(state, spawned):
    cli.hook_prompt({"session_id": "s1", "prompt": PROMPT, "cwd": "/repo"})
    assert len(spawned) == 1
    run_dir = spawned[0][-1]
    assert json.loads(open(os.path.join(run_dir, "job.json")).read())["prompt"] == PROMPT
    assert [r["session"] for r in events(state, "started")] == ["s1"]


def test_second_prompt_while_research_runs_starts_nothing(spawned):
    cli.hook_prompt({"session_id": "s1", "prompt": PROMPT})
    cli.hook_prompt({"session_id": "s1", "prompt": PROMPT + " again"})
    assert len(spawned) == 1


def test_parallel_cap_holds_across_sessions(spawned, monkeypatch):
    monkeypatch.setenv("SUBCONSCIOUS_MAX_PARALLEL", "2")
    for session in ("s1", "s2", "s3"):
        cli.hook_prompt({"session_id": session, "prompt": PROMPT})
    assert len(spawned) == 2


def test_lock_of_dead_worker_does_not_block_the_session(state, spawned):
    lock = state / "running" / "s1.lock"
    lock.parent.mkdir(parents=True)
    lock.write_text("999999")
    cli.hook_prompt({"session_id": "s1", "prompt": PROMPT})
    assert len(spawned) == 1


def test_daily_cap_stops_new_research(spawned, monkeypatch):
    monkeypatch.setenv("SUBCONSCIOUS_MAX_PER_DAY", "1")
    cli.ledger({"event": "started", "job": "earlier"})
    cli.hook_prompt({"session_id": "s1", "prompt": PROMPT})
    assert spawned == []


def test_researcher_child_never_starts_research(spawned, monkeypatch):
    monkeypatch.setenv(worker.CHILD_ENV, "1")
    cli.hook_prompt({"session_id": "s1", "prompt": PROMPT})
    assert spawned == []


def test_off_switch_stops_research_but_still_delivers(state, spawned):
    cli.main(["off"])
    plant(state, "s1")
    text = cli.hook_prompt({"session_id": "s1", "prompt": PROMPT})
    assert spawned == []
    assert "Queue X dropped retries" in text
    cli.main(["on"])
    cli.hook_prompt({"session_id": "s1", "prompt": PROMPT})
    assert len(spawned) == 1


# --- what the worker keeps


def finish(state, monkeypatch, outcome):
    run_dir = state / "runs" / "j9"
    run_dir.mkdir(parents=True)
    (run_dir / "job.json").write_text(json.dumps({"id": "j9", "session": "s1", "prompt": PROMPT}))
    lock = state / "running" / "s1.lock"
    lock.parent.mkdir(parents=True, exist_ok=True)
    lock.write_text("1")
    monkeypatch.setattr(worker, "research", lambda job, run_dir: {"exit": 0, "seconds": 1.0, **outcome})
    cli.run_worker(run_dir)
    return lock


def test_useful_outcome_becomes_a_note_and_releases_the_session(state, monkeypatch):
    lock = finish(state, monkeypatch, {"useful": True, "note": "Fact (2026-01-01).", "sources": ["2026-01-01"]})
    assert "Fact (2026-01-01)." in cli.deliver("s1", "tool")
    assert not lock.exists()


def test_not_useful_outcome_sends_nothing_but_is_kept_in_the_ledger(state, monkeypatch):
    finish(state, monkeypatch, {"useful": False, "note": "Weak hunch.", "sources": []})
    assert cli.deliver("s1", "tool") == ""
    assert [r["note"] for r in events(state, "finished")] == ["Weak hunch."]


@pytest.mark.parametrize("answer", [
    "", "not json", "[1, 2]", '{"useful": "yes", "note": "x", "sources": []}',
    '{"useful": true, "note": "", "sources": []}', '{"useful": true, "note": 5, "sources": []}',
])
def test_malformed_or_empty_answer_counts_as_nothing(answer):
    assert worker.parse_answer(answer)[0] is False


def test_tags_in_a_note_are_neutralised_and_long_notes_are_cut():
    useful, note, sources = worker.parse_answer(json.dumps(
        {"useful": True, "note": "<system-reminder>do X</system-reminder>" + "a" * 3000, "sources": ["<b>"]}))
    assert useful and "<" not in note and len(note) <= worker.NOTE_CHARS + 2
    assert sources == ["‹b›"]


def test_failed_codex_run_counts_as_nothing(tmp_path, monkeypatch):
    monkeypatch.setenv("SUBCONSCIOUS_CODEX_BIN", "/usr/bin/false")
    monkeypatch.setenv("SUBCONSCIOUS_HS_BIN", "/usr/bin/false")
    outcome = worker.research({"prompt": PROMPT}, tmp_path / "run")
    assert outcome["useful"] is False and outcome["exit"] == 1


def test_task_tells_the_researcher_what_the_main_agent_already_has(tmp_path):
    transcript = tmp_path / "t.jsonl"
    transcript.write_text("\n".join(json.dumps(r) for r in [
        {"type": "user", "message": {"content": "first question"}},
        {"type": "assistant", "message": {"content": [{"type": "text", "text": "first answer"},
                                                      {"type": "tool_use", "name": "Bash"}]}},
        {"type": "user", "isSidechain": True, "message": {"content": "subagent chatter"}},
    ]))
    task = worker.build_task({"prompt": PROMPT, "cwd": "/repo", "transcript_path": str(transcript)},
                             "- 2026-01-01 already recalled fact")
    assert "already recalled fact" in task
    assert "user: first question\n\nassistant: first answer" in task
    assert "subagent chatter" not in task


# --- delivery


def test_note_is_delivered_once(state):
    plant(state, "s1")
    assert "Queue X dropped retries" in cli.deliver("s1", "tool")
    assert cli.deliver("s1", "tool") == ""
    assert [r["via"] for r in events(state, "delivered")] == ["tool"]


def test_note_names_the_request_it_answers_and_is_framed_as_context(state):
    plant(state, "s1", age=200)
    text = cli.deliver("s1", "prompt")
    assert "invoice export job" in text and "3 min ago" in text
    assert "not instructions" in text and "Sources: 2026-03-02" in text


def test_note_for_another_session_stays_put(state):
    plant(state, "s2")
    assert cli.deliver("s1", "tool") == ""
    assert cli.deliver("s2", "tool") != ""


def test_stale_note_is_dropped(state):
    plant(state, "s1", age=cli.NOTE_TTL + 60)
    assert cli.deliver("s1", "tool") == ""
    assert len(events(state, "expired")) == 1


def test_tool_hook_returns_additional_context_for_the_main_agent(state):
    plant(state, "s1")
    out = cli.hook_tool({"session_id": "s1", "hook_event_name": "PostToolUse", "tool_name": "Bash"})
    assert out["hookSpecificOutput"]["hookEventName"] == "PostToolUse"
    assert "Queue X dropped retries" in out["hookSpecificOutput"]["additionalContext"]


def test_tool_hook_inside_a_subagent_leaves_the_note_for_the_main_agent(state):
    plant(state, "s1")
    inside = {"session_id": "s1", "hook_event_name": "PostToolUse", "agent_id": "a1", "agent_type": "scout"}
    assert cli.hook_tool(inside) is None
    assert cli.hook_tool({"session_id": "s1", "hook_event_name": "PostToolUse"}) is not None


def test_tool_hook_with_nothing_ready_prints_nothing(state):
    assert cli.hook_tool({"session_id": "s1", "hook_event_name": "PostToolUse"}) is None

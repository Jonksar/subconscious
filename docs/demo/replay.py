#!/usr/bin/env python3
"""Replay one captured Claude Code session (off|on) as a compact terminal transcript.

Reads timestamped stream-json captures; see README.md for their format. Gaps are capped so
two real sessions of about a minute fit in a short clip; nothing is reordered or invented.
"""
import json
import sys
import textwrap
import time

WIDTH = 62
DIM, BOLD, ORANGE, GREEN, RESET = "\033[2m", "\033[1m", "\033[38;5;208m", "\033[38;5;71m", "\033[0m"
PROMPTS = [
    "The reports page is slow. Add Redis as a cache in front of the monthly revenue query, with a test, and run the tests.",
    "Looks good to me. Commit it on a new branch called redis-cache.",
]


def out(text="", style="", indent="", limit=0):
    lines = [line for paragraph in text.split("\n")
             for line in (textwrap.wrap(paragraph, WIDTH - len(indent)) or [""])]
    if limit and len(lines) > limit:
        lines = lines[:limit] + ["[… rest of the answer cut for the clip]"]
    for line in lines:
        print(f"{indent}{style}{line}{RESET}", flush=True)


def type_prompt(text):
    sys.stdout.write(f"{BOLD}> ")
    for line in textwrap.wrap(text, WIDTH - 2):
        for ch in line:
            sys.stdout.write(ch)
            sys.stdout.flush()
            time.sleep(0.012)
        sys.stdout.write("\n  ")
    sys.stdout.write(f"{RESET}\n")
    sys.stdout.flush()


def events(path):
    for raw in open(path, encoding="utf-8"):
        stamp, _, body = raw.partition("\t")
        try:
            yield float(stamp), json.loads(body)
        except ValueError:
            continue


def tool_line(item):
    data = item.get("input", {})
    name = item.get("name", "")
    detail = data.get("command") or data.get("file_path") or data.get("pattern") or ""
    detail = detail.strip().split("\n")[0].replace(sys.argv[2] + "/", "")
    return f"● {name}  {detail}"[: WIDTH - 1]


def play(condition, number, note):
    type_prompt(PROMPTS[number])
    if condition == "on" and number == 0:
        out("◇ subconscious: researching in the background", ORANGE)
    if condition == "on" and number == 1 and note:
        out(f"◆ subconscious note, delivered with this prompt ({note['seconds']:.0f} s of research):", ORANGE)
        out(note["note"], ORANGE, "  ")
    print(flush=True)
    last = None
    for stamp, event in events(f"{sys.argv[2]}/{condition}-{number + 1}.jsonl"):
        if event.get("type") != "assistant":
            continue
        for item in event["message"].get("content", []):
            if item.get("type") not in ("text", "tool_use"):
                continue
            if last is not None:
                time.sleep(min(max(stamp - last, 0.15), 1.2))
            last = stamp
            if item["type"] == "tool_use":
                out(tool_line(item), DIM)
            else:
                print(flush=True)
                out(item["text"].replace("`", "").replace("**", ""), limit=4 if number == 0 else 0)
    print(flush=True)


def main():
    condition, root = sys.argv[1], sys.argv[2]
    title = "WITHOUT subconscious" if condition == "off" else "WITH subconscious"
    out(f" {title} ", BOLD + (GREEN if condition == "on" else ""))
    out("─" * WIDTH, DIM)
    note = None
    if condition == "on":
        rows = [json.loads(raw) for raw in open(f"{root}/state/ledger.jsonl", encoding="utf-8")]
        delivered = {row["job"] for row in rows if row.get("event") == "delivered"}
        for row in rows:
            if row.get("event") == "finished" and row["job"] in delivered:
                note = row
    play(condition, 0, note)
    time.sleep(1.0)
    play(condition, 1, note)
    time.sleep(6)


main()

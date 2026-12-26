#!/usr/bin/env python3
"""Judge release-before JSONL; a k control succeeds only after a normal measurement exit."""

import argparse
import json
import re
import sys
from pathlib import Path

PHASES = [
    "lane-migrated", "head-fixture-written", "edits-queued", "base-batch-taken",
    "base-answers", "base-stopped", "head-reads",
]
KINDS = {"issue", "comment", "ask", "message"}
REQUESTS = [
    "GET /api/v1/search?q=aurora+tidewater&keywords_only=true",
    "GET /api/v1/search?q=aurora+tidewater",
    "GET /api/v1/search/results?q=aurora+tidewater&keywords_only=true",
    "GET /api/v1/search/results?q=aurora+tidewater&project=RBHIDDEN&keywords_only=true",
    "GET /api/v2/search-results?q=aurora+tidewater&keywords_only=true",
    "POST /api/v1/projects/RBHIDDEN/related",
    "GET /api/v1/projects/RBHIDDEN/related?text=Notes+on+the+aurora+over+the+tidewater+for+the+survey.&title=Aurora+tidewater+survey",
    "POST /api/v2/projects/RBHIDDEN/related-searches?include=other_projects",
]
ASSERTION = "kept word counts equal a count of the same search_items rows after the release-before batch"


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"duplicate JSON key {key!r}")
        result[key] = value
    return result


def invalid_constant(value):
    raise ValueError(f"invalid JSON constant {value}")


def decode(text):
    return json.loads(text, object_pairs_hook=unique_object, parse_constant=invalid_constant)


def counts(value):
    return isinstance(value, dict) and all(
        isinstance(key, str) and key and type(count) is int and count > 0
        for key, count in value.items()
    )


def differences(owed, kept):
    result = [
        f"{key}: kept {kept.get(key, 0)}, the rows hold {count}"
        for key, count in owed.items() if kept.get(key, 0) != count
    ]
    result.extend(f"{key}: kept {count}, the rows hold 0" for key, count in kept.items() if key not in owed)
    return sorted(result)


def judge(records, mode, head, base):
    failures = []

    def require(holds, message):
        if not holds:
            failures.append(message)
        return holds

    if not require(all(isinstance(row, dict) for row in records), "every JSONL line must be an object"):
        return failures
    if not require([row.get("phase") for row in records] == PHASES,
                   "required phases must occur exactly once, in order: " + ", ".join(PHASES)):
        return failures
    phases = dict(zip(PHASES, records))
    fixture, queued, batch = (phases[name] for name in ("head-fixture-written", "edits-queued", "base-batch-taken"))
    for phase, row in phases.items():
        require(row.get("base_build") == base, f"{phase}: base_build must be {base}")
        require(type(row.get("queue_rows")) is int and row["queue_rows"] >= 0,
                f"{phase}: queue_rows must be a nonnegative integer")
        if phase not in ("lane-migrated", "edits-queued"):
            require(row.get("queue_rows") == 0, f"{phase}: queue must be drained")
        valid_counts = require(counts(row.get("owed")) and counts(row.get("kept")),
                               f"{phase}: owed and kept must be maps of positive integer counts")
        if valid_counts:
            actual = differences(row["owed"], row["kept"])
            require(row.get("differences") == actual,
                    f"{phase}: differences must describe the emitted owed/kept values exactly")
            if mode == "positive" or phase in PHASES[:3]:
                require(not actual and row["owed"] == row["kept"],
                        f"{phase}: kept must equal owed and differences must be empty")
        if phase in ("lane-migrated", "edits-queued", "base-stopped"):
            expected = []
        elif phase in ("head-fixture-written", "head-reads"):
            expected = [head]
        else:
            expected = [base]
        processes = row.get("processes")
        require(isinstance(processes, list) and all(isinstance(process, dict) for process in processes)
                and [process.get("commit") for process in processes] == expected,
                f"{phase}: running processes must name {expected}")
    require(fixture.get("head_healthz_commit") == head, "head-fixture-written: wrong head healthz commit")
    require(phases["head-reads"].get("head_healthz_commit") == head, "head-reads: wrong head healthz commit")
    require(batch.get("base_healthz_commit") == base, "base-batch-taken: wrong base healthz commit")
    require(bool(fixture.get("kept")), "head-fixture-written: baseline counts must not be empty")
    require(fixture.get("kept") == queued.get("kept") and fixture.get("owed") == queued.get("owed"),
            "edits-queued: counts must equal the head-fixture-written baseline")
    if mode == "positive" and counts(batch.get("kept")) and counts(queued.get("kept")):
        require(batch["kept"] != queued["kept"] and batch["owed"] != queued["owed"],
                "base-batch-taken: the base's real worker must change both stored and live word counts")
    for phase in PHASES[1:]:
        require(type(phases[phase].get("search_items_fill_done")) is bool,
                f"{phase}: search_items_fill_done must be a boolean")
        projects = phases[phase].get("word_projects")
        require(isinstance(projects, list) and all(isinstance(project, dict) for project in projects),
                f"{phase}: persisted listing/cursor/relist rows are required")
    require(queued.get("queue_rows") == 4, "edits-queued: exactly four edits must wait for the base")
    edits = queued.get("edits")
    require(isinstance(edits, list) and len(edits) == 4 and all(isinstance(edit, str) and edit for edit in edits),
            "edits-queued: four edit descriptions are required")
    keys = {}
    try:
        waiting = queued["queued"]
        if not isinstance(waiting, list) or len(waiting) != 4:
            raise ValueError("expected four queued rows")
        for text in waiting:
            item = decode(text) if isinstance(text, str) else None
            if (not isinstance(item, dict) or item.get("kind") not in KINDS
                    or not isinstance(item.get("item_id"), str) or not item["item_id"]):
                raise ValueError("expected an edited kind and a nonempty item_id")
            if item["kind"] in keys:
                raise ValueError("duplicate queued kind")
            keys[item["kind"]] = item["item_id"]
    except (KeyError, TypeError, ValueError) as error:
        failures.append(f"edits-queued: invalid queue evidence: {error}")
    require(set(keys) == KINDS, "edits-queued: queue must hold issue, comment, ask and message")
    copied = []
    for phase in ("base-batch-taken", "head-reads"):
        rows = phases[phase].get("edited_rows")
        if not require(isinstance(rows, list) and len(rows) == 4 and all(isinstance(row, dict) for row in rows),
                       f"{phase}: four edited_rows are required"):
            continue
        require({row.get("kind") for row in rows if isinstance(row.get("kind"), str)} == KINDS,
                f"{phase}: edited_rows must cover all four edited kinds")
        for row in rows:
            kind = row.get("kind")
            table_search = row.get("table_search")
            require(isinstance(kind, str) and row.get("id") == keys.get(kind)
                    and row.get("same") is True and isinstance(table_search, str) and bool(table_search)
                    and table_search == row.get("search_items_search"),
                    f"{phase}: {kind!r} must copy its queued row's nonempty per-table search")
        copied.append(rows)
    if len(copied) == 2:
        require(copied[0] == copied[1], "head-reads: edited search columns must remain as the base wrote them")
    hidden = fixture.get("hidden_from_reader")
    if not require(isinstance(hidden, list) and len(hidden) == 2 and all(isinstance(item, str) for item in hidden)
                   and {item.split(" ", 1)[0] for item in hidden} == {"comment", "message"},
                   "head-fixture-written: the hidden comment and message must be named"):
        hidden = []
    for phase in ("base-answers", "head-reads"):
        answers = phases[phase].get("answers")
        if not require(isinstance(answers, list) and len(answers) == 8
                       and all(isinstance(answer, dict) for answer in answers),
                       f"{phase}: all eight route answers are required"):
            continue
        require([answer.get("request") for answer in answers] == REQUESTS, f"{phase}: wrong or missing route answers")
        for answer in answers:
            named = answer.get("named")
            require(type(answer.get("status")) is int and answer["status"] == 200 and answer.get("as") == "bob"
                    and all(answer.get(key, "") == "" for key in ("code", "error", "body"))
                    and answer.get("hidden_named") == [] and isinstance(named, list)
                    and all(isinstance(item, str) and item not in hidden for item in named),
                    f"{phase}: {answer.get('request')!r} must be error-free and hidden_named empty")
    if mode == "k" and all(counts(value) for value in (batch.get("owed"), batch.get("kept"), queued.get("owed"), queued.get("kept"))):
        actual = differences(batch["owed"], batch["kept"])
        require(bool(actual), "base-batch-taken: k must exhibit nonempty real count differences")
        require(batch["kept"] == queued["kept"], "base-batch-taken: k must leave the baseline kept counts unchanged")
        require(batch["owed"] != queued["owed"], "base-batch-taken: the base's batch must change the live counts")
        changed = [key for key in set(batch["owed"]) | set(batch["kept"])
                   if batch["owed"].get(key, 0) != batch["kept"].get(key, 0)]
        require(all(key.startswith("RBHIDDEN ") for key in changed),
                "base-batch-taken: differences must concern the edited fixture's project")
    return failures


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--mode", choices=("positive", "k"), required=True)
    parser.add_argument("--head", required=True)
    parser.add_argument("--base", required=True)
    parser.add_argument("--raw-exit", type=int, required=True)
    parser.add_argument("--verdict", type=Path)
    parser.add_argument("jsonl", type=Path)
    args = parser.parse_args()
    failures = []
    records = []
    if not all(re.fullmatch("[0-9a-f]{40}", pin) for pin in (args.head, args.base)):
        failures.append("head and base must be exact 40-hex commits")
    if args.raw_exit != 0:
        failures.append(f"measurement exited {args.raw_exit}; a runtime failure is not a control")
    try:
        with args.jsonl.open(encoding="utf-8") as source:
            for number, line in enumerate(source, 1):
                try:
                    records.append(decode(line))
                except ValueError as error:
                    raise ValueError(f"line {number}: {error}") from error
        failures.extend(judge(records, args.mode, args.head, args.base))
    except (OSError, UnicodeError, ValueError, TypeError) as error:
        failures.append(f"cannot read release-before evidence: {error}")
    batch = next((row for row in records if isinstance(row, dict) and row.get("phase") == "base-batch-taken"), {})
    result = {
        "mode": args.mode, "head": args.head, "base": args.base, "raw_exit": args.raw_exit,
        "test": "TestMeasureTheReleaseBeforeOnTheHeadSchema", "assertion": ASSERTION,
        "phases": [row.get("phase") if isinstance(row, dict) else None for row in records],
        "base_batch_taken": {key: batch.get(key) for key in ("kept", "owed", "differences")},
        "failures": failures, "holds": not failures,
    }
    if args.verdict:
        try:
            args.verdict.write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")
        except OSError as error:
            failures.append(f"cannot save verdict: {error}")
            result["holds"] = False
    print(json.dumps(result, indent=2))
    return 0 if result["holds"] else 1


if __name__ == "__main__":
    sys.exit(main())

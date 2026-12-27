#!/usr/bin/env python3
"""Judge counts-operator JSONL from TestMeasureSearchWordCountsOperatorLines."""

import argparse
import json
import sys
from pathlib import Path

PHASES = [
    "initial-populated-listed",
    "initial-walk-finished",
    "initial-empty-look",
    "stable-empty-look",
    "one-trigger-relist-and-one-manual-recount-pending",
    "walk-finished",
    "empty-after-walk",
    "stable-empty-after-walk",
]
PROJECTS = ["MEASUREA", "MEASUREB", "MEASUREC"]
FULL_COUNTS = {
    "MEASUREA (items)": 2,
    "MEASUREA alpha": 1,
    "MEASUREA beta": 2,
    "MEASUREB (items)": 1,
    "MEASUREB gamma": 1,
    "MEASUREC (items)": 1,
    "MEASUREC delta": 1,
}
PENDING_COUNTS = {
    "MEASUREB (items)": 1,
    "MEASUREB gamma": 1,
}
AFTER_COUNTS = {
    "MEASUREA (items)": 1,
    "MEASUREA beta": 1,
    "MEASUREB (items)": 1,
    "MEASUREB gamma": 1,
    "MEASUREC (items)": 1,
    "MEASUREC delta": 1,
}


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


def valid_lines(lines):
    if not isinstance(lines, list):
        return False
    for line in lines:
        if not isinstance(line, dict):
            return False
        if not isinstance(line.get("level"), str) or not line["level"]:
            return False
        if not isinstance(line.get("message"), str) or not line["message"]:
            return False
        if not isinstance(line.get("attrs"), dict):
            return False
        if not isinstance(line.get("time"), str) or not line["time"]:
            return False
    return True


def project_map(row):
    projects = row.get("projects")
    if not isinstance(projects, list) or not all(isinstance(item, dict) for item in projects):
        return None
    by_key = {}
    for item in projects:
        key = item.get("project_key")
        if not isinstance(key, str) or key in by_key:
            return None
        by_key[key] = item
    return by_key


def judge(records):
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

    for phase, row in phases.items():
        require(row.get("search_items_fill_done") is True, f"{phase}: search_items_fill_done must be true")
        require(row.get("differences") == [], f"{phase}: differences must be empty")
        require(row.get("owed") == row.get("kept"), f"{phase}: kept must equal owed")
        require(isinstance(row.get("words"), list), f"{phase}: words must be a list")
        require(isinstance(row.get("items"), list), f"{phase}: items must be a list")
        require(valid_lines(row.get("lines")), f"{phase}: lines must hold structured slog records")
        by_key = project_map(row)
        require(by_key is not None and sorted(by_key) == PROJECTS,
                f"{phase}: projects must hold exact rows for {PROJECTS}")
    if failures:
        return failures

    expected_state = {
        "initial-populated-listed": (PROJECTS, 4, 0, {}),
        "initial-walk-finished": ([], 4, 0, FULL_COUNTS),
        "initial-empty-look": ([], 4, 0, FULL_COUNTS),
        "stable-empty-look": ([], 4, 0, FULL_COUNTS),
        "one-trigger-relist-and-one-manual-recount-pending": (["MEASUREA", "MEASUREC"], 3, 1, PENDING_COUNTS),
        "walk-finished": ([], 3, 1, AFTER_COUNTS),
        "empty-after-walk": ([], 3, 1, AFTER_COUNTS),
        "stable-empty-after-walk": ([], 3, 1, AFTER_COUNTS),
    }
    for phase, (listed, row_count, relists, counts) in expected_state.items():
        row = phases[phase]
        require(row.get("listed") == listed, f"{phase}: listed must be {listed}")
        require(row.get("row_count") == row_count, f"{phase}: row_count must be {row_count}")
        require(row.get("relists") == relists, f"{phase}: relists must be {relists}")
        require(row.get("kept") == counts, f"{phase}: kept counts do not match expected stored state")

    init_projects = project_map(phases["initial-populated-listed"]) or {}
    for key in PROJECTS:
        item = init_projects.get(key, {})
        require(item.get("listed") is True and item.get("cursor_kind") == ""
                and item.get("cursor_id") == "" and item.get("items") == 0,
                f"initial-populated-listed: {key} must be listed at the start of the table with 0 items before the loop starts")
    require(phases["initial-populated-listed"].get("lines") == [],
            "initial-populated-listed: no loop operator line may precede loop startup")

    walk1 = phases["initial-walk-finished"].get("lines") or []
    require(any(line["level"] == "INFO" and line["attrs"].get("listed") == 3 for line in walk1),
            "initial-walk-finished: missing walk-began record with listed=3")
    require(any(line["level"] == "INFO" and line["attrs"].get("rows") == 4
                and line["attrs"].get("relisted") == [] for line in walk1),
            "initial-walk-finished: missing walk-finished record with rows=4 and relisted=[]")
    require(not any(line["level"] == "WARN" for line in walk1),
            "initial-walk-finished: unexpected warning record before any trigger relist")

    empty1 = phases["initial-empty-look"].get("lines") or []
    require(len(empty1) == 1 and empty1[0]["level"] == "INFO" and empty1[0]["attrs"].get("relists") == 0,
            "initial-empty-look: expected one INFO empty-list record with relists=0")
    require(phases["stable-empty-look"].get("lines") == [],
            "stable-empty-look: stable empty look must emit no duplicate record")

    pending_projects = project_map(phases["one-trigger-relist-and-one-manual-recount-pending"]) or {}
    ma = pending_projects.get("MEASUREA", {})
    mb = pending_projects.get("MEASUREB", {})
    mc = pending_projects.get("MEASUREC", {})
    require(ma.get("listed") is True and ma.get("relists") == 1 and ma.get("relisted_word") == "alpha"
            and ma.get("cursor_kind") == "",
            "one-trigger-relist-and-one-manual-recount-pending: MEASUREA must show trigger relist on alpha")
    require(mb.get("listed") is False and mb.get("items") == 1 and mb.get("relists") == 0,
            "one-trigger-relist-and-one-manual-recount-pending: MEASUREB must remain off-list with 1 item")
    require(mc.get("listed") is True and mc.get("relists") == 0 and mc.get("cursor_kind") == "",
            "one-trigger-relist-and-one-manual-recount-pending: MEASUREC must show manual recount listing")
    require(phases["one-trigger-relist-and-one-manual-recount-pending"].get("lines") == [],
            "one-trigger-relist-and-one-manual-recount-pending: no loop line may emit while waiting")

    walk2 = phases["walk-finished"].get("lines") or []
    require(any(line["level"] == "INFO" and line["attrs"].get("listed") == 2 for line in walk2),
            "walk-finished: missing walk-began record with listed=2")
    require(any(line["level"] == "WARN" and line["attrs"].get("project") == "MEASUREA"
                and line["attrs"].get("relists") == 1 and line["attrs"].get("relisted_word") == "alpha"
                for line in walk2),
            "walk-finished: missing WARN relist record for MEASUREA on alpha")
    require(any(line["level"] == "INFO" and line["attrs"].get("rows") == 2
                and isinstance(line["attrs"].get("relisted"), list)
                and any(isinstance(entry, str) and "MEASUREA" in entry for entry in line["attrs"]["relisted"])
                for line in walk2),
            "walk-finished: missing walk-finished record with rows=2 and MEASUREA in relisted")

    empty2 = phases["empty-after-walk"].get("lines") or []
    require(len(empty2) == 1 and empty2[0]["level"] == "INFO" and empty2[0]["attrs"].get("relists") == 1,
            "empty-after-walk: expected one INFO empty-list record with relists=1")
    require(phases["stable-empty-after-walk"].get("lines") == [],
            "stable-empty-after-walk: stable empty look after walk must emit no duplicate record")

    return failures


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--raw-exit", type=int, required=True)
    parser.add_argument("--verdict", type=Path)
    parser.add_argument("jsonl", type=Path)
    args = parser.parse_args()
    failures = []
    records = []
    if args.raw_exit != 0:
        failures.append(f"measurement exited {args.raw_exit}; a runtime failure is not an operator proof")
    try:
        with args.jsonl.open(encoding="utf-8") as source:
            for number, line in enumerate(source, 1):
                try:
                    records.append(decode(line))
                except ValueError as error:
                    raise ValueError(f"line {number}: {error}") from error
        failures.extend(judge(records))
    except (OSError, UnicodeError, ValueError, TypeError) as error:
        failures.append(f"cannot read operator measurement evidence: {error}")
    result = {
        "raw_exit": args.raw_exit,
        "test": "TestMeasureSearchWordCountsOperatorLines",
        "phases": [row.get("phase") if isinstance(row, dict) else None for row in records],
        "failures": failures,
        "holds": not failures,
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

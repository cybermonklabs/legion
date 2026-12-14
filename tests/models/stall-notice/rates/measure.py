#!/usr/bin/env python3
"""Capture and check the stall-notice rates. GitHub and Dispatch reads only.

The merged/head-push cohort and headpush.py reuse INFRA-6565's real-conflict-cases
and head-pushes research. Unlike a current-open snapshot, concurrency replays each
PR's close, reopen and base-change events over the fixed half-open window.
"""
import argparse
import collections
from datetime import datetime
import csv
import json
import math
import os
from pathlib import Path
import re
import statistics
import subprocess
import sys

HERE = Path(__file__).resolve().parent
START_TEXT, END_TEXT = "2026-11-22T10:29:26Z", "2026-11-29T10:29:26Z"
REPO = "cybermonklabs/legion"
PHASE_PRS = {"INFRA-1588": 3924, "INFRA-4115": 5996, "INFRA-6322": 5985, "INFRA-6180": 6234}


def timestamp(value):
    return datetime.fromisoformat(value.replace("Z", "+00:00")).timestamp()


START, END = timestamp(START_TEXT), timestamp(END_TEXT)


def in_window(value):
    return START <= timestamp(value) < END


def distribution(values):
    if not values:
        raise ValueError("UNKNOWN: measurement enumerated nothing")
    values = sorted(values)
    return {"n": len(values), "median": round(statistics.median(values), 4),
            "p90": round(values[math.ceil(.9 * len(values)) - 1], 4),
            "max": round(max(values), 4), "sum": round(sum(values), 4)}


def compare(expected, actual, prefix=""):
    if isinstance(expected, dict) and isinstance(actual, dict):
        if expected.keys() != actual.keys():
            raise ValueError(f"{prefix}: measurement keys changed")
        for key in expected:
            compare(expected[key], actual[key], f"{prefix}.{key}".lstrip("."))
    elif expected != actual:
        raise ValueError(f"{prefix}: expected {expected}, got {actual}")


def main_intervals(pr):
    """Half-open intervals with this PR open on main; replay historical base changes."""
    events = sorted(pr["events"], key=lambda event: event["createdAt"])
    lifecycle = [event for event in events if event["__typename"] in ("ClosedEvent", "MergedEvent", "ReopenedEvent")]
    if lifecycle and lifecycle[-1]["__typename"] != "ReopenedEvent" and timestamp(lifecycle[-1]["createdAt"]) <= START:
        return []  # Closed before the window, with no later reopen: its old base is irrelevant.
    changes = [event for event in events if event["__typename"] == "BaseRefChangedEvent"]
    base = changes[0]["previousRefName"] if changes else pr["baseRefName"]
    if not base:
        raise ValueError(f"UNKNOWN: #{pr['number']} has no readable base")
    opened, cursor, spans = True, timestamp(pr["createdAt"]), []
    for event in events:
        time = timestamp(event["createdAt"])
        if opened and base == "main" and max(cursor, START) < min(time, END):
            spans.append((max(cursor, START), min(time, END)))
        kind = event["__typename"]
        if kind == "BaseRefChangedEvent":
            if base != event["previousRefName"]:
                raise ValueError(f"UNKNOWN: #{pr['number']} has discontinuous base history")
            base = event["currentRefName"]
        elif kind in ("ClosedEvent", "MergedEvent"):
            opened = False
        elif kind == "ReopenedEvent":
            opened = True
        cursor = time
    if opened and base == "main" and max(cursor, START) < END:
        spans.append((max(cursor, START), END))
    return spans


def main_push_times(merged, histories):
    by_number = {pr["number"]: pr for pr in histories}
    pushes = set()
    for merged_pr in merged:
        pr = by_number[merged_pr["number"]]
        changes = sorted([event for event in pr["events"] if event["__typename"] == "BaseRefChangedEvent"],
                         key=lambda event: event["createdAt"])
        base = changes[0]["previousRefName"] if changes else pr["baseRefName"]
        for event in changes:
            if event["createdAt"] <= merged_pr["mergedAt"]:
                base = event["currentRefName"]
        if base == "main":
            pushes.add(timestamp(merged_pr["mergedAt"]))
    return sorted(pushes)


def phase_measurements(directory):
    metadata = json.loads((directory / "phase-prs.json").read_text())
    counts, sequences = collections.Counter(), {}
    for issue, number in PHASE_PRS.items():
        created = timestamp(metadata[str(number)]["createdAt"])
        sequence = []
        raw = (directory / f"{issue}.steps").read_text()
        declared = re.match(rf"{issue}: (\d+) steps", raw)
        records = 0
        for line in raw.splitlines()[1:]:
            times = re.findall(r"\d{4}-\d\d-\d\dT[0-9:.]+Z", line)
            if not times:
                continue
            records += 1
            start = timestamp(times[0])
            end = timestamp(times[1]) if len(times) > 1 else END
            if max(start, START, created) >= min(end, END):
                continue
            fields = line.split()
            if fields[2] in ("retro", "merge"):
                phase = fields[2]
            else:
                phase = "acceptance review" if fields[3:5] == ["acceptance", "review"] else fields[4]
            counts[phase] += 1
            sequence.append(phase)
        if declared is None or records != int(declared[1]) or not sequence:
            raise ValueError(f"UNKNOWN: {issue} step enumeration incomplete ({records} records)")
        sequences[issue] = sequence
    return {"sample_prs": len(PHASE_PRS), "instances": dict(sorted(counts.items())),
            "per_pr_instances": {issue: len(seq) for issue, seq in sequences.items()},
            "sequences": sequences}


def summarize(directory):
    merged = json.loads((directory / "merged.json").read_text())
    if not merged or any(not in_window(pr["mergedAt"]) for pr in merged):
        raise ValueError("UNKNOWN: merged cohort is empty or outside the fixed window")
    legion = [pr for pr in merged if pr["headRefName"].startswith("legion/")]
    all_prs = json.loads((directory / "concurrency.json").read_text())
    pushes = main_push_times(merged, all_prs)
    hourly = [sum(START + h*3600 <= time < START + (h+1)*3600 for time in pushes) for h in range(168)]
    if not all_prs:
        raise ValueError("UNKNOWN: concurrent PR population is empty")
    changes, spans_by_pr = collections.Counter(), {}
    for pr in all_prs:
        spans = main_intervals(pr)
        spans_by_pr[pr["number"]] = spans
        for start, end in spans:
            changes[start] += 1
            changes[end] -= 1
    count, peak = 0, 0
    for time in sorted(changes):
        count += changes[time]
        peak = max(peak, count)
    samples = [sum(any(start <= START + h*3600 < end for start, end in spans)
                   for spans in spans_by_pr.values()) for h in range(168)]
    rows = list(csv.DictReader((directory / "head-pushes.tsv").read_text().splitlines(), delimiter="\t"))
    if {int(row["number"]) for row in rows} != {pr["number"] for pr in legion}:
        raise ValueError("UNKNOWN: head-push cohort differs from merged Legion cohort")
    if any(row["status"] != "OK" or int(row["pushes"]) == 0 for row in rows):
        raise ValueError("UNKNOWN: head-push population has unread or empty rows")
    return {"window": [START_TEXT, END_TEXT], "merged_prs": len(merged), "legion_merged_prs": len(legion),
            "main_pushes": len(pushes), "main_pushes_per_hour": distribution(hourly),
            "main_push_gaps_minutes": distribution([(b-a)/60 for a,b in zip(pushes,pushes[1:])]),
            "legion_lifetime_hours": distribution([(timestamp(pr["mergedAt"])-timestamp(pr["createdAt"]))/3600 for pr in legion]),
            "head_pushes": distribution([int(row["pushes"]) for row in rows]),
            "head_pushes_while_open": distribution([int(row["pushes_while_open"]) for row in rows]),
            "main_concurrency": {"population": sum(bool(spans) for spans in spans_by_pr.values()),
                                 "hourly": distribution(samples), "peak": peak},
            "phases": phase_measurements(directory)}


def command(args):
    result = subprocess.run(args, capture_output=True, text=True)
    if result.returncode:
        raise ValueError(f"UNKNOWN: {Path(args[0]).name} failed (exit {result.returncode})")
    return result.stdout


def graphql(query, **variables):
    args = [os.environ.get("GH_BIN", "gh"), "api", "graphql", "-f", "query=" + query]
    for key, value in variables.items():
        if value is not None:
            args += ["-F" if isinstance(value, int) else "-f", f"{key}={value}"]
    response = json.loads(command(args))
    if response.get("errors") or not response.get("data"):
        raise ValueError("UNKNOWN: GitHub GraphQL refused the query")
    data = response["data"]
    if data["rateLimit"]["remaining"] < 5000:
        raise ValueError("UNKNOWN: leaving the last 5,000 GitHub calls for other work")
    return data


EVENT_FIELDS = """filteredCount pageInfo{hasNextPage endCursor} nodes{
 __typename ... on ClosedEvent{createdAt} ... on ReopenedEvent{createdAt}
 ... on MergedEvent{createdAt} ... on BaseRefChangedEvent{createdAt previousRefName currentRefName}}"""
EVENT_TYPES = "[CLOSED_EVENT,REOPENED_EVENT,MERGED_EVENT,BASE_REF_CHANGED_EVENT]"


def write_records(path, records):
    """Write `records` as a JSON array of one record a line, so a new capture's diff reads by record."""
    path.write_text("[\n" + ",\n".join(json.dumps(record) for record in records) + "\n]\n")


def capture(directory):
    directory.mkdir(parents=True, exist_ok=True)
    # Same population query as the research; the cap is checked, not silently accepted.
    merged = json.loads(command([os.environ.get("GH_BIN", "gh"), "pr", "list", "-R", REPO,
        "--state", "merged", "--search", f"merged:{START_TEXT}..{END_TEXT}", "--limit", "1000",
        "--json", "number,headRefName,createdAt,mergedAt"]))
    if not merged or len(merged) >= 1000:
        raise ValueError("UNKNOWN: empty or capped merged population")
    merged = sorted([pr for pr in merged if in_window(pr["mergedAt"])], key=lambda pr: pr["number"])
    write_records(directory / "merged.json", merged)
    prs, cursor, total = [], None, None
    while True:
        query = '''query($cursor:String){rateLimit{remaining} repository(owner:"cybermonklabs",name:"legion"){
          pullRequests(first:100,after:$cursor,orderBy:{field:CREATED_AT,direction:ASC}){
          totalCount pageInfo{hasNextPage endCursor} nodes{number headRefName baseRefName createdAt
          timelineItems(first:100,itemTypes:''' + EVENT_TYPES + "){ " + EVENT_FIELDS + "}}}}}"
        connection = graphql(query, cursor=cursor)["repository"]["pullRequests"]
        total = connection["totalCount"]
        for pr in connection["nodes"]:
            if timestamp(pr["createdAt"]) >= END:
                continue
            history = pr.pop("timelineItems")
            events = history["nodes"]
            while history["pageInfo"]["hasNextPage"]:
                query = '''query($n:Int!,$cursor:String){rateLimit{remaining} repository(owner:"cybermonklabs",name:"legion"){
                  pullRequest(number:$n){timelineItems(first:100,after:$cursor,itemTypes:''' + EVENT_TYPES + "){ " + EVENT_FIELDS + "}}}}"
                history = graphql(query, n=pr["number"], cursor=history["pageInfo"]["endCursor"])["repository"]["pullRequest"]["timelineItems"]
                events += history["nodes"]
            if len(events) != history["filteredCount"]:
                raise ValueError(f"UNKNOWN: #{pr['number']} event enumeration incomplete")
            pr["events"] = events
            prs.append(pr)
        if not connection["pageInfo"]["hasNextPage"]:
            break
        cursor = connection["pageInfo"]["endCursor"]
    count_query = 'query{rateLimit{remaining} search(query:"repo:' + REPO + ' is:pr created:<' + END_TEXT + '",type:ISSUE,first:1){issueCount}}'
    expected_count = graphql(count_query)["search"]["issueCount"]
    if not prs or len(prs) != expected_count or len({pr["number"] for pr in prs}) != len(prs):
        raise ValueError(f"UNKNOWN: PR enumeration read {len(prs)} of {expected_count} historical PRs")
    # The measures read a PR open on main in the window, and a merged PR, whose base history says
    # whether its merge pushed main; any other PR changes no number, so the capture leaves it out.
    numbers = {pr["number"] for pr in merged}
    write_records(directory / "concurrency.json", [pr for pr in prs if pr["number"] in numbers or main_intervals(pr)])
    fields = " ".join(f'p{n}:pullRequest(number:{n}){{number createdAt}}' for n in PHASE_PRS.values())
    metadata = graphql('query{rateLimit{remaining} repository(owner:"cybermonklabs",name:"legion"){' + fields + '}}')["repository"]
    (directory / "phase-prs.json").write_text(json.dumps({str(pr["number"]): pr for pr in metadata.values()}, indent=2) + "\n")
    for issue in PHASE_PRS:
        (directory / f"{issue}.steps").write_text(command(["dispatch", "steps", "--issue", issue]))
    print(f"Captured {len(merged)} merged PRs; {len(prs)} historical PRs (repository total {total}); four Dispatch histories")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=["capture", "check", "summary"])
    parser.add_argument("--data", type=Path, default=HERE)
    parser.add_argument("--expected", type=Path, default=HERE / "expected.json")
    args = parser.parse_args()
    try:
        if args.mode == "capture":
            capture(args.data)
        else:
            actual = summarize(args.data)
            if args.mode == "check":
                compare(json.loads(args.expected.read_text()), actual)
                print("rates: all fixed-window measurements match expected.json")
            else:
                print(json.dumps(actual, indent=2))
    except (OSError, ValueError, KeyError) as error:
        print(str(error), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())

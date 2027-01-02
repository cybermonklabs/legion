"""sign-in-waves-judge.py EVENTS_JSONL SUMMARY_JSON: holds the candidate's waves to their limits and prints a table."""

import collections
import json
import pathlib
import statistics
import sys

LIMIT = 1.2
LEGACY_LIMITS_UP_TO_MS = 500
LATER_THAN_MAIN = 0.1
ALONE_MS = 500
SLOW_STRETCH_MS = 500
PROBE_EVERY_MS = 10
FULL = {"sessions": 21700, "rounds": 5}
PROCESSES = 2


def ratios(waves, legacy, calm=False):
    """The last sign-in of each wave against the one of the legacy side in the same turn."""
    return [
        waves[turn]["last_ms"] / legacy[turn]["last_ms"]
        for turn in sorted(waves.keys() & legacy.keys())
        if not calm or max(waves[turn]["slow_commits_ms"], legacy[turn]["slow_commits_ms"]) <= SLOW_STRETCH_MS
    ]


def median(values):
    return statistics.median(values) if values else None


def unlike(side, event, rows):
    """What the side had otherwise than every side has to have it: the cut of connections on, and rows in each table of ended pods and accounts."""
    found = []
    if event["connection_cut"] != ["on"] * PROCESSES:
        found.append(f"the cut of connections is {event['connection_cut']} in its processes")
    for table in ["nats_ended"] + ["service_ends"] * (side == "candidate"):
        if table not in event["ended_rows"]:
            found.append(f"it has no table {table}")
    found += [f"{table} held {count} ended pods and accounts, not {rows}" for table, count in sorted(event["ended_rows"].items()) if count != rows]
    return found


def judge_stops(configuration, events):
    failures, table = [], []
    waves = collections.defaultdict(dict)
    for event in events:
        if event["kind"] == "wave":
            waves[event["wave"], event["hang_ms"], event["side"]][event["turn"]] = event
    for wave in ("new", "known", "over"):
        for hang in configuration["hangs_ms"]:
            rows = {}
            legacy = waves[wave, hang, "legacy"]
            for side in configuration["sides"]:
                each = waves[wave, hang, side]
                where = f"{side}, {wave}, {hang} ms"
                if len(each) != configuration["rounds"]:
                    failures.append(f"{where}: {len(each)} of {configuration['rounds']} waves")
                for turn, event in sorted(each.items()):
                    if event["hub_lost"] or event["listen_drops"]:
                        failures.append(f"{where}, turn {turn}: not measured, since a process lost the hub or the kernel dropped a connection")
                    if "ended_rows" in configuration:
                        failures += [f"{where}, turn {turn}: not measured, since {found}" for found in unlike(side, event, configuration["ended_rows"])]
                    if hang and (event["last_ms"] <= event["stopped_at_ms"] or event["longest_commit_ms"] < hang - PROBE_EVERY_MS):
                        failures.append(f"{where}, turn {turn}: not measured, since the last session was in after {event['last_ms']} ms, the commits stopped at {event['stopped_at_ms']} ms, and the longest took {event['longest_commit_ms']} ms")
                    if side == "candidate" and (event["cut"] or event["without_a_path"]):
                        failures.append(f"{where}, turn {turn}: {event['cut']} connections cut and {event['without_a_path']} sessions without a path")
                first = next(iter(each.values()), {})
                rows[side] = {
                    "wave": wave, "hang_ms": hang, "side": side, "waves": len(each),
                    "refused": median([e["refused"] for e in each.values()]), "last_ms": median([e["last_ms"] for e in each.values()]),
                    "ratio": median(ratios(each, legacy)), "calm_ratio": median(ratios(each, legacy, calm=True)),
                    "slow_stretches": sum(e["slow_commits_ms"] > SLOW_STRETCH_MS for e in each.values()),
                    "connection_cut": " ".join(map(str, first.get("connection_cut", []))),
                    "ended_rows": " ".join(f"{table}={count}" for table, count in sorted(first.get("ended_rows", {}).items())),
                }
            table += rows.values()
            candidate, main = rows["candidate"], rows["main"]
            if None in (candidate["ratio"], main["ratio"]):
                continue
            where = f"candidate, {wave}, {hang} ms"
            against_legacy = hang <= LEGACY_LIMITS_UP_TO_MS
            limit = LIMIT if against_legacy else main["ratio"] + LATER_THAN_MAIN
            if candidate["ratio"] > limit:
                failures.append(f"{where}: {candidate['ratio']:.2f} times legacy, over {limit:.2f}")
            if candidate["calm_ratio"] is not None and against_legacy and (candidate["ratio"] > LIMIT) != (candidate["calm_ratio"] > LIMIT):
                failures.append(f"{where}: not decided, since the waves without a slow stretch of the disk give {candidate['calm_ratio']:.2f}")
            if candidate["refused"] > main["refused"]:
                failures.append(f"{where}: the median wave refuses {candidate['refused']:g}, over {main['refused']:g}")
    return failures, table


def judge_alone(configuration, events):
    table = [event for event in events if event["kind"] == "alone"]
    want = len(configuration["sides"]) * len(configuration["hangs_ms"]) * configuration["rounds"] * 3
    failures = [] if len(table) == want else [f"{len(table)} of {want} groups of single sign-ins"]
    for event in table:
        if event["longest_commit_ms"] < event["hang_ms"] - PROBE_EVERY_MS:
            failures.append(f"{event['side']}, {event['wave']}, {event['hang_ms']} ms: not measured, since the longest commit took {event['longest_commit_ms']} ms")
        if event["side"] == "candidate" and event["hang_ms"] <= ALONE_MS and event["refused"]:
            failures.append(f"candidate, {event['wave']}, {event['hang_ms']} ms: {event['refused']} refusals of a session that came alone")
    return failures, table


def judge(events):
    found = [event for event in events if event["kind"] == "configuration"]
    if len(found) != 1:
        return {"passed": False, "qualifies": False, "failures": [f"{len(found)} configurations in the evidence"], "table": []}
    configuration = found[0]
    limits = {"stops": judge_stops, "alone": judge_alone}
    if configuration["plan"] not in limits:
        return {"passed": False, "qualifies": False, "failures": [f"no limits are known for the plan {configuration['plan']}"], "table": []}
    failures, table = limits[configuration["plan"]](configuration, events)
    full = configuration["plan"] == "stops" and all(configuration[name] >= count for name, count in FULL.items())
    return {"passed": not failures, "qualifies": full and not failures, "failures": failures, "table": table, "configuration": configuration}


def show(summary):
    columns = ("wave", "hang_ms", "side", "refused", "last_ms", "ratio", "calm_ratio", "slow_stretches", "connection_cut", "ended_rows")
    print("|" + "|".join(columns) + "|\n" + "|---" * len(columns) + "|")
    for row in summary["table"]:
        print("|" + "|".join(f"{row[c]:.2f}" if isinstance(row.get(c), float) else str(row.get(c, "")) for c in columns) + "|")
    for failure in summary["failures"]:
        print("FAILED " + failure)
    print(f"passed={summary['passed']} qualifies={summary['qualifies']}")


if __name__ == "__main__":
    if len(sys.argv) != 3:
        sys.exit(__doc__)
    path = pathlib.Path(sys.argv[1])
    result = judge([json.loads(line) for line in path.read_text().splitlines()] if path.exists() else [])
    pathlib.Path(sys.argv[2]).write_text(json.dumps(result, indent=1) + "\n")
    show(result)
    sys.exit(0 if result["passed"] else 1)

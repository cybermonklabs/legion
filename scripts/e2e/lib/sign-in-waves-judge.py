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
BUSY_SHARE = 0.9
IDLE_SHARE = 0.25
SHORTEST_SECOND_MS = 500
SHORTEST_COMMIT_US = 600
SERVICES_JUDGED = False


def ratios(waves, legacy, calm=False):
    """The last sign-in of each wave against the one of the legacy side in the same turn."""
    return [
        waves[turn]["last_ms"] / legacy[turn]["last_ms"]
        for turn in sorted(waves.keys() & legacy.keys())
        if not calm or max(waves[turn]["slow_commits_ms"], legacy[turn]["slow_commits_ms"]) <= SLOW_STRETCH_MS
    ]


def median(values):
    return statistics.median(values) if values else None


def unlike(side, event, configuration):
    """What the side had otherwise than every side has to have it: the cut of connections on, and rows in each table of ended pods and accounts."""
    found, rows = [], configuration["ended_rows"]
    if event["connection_cut"] != ["on"] * configuration.get("processes", 2):
        found.append(f"the cut of connections is {event['connection_cut']} in its processes")
    for table in ["nats_ended"] + ["service_ends"] * (side == "candidate"):
        if table not in event["ended_rows"]:
            found.append(f"it has no table {table}")
    found += [f"{table} held {count} ended pods and accounts, not {rows}" for table, count in sorted(event["ended_rows"].items()) if count != rows]
    return found


def unmeasured(where, side, event, configuration):
    failures = []
    if event["hub_lost"] or event["listen_drops"]:
        failures.append(f"{where}: not measured, since a process lost the hub or the kernel dropped a connection")
    if "ended_rows" in configuration:
        failures += [f"{where}: not measured, since {found}" for found in unlike(side, event, configuration)]
    if side == "judged" and (took := sum(event.get("judged", {}).values())) < configuration["sessions"]:
        failures.append(f"{where}: not measured, since the judges took {took} sign-ins of {configuration['sessions']} sessions")
    return failures


def lost(event):
    """What is wrong with how the connections of a person ended who lost their project in a wave."""
    loss = event.get("loss")
    if not loss or not loss["connections"]:
        return ["not measured, since no person lost a project in it"]
    found, last = [], (loss["answers"] or ["nothing"])[-1]
    if not last.startswith("204 "):
        found.append(f"not measured, since the first process never took the loss, and answered last: {last}")
    elif event["in"] and event["last_ms"] <= loss["after_ms"]:
        found.append(f"not measured, since the last session was in after {event['last_ms']} ms, and the loss came after {loss['after_ms']} ms")
    elif loss["gone_before"]:
        found.append(f"not measured, since {loss['gone_before']} of {loss['connections']} connections were gone before their person lost the project")
    elif loss["gone_within_ten_seconds"] != loss["connections"]:
        found.append(f"{loss['gone_within_ten_seconds']} of {loss['connections']} connections were gone ten seconds after their person lost the project")
    if not loss["other_stays"]:
        found.append("a connection was cut whose person had lost nothing")
    return found


def beside(where, event, configuration):
    """What is wrong with the sign-ins of the service beside a wave, once SERVICES_JUDGED is set. A driver that names no time between them had none."""
    if not SERVICES_JUDGED or "service_every_ms" not in configuration:
        return []
    told = event.get("service")
    if not told or not told["sign_ins"]:
        return [f"{where}: not measured, since no service signed in beside it"]
    return [f"{where}: a service was refused {told['refused']} of {told['sign_ins']} times"] if told["refused"] else []


def services(each):
    """The sign-ins of the service over all waves of a kind: how many there were, how many were refused, and the slowest one of the median wave."""
    told = [event["service"] for event in each.values() if event.get("service")]
    if not told:
        return {}
    return {
        "service_sign_ins": sum(one["sign_ins"] for one in told), "service_refused": sum(one["refused"] for one in told),
        "service_ms": median([one["slowest_ms"] for one in told if "slowest_ms" in one]),
    }


def judge_again(configuration, waves):
    """The waves in which each session waits as the client does: all of them have to be in after five minutes."""
    failures, table = [], []
    for side in configuration.get("again", []):
        each = waves["again", 0, side]
        if len(each) != configuration["rounds"]:
            failures.append(f"{side}, again: {len(each)} of {configuration['rounds']} waves")
        for turn, event in sorted(each.items()):
            where = f"{side}, again, turn {turn}"
            failures += unmeasured(where, side, event, configuration)
            if event["cut"]:
                failures.append(f"{where}: {event['cut']} connections cut after they were in")
            if event["renewed"] != event["in"]:
                failures.append(f"{where}: not measured, since {event['in']} sessions were in and {event['renewed']} stored that their path is in use")
            if event["in_after_five_minutes"] != event["sessions"]:
                failures.append(f"{where}: {event['in_after_five_minutes']} of {event['sessions']} sessions were in after five minutes, and {event['in']} at the end")
            failures += [f"{where}: {found}" for found in lost(event)] + beside(where, event, configuration)
            failures += [
                f"{where}: not measured, since the longest time without a {what} could not be read"
                for what in ("beat", "look") if event.get(f"longest_without_{what}_ms", 0) is None
            ]
        table.append({
            "wave": "again", "hang_ms": 0, "side": side, "waves": len(each), "refused": median([e["refused"] for e in each.values()]),
            "last_ms": median([e["last_ms"] for e in each.values() if e["in"]]),
        } | services(each))
    return failures, table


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
                    failures += unmeasured(f"{where}, turn {turn}", side, event, configuration)
                    if hang and (event["last_ms"] <= event["stopped_at_ms"] or event["longest_commit_ms"] < hang - PROBE_EVERY_MS):
                        failures.append(f"{where}, turn {turn}: not measured, since the last session was in after {event['last_ms']} ms, the commits stopped at {event['stopped_at_ms']} ms, and the longest took {event['longest_commit_ms']} ms")
                    if side == "candidate" and (event["cut"] or event["without_a_path"]):
                        failures.append(f"{where}, turn {turn}: {event['cut']} connections cut and {event['without_a_path']} sessions without a path")
                    if side == "candidate":
                        failures += beside(f"{where}, turn {turn}", event, configuration)
                first = next(iter(each.values()), {})
                rows[side] = {
                    "wave": wave, "hang_ms": hang, "side": side, "waves": len(each),
                    "refused": median([e["refused"] for e in each.values()]), "last_ms": median([e["last_ms"] for e in each.values()]),
                    "ratio": median(ratios(each, legacy)), "calm_ratio": median(ratios(each, legacy, calm=True)),
                    "slow_stretches": sum(e["slow_commits_ms"] > SLOW_STRETCH_MS for e in each.values()),
                    "judged": " ".join(f"{answer}={count}" for answer, count in sorted(sum((collections.Counter(e.get("judged", {})) for e in each.values()), collections.Counter()).items())),
                    "connection_cut": " ".join(map(str, first.get("connection_cut", []))),
                    "ended_rows": " ".join(f"{table}={count}" for table, count in sorted(first.get("ended_rows", {}).items())),
                } | services(each)
            for row in rows.values():
                row["refused_to_main"] = row["refused"] / rows["main"]["refused"] if row["waves"] and rows["main"]["refused"] else None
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
    again, rows = judge_again(configuration, waves)
    return failures + again, table + rows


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


def use(configuration, events):
    """How long each process, and the whole pod, was full or nearly idle while sessions were still out, over all waves of a kind, and how many were refused in that time. It is told and not judged."""
    rows = {}
    for event in events:
        began = 0
        for second in event.get("seconds", []):
            length, began = second["at_ms"] - began, second["at_ms"]
            each = {str(process): (used, configuration.get("processors")) for process, used in enumerate(second["cpu_ms"])}
            each["pod"] = (second["pod_cpu_ms"], configuration["pod_processors"])
            for process, (used, limit) in each.items():
                if used is None or not limit or not length:
                    continue
                key = {"wave": event["wave"], "hang_ms": event["hang_ms"], "side": event["side"], "process": process}
                row = rows.setdefault(tuple(key.values()), key | {"seconds": 0, "full_s": 0, "idle_s": 0, "refused_full": 0, "refused_idle": 0})
                row["seconds"] += length / 1000
                share = used / (length * limit)
                if length >= SHORTEST_SECOND_MS:
                    row["highest"] = max(row.get("highest", 0), share)
                name = "full" if share >= BUSY_SHARE else "idle" if share < IDLE_SHARE else None
                if name:
                    row[f"{name}_s"] += length / 1000
                    row[f"refused_{name}"] += second["refused"]
    return list(rows.values())


def commits(configuration, events):
    """Why the run says nothing about production for the time that its commits took, and a line about that time."""
    rows = [event for event in events if event["kind"] == "commit"]
    took = [event["one_commit_us"] for event in rows] + [event["before_us"] for event in rows[1:] if "before_us" in event]
    production, reasons = configuration.get("commit_us"), []
    target = max(SHORTEST_COMMIT_US, production or 0)
    if not production:
        reasons.append("nobody named how long a commit of production takes (--commit-us)")
    else:
        measured, rounds = {event["when"]: event for event in rows}, [f"round {turn}" for turn in range(configuration["rounds"])]
        missing = [when for when in rounds + ["end"] if when not in measured]
        reasons += [f"no commit was measured for {', '.join(missing)}"] if missing else []
        for name, needed in (("floor_us", rounds), ("rest_us", rounds), ("beside_us", rounds + ["end"])):
            without = [when for when in needed if when in measured and name not in measured[when]]
            reasons += [f"the record has no {name} for {', '.join(without)}"] if without else []
    if took and min(took) < target:
        reasons.append(f"a commit took {min(took)} us, under {target}")
    reasons += [
        f"{event['when']}: a commit took {event['beside_us']:g} us beside its write and {event['write_us']} in it, so it mostly waited for others"
        for event in rows if event.get("beside_us", 0) > event["write_us"]
    ]
    floors, rests = ([event[name] for event in rows for name in names if name in event] for names in (("floor_us",), ("rest_us", "beside_us")))
    if floors and rests and (held := round(min(floors) + min(rests), 3)) < target:
        reasons.append(f"the shortest time of a write lets a commit take {held:g} us, under {target}")
    took = took or [event["one_commit_us"] for event in events if event["kind"] == "database"]
    return reasons, f"one commit took {min(took)} to {max(took)} us, and {target} are wanted" if took else None


def judge(events):
    found = [event for event in events if event["kind"] == "configuration"]
    if len(found) != 1:
        return {"passed": False, "qualifies": False, "failures": [f"{len(found)} configurations in the evidence"], "table": []}
    configuration = found[0]
    limits = {"stops": judge_stops, "alone": judge_alone}
    if configuration["plan"] not in limits:
        return {"passed": False, "qualifies": False, "failures": [f"no limits are known for the plan {configuration['plan']}"], "table": []}
    failures, table = limits[configuration["plan"]](configuration, events)
    failures += [
        f"{event['side']}, {event['wave']}, {event['hang_ms']} ms, turn {event['turn']}: not measured, since the driver ended before its record was whole, with {event['in']} of {event['sessions']} sessions in"
        for event in events if event["kind"] == "broken_wave"
    ]
    full = configuration["plan"] == "stops" and all(configuration[name] >= count for name, count in FULL.items())
    unlike_production, disk = commits(configuration, events)
    return {
        "passed": not failures, "qualifies": full and not failures and not unlike_production, "failures": failures, "unlike_production": unlike_production, "commits": disk,
        "table": table, "services_judged": SERVICES_JUDGED, "use": use(configuration, events), "configuration": configuration,
    }


def show_table(columns, rows):
    print("|" + "|".join(columns) + "|\n" + "|---" * len(columns) + "|")
    for row in rows:
        print("|" + "|".join(f"{row[c]:.2f}" if isinstance(row.get(c), float) else str(row.get(c, "")) for c in columns) + "|")


def show(summary):
    show_table(("wave", "hang_ms", "side", "refused", "refused_to_main", "last_ms", "ratio", "calm_ratio", "service_sign_ins", "service_refused", "service_ms", "slow_stretches", "judged", "connection_cut", "ended_rows"), summary["table"])
    if summary.get("services_judged") is False and any("service_refused" in row for row in summary["table"]):
        print("\nThe refusals of the service are told and not judged yet: a run that passes does not show that services get in")
    if summary.get("use"):
        print()
        show_table(("wave", "hang_ms", "side", "process", "seconds", "highest", "full_s", "idle_s", "refused_full", "refused_idle"), summary["use"])
    if summary.get("commits"):
        print("\n" + summary["commits"])
    for failure in summary["failures"]:
        print("FAILED " + failure)
    for reason in summary.get("unlike_production", []):
        print("NOT LIKE PRODUCTION " + reason)
    print(f"passed={summary['passed']} qualifies={summary['qualifies']}")


if __name__ == "__main__":
    if len(sys.argv) != 3:
        sys.exit(__doc__)
    path = pathlib.Path(sys.argv[1])
    result = judge([json.loads(line) for line in path.read_text().splitlines()] if path.exists() else [])
    pathlib.Path(sys.argv[2]).write_text(json.dumps(result, indent=1) + "\n")
    show(result)
    sys.exit(0 if result["passed"] else 1)

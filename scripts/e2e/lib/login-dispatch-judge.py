import json
import pathlib
import statistics
import sys


def positive(value):
    return type(value) is int and value > 0


def judge(rows):
    failures = []
    configurations = [row for row in rows if row.get("kind") == "configuration"]
    if len(configurations) != 1:
        return dict(passed=False, qualifying=False, binding="unknown", failures=["missing or repeated configuration"])
    config = configurations[0]
    binding = config.get("binding", "unknown")
    mode = config.get("case")
    count, rounds = config.get("sessions"), config.get("rounds")
    if mode not in ("wave", "distance") or not positive(count) or count > 21700 or not positive(rounds) or rounds > 5:
        return dict(passed=False, qualifying=False, binding=binding, failures=["invalid configuration"])
    if binding not in ("overlay", "production"):
        failures.append("unknown source binding")
    for name in ("candidate", "baseline"):
        value = config.get(name, "")
        if not isinstance(value, str) or len(value) != 40 or any(c not in "0123456789abcdef" for c in value):
            failures.append("missing full " + name + " commit")
    databases = [row for row in rows if row.get("kind") == "database"]
    if len(databases) != 1 or any(databases[0].get(field) != "on" for field in ("fsync", "full_page_writes", "synchronous_commit")):
        failures.append("missing durable database settings")
    controls = [row for row in rows if row.get("kind") == "no_update"]
    if len(controls) != 1 or controls[0].get("side") != "candidate" or not positive(controls[0].get("sessions")) or controls[0].get("admitted") != controls[0].get("sessions") or controls[0].get("list_changed") != 0:
        failures.append("missing or failed no-update control")
    guards = [row for row in rows if row.get("kind") == "changed_guard"]
    if len(guards) != 1 or guards[0].get("side") != "candidate" or guards[0].get("causes") != {} or guards[0].get("refused") != 0 or guards[0].get("list_changed") != 1 or guards[0].get("admitted") != 1 or guards[0].get("attempts") != 1 or not positive(guards[0].get("apply_ns")):
        failures.append("missing or failed stale-verdict control")
    control = "pool1" if mode == "wave" else "pool8"
    expected = {(side, phase, index) for side in ("baseline", "candidate", control)
                for phase in ("first", "stored") for index in range(rounds)}
    indexed = {}
    not_measured = set()
    for row in rows:
        kind = row.get("kind")
        if kind in ("round", "no_update", "changed_guard"):
            causes = row.get("causes")
            if not isinstance(causes, dict) or any(type(n) is not int or n < 0 for n in causes.values()) or sum(causes.values()) != row.get("refused"):
                failures.append("refusal causes do not equal program-side refusals")
            if type(row.get("list_changed")) is not int or row["list_changed"] < 0:
                failures.append("missing or invalid changed-read count")
            if isinstance(causes, dict) and causes.get("list_changed", 0) != 0:
                failures.append("a changed read was reported as a refusal")
            if row.get("side") == "baseline" and row.get("list_changed", 0) != 0:
                failures.append("baseline reported list_changed")
        if kind != "round":
            continue
        key = (row.get("side"), row.get("phase"), row.get("index"))
        if key not in expected:
            failures.append("unexpected round " + str(key))
        if key in indexed:
            failures.append("duplicate round " + str(key))
        indexed[key] = row
        if any(type(row.get(name)) is not int or row[name] < 0 for name in ("ListenOverflows", "ListenDrops", "RetransSegs")):
            failures.append("missing TCP counts in " + str(key))
        elif row["ListenOverflows"] > 0 or row["ListenDrops"] > 0:
            not_measured.add(key)
            continue
        if row.get("sessions") != count or row.get("admitted") != count:
            failures.append("unadmitted sessions in " + str(key))
        if not positive(row.get("last_ns")):
            failures.append("missing last-in time in " + str(key))
        if row.get("side") != "baseline":
            if not positive(row.get("apply_ns")):
                failures.append("missing Apply completion time in " + str(key))
            if row.get("lists") != count or row.get("native") != count:
                failures.append("missing native held lists in " + str(key))
    if mode == "distance":
        rtt = config.get("rtt_ms")
        if not positive(rtt) or rtt < 50 or count < 12:
            failures.append("invalid distance configuration")
        for operation in ("open", "select"):
            measured = [row for row in rows if row.get("kind") == "network" and row.get("operation") == operation]
            if len(measured) != 1 or any(not positive(measured[0].get(field)) for field in ("count", "average_ns", "p99_ns", "max_ns")):
                failures.append("missing network measurement for " + operation)
        for side in ("candidate", "pool8", "unprepared"):
            pools = [row for row in rows if row.get("kind") == "pools" and row.get("side") == side]
            want = (8, 2) if side == "pool8" else (64, 64)
            if len(pools) != 1 or (pools[0].get("far_path"), pools[0].get("far_hold")) != want or pools[0].get("near_path") != 8 or pools[0].get("near_hold") != 2:
                failures.append("missing distance pool settings for " + side)
        for side in ("baseline", "candidate", "unprepared"):
            apart = [row for row in rows if row.get("kind") == "apart" and row.get("side") == side]
            if len(apart) != 12 or {row.get("index") for row in apart} != set(range(12)):
                failures.append("missing distant new-session result for " + side)
                continue
            if any(row.get("tries") not in (1, 2) or not positive(row.get("elapsed_ns")) or type(row.get("admitted")) is not bool for row in apart):
                failures.append("invalid distant new-session result for " + side)
            if side == "unprepared":
                if not any(row.get("admitted") is False and row.get("tries") == 2 for row in apart):
                    failures.append("preparation control admitted every new session")
            elif any(row.get("admitted") is not True for row in apart):
                failures.append("a new distant session missed its second try for " + side)
    ratios = {}
    for phase in ("first", "stored"):
        arms = {}
        for side in ("baseline", "candidate", control):
            values = [indexed.get((side, phase, index)) for index in range(rounds)]
            if any(row is None for row in values):
                failures.append("missing round for " + side + " " + phase)
                continue
            if any((side, phase, index) in not_measured for index in range(rounds)):
                continue
            if all(positive(row.get("last_ns")) for row in values):
                arms[side] = values
        if len(arms) != 3:
            continue
        baseline = statistics.median(row["last_ns"] for row in arms["baseline"])
        candidate = statistics.median(row["last_ns"] for row in arms["candidate"])
        ratios[phase] = candidate / baseline
        if candidate > baseline * 1.2:
            failures.append("candidate last-in ratio exceeds 1.2 for " + phase)
        waited, allowed = (sum(row["causes"].get("waiting_bound", 0) for row in arms[side]) for side in (control, "candidate"))
        if not any(row.get("path_no_answer", 0) > 0 for row in arms[control]) and waited <= allowed:
            failures.append(control + " did not fail for path capacity in " + phase)
        if statistics.median(row["last_ns"] for row in arms[control]) <= baseline * 1.2:
            failures.append(control + " did not fail the last-in ratio in " + phase)
        if mode == "distance":
            far = statistics.median(row.get("far_admitted", 0) for row in arms["candidate"])
            base_far = statistics.median(row.get("far_admitted", 0) for row in arms["baseline"])
            if base_far <= 0 or far < base_far / 2:
                failures.append("distant process admitted fewer than half the baseline count")
    passed = not failures and not not_measured
    return dict(passed=passed, qualifying=passed and binding == "production" and count == 21700 and rounds == 5,
                binding=binding, case=mode, sessions=count, rounds=rounds, ratios=ratios,
                round_results=len(indexed), expected_round_results=len(expected), failures=failures,
                not_measured=[" ".join(map(str, key)) for key in sorted(not_measured)])


def main():
    if len(sys.argv) != 3:
        sys.exit("usage: login-dispatch-judge.py EVENTS_JSONL SUMMARY_JSON")
    try:
        rows = [json.loads(line) for line in pathlib.Path(sys.argv[1]).read_text().splitlines()]
        result = judge(rows)
    except (OSError, ValueError, TypeError, KeyError, ZeroDivisionError, AttributeError) as error:
        result = dict(passed=False, qualifying=False, binding="unknown", failures=[str(error)])
    pathlib.Path(sys.argv[2]).write_text(json.dumps(result, sort_keys=True, indent=2) + "\n")
    print(json.dumps(result, sort_keys=True))
    return 0 if result["passed"] else 1


if __name__ == "__main__":
    sys.exit(main())

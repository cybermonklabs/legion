import json
import pathlib
import statistics
import sys


def judge(rows):
    failures = []
    configurations = [row for row in rows if row.get("kind") == "configuration"]
    if len(configurations) != 1:
        return dict(passed=False, qualifying=False, binding="unknown", failures=["missing or repeated configuration"])
    config = configurations[0]
    binding = config.get("binding", "unknown")
    mode = config.get("case")
    count, rounds = config.get("sessions"), config.get("rounds")
    if mode not in ("wave", "distance") or type(count) is not int or count < 1 or type(rounds) is not int or rounds < 1:
        return dict(passed=False, qualifying=False, binding=binding, failures=["invalid configuration"])
    for name in ("candidate", "baseline"):
        value = config.get(name, "")
        if len(value) != 40 or any(c not in "0123456789abcdef" for c in value):
            failures.append("missing full " + name + " commit")
    databases = [row for row in rows if row.get("kind") == "database"]
    if len(databases) != 1 or any(databases[0].get(field) != "on" for field in ("fsync", "full_page_writes", "synchronous_commit")):
        failures.append("missing durable database settings")
    control = "pool1" if mode == "wave" else "pool8"
    indexed = {}
    for row in rows:
        kind = row.get("kind")
        if kind in ("round", "no_update", "changed_guard"):
            causes = row.get("causes", {})
            if not isinstance(causes, dict) or any(type(n) is not int or n < 0 for n in causes.values()) or sum(causes.values()) != row.get("refused"):
                failures.append("refusal causes do not equal program-side refusals")
            if row.get("list_changed", 0) != causes.get("list_changed", 0):
                failures.append("list_changed observer and cause differ")
            if row.get("side") == "baseline" and row.get("list_changed", 0) != 0:
                failures.append("baseline reported list_changed")
        if kind == "no_update" and (row.get("list_changed") != 0 or row.get("admitted") != row.get("sessions")):
            failures.append("no-update control failed")
        if kind != "round":
            continue
        key = (row.get("side"), row.get("phase"), row.get("index"))
        if key in indexed:
            failures.append("duplicate round " + str(key))
        indexed[key] = row
        if row.get("sessions") != count or row.get("admitted") != count:
            failures.append("unadmitted sessions in " + str(key))
        if type(row.get("last_ns")) is not int or row["last_ns"] <= 0:
            failures.append("missing last-in time in " + str(key))
        if row.get("side") != "baseline":
            if row.get("apply_ns", 0) <= 0:
                failures.append("missing Apply completion time in " + str(key))
            if row.get("lists", 0) != count or row.get("native", 0) != count:
                failures.append("missing native held lists in " + str(key))
    ratios = {}
    for phase in ("first", "stored"):
        arms = {}
        for side in ("baseline", "candidate", control):
            values = [indexed.get((side, phase, index)) for index in range(rounds)]
            if any(row is None for row in values):
                failures.append("missing round for " + side + " " + phase)
                continue
            arms[side] = values
        if len(arms) != 3:
            continue
        baseline = statistics.median(row["last_ns"] for row in arms["baseline"])
        candidate = statistics.median(row["last_ns"] for row in arms["candidate"])
        ratios[phase] = candidate / baseline
        if candidate > baseline * 1.2:
            failures.append("candidate last-in ratio exceeds 1.2 for " + phase)
        if not any(row.get("path_no_answer", 0) > 0 for row in arms[control]):
            failures.append(control + " did not fail for path capacity")
        if statistics.median(row["last_ns"] for row in arms[control]) <= baseline * 1.2:
            failures.append(control + " did not fail the last-in ratio")
        if mode == "distance":
            far = statistics.median(row.get("far_admitted", 0) for row in arms["candidate"])
            base_far = statistics.median(row.get("far_admitted", 0) for row in arms["baseline"])
            if base_far <= 0 or far < base_far / 2:
                failures.append("distant process admitted fewer than half the baseline count")
    return dict(passed=not failures, qualifying=not failures and binding == "production" and count == 21700 and rounds == 5,
                binding=binding, case=mode, sessions=count, rounds=rounds, ratios=ratios, failures=failures)


def main():
    if len(sys.argv) != 3:
        sys.exit("usage: login-dispatch-judge.py EVENTS_JSONL SUMMARY_JSON")
    try:
        rows = [json.loads(line) for line in pathlib.Path(sys.argv[1]).read_text().splitlines()]
        result = judge(rows)
    except (OSError, ValueError, TypeError, KeyError, ZeroDivisionError) as error:
        result = dict(passed=False, qualifying=False, binding="unknown", failures=[str(error)])
    pathlib.Path(sys.argv[2]).write_text(json.dumps(result, sort_keys=True, indent=2) + "\n")
    print(json.dumps(result, sort_keys=True))
    return 0 if result["passed"] else 1


if __name__ == "__main__":
    sys.exit(main())

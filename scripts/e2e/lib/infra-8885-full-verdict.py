#!/usr/bin/env python3
import json
import pathlib
import sys


def verdicts(names, events):
    seen = {name: [] for name in names}
    for event in events:
        name, action = event.get("Test"), event.get("Action")
        if name in seen and action in ("pass", "fail", "skip"):
            seen[name].append(action)
    return {name: actions[0] if len(actions) == 1 else "unknown" for name, actions in seen.items()}


if sys.argv[1:] == ["--self-test"]:
    got = verdicts(["pass", "fail", "skip", "missing"], [
        {"Test": "pass", "Action": "pass"}, {"Test": "fail", "Action": "fail"},
        {"Test": "skip", "Action": "skip"}, {"Test": "pass/sub", "Action": "fail"},
    ])
    assert got == {"pass": "pass", "fail": "fail", "skip": "skip", "missing": "unknown"}, got
    print("verdict control: pass, fail, skip and missing distinguished")
    sys.exit(0)

names = [line for line in pathlib.Path(sys.argv[1]).read_text().splitlines() if line.startswith("Test")]
if not names or len(set(names)) != len(names):
    raise SystemExit("UNKNOWN: no tests were listed or names repeat")
try:
    events = [json.loads(line) for line in pathlib.Path(sys.argv[2]).read_text().splitlines()]
except (OSError, ValueError) as exc:
    raise SystemExit(f"UNKNOWN: cannot read the test event log: {exc}")
result = verdicts(names, events)
print(json.dumps(result, sort_keys=True))
print(json.dumps({action: sum(value == action for value in result.values()) for action in ("pass", "fail", "skip", "unknown")}, sort_keys=True))
if any(value == "unknown" for value in result.values()):
    raise SystemExit(2)
if any(value == "fail" for value in result.values()):
    raise SystemExit(1)

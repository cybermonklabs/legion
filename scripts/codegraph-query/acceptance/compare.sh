#!/usr/bin/env bash
# Compares the hosted service's answers with the oracle, byte for byte, for task hs (INFRA-6812).
#
# Usage: compare.sh <oracle dir> <answers dir>
#
# <oracle dir> is the `oracle` directory of a collected oracle run: result.json (which lists the
# fixture's commands), `commit`, and `<name>.stdout` for each command.
# <answers dir> holds, for each command name of the fixture, either `<name>.json` (the service's
# whole `answered` response; its `stdout` field is compared and its `commit` field read) or
# `<name>.stdout` (the `stdout` field alone, as UTF-8 bytes) beside one `commit` file. Another oracle
# directory is valid answers, which is how the controls run.
#
# For each command it prints EQUAL, DIFFERENT (with the first differing byte offset, counted from 0,
# and the bytes around it on each side), MISSING or NOT-ANSWERED, then the commit each side names
# and a summary line. Exit 0 only when every command is EQUAL and every commit the answers name is
# the oracle's commit; exit 1 on any difference; exit 2 when it cannot read its input (UNKNOWN).
set -euo pipefail
[[ $# -eq 2 ]] || { echo 'usage: compare.sh <oracle dir> <answers dir>' >&2; exit 2; }
exec python3 -I - "$1" "$2" <<'PY'
import json
import pathlib
import re
import sys

oracle_dir, answers_dir = (pathlib.Path(p) for p in sys.argv[1:3])


def unknown(message):
    print(f"UNKNOWN: {message}")
    sys.exit(2)


def read_commit(path):
    value = path.read_text().strip()
    if not re.fullmatch(r"[0-9a-f]{40}", value):
        unknown(f"{path} does not hold one 40-hex commit")
    return value


try:
    result = json.loads((oracle_dir / "result.json").read_text())
except (OSError, ValueError) as error:
    unknown(f"cannot read {oracle_dir / 'result.json'}: {error}")
names = [command.get("name") for command in result.get("commands", [])]
if not names or not all(isinstance(n, str) and re.fullmatch(r"[a-z][a-z0-9-]*", n) for n in names):
    unknown(f"{oracle_dir / 'result.json'} lists no commands, or a bad command name")
oracle_commit = read_commit(oracle_dir / "commit")
if result.get("commit") != oracle_commit:
    unknown(f"the oracle's result.json names {result.get('commit')}, its commit file {oracle_commit}")
print(f"oracle: {result.get('repo')} commit {oracle_commit} engine {result.get('engine', {}).get('version')}")


def context(data, offset):
    start = max(0, offset - 24)
    return repr(data[start:offset + 40])[1:] + f" (bytes {start}..{min(len(data), offset + 40)} of {len(data)})"


answer_commits = {}
counts = {"EQUAL": 0, "DIFFERENT": 0, "MISSING": 0, "NOT-ANSWERED": 0}
shared_commit_file = answers_dir / "commit"
for name in names:
    expected_path = oracle_dir / f"{name}.stdout"
    if not expected_path.is_file():
        unknown(f"the oracle has no {expected_path.name}")
    expected = expected_path.read_bytes()
    json_path, stdout_path = answers_dir / f"{name}.json", answers_dir / f"{name}.stdout"
    if json_path.is_file():
        try:
            response = json.loads(json_path.read_text())
        except ValueError as error:
            unknown(f"{json_path} is not JSON: {error}")
        if response.get("state") != "answered" or not isinstance(response.get("stdout"), str):
            counts["NOT-ANSWERED"] += 1
            print(f"{name}: NOT-ANSWERED (state {response.get('state')!r})")
            continue
        actual = response["stdout"].encode("utf-8")
        answer_commits[name] = response.get("commit")
    elif stdout_path.is_file():
        actual = stdout_path.read_bytes()
        answer_commits[name] = read_commit(shared_commit_file) if shared_commit_file.is_file() else None
    else:
        counts["MISSING"] += 1
        print(f"{name}: MISSING (no {json_path.name} or {stdout_path.name} in {answers_dir})")
        continue
    if actual == expected:
        counts["EQUAL"] += 1
        print(f"{name}: EQUAL ({len(expected)} bytes)")
        continue
    counts["DIFFERENT"] += 1
    offset = next((i for i, (a, b) in enumerate(zip(expected, actual)) if a != b), min(len(expected), len(actual)))
    print(f"{name}: DIFFERENT at byte {offset} (oracle {len(expected)} bytes, answer {len(actual)} bytes)")
    print(f"  oracle: {context(expected, offset)}")
    print(f"  answer: {context(actual, offset)}")

named = sorted({commit for commit in answer_commits.values()}, key=str)
print(f"answers: commit {', '.join(str(c) for c in named) if named else 'none read'}")
commits_match = bool(answer_commits) and all(commit == oracle_commit for commit in answer_commits.values())
if not commits_match:
    print(f"COMMIT MISMATCH: the oracle names {oracle_commit}; the answers name {', '.join(str(c) for c in named) or 'no commit'}")
passed = commits_match and counts["EQUAL"] == len(names)
print(
    f"SUMMARY: {len(names)} commands: {counts['EQUAL']} equal, {counts['DIFFERENT']} different, "
    f"{counts['MISSING']} missing, {counts['NOT-ANSWERED']} not answered; commits {'match' if commits_match else 'DIFFER'}; "
    f"{'PASS' if passed else 'FAIL'}"
)
sys.exit(0 if passed else 1)
PY

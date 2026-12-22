#!/usr/bin/env bash
# Count the API no-database target's skips in its rules_go test.xml. The allowance remains the
# EXPECTED_SKIPS table in database-skips.sh; both it and the report are declared runfiles/outputs.
set -euo pipefail

log=${1:?usage: api-no-database-skips.sh <test log> <test arguments>...}
shift
if [[ ${GO_TEST_WRAP_TESTV:-} != 1 ]]; then
  echo 'api-no-database-skips: GO_TEST_WRAP_TESTV must be 1 to judge the test report' >&2
  exit 2
fi
[[ -s "$log" ]] || { echo "api-no-database-skips: missing or empty test log: $log" >&2; exit 2; }
report=${XML_OUTPUT_FILE:?Bazel sets XML_OUTPUT_FILE to the test report}
table="${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}/_main/packages/envoy/scripts/database-skips.sh"

python3 - "$table" "$report" "$@" <<'PY'
import re
import sys
import xml.etree.ElementTree as ET
from pathlib import Path


def unknown(message):
    print(f"api-no-database-skips: UNKNOWN: {message}", file=sys.stderr)
    sys.exit(2)


def names(flag, pattern):
    if not pattern.startswith("^(") or not pattern.endswith(")$"):
        unknown(f"{flag} is not an anchored list of test names: {pattern!r}")
    values = pattern[2:-2].split("|")
    if not all(re.fullmatch(r"(?:Test|Fuzz|Example)[^\s.*+?(){}|^$\\\[\]]*", value) for value in values):
        unknown(f"{flag} contains an invalid test name: {pattern!r}")
    return set(values)


table, report, *args = sys.argv[1:]
run = skip = None
it = iter(args)
for arg in it:
    if arg in ("-test.run", "--test.run", "-test.skip", "--test.skip"):
        value = next(it, None)
        if value is None:
            unknown(f"{arg} has no value")
        if arg.endswith(".run"):
            run = value
        else:
            skip = value
    elif arg.startswith(("-test.run=", "--test.run=")):
        run = arg.split("=", 1)[1]
    elif arg.startswith(("-test.skip=", "--test.skip=")):
        skip = arg.split("=", 1)[1]
if run is None:
    unknown("no -test.run names the no-database tests")
selected = names("-test.run", run)
excluded = names("-test.skip", skip) if skip is not None else set()

try:
    text = Path(table).read_text(encoding="utf-8")
except OSError as error:
    unknown(f"cannot read skip allowances: {error}")
match = re.search(r"(?m)^EXPECTED_SKIPS='(.*?)'", text, re.DOTALL)
if not match:
    unknown("cannot read EXPECTED_SKIPS")
allowed = set()
for line in match.group(1).splitlines():
    fields = line.split(maxsplit=2)
    if len(fields) != 3 or not fields[2]:
        unknown(f"invalid EXPECTED_SKIPS line: {line!r}")
    if fields[0] == "github.com/sjawhar/envoy/internal/dispatch/api":
        allowed.add(fields[1])
expected = (allowed & selected) - excluded

try:
    root = ET.parse(report).getroot()
except (OSError, ET.ParseError) as error:
    unknown(f"cannot read test.xml {report}: {error}")
if root.tag != "testsuites":
    unknown(f"{report} is not a testsuites report")
held = set()
skipped = set()
failed = set()
evidence = False
for case in root.iter("testcase"):
    name = case.get("name")
    if not name:
        unknown(f"{report} has an unnamed testcase")
    held.add(name)
    has_skip = case.find("skipped") is not None
    has_failure = case.find("failure") is not None or case.find("error") is not None
    if has_skip:
        skipped.add(name)
    if not has_skip or has_failure:
        evidence = True
    if has_failure:
        failed.add(name)
if not evidence:
    unknown(f"{report} holds no test that passed or failed")
missing = expected - held
if missing:
    unknown("EXPECTED_SKIPS names tests absent from the report: " + ", ".join(sorted(missing)))
unexpected = skipped - allowed
for name in sorted(unexpected):
    print(f"SKIP github.com/sjawhar/envoy/internal/dispatch/api {name}")
for name in sorted(failed):
    print(f"FAIL github.com/sjawhar/envoy/internal/dispatch/api {name}", file=sys.stderr)
print(f"database_skips={len(unexpected)}")
if unexpected or failed:
    sys.exit(1)
PY

#!/usr/bin/env bash
set -euo pipefail

log=${1:?usage: api-no-database-skips.sh <test log> <test arguments>...}
if [[ ${GO_TEST_WRAP_TESTV:-} != 1 ]]; then
  echo 'api-no-database-skips: GO_TEST_WRAP_TESTV must be 1 to judge the test report' >&2
  exit 2
fi
[[ -s "$log" ]] || { echo "api-no-database-skips: missing or empty test log: $log" >&2; exit 2; }
report=${XML_OUTPUT_FILE:?Bazel sets XML_OUTPUT_FILE to the test report}
table="${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}/_main/packages/envoy/scripts/database-skips.sh"
label=${TEST_TARGET:?Bazel sets TEST_TARGET to the label it tests}
label=${label#@@}
label=${label#@}
if [[ ! $label =~ ^//(packages/envoy/internal/dispatch|dispatch/internal)/(api/tests/[^/:]+): ]]; then
  echo "api-no-database-skips: $label is not a target of an API test package, //packages/envoy/internal/dispatch/api/tests/<subject>" >&2
  exit 2
fi
package="github.com/sjawhar/envoy/internal/dispatch/${BASH_REMATCH[2]}"

python3 - "$table" "$report" "$package" <<'PY'
import json
import os
import re
import sys
import xml.etree.ElementTree as ET
from pathlib import Path


def unknown(message):
    print(f"api-no-database-skips: UNKNOWN: {message}", file=sys.stderr)
    sys.exit(2)


def read_report(report):
    try:
        root = ET.parse(report).getroot()
    except (OSError, ET.ParseError) as error:
        unknown(f"cannot read test.xml {report}: {error}")
    if root.tag != "testsuites":
        unknown(f"{report} is not a testsuites report")
    return root


table, report, package = sys.argv[1:]
try:
    selected = set(Path(os.environ["GO_TEST_SELECTED_TESTS"]).read_text(encoding="utf-8").splitlines())
    os.environ["GO_TEST_EFFECTIVE_SKIP"]
except (KeyError, OSError, ValueError) as error:
    unknown(f"cannot read the wrapper's effective selection: {error}")

root = read_report(report)
if os.environ.get("GO_TEST_DISJOINT_SELECTION") == "true":
    try:
        record = Path(os.environ["GO_TEST_CHECK_CASE_RECORD"]).read_text(encoding="utf-8")
    except (KeyError, OSError, ValueError) as error:
        unknown(f"cannot read the wrapper's case record: {error}")
    if selected or record != '{"complete":true}\n':
        unknown("the disjoint selection requires a completed empty case record")
    for element in root.iter():
        if element.tag in ("testcase", "failure", "error", "skipped") or any(
            element.get(count, "0") != "0" for count in ("tests", "failures", "errors", "skipped")
        ):
            unknown(f"the disjoint selection contradicts case evidence in {report}")
    print("database_skips=0")
    sys.exit(0)

try:
    text = Path(table).read_text(encoding="utf-8")
except OSError as error:
    unknown(f"cannot read skip allowances: {error}")
match = re.search(r"(?m)^EXPECTED_SKIPS='(.*?)'", text, re.DOTALL)
if not match:
    unknown("cannot read EXPECTED_SKIPS")
allowed = set()
for line in match.group(1).splitlines():
    try:
        row = json.loads(line)
    except ValueError:
        row = None
    if not isinstance(row, list) or len(row) != 3 or not all(isinstance(value, str) and value for value in row):
        unknown(f"invalid EXPECTED_SKIPS line: {line!r}")
    if row[0] == package:
        allowed.add(row[1])
expected = allowed & selected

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
    print(f"SKIP {package} {name}")
for name in sorted(failed):
    print(f"FAIL {package} {name}", file=sys.stderr)
print(f"database_skips={len(unexpected)}")
if unexpected or failed:
    sys.exit(1)
PY

#!/usr/bin/env bash
set -euo pipefail

: "${1:?usage: down-files-check.sh <test log> <test arguments>...}"
python3 - "${TEST_TARGET:?Bazel sets TEST_TARGET}" "${XML_OUTPUT_FILE:?Bazel sets XML_OUTPUT_FILE}" <<'PY'
import os
import re
import sys
import xml.etree.ElementTree as ET

label, report = sys.argv[1:]
label = label.removeprefix("@@").removeprefix("@")


def refuse(message):
    print(f"down-files-check: {label}: {message}", file=sys.stderr)
    sys.exit(1)


if os.getenv("GO_TEST_WRAP_TESTV") != "1":
    refuse("passing range events require GO_TEST_WRAP_TESTV=1; run with --config=ci")
part = re.fullmatch(r"//packages/envoy/internal/dispatch/store:store_down_files_test_part_([1-9][0-9]*)", label)
if part is None:
    refuse("the target label does not select a down-file part")
name = "TestEveryDownFileRestoresTheSchemaBeforeItsUpPart" + part[1]
try:
    root = ET.parse(report).getroot()
except (OSError, ET.ParseError) as error:
    refuse(f"cannot read the passing range events in {report}: {error}")
if root.tag != "testsuites":
    refuse(f"{report} is not a rules_go testsuites report")
cases = {}
for case in root.iter("testcase"):
    case_name = case.get("name")
    if not case_name or case_name in cases:
        refuse(f"the report has an unnamed or repeated testcase {case_name!r}")
    cases[case_name] = not any(case.find(tag) is not None for tag in ("failure", "error", "skipped"))
for required in (name, name + "/migration_ranges"):
    if not cases.get(required):
        refuse(f"{required} has no passing event; no down-file range is qualified")
ranges = [case for case in cases if re.fullmatch(re.escape(name) + r"/migration_ranges/[0-9]+–[0-9]+", case)]
if len(ranges) != 1 or not cases[ranges[0]]:
    refuse(f"{name} has no single passing database-range event; no down-file range is qualified")
print(f"down-files-check: {ranges[0]} passed; whole-directory coverage requires all parts and the inventory")
PY

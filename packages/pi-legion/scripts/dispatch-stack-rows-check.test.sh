#!/usr/bin/env bash
# Harness for dispatch-stack-rows-check.py, the check of //packages/pi-legion:bun_test, over Bun
# JUnit reports this harness writes, each holding the check's rows (its --list) as a case says, each
# in its own file's suite, beside an unrelated test of each such file and a test of another file
# inside a describe:
#   list             --list names the four rows: one of extensions/controller-start-omp-records.test.ts
#                    and three of extensions/controller-start-omp-handover.test.ts;
#   all ran          every row passed: the check passes, in CI and outside it;
#   one skipped      in CI the check fails, naming that row and no other; outside CI it passes and
#                    names the row as skipped;
#   one to do        in CI a test.todo row fails as a row that did not run;
#   one absent       the check fails naming the row, in CI and outside it;
#   one elsewhere    the row's name in another file is no row: the row is absent;
#   one twice        a row written twice fails, naming it;
#   one failed       a failed row fails, outside CI too;
#   unreadable       no report, a report that is not XML, and a root that is not <testsuites> exit 2;
#   usage            no argument exits 2;
# and through bazel/bun/runner.sh --junit --check, with a stand-in command that writes the report:
#   runner skipped   the command passes and the check fails: the test fails with the check's status,
#                    naming the check and the row;
#   runner all ran   the command passes and the check passes: the test passes;
#   runner fails     the command fails: the test fails with the command's status, and the check
#                    never runs;
#   runner refusal   --check without --junit is a usage error;
#   runner plain     with no --check the runner runs no check: a passing command passes.
#
# Run from anywhere: bash packages/pi-legion/scripts/dispatch-stack-rows-check.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_py=$script_dir/dispatch-stack-rows-check.py
runner=$(cd "$script_dir/../../../bazel/bun" && pwd)/runner.sh

PASS=0
FAIL=0
check() {
  if [ "$2" = true ]; then
    echo "  PASS: $1"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $1"
    FAIL=$((FAIL + 1))
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
contains() { grep -qF -- "$2" <<<"$1" && echo true || echo false; }
count() { grep -cF -- "$2" <<<"$1" || true; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

mapfile -t rows < <("$check_py" --list | cut -f2)

# report <path> <outcome of row 1> ... <outcome of row 4>: a Bun JUnit report, each outcome one of
# pass, skip, todo, fail, absent, twice (two passing entries) and elsewhere (a passing entry in
# another file).
report() {
  python3 - "$check_py" "$@" <<'PY'
import subprocess, sys, xml.etree.ElementTree as ET
check, path, *outcomes = sys.argv[1:]
listed = [line.split("\t") for line in subprocess.run([check, "--list"], capture_output=True, text=True, check=True).stdout.splitlines()]
assert len(listed) == len(outcomes), (listed, outcomes)
root = ET.Element("testsuites", name="bun test")
def suite(parent, name, file):
    return ET.SubElement(parent, "testsuite", name=name, file=file)
def case(parent, name, file, line, child=None, **attributes):
    element = ET.SubElement(parent, "testcase", name=name, classname="", time="0.1", file=file, line=str(line))
    if child:
        ET.SubElement(element, child, **attributes)
tops = {}
for file in dict.fromkeys(file for file, _ in listed):
    tops[file] = suite(root, file, file)
    case(tops[file], "an unrelated row of the same file", file, 10)
other = suite(root, "extensions/other.test.ts", "extensions/other.test.ts")
case(suite(other, "a describe", "extensions/other.test.ts"), "a row inside a describe", "extensions/other.test.ts", 20)
for line, ((file, name), outcome) in enumerate(zip(listed, outcomes), start=100):
    top = tops[file]
    if outcome == "pass":
        case(top, name, file, line)
    elif outcome == "skip":
        case(top, name, file, line, "skipped")
    elif outcome == "todo":
        case(top, name, file, line, "skipped", message="TODO")
    elif outcome == "fail":
        case(top, name, file, line, "failure", message="expected 1", type="AssertionError")
    elif outcome == "twice":
        case(top, name, file, line)
        case(top, name, file, line + 50)
    elif outcome == "elsewhere":
        # The row's title in the other file of the check's two: still no row there.
        elsewhere = next((f for f in tops if f != file), "extensions/other.test.ts")
        case(tops.get(elsewhere, other), name, elsewhere, line)
    elif outcome != "absent":
        sys.exit(f"unknown outcome {outcome}")
root.set("tests", str(len(list(root.iter("testcase")))))
ET.ElementTree(root).write(path, encoding="UTF-8", xml_declaration=True)
PY
}

# run <name> <CI value, or - for unset> <command>...: the command's stderr in out, its status in
# status.
run() {
  local name=$1 ci=$2
  shift 2
  status=0
  if [ "$ci" = - ]; then
    env -u CI "$@" > "$work/$name.stdout" 2> "$work/$name.err" || status=$?
  else
    env CI="$ci" "$@" > "$work/$name.stdout" 2> "$work/$name.err" || status=$?
  fi
  out=$(cat "$work/$name.err")
}

echo "case: list"
check "--list names four rows" "$(is "${#rows[@]}" 4)"
check "the rows are of the records and handover files, one and three" \
  "$(is "$("$check_py" --list | cut -f1 | sort | uniq -c | awk '{print $1" "$2}' | paste -sd,)" \
    "3 extensions/controller-start-omp-handover.test.ts,1 extensions/controller-start-omp-records.test.ts")"

echo "case: all ran"
report "$work/all.xml" pass pass pass pass
run all-ci true "$check_py" "$work/all.xml"
check "in CI the check passes" "$(is "$status" 0)"
check "it says the four rows ran" "$(contains "$out" "4 of the 4 rows")"
run all-local - "$check_py" "$work/all.xml"
check "outside CI the check passes" "$(is "$status" 0)"

echo "case: one skipped"
report "$work/skip.xml" pass skip pass pass
run skip-ci true "$check_py" "$work/skip.xml"
check "in CI the check fails with status 1" "$(is "$status" 1)"
check "it names the skipped row as skipped" "$(contains "$out" "skipped, so it did not run: ${rows[1]}")"
check "it names no other row" \
  "$(is "$(count "$out" "${rows[0]}"):$(count "$out" "${rows[2]}"):$(count "$out" "${rows[3]}")" 0:0:0)"
check "it names the variable the rows need" "$(contains "$out" "LEGION_E2E_DISPATCH_STACK=1")"
run skip-local - "$check_py" "$work/skip.xml"
check "outside CI the check passes" "$(is "$status" 0)"
check "outside CI it names the skipped row" "$(contains "$out" "skipped, so it did not run: ${rows[1]}")"
check "outside CI it counts three rows that ran" "$(contains "$out" "3 of the 4 rows")"
run skip-empty "" "$check_py" "$work/skip.xml"
check "an empty CI is outside CI" "$(is "$status" 0)"

echo "case: one to do"
report "$work/todo.xml" pass pass pass todo
run todo-ci true "$check_py" "$work/todo.xml"
check "in CI a to-do row fails, named" \
  "$(is "$status:$(contains "$out" "to do, so it did not run: ${rows[3]}")" 1:true)"

echo "case: one absent"
report "$work/absent.xml" absent pass pass pass
run absent-ci true "$check_py" "$work/absent.xml"
check "in CI an absent row fails, named" \
  "$(is "$status:$(contains "$out" "absent from the report, so renamed or removed (write its name into ROWS again): ${rows[0]}")" 1:true)"
run absent-local - "$check_py" "$work/absent.xml"
check "outside CI an absent row fails too" "$(is "$status" 1)"

echo "case: one elsewhere"
report "$work/elsewhere.xml" pass pass elsewhere pass
run elsewhere-ci true "$check_py" "$work/elsewhere.xml"
check "a row's name in another file leaves the row absent" \
  "$(is "$status:$(contains "$out" "absent from the report, so renamed or removed (write its name into ROWS again): ${rows[2]}")" 1:true)"

echo "case: one twice"
report "$work/twice.xml" pass twice pass pass
run twice-ci true "$check_py" "$work/twice.xml"
check "a row written twice fails, named" \
  "$(is "$status:$(contains "$out" "in the report 2 times (passed, passed): ${rows[1]}")" 1:true)"

echo "case: one failed"
report "$work/fail.xml" pass pass fail pass
run fail-local - "$check_py" "$work/fail.xml"
check "outside CI a failed row fails, named" "$(is "$status:$(contains "$out" "failed: ${rows[2]}")" 1:true)"

echo "case: unreadable"
run missing true "$check_py" "$work/no-such.xml"
check "no report exits 2" "$(is "$status:$(contains "$out" "cannot be read")" 2:true)"
printf 'not xml\n' > "$work/garbage.xml"
run garbage true "$check_py" "$work/garbage.xml"
check "a report that is not XML exits 2" "$(is "$status:$(contains "$out" "cannot be read")" 2:true)"
printf '<testsuite name="x"/>\n' > "$work/root.xml"
run root true "$check_py" "$work/root.xml"
check "a root that is not <testsuites> exits 2" "$(is "$status:$(contains "$out" "not Bun's <testsuites>")" 2:true)"

echo "case: usage"
run usage true "$check_py"
check "no argument exits 2" "$(is "$status:$(contains "$out" "usage:")" 2:true)"

# The runner's runfiles: the check at its runfiles path, as $(rlocationpath) names it, and a Bun
# that is never run. The stand-in command copies $REPORT to the --reporter-outfile the runner
# appends, then exits $COMMAND_STATUS.
runfiles=$work/runfiles
mkdir -p "$runfiles/_main/packages/pi-legion/scripts"
cp "$check_py" "$runfiles/_main/packages/pi-legion/scripts/"
: > "$runfiles/bun"
standin='cp "$REPORT" "${1#--reporter-outfile=}"; echo "stand-in ran"; exit "${COMMAND_STATUS:-0}"'
# run_runner <name> <report> <command status> <runner option>...: the runner as the bun_test
# target's args give it, with a test environment of its own.
run_runner() {
  local name=$1 fixture=$2 command_status=$3
  shift 3
  mkdir -p "$work/$name.tmp"
  rm -f "$work/$name.test.xml"
  run "$name" true env TEST_SRCDIR="$runfiles" TEST_TMPDIR="$work/$name.tmp" \
    XML_OUTPUT_FILE="$work/$name.test.xml" REPORT="$fixture" COMMAND_STATUS="$command_status" \
    bash "$runner" bun - . "$@" -- bash -c "$standin"
}

echo "case: runner skipped"
run_runner runner-skip "$work/skip.xml" 0 --junit --check _main/packages/pi-legion/scripts/dispatch-stack-rows-check.py
check "the test fails with the check's status, 1" "$(is "$status" 1)"
check "the command ran" "$(contains "$(cat "$work/runner-skip.stdout")" "stand-in ran")"
check "the runner names the check that failed" \
  "$(contains "$out" "runner.sh: the command passed, and its check $runfiles/_main/packages/pi-legion/scripts/dispatch-stack-rows-check.py failed (status 1) over $work/runner-skip.test.xml")"
check "the check names the skipped row" "$(contains "$out" "skipped, so it did not run: ${rows[1]}")"

echo "case: runner all ran"
run_runner runner-all "$work/all.xml" 0 --junit --check _main/packages/pi-legion/scripts/dispatch-stack-rows-check.py
check "the test passes" "$(is "$status" 0)"
check "the check ran over the report" "$(contains "$out" "4 of the 4 rows")"

echo "case: runner fails"
run_runner runner-fails "$work/skip.xml" 3 --junit --check _main/packages/pi-legion/scripts/dispatch-stack-rows-check.py
check "the test fails with the command's status, 3" "$(is "$status" 3)"
check "the check never ran" "$(is "$(count "$out" "dispatch-stack-rows-check")" 0)"

echo "case: runner refusal"
run_runner runner-nojunit "$work/all.xml" 0 --check _main/packages/pi-legion/scripts/dispatch-stack-rows-check.py
check "--check without --junit exits 2, naming why" \
  "$(is "$status:$(contains "$out" "runner.sh: --check reads the run's JUnit report, so it takes --junit")" 2:true)"
check "the command never ran" "$(is "$(count "$(cat "$work/runner-nojunit.stdout")" "stand-in ran")" 0)"

echo "case: runner plain"
run_runner runner-plain "$work/skip.xml" 0 --junit
check "with no --check a passing command passes, over a report the check would refuse" "$(is "$status" 0)"
check "no check ran" "$(is "$(count "$out" "dispatch-stack-rows-check")" 0)"
check "the report is Bazel's test.xml" "$(is "$(cmp -s "$work/skip.xml" "$work/runner-plain.test.xml" && echo same)" same)"

echo
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ] || exit 1
echo "PASS: dispatch-stack-rows-check.py and bazel/bun/runner.sh --check"

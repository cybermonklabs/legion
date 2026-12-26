#!/usr/bin/env bash
set -euo pipefail

say() { printf 'database-skips-check: %s\n' "$*" >&2; }

required_parents=''
if [[ ${1:-} == --required-parents ]]; then
  [[ $# -ge 4 && -n $2 && $3 == -- ]] || {
    say "usage: database-skips-check.sh [--required-parents <declaration> --] <test log> <test arguments>..."
    exit 2
  }
  required_parents=$2
  shift 3
fi

log=${1:?usage: database-skips-check.sh <test log> <test arguments>...}
shift
if [[ ${GO_TEST_WRAP_TESTV:-} != 1 ]]; then
  if [[ -n $required_parents ]]; then
    say "required-parents: GO_TEST_WRAP_TESTV is not 1, so required parents cannot be judged"
    exit 2
  fi
  if [[ -n ${CI:-} ]]; then
    say "GO_TEST_WRAP_TESTV is not 1, so the log holds no test's events and no skip can be counted; CI runs bazel test with --config=ci, which sets it"
    exit 2
  fi
  say "GO_TEST_WRAP_TESTV is not 1 outside CI, so no skip is counted; run with --config=ci to count them"
  exit 0
fi
[[ -f $log ]] || {
  say "no test log at $log"
  exit 2
}
label=${TEST_TARGET:?Bazel sets TEST_TARGET to the label it tests}
label=${label#@@}
label=${label#@}
package=${label#//}
package=${package%%:*}
case $package in
  packages/envoy/?*) package=${package#packages/envoy/} ;;
  *)
    say "$label is not a target under packages/envoy"
    exit 2
    ;;
esac

if [[ -n $required_parents && -n ${TESTBRIDGE_TEST_ONLY:-} ]]; then
  say "required-parents: TESTBRIDGE_TEST_ONLY narrows the declared parents"
  exit 1
fi
test_arguments=("$@")

run='' run_set='' skip='' skip_set=''
while [[ $# -gt 0 ]]; do
  case $1 in
    -test.run | --test.run)
      if [[ -n $required_parents && ( $# -lt 2 || -n $run_set ) ]]; then
        say "required-parents: require exactly one -test.run flag with its anchored parent union"
        exit 1
      fi
      [[ $# -lt 2 ]] || { run=$2 run_set=1 && shift; }
      ;;
    -test.run=* | --test.run=*)
      if [[ -n $required_parents && -n $run_set ]]; then
        say "required-parents: duplicate -test.run flags"
        exit 1
      fi
      run=${1#*=} run_set=1
      ;;
    -test.skip | --test.skip | -test.skip=* | --test.skip=*)
      if [[ -n $required_parents ]]; then
        say "required-parents: $1 can skip a declared parent or descendant"
        exit 1
      fi
      case $1 in
        *=*) skip=${1#*=} skip_set=1 ;;
        *) [[ $# -lt 2 ]] || { skip=$2 skip_set=1 && shift; } ;;
      esac
      ;;
  esac
  shift
done
selection=()
[[ -z $run_set ]] || selection+=("-run=$run")
[[ -z $skip_set ]] || selection+=("-skip=$skip")
if [[ -n ${GO_TEST_SHARD_TESTS:-} ]]; then
  selection+=(--shard "$GO_TEST_SHARD_TESTS" "${GO_TEST_DECLARED_TESTS:?wrapper.sh --shard exports GO_TEST_DECLARED_TESTS beside GO_TEST_SHARD_TESTS}")
fi

import="github.com/sjawhar/envoy/$package"
test2json="${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}/_main/bazel/go/test2json"
[[ -x $test2json ]] || {
  say "no test2json at $test2json: the check's target holds //bazel/go:test2json in its data"
  exit 2
}
events=$(mktemp)
trap 'rm -f "$events" "$events.selected"' EXIT
"$test2json" -p "$import" <"$log" >"$events"
if [[ -n ${LEGION_GO_SHARD_FILTER:-} ]]; then
  jq -r --arg package "$import" 'select(.Package == $package and .Action == "run" and .Test != null) | .Test | split("/")[0]' "$events" >"$events.selected"
  selection=(--selected "$events.selected")
fi
echo "database-skips-check: //packages/envoy/$package:${label##*:}"
"$TEST_SRCDIR/_main/packages/envoy/scripts/database-skips.sh" --report "$events" "${selection[@]}" --package "$import"
if [[ -z $required_parents ]]; then
  exit 0
fi
python3 - "$required_parents" "$events" "$import" "$label" "${test_arguments[@]}" <<'PY'
import json
from pathlib import Path
import re
import sys

declaration, report, package, label, *arguments = sys.argv[1:]


def refuse(message):
    print(f"required-parents: {label}: {message}", file=sys.stderr)
    sys.exit(1)


def go_name(name):
    return isinstance(name, str) and name != "TestMain" and re.fullmatch(r"(?:Test|Fuzz|Example)[A-Za-z0-9_]*", name) is not None


try:
    parents = json.loads(Path(declaration).read_text())
except (OSError, UnicodeError, ValueError) as error:
    refuse(f"cannot read parent declaration: {error}")
if not isinstance(parents, list) or not parents or not all(go_name(name) for name in parents):
    refuse("the declaration must be a nonempty JSON array of exact top-level Go names")
if len(set(parents)) != len(parents):
    refuse("the declaration repeats a parent")
required = set(parents)
selected = None
index = 0
boolean_flags = {"short", "failfast", "v", "artifacts", "paniconexit0", "fullpath", "benchmem", "fuzzworker"}
while index < len(arguments):
    argument = arguments[index]
    if argument in ("--", "-") or not argument.startswith("-"):
        break
    flag, equals, value = argument.partition("=")
    if flag in ("-test.run", "--test.run"):
        if not equals:
            index += 1
            if index == len(arguments):
                refuse("-test.run has no value")
            value = arguments[index]
        if selected is not None:
            refuse("duplicate -test.run flags")
        selected = value
    elif not equals and flag.lstrip("-").removeprefix("test.") not in boolean_flags:
        index += 1
    index += 1
if not selected or not selected.startswith("^(") or not selected.endswith(")$"):
    refuse("selection must be the declared anchored parent union ^(Name|Name|...)$")
names = selected[2:-2].split("|")
if not all(go_name(name) for name in names) or set(names) != required:
    refuse("selection differs from the declared parent union")

states = {}
active_descendants = {}
started = False
completed = False
actions = {"start", "run", "pause", "cont", "pass", "fail", "skip", "output", "attr", "artifacts"}


def ancestors(name):
    parts = name.split("/")
    return ["/".join(parts[:index]) for index in range(1, len(parts))]


try:
    with open(report) as stream:
        for line_number, line in enumerate(stream, 1):
            try:
                event = json.loads(line)
            except ValueError:
                refuse(f"malformed JSON event at line {line_number}")
            if not isinstance(event, dict) or event.get("Package") != package or not isinstance(event.get("Action"), str) or event["Action"] not in actions:
                refuse(f"malformed or unexpected package event at line {line_number}")
            action = event["Action"]
            if completed:
                refuse(f"event after package completion at line {line_number}")
            name = event.get("Test")
            if "Test" in event and (not isinstance(name, str) or not name or any(character.isspace() for character in name)):
                refuse(f"malformed test name at line {line_number}")
            if name and name.split("/", 1)[0] not in required:
                refuse(f"unexpected parent in {name}")
            if action == "start":
                if started or name:
                    refuse(f"duplicate or named package start at line {line_number}")
                started = True
                continue
            if not started:
                refuse(f"event before package start at line {line_number}")
            if action == "output":
                if not isinstance(event.get("Output"), str):
                    refuse(f"malformed output at line {line_number}")
                if name and name not in states:
                    refuse(f"output for {name} without RUN")
                continue
            if not name:
                if action != "pass":
                    refuse(f"package did not pass: {action}")
                completed = True
                continue
            if action == "run":
                if name in states:
                    refuse(f"duplicate RUN for {name}")
                for ancestor in ancestors(name):
                    if ancestor not in states and "/" in ancestor:
                        continue
                    if states.get(ancestor) not in ("running", "paused"):
                        refuse(f"RUN for {name} without active ancestor {ancestor}")
                    active_descendants[ancestor] = active_descendants.get(ancestor, 0) + 1
                states[name] = "running"
            elif action in ("pause", "cont"):
                expected = "running" if action == "pause" else "paused"
                if states.get(name) != expected:
                    refuse(f"{action} for {name} without {expected} RUN")
                states[name] = "paused" if action == "pause" else "running"
            elif action in ("pass", "skip", "fail"):
                if states.get(name) not in ("running", "paused"):
                    refuse(f"terminal for {name} without exactly one active RUN")
                if active_descendants.get(name, 0):
                    refuse(f"{name} ended with an unfinished descendant")
                if action == "fail" or (action == "skip" and "/" in name):
                    refuse(f"started test {name} ended with {action}")
                states[name] = "ended"
                for ancestor in ancestors(name):
                    if ancestor in states:
                        active_descendants[ancestor] -= 1
            elif states.get(name) not in ("running", "paused"):
                refuse(f"{action} for {name} without active RUN")
except (OSError, UnicodeError) as error:
    refuse(f"cannot read test events: {error}")

if not completed:
    refuse("missing successful package terminal")
for parent in parents:
    if states.get(parent) != "ended":
        refuse(f"required parent {parent} has no complete RUN and successful terminal")
unfinished = [name for name, state in states.items() if state != "ended"]
if unfinished:
    refuse("started tests missing a terminal: " + ", ".join(unfinished))
print(f"required-parents: {label}: all {len(parents)} required parents and {len(states) - len(parents)} started descendants completed")
PY

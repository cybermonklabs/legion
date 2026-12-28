#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 <<'TXT'
usage: tools/inventory/collect.sh --out <directory> [--test-arg <arg>]... [--run-id <name>]
                                  [--role reference|under-test|decision|control]
                                  [--rules <saved query answer>] <public test label>...
TXT
  exit 64
}

out=''
rules=''
run_id=''
role=under-test
test_args=()
labels=()
# The one-word `--flag=value` forms are needed after `--script`: the build Job runner consumes the
# rest of that line and refuses any word there that is one of its own options, `--out` among them.
while (( $# > 0 )); do
  case $1 in
    --out) [[ $# -ge 2 && -n $2 ]] || usage; out=$2; shift 2 ;;
    --rules) [[ $# -ge 2 && -n $2 ]] || usage; rules=$2; shift 2 ;;
    --run-id) [[ $# -ge 2 && -n $2 ]] || usage; run_id=$2; shift 2 ;;
    --role) [[ $# -ge 2 && -n $2 ]] || usage; role=$2; shift 2 ;;
    --test-arg) [[ $# -ge 2 ]] || usage; test_args+=("$2"); shift 2 ;;
    --out=?*) out=${1#*=}; shift ;;
    --rules=?*) rules=${1#*=}; shift ;;
    --run-id=?*) run_id=${1#*=}; shift ;;
    --role=?*) role=${1#*=}; shift ;;
    --test-arg=*) test_args+=("${1#*=}"); shift ;;
    --) shift; labels+=("$@"); break ;;
    -*) usage ;;
    *) labels+=("$1"); shift ;;
  esac
done
[[ -n $out ]] || usage
(( ${#labels[@]} > 0 )) || usage
case $role in
  reference | under-test | decision | control) ;;
  *) echo "collect.sh: --role takes reference, under-test, decision or control, not $role" >&2; exit 64 ;;
esac

named=()
for label in "${labels[@]}"; do
  [[ $label == //* ]] || usage
  [[ $label == *:* ]] || label=$label:${label##*/}
  named+=("$label")
done
labels=("${named[@]}")

mkdir -p "$out"
out=$(cd "$out" && pwd)
if [[ -n $rules ]]; then
  [[ -f $rules ]] || { echo "collect.sh: no saved query answer at $rules" >&2; exit 64; }
  rules=$(cd "$(dirname "$rules")" && pwd)/$(basename "$rules")
fi

collector=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "$collector/../.."

bazel=${BAZEL:-bazel}
if [[ $bazel == */* && $bazel != /* ]]; then
  bazel=$PWD/$bazel
fi
export BAZEL=$bazel
export PYTHONPATH=$PWD/bazel:$PWD/tools${PYTHONPATH:+:$PYTHONPATH}
export PYTHONDONTWRITEBYTECODE=1

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT

unknown=$out/unknown.txt
: > "$unknown"
: > "$scratch/labels"
mkdir -p "$out/testlogs" "$out/lists" "$out/shard-lists" "$out/run-lists"

note() { printf '%s\n' "$*" >> "$unknown"; }

# A -test.run or -test.skip given here does not narrow the target's own filter: Go's flag parsing
# takes the last value of a flag, so the run executes tests the public target leaves out
# (measured: `-test.skip=^TestA$ -test.skip=^TestB$` runs TestA). Bun's `-t` and
# `--test-name-pattern` leave tests out by name too. Such a run is no reference, and the reader
# of this evidence is told so here as well as by the options the run's own events record.
for argument in "${test_args[@]}"; do
  case $argument in
    -test.run* | --test.run* | -test.skip* | --test.skip* | --test_filter=*)
      note "the test argument $argument replaces the target's own filter, so this run executed another set of tests than the public target does: it is no reference" ;;
    -t | -t=* | --test-name-pattern*)
      note "the test argument $argument leaves Bun tests out by name, so this run executed another set of tests than the public target does: it is no reference" ;;
  esac
done

noted() {
  local line
  while IFS= read -r line; do
    [[ -z $line ]] || note "$line"
  done < "$1"
}

mangle() { printf '%s' "$1" | tr -c 'A-Za-z0-9._-' '_'; }

remember() { printf '%s\t%s\n' "$(mangle "$1")" "$1" >> "$scratch/labels"; }

read -r -d '' READ_PLAN <<'PY' || true
import json
import os
import re
import sys
import zipfile

from bazel_patterns import RuleGraph, path_of
from inventory.routes import env_of, route

MAKE_VARIABLE = re.compile(r"\$\((rootpath|rlocationpath) (//[^\s)]+|:[^\s)]+)\)")
GO_RUNNERS = ("go", "go+bun")


def mangle(label):
    return re.sub(r"[^A-Za-z0-9._-]", "_", label)


def expanded(label, value):
    """The value with each $(rootpath) and $(rlocationpath) of the graph read as the path the
    inner sees from its runfiles tree, which Bazel expands for a real run and a saved answer
    keeps unexpanded."""
    def one(match):
        kind, target = match.groups()
        if target.startswith(":"):
            target = label.partition(":")[0] + target
        path = path_of(target)
        if path is None:
            return match.group(0)
        return path if kind == "rootpath" else f"_main/{path}"
    return MAKE_VARIABLE.sub(one, value)


def output_path(graph, label):
    """The executable of a Go rule under bazel-bin. A rule's own executable carries the rule's
    label, so it is in no `ruleOutput`; rules_go lays it out as `<package>/<name>_/<name>`, which
    `cquery --output=files` confirms."""
    files = [child for child in graph.dependents.get(label, ()) if child not in graph.rules]
    package, _, name = label.removeprefix("//").partition(":")
    for child in files:
        path = path_of(child)
        if path and path.rsplit("/", 1)[-1] == name:
            return path
    if len(files) == 1:
        return path_of(files[0])
    return f"{package}/{name}_/{name}" if package and name else None


def write(job, name, text):
    with open(os.path.join(job, name), "w") as handle:
        handle.write(text)


def listing_environment(graph, label, problems):
    try:
        chain = route(graph, label)
    except (ValueError, KeyError) as error:
        problems.append(f"{label}: {error}, so its listing runs with the public target's environment alone")
        chain = [label]
    environment = {}
    for rule in chain:
        try:
            environment.update(env_of(graph, rule))
        except ValueError as error:
            problems.append(f"{label}: {error}")
    return environment


def jobs(plan_path, rules_path, directory, requests_path, binaries_path, binary_labels):
    problems = []
    with open(plan_path) as handle:
        plan = json.load(handle)
    graph = RuleGraph.load(saved=rules_path)
    with open(requests_path, "w") as requests:
        for entry in plan.get("targets", []):
            if entry.get("runner") not in GO_RUNNERS:
                continue
            label = entry["label"]
            variant = entry.get("variant")
            if variant:
                requests.write(json.dumps(variant, sort_keys=True) + "\n")
            else:
                problems.append(f"{label}: the plan holds no Go variant of it, so no case was asked of the census")
            binary = entry.get("binary")
            inner = output_path(graph, binary) if binary else None
            if inner is None:
                problems.append(f"{label}: the graph names no executable of its test binary {binary}, so its tests could not be listed")
                continue
            if label not in graph.rules:
                problems.append(f"{label}: the graph holds no such rule, so its tests could not be listed")
                continue
            job = os.path.join(directory, mangle(label))
            os.makedirs(job, exist_ok=True)
            write(job, "label", label)
            write(job, "workdir", f"{path_of(label)}.runfiles/_main")
            write(job, "inner", inner)
            write(job, "shards", str((variant or {}).get("Shards", 1)))
            write(job, "shard", str((variant or {}).get("Shard", 0)))
            with open(os.path.join(job, "env"), "wb") as handle:
                for key, value in sorted(listing_environment(graph, label, problems).items()):
                    handle.write(f"{key}={expanded(label, value)}\0".encode())
    with open(binaries_path, "w") as handle:
        for label in binary_labels:
            handle.write(f"{label}\t{output_path(graph, label) or ''}\n")
    return problems


def bun(plan_path, destination):
    problems = []
    with open(plan_path) as handle:
        plan = json.load(handle)
    files = sorted({
        path
        for entry in plan.get("targets", [])
        for path in (entry.get("bun") or {}).get("files", [])
    })
    rows = {}
    if files:
        try:
            from inventory.bun_sources import parse_sources, typescript_compiler
            sources = {}
            for path in files:
                with open(path) as handle:
                    sources[path] = [path, handle.read()]
            rows = parse_sources(sources, typescript_compiler())
        except Exception as error:
            problems.append(f"the Bun rows of {', '.join(files)} could not be read: {type(error).__name__}: {error}")
            rows = {}
    with open(destination, "w") as handle:
        json.dump(rows, handle, sort_keys=True, indent=2)
        handle.write("\n")
    return problems


def member(archive_path, name, destination):
    try:
        with zipfile.ZipFile(archive_path) as archive:
            if name not in archive.namelist():
                return []
            held = archive.read(name)
    except (OSError, ValueError, zipfile.BadZipFile) as error:
        return [f"{archive_path}: the lists the run left could not be read: {type(error).__name__}: {error}"]
    with open(destination, "wb") as handle:
        handle.write(held)
    return []


def invocation(bep_path, destination):
    """The run its own events name, left beside the reports so a reader can tie the two
    together: a report is matched by the path the run wrote it to, and another run's tree, laid
    out the same way, matches as well."""
    found = ""
    with open(bep_path) as handle:
        for line in handle:
            if not line.strip():
                continue
            event = json.loads(line)
            if "started" in (event.get("id") or {}):
                found = event.get("started", {}).get("uuid") or found
    if not found:
        return [f"{bep_path}: the build event file names no invocation, so the reports it "
                "gathered name no run"]
    with open(destination, "w") as handle:
        handle.write(found + "\n")
    return []


def summary(inventory_path):
    with open(inventory_path) as handle:
        inventory = json.load(handle)
    for entry in inventory.get("targets", []):
        print(f"{entry['label']}\t{len(entry.get('tests', []))}")
    return []


def run(arguments):
    step = arguments[0]
    if step == "jobs":
        return jobs(*arguments[1:6], arguments[6:])
    if step == "bun":
        return bun(*arguments[1:3])
    if step == "member":
        return member(*arguments[1:4])
    if step == "invocation":
        return invocation(*arguments[1:3])
    if step == "summary":
        return summary(arguments[1])
    raise ValueError(f"no step {step}")


try:
    reported = run(sys.argv[1:])
except Exception as error:
    reported = [f"collect.sh {sys.argv[1]}: {type(error).__name__}: {error}"]
for problem in reported:
    print(problem, file=sys.stderr)
raise SystemExit(2 if reported else 0)
PY

read_plan() {
  local status=0
  python3 -c "$READ_PLAN" "$@" 2> "$scratch/reported" || status=$?
  noted "$scratch/reported"
  return "$status"
}

plan=$out/plan.json
rules_file=$out/rules.jsonl
if [[ -n $rules && $rules != "$rules_file" ]]; then
  # The commit the answer is of goes with it, and that of an answer an earlier gather left here
  # goes away. Without one cli.py plan calls the plan UNKNOWN.
  rm -f -- "$rules_file.commit"
  cp -- "$rules" "$rules_file"
  [[ ! -f $rules.commit ]] || cp -- "$rules.commit" "$rules_file.commit"
fi
plan_status=0
target_args=()
for label in "${labels[@]}"; do target_args+=(--target "$label"); done

run_flags=(--config=ci --nocache_test_results)
for argument in "${test_args[@]}"; do
  run_flags+=("--test_arg=$argument")
done

# The one case of a report Bazel writes itself is named after the file Bazel ran. A rule declares
# that file in its implementation, so no `bazel query` holds it: the configured graph is asked for
# it here, with the flags of the run it serves, since another configuration can build another
# file. The query goes in batches that a refusal splits, and each target it leaves unanswered is
# named in unknown.txt by the gatherer itself.
executables=$out/executables.tsv
executables_args=(--out "$executables" --unknown "$unknown" --log "$out/bazel-cquery.log")
for flag in "${run_flags[@]}"; do executables_args+=(--flag "$flag"); done
executables_status=0
"$collector/executables.sh" "${executables_args[@]}" "${labels[@]}" \
  >> "$out/bazel-cquery.log" 2>&1 || executables_status=$?
if (( executables_status != 0 && executables_status != 2 )); then
  note "tools/inventory/executables.sh exited $executables_status, as $out/bazel-cquery.log says: nothing asked the configured graph for the file Bazel runs"
fi
if [[ -s $executables ]]; then
  target_args+=(--executables "$executables")
else
  rm -f "$executables"
  note "bazel cquery of the test executables failed, as $out/bazel-cquery.log says: it names the file Bazel runs for no target of this run, and each target whose report Bazel writes is UNKNOWN"
fi
python3 tools/inventory/cli.py plan --rules "$rules_file" --out "$plan" "${target_args[@]}" || plan_status=$?
if [[ ! -f $plan ]]; then
  echo "collect.sh: cli.py plan exited $plan_status and wrote no plan, so the run gathered nothing" >&2
  exit 2
fi
if (( plan_status != 0 )); then
  note "cli.py plan exited $plan_status: the plan names what it could not read"
fi

bep=$out/bep.json
test_status=0
if "$bazel" test "${run_flags[@]}" \
  "--build_event_json_file=$bep" --nobuild_event_json_file_path_conversion \
  "${labels[@]}" 2>&1 | tee "$out/bazel-test.log"; then
  test_status=0
else
  test_status=${PIPESTATUS[0]}
fi
case $test_status in
  0 | 3) ;;
  *) note "bazel test exited $test_status: the run did not finish, so its evidence is partial" ;;
esac

testlogs=''
if ! testlogs=$("$bazel" info --config=ci bazel-testlogs 2>> "$out/bazel-test.log"); then
  note "bazel info bazel-testlogs failed: no report of the run could be read"
  testlogs=''
fi
bin=''
if ! bin=$("$bazel" info --config=ci bazel-bin 2>> "$out/bazel-test.log"); then
  note "bazel info bazel-bin failed: no test binary and no scanner could be run"
  bin=''
fi

copy_reports() {
  local label=$1 package=$2 name=$3 source report relative found=0
  source=$testlogs/$package/$name
  if [[ -z $testlogs || ! -d $source ]]; then
    note "$label: the run left no test report under $testlogs/$package/$name"
    return
  fi
  # An attempt before the last leaves its report as test_attempts/attempt_<n>.xml, and the
  # observations read every attempt the run's events name.
  while IFS= read -r report; do
    relative=${report#"$testlogs/"}
    mkdir -p "$out/testlogs/$(dirname "$relative")"
    cp -- "$report" "$out/testlogs/$relative"
    found=1
  done < <(find "$source" -type f \( -name test.xml -o -name 'attempt_*.xml' \) | LC_ALL=C sort)
  if (( found == 0 )); then
    note "$label: the run left no test.xml under $source"
  fi
}

copy_run_lists() {
  local mangled=$2 package=$3 name=$4 source item destination
  source=$testlogs/$package/$name/test.outputs
  [[ -n $testlogs ]] || return 0
  for item in declared-tests.txt shard-tests.txt; do
    destination=$out/run-lists/$mangled.txt
    [[ $item == declared-tests.txt ]] || destination=$out/run-lists/$mangled.shard.txt
    if [[ -f $source/outputs.zip ]]; then
      read_plan member "$source/outputs.zip" "$item" "$destination" || true
    elif [[ -f $source/$item ]]; then
      cp -- "$source/$item" "$destination"
    fi
  done
}

for label in "${labels[@]}"; do
  remember "$label"
  package=${label#//}
  package=${package%%:*}
  name=${label##*:}
  copy_reports "$label" "$package" "$name"
  copy_run_lists "$label" "$(mangle "$label")" "$package" "$name"
done

read_plan invocation "$bep" "$out/testlogs/INVOCATION" || true

requests=$out/requests.jsonl
: > "$requests"
binaries=$scratch/binaries
census_label=//tools/inventory/go-census:census
cases_label=//tools/inventory/cases:cases
printf '%s\t\n%s\t\n' "$census_label" "$cases_label" > "$binaries"
read_plan jobs "$plan" "$rules_file" "$scratch/jobs" "$requests" "$binaries" \
  "$census_label" "$cases_label" || true

list_tests() {
  local label=$1 destination=$2 work=$3 inner=$4
  shift 4
  local race=${GORACE:+$GORACE }atexit_sleep_ms=0
  if (
    cd "$work" || exit 1
    exec env -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX \
      TEST_TMPDIR="$scratch/tmp" TEST_SRCDIR="$work/.." RUNFILES_DIR="$work/.." \
      "$@" GO_TEST_WRAP=0 GORACE="$race" \
      "$inner" -test.list '^(Test|Fuzz|Example)'
  ) > "$destination" 2> "$scratch/list-error"; then
    return 0
  fi
  rm -f "$destination"
  note "$label: -test.list failed, so its tests could not be named: $(tr '\n' ' ' < "$scratch/list-error")"
  return 1
}

mkdir -p "$scratch/tmp"
if [[ -d $scratch/jobs ]]; then
  while IFS= read -r job; do
    mangled=$(basename "$job")
    label=$(cat "$job/label")
    remember "$label"
    work=$bin/$(cat "$job/workdir")
    inner=$work/$(cat "$job/inner")
    shards=$(cat "$job/shards")
    shard=$(cat "$job/shard")
    mapfile -d '' -t job_env < "$job/env"
    if [[ -z $bin || ! -x $inner ]]; then
      note "$label: no test binary at $inner, so its tests could not be listed"
      continue
    fi
    list_tests "$label" "$out/lists/$mangled.txt" "$work" "$inner" "${job_env[@]}" || true
    if (( shards >= 2 )); then
      list_tests "$label as shard $shard of $shards" "$out/shard-lists/$mangled.txt" "$work" "$inner" \
        "${job_env[@]}" TEST_TOTAL_SHARDS="$shards" TEST_SHARD_INDEX="$shard" \
        TEST_SHARD_STATUS_FILE="$scratch/tmp/shard-status" || true
    fi
  done < <(find "$scratch/jobs" -mindepth 1 -maxdepth 1 -type d | LC_ALL=C sort)
fi

if ! "$bazel" build --config=ci "$census_label" "$cases_label" > "$out/bazel-build.log" 2>&1; then
  note "bazel build $census_label $cases_label failed, as $out/bazel-build.log says: a scan of the sources may be absent"
fi

scan() {
  local label=$1 destination=$2 relative binary
  relative=$(awk -F'\t' -v label="$label" '$1 == label {print $2}' "$binaries")
  if [[ -z $bin || -z $relative ]]; then
    note "$label: the graph names no executable of it, so it scanned nothing"
    return
  fi
  binary=$bin/$relative
  if [[ ! -x $binary ]]; then
    note "$label: no binary at $binary, so it scanned nothing"
    return
  fi
  if ! "$binary" < "$requests" > "$destination" 2> "$scratch/scan-error"; then
    rm -f "$destination"
    note "$label: the scan failed: $(tr '\n' ' ' < "$scratch/scan-error")"
  fi
}

scan "$census_label" "$out/census.jsonl"
scan "$cases_label" "$out/cases.jsonl"
read_plan bun "$plan" "$out/bun-rows.json" || true

LC_ALL=C sort -u -o "$out/labels.tsv" "$scratch/labels"

commit=''
if ! commit=$(git rev-parse HEAD 2> /dev/null); then
  commit=''
  note "git names no commit of this tree, so the inventory records none"
fi

build_args=(
  build
  --plan "$plan"
  --census "$out/census.jsonl"
  --cases "$out/cases.jsonl"
  --bun-rows "$out/bun-rows.json"
  --lists "$out/lists"
  --shard-lists "$out/shard-lists"
  --run-lists "$out/run-lists"
  --labels "$out/labels.tsv"
  --testlogs "$out/testlogs"
  --bep "$bep"
  --skips packages/envoy/scripts/database-skips.sh
  --hand tools/inventory/unreported-cases.tsv
  --unreadable "$unknown"
  --out "$out/inventory.json"
)
[[ -z $commit ]] || build_args+=(--commit "$commit")
build_status=0
python3 tools/inventory/cli.py "${build_args[@]}" || build_status=$?

configuration="bazel test --config=ci --nocache_test_results"
for argument in "${test_args[@]}"; do
  configuration+=" --test_arg=$argument"
done
observe_args=(
  observe
  --plan "$plan"
  --bep "$bep"
  --testlogs "$out/testlogs"
  --commit "$commit"
  --configuration "$configuration"
  --role "$role"
  --unreadable "$unknown"
  --out "$out/observations.json"
)
[[ -z $run_id ]] || observe_args+=(--run-id "$run_id")
observe_status=0
python3 tools/inventory/cli.py "${observe_args[@]}" || observe_status=$?

: > "$scratch/summary"
if [[ -f $out/inventory.json ]]; then
  # Both saved documents have read $unknown by this point, so this step reports its own failure
  # and adds nothing there: an item appended now would reach neither document, and the exit code
  # covers it through the test count below.
  python3 -c "$READ_PLAN" summary "$out/inventory.json" > "$scratch/summary" \
    || : > "$scratch/summary"
fi
tests=$(awk -F'\t' '{total += $2} END {print total + 0}' "$scratch/summary")

echo "collect.sh: the tests the inventory holds for each label:"
while IFS=$'\t' read -r label count; do
  printf '  %s\t%s\n' "$label" "$count"
done < "$scratch/summary"
if [[ -s $unknown ]]; then
  echo "collect.sh: unknown, from $unknown:"
  cat "$unknown"
else
  echo "collect.sh: nothing is unknown"
fi

status=0
if (( tests == 0 )); then
  echo "collect.sh: the run gathered nothing: the inventory holds no test, so no check of it can pass" >&2
  status=2
fi
if (( build_status == 2 )); then
  echo "collect.sh: cli.py build reported UNKNOWN, as $out/inventory.json names" >&2
  status=2
fi
if (( observe_status == 2 )); then
  echo "collect.sh: cli.py observe reported UNKNOWN, as $out/observations.json names" >&2
  status=2
fi
if [[ -s $unknown ]] && (( status == 0 )); then
  echo "collect.sh: the run left items unknown, named in $unknown" >&2
  status=2
fi
if (( status == 0 )) && { (( build_status != 0 )) || (( observe_status != 0 )); }; then
  status=1
  echo "collect.sh: cli.py build exited $build_status and cli.py observe exited $observe_status" >&2
fi
exit "$status"

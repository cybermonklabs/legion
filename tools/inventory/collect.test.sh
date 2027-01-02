#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
source_root=$(cd "$script_dir/../.." && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$source_root/bazel/sh/test-lib.sh"

work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/inventory-collect.XXXXXX")
trap 'rm -rf "$work"' EXIT

root=$work/repo
stubs=$work/bin
export STUB_BIN=$work/bazel-bin
export STUB_TESTLOGS=$work/testlogs
export STUB_BAZEL_LOG=$work/bazel-command.log
export STUB_INNER_LOG=$work/inner.log
export STUB_CLI_LOG=$work/cli.log
mkdir -p "$root/tools/inventory" "$root/bazel/casecap" "$stubs" "$STUB_BIN"

cp "$script_dir/collect.sh" "$root/tools/inventory/collect.sh"
cp "$script_dir/executables.sh" "$root/tools/inventory/executables.sh"
cp "$source_root/bazel/bazel_patterns.py" "$root/bazel/bazel_patterns.py"
cp "$source_root/bazel/ratchet_moves.py" "$root/bazel/ratchet_moves.py"
cp "$source_root/bazel/casecap/graph.py" "$root/bazel/casecap/graph.py"
git -C "$root" init -q
git -C "$root" -c user.email=inventory@example.invalid -c user.name=inventory \
  commit -q --allow-empty -m fixture

rule() {
  python3 -c '
import json, sys
name, kind = sys.argv[1], sys.argv[2]
attrs, outputs = [], []
for word in sys.argv[3:]:
    key, _, value = word.partition("=")
    if key == "out":
        outputs.append(value)
    elif key == "env":
        pairs = [pair.split(":", 1) for pair in value.split(",")]
        attrs.append({"name": "env", "type": "STRING_DICT",
                      "stringDictValue": [{"key": k, "value": v} for k, v in pairs]})
    elif key == "test" or key == "service":
        attrs.append({"name": key, "type": "LABEL", "stringValue": value})
    else:
        attrs.append({"name": key, "type": "STRING_LIST", "stringListValue": value.split(",")})
print(json.dumps({"type": "RULE", "rule": {
    "name": name, "ruleClass": kind, "attribute": attrs, "ruleOutput": outputs}}))
' "$@"
}

# A real `bazel query` answer gives a Go rule's own executable no ruleOutput: the file carries the
# rule's label, and rules_go lays it out as <package>/<name>_/<name>. The fixture says the same, so
# a reader that depends on an invented output entry fails here as it does on the build service.
{
  rule //demo:alpha_test sh_test env=DEMO_ENV:from-graph,LEGION_SOURCE:'$(rootpath //demo:alpha.txt)'
  rule //demo:alpha_test_inner go_test_binary
  rule //demo:beta_test timed_service_test service=//demo:beta_test_service
  rule //demo:beta_test_service service_test_binary test=//demo:beta_test_run env=DEMO_SHARDED:yes
  rule //demo:beta_test_run sh_binary
  rule //demo:beta_test_inner go_test_binary
  rule //bazel/casecap/census:census go_binary
  rule //tools/inventory/cases:cases go_binary
} > "$root/rules.jsonl"
echo stub-commit > "$root/rules.jsonl.commit"

cat > "$stubs/bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$STUB_BAZEL_LOG"
command=$1
shift
case $command in
  info)
    case ${*: -1} in
      bazel-testlogs) printf '%s\n' "$STUB_TESTLOGS" ;;
      bazel-bin) printf '%s\n' "$STUB_BIN" ;;
      *) echo "stub bazel: no info key ${*: -1}" >&2; exit 1 ;;
    esac
    ;;
  build) ;;
  cquery)
    # The configured graph's answer: one `<label>\t<file Bazel runs>` a line, which for these
    # rules is the target's own path. The fault `cquery-fails` answers as a refused query does,
    # and `cquery-batch-fails` refuses every batch that holds //demo:beta_test, as Bazel refuses
    # a batch it runs out of heap on: the gatherer must split the batch and keep the rest.
    [ "$STUB_FAULT" != cquery-fails ] || { echo "stub bazel: the cquery is refused" >&2; exit 2; }
    for argument in "$@"; do
      case $argument in
        --query_file=*)
          if [ "$STUB_FAULT" = cquery-batch-fails ] && grep -q beta_test "${argument#*=}"; then
            echo "stub bazel: java.lang.OutOfMemoryError: Java heap space" >&2
            exit 33
          fi
          python3 - "${argument#*=}" <<'PY'
import re
import sys

for label in re.findall(r"//[^\s()]+", open(sys.argv[1]).read()):
    package, _, name = label[2:].partition(":")
    print(f"{label}\t{package}/{name}")
PY
          ;;
      esac
    done
    ;;
  test)
    labels=()
    for argument in "$@"; do
      case $argument in
        --build_event_json_file=*) printf '{"id":{"started":{}},"started":{"uuid":"stub-invocation"}}\n' > "${argument#*=}" ;;
        --*) ;;
        *) labels+=("$argument") ;;
      esac
    done
    for label in "${labels[@]}"; do
      package=${label#//}
      package=${package%%:*}
      name=${label##*:}
      directory=$STUB_TESTLOGS/$package/$name
      [ "$STUB_FAULT" != nothing ] || continue
      [ "$STUB_FAULT$label" != "missing-report//demo:beta_test" ] || continue
      mkdir -p "$directory/test.outputs"
      printf '<testsuites><testsuite name="%s"/></testsuites>\n' "$label" > "$directory/test.xml"
      case $name in
        alpha_test)
          printf 'TestOne\nTestTwo\n' > "$directory/test.outputs/declared-tests.txt"
          ;;
        beta_test)
          python3 - "$directory/test.outputs/outputs.zip" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w") as archive:
    archive.writestr("declared-tests.txt", "TestOne\nTestTwo\n")
    archive.writestr("shard-tests.txt", "TestOne\n")
PY
          ;;
      esac
    done
    ;;
  query) echo "stub bazel: the collector asked a query though it was given saved rules" >&2; exit 1 ;;
  *) echo "stub bazel: unexpected command $command" >&2; exit 1 ;;
esac
STUB
chmod +x "$stubs/bazel"

inner() {
  local path=$1 failing=$2
  mkdir -p "$(dirname "$path")"
  cat > "$path" <<STUB
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "\$PWD \$* GO_TEST_WRAP=\${GO_TEST_WRAP-unset} GORACE=\${GORACE-unset} shards=\${TEST_TOTAL_SHARDS-unset} index=\${TEST_SHARD_INDEX-unset} DEMO_ENV=\${DEMO_ENV-unset} DEMO_SHARDED=\${DEMO_SHARDED-unset} LEGION_SOURCE=\${LEGION_SOURCE-unset}" >> "\$STUB_INNER_LOG"
if [ "$failing" = yes ] && [ "\$STUB_FAULT" = listing-fails ]; then
  echo "the stub test binary refused to list its tests" >&2
  exit 3
fi
if [ "\${TEST_TOTAL_SHARDS:-0}" = 2 ]; then
  printf 'TestOne\n'
else
  printf 'TestOne\nTestTwo\n'
fi
STUB
  chmod +x "$path"
}

inner "$STUB_BIN/demo/alpha_test.runfiles/_main/demo/alpha_test_inner_/alpha_test_inner" no
inner "$STUB_BIN/demo/beta_test.runfiles/_main/demo/beta_test_inner_/beta_test_inner" yes

census() {
  local path=$1
  mkdir -p "$(dirname "$path")"
  cat > "$path" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
while IFS= read -r request; do
  printf '%s\n' "$request"
done
STUB
  chmod +x "$path"
}

census "$STUB_BIN/bazel/casecap/census/census_/census"
census "$STUB_BIN/tools/inventory/cases/cases_/cases"

cat > "$root/tools/inventory/cli.py" <<'STUB'
import json
import sys


def options(words):
    flags, rest, index = {}, [], 0
    while index < len(words):
        if words[index].startswith("--"):
            flags.setdefault(words[index][2:], []).append(words[index + 1])
            index += 2
        else:
            rest.append(words[index])
            index += 1
    return flags, rest


def save(path, document):
    with open(path, "w") as handle:
        json.dump(document, handle, sort_keys=True, indent=2)
        handle.write("\n")


def go_target(label, binary, shard, shards):
    return {"label": label, "runner": "go", "binary": binary, "unknown": [],
            "variant": {"Label": label, "Files": [label.split(":")[1] + ".go"], "Tags": [],
                        "Arch": "amd64", "Run": "", "Skip": "", "ExactTag": "",
                        "Shard": shard, "Shards": shards, "Race": True}}


def plan(fault):
    if fault == "nothing":
        return {"schema": "legion.inventory.plan.v1", "targets": [], "excluded": [],
                "unknown": ["the fixture plan names no target"]}
    targets = [go_target("//demo:alpha_test", "//demo:alpha_test_inner", 0, 1),
               go_target("//demo:beta_test", "//demo:beta_test_inner", 0, 2)]
    if fault == "bun":
        targets.append({"label": "//demo:gamma_test", "runner": "bun", "unknown": [],
                        "bun": {"directory": "demo", "files": ["demo/gamma.test.ts"]}})
    return {"schema": "legion.inventory.plan.v1", "targets": targets, "excluded": [], "unknown": []}


def inventory(flags, fault):
    targets = []
    for entry in json.load(open(flags["plan"][0]))["targets"]:
        listed = entry["label"].translate({ord(c): "_" for c in "/:"})
        try:
            with open(f"{flags['lists'][0]}/{listed}.txt") as handle:
                names = handle.read().split()
        except OSError:
            names = []
        targets.append({"label": entry["label"], "runner": entry["runner"],
                        "status": "complete" if names else "unknown",
                        "tests": [{"name": name, "kind": "top"} for name in names],
                        "unknown": [] if names else ["no list"]})
    status = "complete" if targets and all(t["status"] == "complete" for t in targets) else "unknown"
    return {"schema": "legion.inventory.v1", "commit": (flags.get("commit") or [None])[0],
            "status": status, "targets": targets, "unknown": []}


def main():
    command, (flags, rest) = sys.argv[1], options(sys.argv[2:])
    # The real cli.py is argparse: every value is a flag and a positional word is an error. The
    # stub refuses one too, so a caller that passes labels positionally fails here as it would
    # against the real command.
    if rest:
        raise SystemExit(f"stub cli.py: unrecognized arguments: {' '.join(rest)}")
    # The real cli.py is argparse with required flags. The stub refuses exactly what it refuses,
    # so a caller that stops passing one fails here as it does against the real command.
    required = {"plan": ["out", "rules"],
                "build": ["cases", "census", "out", "plan"],
                "observe": ["bep", "commit", "configuration", "out", "plan", "role", "testlogs"],
                "compare": ["inventory", "observed"]}
    missing = [f"--{f}" for f in required.get(command, []) if f not in flags]
    if missing:
        raise SystemExit(
            f"stub cli.py: the following arguments are required: {', '.join(missing)}")
    fault = __import__("os").environ["STUB_FAULT"]
    with open(__import__("os").environ["STUB_CLI_LOG"], "a") as log:
        log.write(" ".join(sys.argv[1:]) + "\n")
    if command == "plan":
        save(flags["out"][0], plan(fault))
        return 0
    if command == "build":
        if fault == "unreadable-inventory":
            with open(flags["out"][0], "w") as handle:
                handle.write("{ this is no inventory\n")
            return 2
        document = inventory(flags, fault)
        save(flags["out"][0], document)
        return 0 if document["status"] == "complete" else 2
    if command == "observe":
        save(flags["out"][0], {"schema": "legion.inventory.observations.v1",
                               "run": (flags.get("run-id") or ["stub-invocation"])[0],
                               "commit": flags["commit"][0] or None,
                               "configuration": flags["configuration"][0],
                               "role": flags["role"][0],
                               "targets": [], "unknown": []})
        return 0
    raise SystemExit(f"stub cli.py: unexpected command {command}")


if __name__ == "__main__":
    raise SystemExit(main())
STUB

collect() {
  local fault=$1 want=$2 status=0
  shift 2
  rm -rf "$work/out-$fault" "$STUB_TESTLOGS" "$STUB_BAZEL_LOG" "$STUB_INNER_LOG" "$STUB_CLI_LOG"
  STUB_FAULT=$fault PATH=$stubs:$PATH \
    "$root/tools/inventory/collect.sh" --out "$work/out-$fault" --rules "$root/rules.jsonl" "$@" \
    > "$work/$fault.log" 2>&1 || status=$?
  check "$fault: exit $want" "$(is "$status" "$want")"
  [ "$status" = "$want" ] || cat "$work/$fault.log" >&2
}

# A gather with nothing wrong in it, and the forms its flags take.
whole() {
  out=$work/out-complete
  collect complete 0 --test-arg -test.v --run-id fixture-run //demo:alpha_test //demo:beta_test

  for file in rules.jsonl plan.json bep.json bazel-test.log labels.tsv unknown.txt \
    census.jsonl cases.jsonl bun-rows.json inventory.json observations.json \
    testlogs/demo/alpha_test/test.xml testlogs/demo/beta_test/test.xml \
    lists/__demo_alpha_test.txt lists/__demo_beta_test.txt shard-lists/__demo_beta_test.txt \
    run-lists/__demo_alpha_test.txt run-lists/__demo_beta_test.txt \
    run-lists/__demo_beta_test.shard.txt; do
    check "complete: writes $file" "$(test -f "$out/$file" && echo true || echo false)"
  done

  check "complete: the reports name the run that wrote them" \
    "$(is "$(cat "$out/testlogs/INVOCATION" 2>/dev/null)" stub-invocation)"
  check "complete: no unknown item" "$(is "$(wc -c < "$out/unknown.txt")" 0)"
  check "complete: the labels map names each label" \
    "$(is "$(LC_ALL=C sort "$out/labels.tsv")" "$(printf '__demo_alpha_test\t//demo:alpha_test\n__demo_beta_test\t//demo:beta_test')")"
  check "complete: the unsharded listing holds every test" \
    "$(is "$(cat "$out/lists/__demo_alpha_test.txt")" "$(printf 'TestOne\nTestTwo')")"
  check "complete: the sharded listing holds the shard's tests" \
    "$(is "$(cat "$out/shard-lists/__demo_beta_test.txt")" TestOne)"
  check "complete: the undeclared outputs of a directory are copied" \
    "$(is "$(cat "$out/run-lists/__demo_alpha_test.txt")" "$(printf 'TestOne\nTestTwo')")"
  check "complete: the undeclared outputs of an archive are copied" \
    "$(is "$(cat "$out/run-lists/__demo_beta_test.shard.txt")" TestOne)"
  check "complete: the file Bazel runs for each target is gathered" \
    "$(is "$(cat "$out/executables.tsv")" "$(printf '//demo:alpha_test\tdemo/alpha_test\n//demo:beta_test\tdemo/beta_test')")"
  check "complete: a request is written for each Go target" \
    "$(is "$(wc -l < "$out/census.jsonl")" 2)"
  check "complete: the cases scan reads the same requests" \
    "$(is "$(wc -l < "$out/cases.jsonl")" 2)"
  check "complete: no bun target gives no bun row" "$(is "$(cat "$out/bun-rows.json")" '{}')"

  log=$(cat "$STUB_BAZEL_LOG")
  check "complete: the run is uncached" "$(contains "$log" '--nocache_test_results')"
  check "complete: the run uses the CI configuration" "$(contains "$log" '--config=ci')"
  check "complete: the run writes the build event file" \
    "$(contains "$log" "--build_event_json_file=$out/bep.json")"
  check "complete: the run does not convert build event paths" \
    "$(contains "$log" '--nobuild_event_json_file_path_conversion')"
  check "complete: --test-arg reaches the run" "$(contains "$log" '--test_arg=-test.v')"

  inner_log=$(cat "$STUB_INNER_LOG")
  check "complete: the listing runs in the runfiles tree" \
    "$(contains "$inner_log" "$STUB_BIN/demo/alpha_test.runfiles/_main ")"
  check "complete: the listing asks for the runnable tests" \
    "$(contains "$inner_log" '-test.list ^(Test|Fuzz|Example)')"
  check "complete: the listing turns off the rules_go wrapper" "$(contains "$inner_log" 'GO_TEST_WRAP=0')"
  check "complete: the listing sets the race exit option" "$(contains "$inner_log" 'atexit_sleep_ms=0')"
  check "complete: the listing carries the target's own environment" \
    "$(contains "$inner_log" 'DEMO_ENV=from-graph')"
  check "complete: the listing carries the environment of the run rule" \
    "$(contains "$inner_log" 'DEMO_SHARDED=yes')"
  check "complete: a path in the environment is expanded" \
    "$(contains "$inner_log" 'LEGION_SOURCE=demo/alpha.txt')"
  check "complete: the unsharded listing hides Bazel's shard variables" \
    "$(contains "$inner_log" 'shards=unset index=unset')"
  check "complete: the sharded listing sets the shard as the wrapper does" \
    "$(contains "$inner_log" 'shards=2 index=0')"

  cli_log=$(cat "$STUB_CLI_LOG")
  check "complete: the plan is made from the saved rules" "$(contains "$cli_log" "plan --rules $out/rules.jsonl")"
  check "complete: the saved rules keep the commit they are of" \
    "$(is "$(cat "$out/rules.jsonl.commit" 2> /dev/null)" stub-commit)"
  check "complete: the plan reads the file Bazel runs for each target" \
    "$(contains "$cli_log" "plan .*--executables $out/executables.tsv")"
  check "complete: the configured graph is asked with the flags of the run" \
    "$(contains "$log" 'cquery --config=ci --nocache_test_results --test_arg=-test.v --output=starlark')"
  check "complete: a batch nothing refuses is asked once" \
    "$(is "$(grep -c '^cquery ' "$STUB_BAZEL_LOG")" 1)"
  check "complete: the inventory reads every gathered file" \
    "$(contains "$cli_log" "build .*--census $out/census.jsonl.*--lists $out/lists")"
  check "complete: the inventory reads the hand-written list" \
    "$(contains "$cli_log" '--hand tools/inventory/unreported-cases.tsv')"
  check "complete: the inventory reads the run's own events" \
    "$(contains "$cli_log" "build .*--bep $out/bep.json")"
  check "complete: the inventory reads what the gatherer could not read" \
    "$(contains "$cli_log" "build .*--unreadable $out/unknown.txt")"
  check "complete: the observations read what the gatherer could not read" \
    "$(contains "$cli_log" "observe .*--unreadable $out/unknown.txt")"
  check "complete: the observations read the build event file" \
    "$(contains "$cli_log" "observe .*--bep $out/bep.json")"
  check "complete: the run identifier reaches the observations" "$(contains "$cli_log" '--run-id fixture-run')"

  read_field() { python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get(sys.argv[2]))' "$1" "$2"; }
  check "complete: the observations name the role of the run" \
    "$(is "$(read_field "$out/observations.json" role)" under-test)"
  check "complete: the observations name the configuration the run ran in" \
    "$(contains "$(read_field "$out/observations.json" configuration)" '--config=ci.*--nocache_test_results.*--test_arg=-test.v')"
  check "complete: the observations name the commit of the tree" \
    "$(is "$(read_field "$out/observations.json" commit)" "$(git -C "$root" rev-parse HEAD)")"

  summary=$(cat "$work/complete.log")
  check "complete: the summary counts the tests of each label" \
    "$(contains "$summary" '//demo:alpha_test.*2')"
  check "complete: no word of a test argument that leaves tests out" \
    "$(is "$(grep -cE 'replaces the target|leaves Bun tests' "$out/unknown.txt" || true)" 0)"

  rm -rf "$work/out-equals" "$STUB_TESTLOGS" "$STUB_BAZEL_LOG" "$STUB_INNER_LOG" "$STUB_CLI_LOG"
  equals_status=0
  # An earlier gather left its rules here, of another commit, and these rules say none.
  mkdir -p "$work/out-equals"
  echo earlier-commit > "$work/out-equals/rules.jsonl.commit"
  cp "$root/rules.jsonl" "$work/unstamped.jsonl"
  STUB_FAULT=complete PATH=$stubs:$PATH \
    "$root/tools/inventory/collect.sh" "--out=$work/out-equals" "--rules=$work/unstamped.jsonl" \
    --test-arg=-test.v --run-id=fixture-run //demo:alpha_test //demo:beta_test \
    > "$work/equals.log" 2>&1 || equals_status=$?
  check "one-word flags: exit 0" "$(is "$equals_status" 0)"
  [ "$equals_status" = 0 ] || cat "$work/equals.log" >&2
  check "one-word flags: the inventory is written" \
    "$(test -f "$work/out-equals/inventory.json" && echo true || echo false)"
  check "rules of no commit: the commit of an earlier gather's rules is not theirs" \
    "$(is "$(cat "$work/out-equals/rules.jsonl.commit" 2> /dev/null)" "")"
  check "one-word flags: --test-arg reaches the run" \
    "$(contains "$(cat "$STUB_BAZEL_LOG")" '--test_arg=-test.v')"
  check "one-word flags: the run identifier reaches the observations" \
    "$(contains "$(cat "$STUB_CLI_LOG")" '--run-id fixture-run')"
  check "one-word flags: the role reaches the observations" \
    "$(is "$(read_field "$work/out-equals/observations.json" role)" under-test)"

  rm -rf "$work/out-reference" "$STUB_TESTLOGS" "$STUB_BAZEL_LOG" "$STUB_INNER_LOG" "$STUB_CLI_LOG"
  reference_status=0
  STUB_FAULT=complete PATH=$stubs:$PATH \
    "$root/tools/inventory/collect.sh" "--out=$work/out-reference" "--rules=$root/rules.jsonl" \
    --role=reference --run-id=reference-run //demo:alpha_test //demo:beta_test \
    > "$work/reference.log" 2>&1 || reference_status=$?
  check "role: a reference run exits 0" "$(is "$reference_status" 0)"
  [ "$reference_status" = 0 ] || cat "$work/reference.log" >&2
  check "role: the reference run records its role" \
    "$(is "$(read_field "$work/out-reference/observations.json" role)" reference)"

  role_status=0
  STUB_FAULT=complete PATH=$stubs:$PATH \
    "$root/tools/inventory/collect.sh" "--out=$work/out-bad-role" "--rules=$root/rules.jsonl" \
    --role=whatever //demo:alpha_test > "$work/bad-role.log" 2>&1 || role_status=$?
  check "role: a role that is no role is refused" "$(is "$role_status" 64)"
  check "role: the refusal names the roles it takes" \
    "$(contains "$(cat "$work/bad-role.log")" 'reference, under-test, decision or control')"
}

# A gather with one fault in it each time.
faults() {
  collect missing-report 2 //demo:alpha_test //demo:beta_test
  check "missing-report: the label with no report is named" \
    "$(contains "$(cat "$work/out-missing-report/unknown.txt")" '//demo:beta_test')"
  check "missing-report: the run says which items are unknown" \
    "$(contains "$(cat "$work/missing-report.log")" '//demo:beta_test')"
  check "missing-report: the report that exists is still copied" \
    "$(test -f "$work/out-missing-report/testlogs/demo/alpha_test/test.xml" && echo true || echo false)"

  collect listing-fails 2 //demo:alpha_test //demo:beta_test
  check "listing-fails: the failing listing is named with its message" \
    "$(contains "$(cat "$work/out-listing-fails/unknown.txt")" 'the stub test binary refused to list its tests')"
  check "listing-fails: the other listing is still written" \
    "$(test -s "$work/out-listing-fails/lists/__demo_alpha_test.txt" && echo true || echo false)"
  check "listing-fails: the inventory is still built" \
    "$(test -f "$work/out-listing-fails/inventory.json" && echo true || echo false)"

  collect cquery-fails 2 //demo:alpha_test //demo:beta_test
  check "cquery-fails: the refused query is named" \
    "$(contains "$(cat "$work/out-cquery-fails/unknown.txt")" 'bazel cquery of the test executables failed')"
  check "cquery-fails: each target of the refused query is named" \
    "$(is "$(grep -c 'bazel cquery of //demo:.*exited 2' "$work/out-cquery-fails/unknown.txt")" 2)"
  check "cquery-fails: the plan is given no answer of the configured graph" \
    "$(is "$(grep -c '^plan ' "$STUB_CLI_LOG") $(grep -c '^plan .*--executables' "$STUB_CLI_LOG" || true)" '1 0')"
  check "cquery-fails: no empty answer is left behind" \
    "$(test ! -e "$work/out-cquery-fails/executables.tsv" && echo true || echo false)"

  # A batch Bazel refuses is split and asked again, down to one target. The answered targets keep
  # their answer and the refused one is UNKNOWN and named: a gather that lost the whole batch, or
  # one that reported the refused target as a target with no file of its own, reads alike otherwise.
  collect cquery-batch-fails 2 //demo:alpha_test //demo:beta_test
  check "cquery-batch-fails: the target the batch was refused for is named" \
    "$(contains "$(cat "$work/out-cquery-batch-fails/unknown.txt")" '//demo:beta_test exited 33.*nothing names the file Bazel runs for it')"
  check "cquery-batch-fails: the answered target keeps its answer" \
    "$(is "$(cat "$work/out-cquery-batch-fails/executables.tsv")" "$(printf '//demo:alpha_test\tdemo/alpha_test')")"
  check "cquery-batch-fails: the refused batch is split and each half asked again" \
    "$(is "$(grep -c '^cquery ' "$STUB_BAZEL_LOG")" 3)"
  check "cquery-batch-fails: the plan still reads the answer the gather holds" \
    "$(contains "$(cat "$STUB_CLI_LOG")" 'plan .*--executables')"

  collect nothing 2 //demo:alpha_test
  check "nothing: the run says it gathered nothing" \
    "$(contains "$(cat "$work/nothing.log")" 'gathered nothing')"

  collect unreadable-inventory 2 //demo:alpha_test
  check "unreadable-inventory: the summary step reports what it could not read" \
    "$(contains "$(cat "$work/unreadable-inventory.log")" 'summary')"
  check "unreadable-inventory: the summary step adds nothing to the items both documents read" \
    "$(is "$(grep -c summary "$work/out-unreadable-inventory/unknown.txt" || true)" 0)"
  check "unreadable-inventory: the run says it gathered nothing" \
    "$(contains "$(cat "$work/unreadable-inventory.log")" 'gathered nothing')"

  collect bun 2 //demo:alpha_test //demo:beta_test //demo:gamma_test
  check "bun: the unreadable bun scan is named" \
    "$(contains "$(cat "$work/out-bun/unknown.txt")" 'demo/gamma.test.ts')"
  check "bun: the Go listings are still written" \
    "$(test -s "$work/out-bun/lists/__demo_alpha_test.txt" && echo true || echo false)"

  collect filtered 2 --test-arg -test.skip=^TestTwo$ --test-arg -t --test-arg '^adds$' \
    --test-arg '--test_filter=^TestOne$' \
    //demo:alpha_test //demo:beta_test
  check "filtered: the run names its Go selection as non-reference evidence" \
    "$(contains "$(cat "$work/out-filtered/unknown.txt")" 'argument -test.skip=.TestTwo. selects tests by name.*no reference')"
  check "filtered: the run names its Bun selection as non-reference evidence" \
    "$(contains "$(cat "$work/out-filtered/unknown.txt")" 'argument -t selects tests by name.*no reference')"
  check "filtered: Bazel receives its name filter as a Bazel option" \
    "$(contains "$(cat "$STUB_BAZEL_LOG")" '^test .* --test_filter=\^TestOne\$ ')"
}

# Each half is a Bazel target: the twelve gathers of both took a slow machine's whole 60 s.
case ${1:-both} in
  whole | faults) "$1" ;;
  both) whole && faults ;;
  *) echo "usage: collect.test.sh [whole | faults]" >&2 && exit 64 ;;
esac

summary collect.test.sh

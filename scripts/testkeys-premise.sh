#!/usr/bin/env bash
# Scratch, never merged: does `testkeys ci`, called as the step of #13900 calls it, give any test a
# key on what `bazel query` and `bazel test` of this tree really print?
set -euo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
export LEGION_PLATFORM=premise
commit=$(git rev-parse HEAD^)
echo "PREMISE tree of main $commit"
git diff --stat HEAD^ HEAD
sdk() { find "$(bazel info --config=ci output_base 2>/dev/null)/external" -maxdepth 3 -path '*/bin/go' | head -1; }

try() {
  local target=$1; shift
  local name=${target##*:} dir=$RUNNER_TEMP/${target##*:}
  local package=${target%%:*}; package=${package#//}
  mkdir -p "$dir/reports"
  bazel test --config=ci --build_event_json_file="$dir/bep.json" --nobuild_event_json_file_path_conversion "$target" "$@" 2>&1 |
    grep -E 'PASSED|FAILED|TIMEOUT|ERROR' || true
  local logs; logs=$(bazel info --config=ci bazel-testlogs 2>/dev/null)
  mkdir -p "$dir/reports/test-reports/$package"
  cp -rL "$logs/$package/." "$dir/reports/test-reports/$package/"
  bazel --noblock_for_lock query "kind('go_library|go_test', deps($target))" --output=streamed_jsonproto > "$dir/query.jsonl" 2>/dev/null
  python3 - "$dir" <<'PY'
import collections, json, sys
work = sys.argv[1]
own, generated, example, lines = 0, 0, None, []
for line in open(work + "/query.jsonl"):
    rule = json.loads(line).get("rule")
    if rule and rule["name"].startswith("//") and rule["ruleClass"].startswith("go_"):
        own += 1
        hit = False
        for a in rule["attribute"]:
            if a["name"] in ("srcs", "embedsrcs"):
                held = a.get("stringListValue", [])
                kept = [l for l in held if "_control_sources" not in l]
                if a["name"] == "srcs" and kept != held:
                    hit, example = True, example or (rule["name"], held)
                if "stringListValue" in a:
                    a["stringListValue"] = kept
        generated += hit
        record = json.loads(line); record["rule"] = rule; line = json.dumps(record) + "\n"
    lines.append(line)
open(work + "/query-stripped.jsonl", "w").writelines(lines)
print("PREMISE own Go rules in the query: %d, with a generated label among their srcs: %d" % (own, generated))
print("PREMISE example:", example)
out, flags = [], []
for line in open(work + "/bep.json"):
    event = json.loads(line)
    command = event.get("structuredCommandLine", {})
    if command.get("commandLineLabel") == "canonical":
        for section in command["sections"]:
            options = section.get("optionList", {}).get("option")
            if options:
                flags += [o["combinedForm"] for o in options if o["combinedForm"].startswith(("--@", "--//"))]
                section["optionList"]["option"] = [o for o in options if "gc_linkopts" not in o["combinedForm"]]
        line = json.dumps(event) + "\n"
    out.append(line)
open(work + "/bep-stripped.json", "w").writelines(out)
print("PREMISE Starlark flags of the command:", flags)
PY
  local query bep
  for query in query query-stripped; do
    for bep in bep bep-stripped; do
      echo "PREMISE == $target with $query and $bep"
      local code=0
      bazel --noblock_for_lock run --config=ci //tools/testkeys -- ci -target "$target" -bep "$dir/$bep.json" -reports "$dir/reports" \
        -bazel-query "$dir/$query.jsonl" -commit "$commit" -store "$dir/store-$query-$bep" -summary "" > "$dir/report.md" 2> "$dir/errors" || code=$?
      echo "PREMISE    exit $code, $(wc -l < "$dir/report.md") lines of report"
      [ "$code" -eq 0 ] || tail -5 "$dir/errors" | cut -c1-300 | sed 's/^/PREMISE    error: /'
      awk '/no key|Tests and subtests|otherwise than|Ran in this job|^- [0-9]+: |^No keys|^- Bazel/ && ++n <= 9 {print "PREMISE    " substr($0, 1, 260)}' "$dir/report.md"
    done
  done
}

bazel build --config=ci //tools/testkeys 2>&1 | tail -1
go=$(sdk); export PATH="$(dirname "$go"):$PATH" GOTOOLCHAIN=local
go version
try //packages/envoy/clock:clock_test
cistore=//packages/envoy/internal/cistore:cistore_test
try "$cistore" "${cistore}_shard_2" "${cistore}_shard_3" "${cistore}_shard_4"

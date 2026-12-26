#!/usr/bin/env bash
# Scratch, never merged: `testkeys ci` at this head on what Bazel really prints, and its keys beside
# those of the head before the change.
set -euo pipefail
before=b4550a4ff1c96e4835065abfb275d4aaed17af6f
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" --host_jvm_args=-Xmx8g "$@"; }
export LEGION_PLATFORM=proof
commit=$(git rev-parse HEAD^)
echo "PROOF reader at $commit"
git worktree add -q --detach "$RUNNER_TEMP/before" "$before"
(cd "$RUNNER_TEMP/before/tools" && go build -o "$RUNNER_TEMP/testkeys-before" ./testkeys)
(cd tools && go build -o "$RUNNER_TEMP/testkeys-now" ./testkeys)
export BUILD_WORKSPACE_DIRECTORY=$PWD
classes='(go_.*|filegroup|alias|sh_test|control_sources) rule'

report() {
  local label=$1 dir=$2 code=0; shift 2
  "$@" -reports "$dir/reports" -commit "$commit" -store "$dir/store-$label" -summary "" > "$dir/$label.md" 2> "$dir/$label.err" || code=$?
  echo "PROOF    $label: exit $code"
  [ "$code" -eq 0 ] || tail -3 "$dir/$label.err" | cut -c1-300 | sed 's/^/PROOF       error: /'
  awk '/No test has a key|with no key|Tests and subtests|otherwise than|Ran in this job|Candidate passes|^- [0-9]+: / {print "PROOF       " substr($0, 1, 260)}' "$dir/$label.md"
}

prove() {
  local target=$1; shift
  local name=${target##*:} dir=$RUNNER_TEMP/${target##*:}
  local package=${target%%:*}; package=${package#//}
  mkdir -p "$dir/reports/test-reports/$package"
  echo "PROOF == $target"
  bazel test --config=ci --nocache_test_results --build_event_json_file="$dir/bep.json" "$target" "$@" 2>&1 | grep -E 'PASSED|FAILED|TIMEOUT|ERROR' || true
  cp -rL "$(bazel info --config=ci bazel-testlogs 2>/dev/null)/$package/." "$dir/reports/test-reports/$package/"
  bazel cquery --config=ci --output=jsonproto "kind('$classes', deps($target))" > "$dir/cquery.json" 2>/dev/null
  bazel query "kind('go_library|go_test', deps($target))" --output=streamed_jsonproto > "$dir/query.jsonl" 2>/dev/null
  report now "$dir" "$RUNNER_TEMP/testkeys-now" ci -target "$target" -bep "$dir/bep.json" -bazel-cquery "$dir/cquery.json"
  report before "$dir" "$RUNNER_TEMP/testkeys-before" ci -target "$target" -bep "$dir/bep.json" -bazel-query "$dir/query.jsonl"

  # The head before the change gives a key only where neither cause stands, so take both out of its
  # inputs, and the flag out of the new one's, and compare test by test.
  python3 - "$dir" <<'PY'
import json, sys
work = sys.argv[1]
with open(work + "/query-stripped.jsonl", "w") as out:
    for line in open(work + "/query.jsonl"):
        record = json.loads(line)
        for a in record.get("rule", {}).get("attribute", []):
            if a["name"] in ("srcs", "embedsrcs") and "stringListValue" in a:
                a["stringListValue"] = [l for l in a["stringListValue"] if "_control_sources" not in l]
        out.write(json.dumps(record) + "\n")
with open(work + "/bep-stripped.json", "w") as out:
    for line in open(work + "/bep.json"):
        event = json.loads(line)
        for section in event.get("structuredCommandLine", {}).get("sections", []):
            options = section.get("optionList", {}).get("option")
            if options:
                section["optionList"]["option"] = [o for o in options if "gc_linkopts" not in o["combinedForm"]]
        out.write(json.dumps(event) + "\n")
PY
  report before-stripped "$dir" "$RUNNER_TEMP/testkeys-before" ci -target "$target" -bep "$dir/bep-stripped.json" -bazel-query "$dir/query-stripped.jsonl"
  report now-stripped "$dir" "$RUNNER_TEMP/testkeys-now" ci -target "$target" -bep "$dir/bep-stripped.json" -bazel-cquery "$dir/cquery.json"
  python3 - "$dir" <<'PY'
import json, pathlib, sys
def keys(label):
    out = {}
    for path in pathlib.Path(sys.argv[1], "store-" + label).rglob("*"):
        if path.is_file():
            try:
                held = json.loads(path.read_bytes())
            except ValueError:
                continue
            if isinstance(held, dict) and held.get("state") == "candidate":
                out[held["test"]] = held["key"]
    return out
before, now, flagged = keys("before-stripped"), keys("now-stripped"), keys("now")
def compare(what, a, b):
    if not a or not b:
        print("PROOF    %s: UNKNOWN, %d and %d keys were read" % (what, len(a), len(b)))
        return
    same = sum(a.get(t) == k for t, k in b.items())
    print("PROOF    %s: %d of %d tests equal, only in one: %d" % (what, same, len(b), len(set(a) ^ set(b))))
compare("keys before and now, both without the link flag", before, now)
compare("control, now with and without the link flag", now, flagged)
PY
}

prove //packages/envoy/clock:clock_test
cistore=//packages/envoy/internal/cistore:cistore_test
prove "$cistore" "${cistore}_shard_2" "${cistore}_shard_3" "${cistore}_shard_4"

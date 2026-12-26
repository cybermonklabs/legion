#!/usr/bin/env bash
# Scratch probe, never merged: what a recorded Bazel run leaves, and what query and cquery say.
set -euo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
cistore=//packages/envoy/internal/cistore:cistore_test
labels=(//tools/recordfixture:recordfixture_test "$cistore" "${cistore}_shard_2" "${cistore}_shard_3" "${cistore}_shard_4")

status=0
bazel test --config=ci --//bazel/go:record=true --nozip_undeclared_test_outputs \
  --build_event_json_file="$RUNNER_TEMP/bep.json" --nobuild_event_json_file_path_conversion \
  "${labels[@]}" || status=$?
echo "PROBE test exit $status"

logs=$(bazel info --config=ci bazel-testlogs 2>/dev/null)
echo "PROBE outputs"
find -L "$logs" -path '*reuse*' -type f -printf '%s %P\n' | sort -k2
find -L "$logs" -name run.json -exec cat {} +
echo "PROBE raw of the fixture"
find -L "$logs/tools/recordfixture" -name '*.jsonl' -path '*reuse*' -exec cut -c1-600 {} +
echo "PROBE test results of the build event file"
python3 - "$RUNNER_TEMP/bep.json" <<'PY'
import json, sys
for line in open(sys.argv[1]):
    event = json.loads(line)
    if "testResult" in event:
        print(json.dumps(event)[:900])
    if "structuredCommandLine" in event and event["structuredCommandLine"].get("commandLineLabel") == "canonical":
        for section in event["structuredCommandLine"]["sections"]:
            for option in section.get("optionList", {}).get("option", []):
                if option["combinedForm"].startswith("--//") or option["combinedForm"].startswith("--@"):
                    print("canonical", option["combinedForm"])
PY

show() {
  python3 - "$1" "$2" <<'PY'
import json, sys
kind, path = sys.argv[1:]
rules = []
if kind == "query":
    rules = [json.loads(line).get("rule") for line in open(path)]
else:
    text = open(path).read()
    rules = [result["target"].get("rule") for result in json.loads(text).get("results", [])]
seen = 0
for rule in rules:
    if not rule or "recordfixture" not in rule["name"]:
        continue
    seen += 1
    attrs = {a["name"]: a.get("stringListValue", a.get("stringValue")) for a in rule["attribute"]
             if a["name"] in ("srcs", "deps", "embed", "embedsrcs", "importpath", "race") and a.get("explicitlySpecified")}
    print("PROBE", kind, rule["ruleClass"], rule["name"], json.dumps(attrs))
print("PROBE", kind, "rules of the fixture:", seen, "of", len(rules))
PY
}
scope='deps(//tools/recordfixture:recordfixture_test)'
bazel query --output=streamed_jsonproto "$scope" > "$RUNNER_TEMP/query.jsonl" || echo "PROBE query exit $?"
show query "$RUNNER_TEMP/query.jsonl" || true
for record in false true; do
  echo "PROBE cquery with record=$record"
  bazel cquery --config=ci --//bazel/go:record=$record --output=jsonproto "$scope" > "$RUNNER_TEMP/cquery.json" || echo "PROBE cquery exit $?"
  ls -l "$RUNNER_TEMP/cquery.json"
  show cquery "$RUNNER_TEMP/cquery.json" || true
done

echo "PROBE producer"
bazel build --config=ci //tools/testkeys //tools/reusego/record 2>&1 | tail -3
root=$(bazel info --config=ci execution_root 2>/dev/null)
bin() { echo "$root/$(bazel cquery --config=ci --output=files "$1" 2>/dev/null | head -1)"; }
testkeys=$(bin //tools/testkeys) convert=$(bin //tools/reusego/record)
sdk=$(find "$(bazel info --config=ci output_base 2>/dev/null)/external" -maxdepth 3 -path '*/bin/go' | head -1)
echo "PROBE go $sdk"
export PATH="$(dirname "$sdk"):$PATH" GOTOOLCHAIN=local LEGION_PLATFORM=probe
go version
commit=$(git rev-parse HEAD) store=$RUNNER_TEMP/records
mkdir -p "$store"
produce() {
  local target=$1 package=$2 answers=$RUNNER_TEMP/answers.json began=$SECONDS
  "$testkeys" answers -store "$RUNNER_TEMP/keys" -commit "$commit" -target "$target" -out "$answers" "$package" || return
  echo "PROBE answers of $target took $((SECONDS - began)) s, $(wc -c < "$answers") bytes"
  local file dir shard inner
  while read -r file; do
    dir=$(dirname "$file")
    shard=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["shard"])' "$file")
    inner=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["exit"])' "$file")
    began=$SECONDS
    "$convert" -store "$store" -target "$target" -run probe -commit "$commit" -writer probe -exit "$inner" -shard "$shard" \
      -answers "$answers" "$dir/raw" || echo "PROBE convert exit $?"
    echo "PROBE converted shard $shard of $target in $((SECONDS - began)) s"
  done < <(find -L "$logs" -name run.json -path '*reuse*' -exec grep -l "\"$target\(_shard_[0-9]*\)\?\"" {} +)
}
produce //tools/recordfixture:recordfixture_test ./tools/recordfixture || echo "PROBE produce exit $?"
produce "$cistore" ./packages/envoy/internal/cistore || echo "PROBE produce exit $?"
python3 - "$store" <<'PY'
import collections, json, pathlib, sys
records = [json.loads(p.read_text())["record"] for p in pathlib.Path(sys.argv[1]).rglob("*.json")]
by = collections.Counter((r["unit"]["name"][0], r["run"], r["complete"] if "complete" in r else False) for r in records)
for key, n in sorted(by.items()): print("PROBE records", key, n)
reads = sorted(len(r["reads"]) for r in records)
print("PROBE reads per record: min %d median %d max %d" % (reads[0], reads[len(reads) // 2], reads[-1]))
kinds = collections.Counter(q["question"]["kind"] for r in records for q in r["reads"])
print("PROBE kinds", dict(kinds))
for r in records:
    if r["unit"]["name"][0].startswith("//tools/recordfixture"):
        print("PROBE", json.dumps(r["unit"]["name"][2:]), sorted(q["question"]["name"].rsplit("/", 1)[-1] for q in r["reads"]))
print("PROBE bytes", sum(p.stat().st_size for p in pathlib.Path(sys.argv[1]).rglob("*.json")))
PY
exit "$status"

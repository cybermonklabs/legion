#!/usr/bin/env bash
# Scratch probe, never merged: what a recorded Bazel run leaves, and what query and cquery say.
set -euo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
labels=(//tools/recordfixture:recordfixture_test //packages/envoy/internal/cistore:cistore_test)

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
bazel query --config=ci --output=streamed_jsonproto "$scope" > "$RUNNER_TEMP/query.jsonl"
show query "$RUNNER_TEMP/query.jsonl"
for record in false true; do
  echo "PROBE cquery with record=$record"
  bazel cquery --config=ci --//bazel/go:record=$record --output=jsonproto "$scope" > "$RUNNER_TEMP/cquery.json"
  ls -l "$RUNNER_TEMP/cquery.json"
  show cquery "$RUNNER_TEMP/cquery.json"
done
exit "$status"

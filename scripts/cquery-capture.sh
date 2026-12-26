#!/usr/bin/env bash
# Scratch, never merged: what cquery says of real targets, which configuration Bazel ran each in, and
# what cquery costs beside query after a real pull request's targets were analysed.
set -euo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" --host_jvm_args=-Xmx8g "$@"; }
classes='(go_.*|filegroup|alias|sh_test|control_sources) rule'

capture() {
  local target=$1 name=${1##*:}
  bazel test --config=ci --build_event_json_file="$RUNNER_TEMP/$name.bep.json" --nobuild_event_json_file_path_conversion "$target" 2>&1 |
    grep -E 'PASSED|FAILED|TIMEOUT|ERROR' || true
  bazel cquery --config=ci --output=jsonproto "kind('$classes', deps($target))" > "$RUNNER_TEMP/$name.cquery.json" 2> "$RUNNER_TEMP/$name.err" ||
    { echo "CAPTURE cquery failed for $target"; tail -5 "$RUNNER_TEMP/$name.err"; return; }
  python3 - "$target" "$RUNNER_TEMP/$name" <<'PY'
import collections, json, sys
target, stem = sys.argv[1:]
held = json.load(open(stem + ".cquery.json"))
checksums = {c.get("id", 0): (c.get("checksum", "")[:12], c.get("mnemonic"), c.get("isTool", False)) for c in held.get("configurations", [])}
where = collections.defaultdict(set)
for r in held["results"]:
    where[r["target"].get("rule", {}).get("name")].add(r.get("configurationId", 0))
print("CAPTURE", target, "results", len(held["results"]), "keys", sorted(held), "result keys", sorted(held["results"][0]))
print("CAPTURE configurations", checksums)
print("CAPTURE root in", where[target], "rules in several:", {k: sorted(v) for k, v in where.items() if k and k.startswith("//") and len(v) > 1})
for line in open(stem + ".bep.json"):
    i = json.loads(line).get("id", {})
    if "testResult" in i:
        print("CAPTURE bep ran", i["testResult"]["label"], "in", i["testResult"]["configuration"]["id"][:12])
for r in held["results"]:
    rule = r["target"]["rule"]
    if rule["name"].startswith(target.split(":")[0] + ":") and rule["ruleClass"] in ("sh_test", "go_test_binary", "go_library"):
        print("CAPTURE", rule["ruleClass"], rule["name"], "config", r.get("configurationId"), "inputs", json.dumps(rule.get("configuredRuleInput", [])[:6])[:700])
PY
  ls -l "$RUNNER_TEMP/$name.cquery.json" | awk '{print "CAPTURE bytes " $5}'
  echo "BEGIN $name"; gzip -9c "$RUNNER_TEMP/$name.cquery.json" | base64 -w 160; echo "END $name"
}

capture //packages/envoy/clock:clock_test
capture "$(bazel query 'attr(race, on, kind("go_test_binary rule", //packages/envoy/infra/host/heldportwrapper/...))' 2>/dev/null | head -1 | sed 's/_inner$//')"

# The timing: analyse the pull request's targets as its job does, then time each query as the step
# would run it, in the same server.
if [ -s scripts/pr-patterns.txt ]; then
  target=//packages/envoy/internal/cistore:cistore_test
  flags=(--config=ci --skip_incompatible_explicit_targets --jobs=64)
  bazel build "${flags[@]}" --nobuild --keep_going --target_pattern_file=scripts/pr-patterns.txt --build_tag_filters=-manual 2>&1 | tail -3 || true
  bazel test "${flags[@]}" --nobuild --keep_going --target_pattern_file=scripts/pr-patterns.txt --build_tests_only --test_tag_filters=-manual --test_size_filters=small 2>&1 | tail -3 || true
  now() { date +%s.%N; }
  took() { echo "TIMING $1: $(echo "$3 - $2" | bc) s, $(wc -c < "$4") bytes"; }
  for round in 1 2 3; do
    a=$(now); bazel query "kind('go_library|go_test', deps($target))" --output=streamed_jsonproto > "$RUNNER_TEMP/q" 2>/dev/null; b=$(now); took "query round $round" "$a" "$b" "$RUNNER_TEMP/q"
    a=$(now); bazel cquery "${flags[@]}" --output=jsonproto "kind('$classes', deps($target))" > "$RUNNER_TEMP/c" 2> "$RUNNER_TEMP/c.err"; b=$(now); took "cquery round $round" "$a" "$b" "$RUNNER_TEMP/c"
    grep -E 'discarding|Analyzed' "$RUNNER_TEMP/c.err" | sed 's/^/TIMING    /' || true
  done
fi

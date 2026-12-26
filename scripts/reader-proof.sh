#!/usr/bin/env bash
# Scratch, never merged: `testkeys ci` at this head on what Bazel really prints, its keys beside those of
# the head before the change and of the keys command, and what its query costs.
set -euo pipefail
before=b4550a4ff1c96e4835065abfb275d4aaed17af6f
source .github/scripts/ci-tools.sh
mkdir -p "$RUNNER_TEMP/bin"
ci_tools_fetch bazel "$RUNNER_TEMP/bin/bazel.real"
chmod +x "$RUNNER_TEMP/bin/bazel.real"
printf '#!/bin/sh\nexec "%s" --host_jvm_args=-Xmx10g "$@"\n' "$RUNNER_TEMP/bin/bazel.real" > "$RUNNER_TEMP/bin/bazel"
chmod +x "$RUNNER_TEMP/bin/bazel"
export PATH=$RUNNER_TEMP/bin:$PATH LEGION_PLATFORM=proof
out=/work/out/proof
mkdir -p "$out"
commit=$(git rev-parse HEAD)
echo "PROOF at $commit, the reader of $(git log -1 --format=%H --grep='^scratch' --invert-grep)"

git worktree add -q --detach "$RUNNER_TEMP/before" "$before"
(cd "$RUNNER_TEMP/before/tools" && go build -o "$RUNNER_TEMP/testkeys-before" ./testkeys)
(cd tools && go build -o "$RUNNER_TEMP/testkeys-now" ./testkeys && go vet ./testkeys)
export BUILD_WORKSPACE_DIRECTORY=$PWD

# The options of ci.yaml's job, less those that name its own files, with the one that #14437 adds.
job=(--config=ci --skip_incompatible_explicit_targets --nobuild_runfile_links "--repo_env=LEGION_BASE_SHA=$before" --repo_env=LEGION_BASE_KIND=pull-request
  "--build_metadata=COMMIT_SHA=$commit" --build_metadata=REPO_URL=https://github.com/cybermonklabs/legion --jobs=64)
testing=(--build_tests_only --test_tag_filters=-manual --test_size_filters=small --test_timeout=60,300,900,4200)
edges=(--transitions=lite --notool_deps --noimplicit_deps --noproto:default_values --noproto:locations --noproto:rule_inputs_and_outputs --output=jsonproto)

report() {
  local label=$1 dir=$2 code=0; shift 2
  "$@" -reports "$dir/reports" -commit "$commit" -store "$dir/store-$label" -summary "" > "$dir/$label.md" 2> "$dir/$label.err" || code=$?
  echo "PROOF    $label: exit $code"
  [ "$code" -eq 0 ] || tail -2 "$dir/$label.err" | cut -c1-400 | sed 's/^/PROOF       error: /'
  awk '/No test has a key|with no key|Tests and subtests|otherwise than|Ran in this job|Not run in|Candidate passes|^- [0-9]+: / {print "PROOF       " substr($0, 1, 330)}' "$dir/$label.md"
}

copy_reports() { # <bep> <dir>
  python3 - "$1" "$2" <<'PY'
import json, pathlib, shutil, sys, urllib.parse
for line in open(sys.argv[1]):
    e = json.loads(line); i = e.get("id", {}).get("testResult")
    if not i: continue
    pkg, name = i["label"][2:].split(":")
    run, shard, attempt = i.get("run", 1), i.get("shard", 1), i.get("attempt", 1)
    suffix = "" if (run, shard, attempt) == (1, 1, 1) else "run-%d-shard-%d-attempt-%d" % (run, shard, attempt)
    for o in e["testResult"].get("testActionOutput", []):
        if o["name"] == "test.xml":
            dest = pathlib.Path(sys.argv[2], "reports/test-reports", pkg, name, suffix); dest.mkdir(parents=True, exist_ok=True)
            shutil.copy(urllib.parse.unquote(urllib.parse.urlsplit(o["uri"]).path), dest / "test.xml")
PY
}

compare() { # <what> <dir> <label> <label>
  python3 - "$@" <<'PY'
import json, pathlib, sys
what, work, one, two = sys.argv[1:]
def keys(label):
    out = {}
    for path in pathlib.Path(work, "store-" + label).rglob("*"):
        if path.is_file():
            try: held = json.loads(path.read_bytes())
            except ValueError: continue
            if isinstance(held, dict) and held.get("state") == "candidate": out[held["test"]] = held["key"]
    return out
a, b = keys(one), keys(two)
if not a or not b: print("PROOF    %s: UNKNOWN, %d and %d keys were read" % (what, len(a), len(b)))
else: print("PROOF    %s: %d of %d tests have equal keys; tests in only one: %d" % (what, sum(a.get(t) == k for t, k in b.items()), len(b), len(set(a) ^ set(b))))
PY
}

prove() { # <setting that the head before the change does not see, or ''> <target> [<shard>...]
  local unseen=$1 target=$2; shift
  local dir=$out/${target##*:}
  local package=${target%%:*}
  mkdir -p "$dir"
  echo "PROOF == $target"
  printf '%s\n' "$@" > "$dir/patterns.txt"
  bazel test "${job[@]}" --target_pattern_file="$dir/patterns.txt" "${testing[@]}" --build_event_json_file="$dir/bep.json" \
    --execution_log_compact_file="$dir/test-exec.binpb.zst" 2>&1 | grep -E 'PASSED|FAILED|TIMEOUT|ERROR' || true
  copy_reports "$dir/bep.json" "$dir"
  # The lines that #13900's step would run: the options the job gave bazel test, without those that
  # name a target or an output file.
  mapfile -t options < <(jq -r 'select(.optionsParsed) | .optionsParsed.explicitCmdLine[]
    | select(test("^--(target_pattern_file|build_event_json_file|execution_log_compact_file)=") | not)' "$dir/bep.json")
  echo "PROOF    cquery takes the options ${options[*]}"
  local start=$SECONDS
  bazel --noblock_for_lock cquery "${options[@]}" --transitions=lite --notool_deps --noimplicit_deps \
    --noproto:default_values --noproto:locations --noproto:rule_inputs_and_outputs --output=jsonproto \
    "kind(rule, deps($target))" > "$dir/cquery.json" 2> "$dir/cquery.err" || tail -3 "$dir/cquery.err"
  echo "PROOF    cquery: $((SECONDS - start)) s; $(grep -cE 'discarding analysis cache' "$dir/cquery.err") discards of the analysis cache"
  rm -f "$dir/test-exec.binpb.zst"
  bazel query "kind('go_library|go_test', deps($target))" --output=streamed_jsonproto > "$dir/query.jsonl" 2>/dev/null
  bazel aquery --config=ci --nobuild_runfile_links --include_param_files --output=jsonproto "mnemonic('GoCompilePkg', deps($target))" > "$dir/aquery.json" 2> "$dir/aquery.err" || tail -3 "$dir/aquery.err"
  report now "$dir" "$RUNNER_TEMP/testkeys-now" ci -target "$target" -bep "$dir/bep.json" -bazel-cquery "$dir/cquery.json"
  report before "$dir" "$RUNNER_TEMP/testkeys-before" ci -target "$target" -bep "$dir/bep.json" -bazel-query "$dir/query.jsonl"

  # The head before the change gives a key only where no cause stands: take the sources of the other branch
  # of each select out of its query, and the two flags out of the events, and give the new head those events.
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
                section["optionList"]["option"] = [o for o in options if "gc_linkopts" not in o.get("combinedForm", "")]
        if "optionsParsed" in event:
            event["optionsParsed"]["cmdLine"] = [o for o in event["optionsParsed"]["cmdLine"] if o != "--nobuild_runfile_links"]
        out.write(json.dumps(event) + "\n")
PY
  report now-stripped "$dir" "$RUNNER_TEMP/testkeys-now" ci -target "$target" -bep "$dir/bep-stripped.json" -bazel-cquery "$dir/cquery.json"
  report before-stripped "$dir" "$RUNNER_TEMP/testkeys-before" ci -target "$target" -bep "$dir/bep-stripped.json" -bazel-query "$dir/query-stripped.jsonl"
  compare "before and now, both without the flags" "$dir" before-stripped now-stripped
  compare "control, now with and without the link flag" "$dir" now-stripped now
}

cistore=//packages/envoy/internal/cistore:cistore_test
targets="//packages/envoy/clock:clock_test $cistore //packages/envoy/internal/oidc:oidc_test //tools/testkeys/internal/store:store_test //packages/envoy/internal/fold:fold_test"
prove '' //packages/envoy/clock:clock_test
prove 'argument 0 -test.paniconexit0' "$cistore" "${cistore}"_shard_{2,3,4}
prove '' //packages/envoy/internal/oidc:oidc_test
prove '' //tools/testkeys/internal/store:store_test
prove '' //packages/envoy/internal/fold:fold_test

echo "PROOF == ci against the keys command and against Bazel's compile actions"
proof() { (cd tools && PROOF_ROOT=$BUILD_WORKSPACE_DIRECTORY PROOF_DIR=$out PROOF_TARGETS=$targets go test ./testkeys -run "$1" -count=1 -v -timeout 40m) 2>&1 | grep -E '^PROOF|FAIL|proof_test' | cut -c1-900 || true; }
proof TestProofCiAgainst
echo "PROOF == the head before, given the lines that it did not see"
for target in $targets; do
  dir=$out/${target##*:}; unseen=(); while IFS= read -r line; do unseen+=(-setting "$line"); done < "$dir/told.txt"
  report before-told "$dir" "$RUNNER_TEMP/testkeys-before" ci "${unseen[@]}" -target "$target" -bep "$dir/bep-stripped.json" -bazel-query "$dir/query-stripped.jsonl" | grep -E 'exit|with no key'
  compare "$target, before with those lines and now" "$dir" before-told now-stripped
done
echo "PROOF == the control of that comparison: a view that lacks one source"
PROOF_BREAK=1 proof TestProofCiAgainst | grep 'compile actions' | cut -c1-330

echo "PROOF == refusals on real output"
clock=//packages/envoy/clock:clock_test
refuse() { # <what> <options of the test> -- <options of cquery>
  local what=$1 dir=$out/refuse; shift
  local -a one=() two=()
  while [ "$1" != -- ]; do one+=("$1"); shift; done; shift; two=("$@")
  rm -rf "$dir"; mkdir -p "$dir"
  bazel test --config=ci "${one[@]}" --build_event_json_file="$dir/bep.json" "$clock" 2>&1 | grep -E 'PASSED|FAILED|TIMEOUT|ERROR' || true
  copy_reports "$dir/bep.json" "$dir"
  bazel cquery --config=ci "${two[@]}" "${edges[@]}" "kind(rule, deps($clock))" > "$dir/cquery.json" 2> "$dir/cquery.err" || { echo "PROOF  $what: cquery failed"; grep -m2 ERROR "$dir/cquery.err" | cut -c1-300; return 0; }
  echo "PROOF  $what"
  report refused "$dir" "$RUNNER_TEMP/testkeys-now" ci -target "$clock" -bep "$dir/bep.json" -bazel-cquery "$dir/cquery.json"
}
refuse "the test took an option that cquery did not" --nobuild_runfile_links --
refuse "cquery took the flag of a control, which gives a library other sources, and the test did not" -- --//bazel/control:library=//packages/envoy/clock:clock --//bazel/control:patch=//patches:rules_go-case-cap.patch
refuse "the same flag in both, over a patch of no file" --//bazel/control:library=//packages/envoy/clock:none -- --//bazel/control:library=//packages/envoy/clock:none
refuse "the race detector from the command" --config=race -- --config=race

echo "PROOF == the source group that this repository's select brings in, as cquery writes it"
bazel cquery --config=ci --//bazel/control:library=//packages/envoy/clock:clock --//bazel/control:patch=//patches:rules_go-case-cap.patch "${edges[@]}" "kind(rule, deps($clock))" > "$out/control.json" 2> "$out/control.err" || grep -m2 ERROR "$out/control.err"
PROOF_CONTROL=$out/control.json proof TestProofGroup

echo "PROOF == the fixtures, by the script in the tree"
tools/testkeys/testdata/bazel/capture.sh "$out/fixtures" 2>&1 | grep -E 'PASSED|FAILED|ERROR' || true
wc -c "$out"/fixtures/*

echo "PROOF == the sweep"
bazel query 'kind("sh_test|service_test|timed_service_test", rdeps(//tools/... + //packages/envoy/..., kind("go_test_binary rule", //tools/... + //packages/envoy/...), 2)) except attr(name, "_shards_test$", //tools/... + //packages/envoy/...)' 2>/dev/null | sort > "$out/sweep.txt" || true
wc -l < "$out/sweep.txt"
{ echo 'kind(rule, deps(set('; cat "$out/sweep.txt"; echo ')))'; } > "$out/sweep.query"
start=$SECONDS
bazel cquery --config=ci --keep_going "${edges[@]}" --query_file="$out/sweep.query" > /work/out/sweep.json 2> "$out/sweep.err" || tail -5 "$out/sweep.err"
echo "PROOF sweep cquery: $((SECONDS - start)) s, $(wc -c < /work/out/sweep.json) bytes"
PROOF_SWEEP=/work/out/sweep.json PROOF_SWEEP_TARGETS=$out/sweep.txt proof TestProofSweep
for f in "$out"/fixtures/*.json; do
  if cmp -s "$f" "tools/testkeys/testdata/bazel/${f##*/}"; then echo "PROOF fixture ${f##*/}: the same as the one in the tree"; else echo "PROOF fixture ${f##*/}: differs from the one in the tree"; fi
done
gzip -9 "$out"/*/aquery.json "$out"/*/query*.jsonl
gzip -9c /work/out/sweep.json > "$out/sweep.json.gz"
rm -rf "$out"/*/store-*

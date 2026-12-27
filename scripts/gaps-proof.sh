#!/usr/bin/env bash
# Scratch, never merged: `testkeys ci` at this head on what Bazel really prints, its keys beside those of
# the keys command and its files beside Bazel's compile actions, the sweep of every public Go test,
# the red team's edits, and a second run of the capture script.
set -euo pipefail
base=cf551ce734ff4cb8760f72f6bb401ec493eb09d4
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
(cd tools && go build -o "$RUNNER_TEMP/testkeys-now" ./testkeys && go vet ./testkeys)
export BUILD_WORKSPACE_DIRECTORY=$PWD

echo "PROOF == the small tests of the root, lint, tools and bazel packages that a changed file reaches"
mapfile -t files < <(git diff --name-only --diff-filter=d "$base" HEAD | grep -vE '^scripts/gaps|/(proof|sweep|repro)_test\.go$')
printf 'PROOF    changed %s\n' "${files[@]}"
labels=()
for f in "${files[@]}"; do
  dir=$(dirname "$f")
  until [ "$dir" = . ] || [ -f "$dir/BUILD.bazel" ]; do dir=$(dirname "$dir"); done
  if [ "$dir" = . ]; then labels+=("//:$f"); else labels+=("//$dir:${f#"$dir"/}"); fi
done
mkdir "$RUNNER_TEMP/aside"
mv tools/testkeys/{proof,sweep}_test.go "$RUNNER_TEMP/aside/"
universe='//:all + //lint/... + //tools/... + //bazel/...'
bazel query --keep_going "tests(rdeps($universe, set(${labels[*]}))) except attr(tags, manual, $universe)" > "$RUNNER_TEMP/tests" 2> "$RUNNER_TEMP/err" || tail -5 "$RUNNER_TEMP/err"
echo "PROOF    $(wc -l < "$RUNNER_TEMP/tests") tests reach a changed file"
bazel test --config=ci --test_size_filters=small --target_pattern_file="$RUNNER_TEMP/tests" > "$out/checks.log" 2>&1 || echo "PROOF    bazel test: exit $?"
grep -E 'PASSED|FAILED|TIMEOUT|NO STATUS|Executed' "$out/checks.log" | cut -c1-200 | sed 's/^/PROOF    /' || true
mv "$RUNNER_TEMP"/aside/*.go tools/testkeys/

# The options of ci.yaml's job, less those that name its own files, with the one that #14437 adds.
job=(--config=ci --skip_incompatible_explicit_targets --nobuild_runfile_links "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request
  "--build_metadata=COMMIT_SHA=$commit" --build_metadata=REPO_URL=https://github.com/cybermonklabs/legion --jobs=64)
testing=(--build_tests_only --test_tag_filters=-manual --test_timeout=60,300,900,4200)
edges=(--transitions=lite --notool_deps --noimplicit_deps --noproto:default_values --noproto:locations --noproto:rule_inputs_and_outputs --output=jsonproto)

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

prove() { # <target> [<shard>...]
  local target=$1 code=0
  local dir=$out/${target##*:}
  mkdir -p "$dir"
  echo "PROOF == $target"
  printf '%s\n' "$@" > "$dir/patterns.txt"
  bazel test "${job[@]}" --target_pattern_file="$dir/patterns.txt" "${testing[@]}" --build_event_json_file="$dir/bep.json" 2>&1 \
    | grep -E 'PASSED|FAILED|TIMEOUT|ERROR' || true
  copy_reports "$dir/bep.json" "$dir"
  mapfile -t options < <(jq -r 'select(.optionsParsed) | .optionsParsed.explicitCmdLine[]
    | select(test("^--(target_pattern_file|build_event_json_file|execution_log_compact_file)=") | not)' "$dir/bep.json")
  bazel --noblock_for_lock cquery "${options[@]}" "${edges[@]}" "kind(rule, deps($target))" > "$dir/cquery.json" 2> "$dir/cquery.err" || tail -3 "$dir/cquery.err"
  bazel aquery --config=ci --nobuild_runfile_links --include_param_files --output=jsonproto "mnemonic('GoCompilePkg(External)?', deps($target))" > "$dir/aquery.json" 2> "$dir/aquery.err" || tail -3 "$dir/aquery.err"
  start=$(date +%s%N)
  bazel --noblock_for_lock cquery "${options[@]}" --output=starlark --starlark:file=tools/testkeys/runfiles.bzl "$target" > "$dir/runfiles.txt" 2> "$dir/runfiles.err" || tail -3 "$dir/runfiles.err"
  bazel --noblock_for_lock mod dump_repo_mapping "" > "$dir/repos.json" 2> "$dir/repos.err" || tail -3 "$dir/repos.err"
  echo "PROOF    the list and the repository names: $(( ($(date +%s%N) - start) / 1000000 )) ms, $(wc -l < "$dir/runfiles.txt") lines"
  "$RUNNER_TEMP/testkeys-now" ci -target "$target" -bep "$dir/bep.json" -bazel-cquery "$dir/cquery.json" -bazel-runfiles "$dir/runfiles.txt" -bazel-repos "$dir/repos.json" \
    -reports "$dir/reports" -commit "$commit" -store "$dir/store" -summary "" > "$dir/now.md" 2> "$dir/now.err" || code=$?
  echo "PROOF    ci: exit $code"
  [ "$code" -eq 0 ] || tail -2 "$dir/now.err" | cut -c1-400 | sed 's/^/PROOF       error: /'
  awk '/No test has a key|with no key|Tests and subtests|otherwise than|Ran in this job|Not run in|Not counted|Candidate passes|^- [0-9]+: / {print "PROOF       " substr($0, 1, 330)}' "$dir/now.md"
}

cistore=//packages/envoy/internal/cistore:cistore_test
margin=//packages/envoy/cmd/dispatch:dispatch_full_margin_memory_other_test
cold=//packages/envoy/internal/dispatch/store/cmd/coldmigration:coldmigration_test
targets="//packages/envoy/clock:clock_test $cistore //packages/envoy/internal/oidc:oidc_test //tools/testkeys/internal/store:store_test //packages/envoy/internal/fold:fold_test //packages/envoy/internal/dispatch/specform/ste:ste_test //packages/envoy/internal/ciphertoken:ciphertoken_test $cold //packages/envoy/cmd/ci-report:ci-report_test //tools/quality/cmd/quality:quality_test //packages/envoy/internal/cipher/jws:jws_test //packages/envoy/cmd/merge-bot-check:merge-bot-check_test $margin"
for target in $targets; do
  case $target in
    "$cistore") prove "$target" "$target"_shard_{2,3,4} ;;
    "$margin") prove "$target" "$target"_shard_2 ;;
    *) prove "$target" ;;
  esac
done

largest=//packages/envoy/internal/dispatch/api:api_test
echo "PROOF == the seconds that the files a test gets add to ci"
printf '{"Replace": {"%s/tools/testkeys/runfiles.go": "", "%s/tools/testkeys/source.go": "", ' "$PWD" "$PWD" > "$RUNNER_TEMP/before.json"
for f in bazel cquery ci; do printf '"%s/tools/testkeys/%s.go": "%s/scripts/gaps-before-%s.go.txt"%s' "$PWD" "$f" "$PWD" "$f" "$([ "$f" = ci ] || echo ', ')"; done >> "$RUNNER_TEMP/before.json"
echo '}}' >> "$RUNNER_TEMP/before.json"
(cd tools && go build -overlay "$RUNNER_TEMP/before.json" -o "$RUNNER_TEMP/testkeys-before" ./testkeys)
prove "$largest"
for target in "$cistore" "$largest"; do
  dir=$out/${target##*:}
  for round in 1 2 3 4; do
    for which in before now; do
      more=(-bazel-runfiles "$dir/runfiles.txt" -bazel-repos "$dir/repos.json")
      [ "$which" = now ] || more=()
      start=$(date +%s%N)
      "$RUNNER_TEMP/testkeys-$which" ci -target "$target" -bep "$dir/bep.json" -bazel-cquery "$dir/cquery.json" "${more[@]}" -reports "$dir/reports" -commit "$commit" \
        -store "$RUNNER_TEMP/timed-$which" -summary "" > "$dir/timed-$which.md" 2> "$dir/timed.err" || tail -1 "$dir/timed.err" | cut -c1-300
      echo "PROOF    ${target##*:}, round $round, the command $which: $(( ($(date +%s%N) - start) / 1000000 )) ms, $(awk '/Tests with no key/ {print substr($0, 1, 80)}' "$dir/timed-$which.md")"
    done
  done
done

echo "PROOF == ci against the keys command and against Bazel's compile actions"
proof() { (cd tools && PROOF_ROOT=$BUILD_WORKSPACE_DIRECTORY PROOF_DIR=$out PROOF_TARGETS=$targets go test ./testkeys -run "$1" -count=1 -v -timeout 40m) 2>&1 | grep -E '^(PROOF|SWEEP|REPRO)|FAIL|panic|_test\.go:' | cut -c1-900 || true; }
proof TestProofCiAgainst
echo "PROOF == the control of that comparison: a view that lacks one source"
PROOF_BREAK=1 proof TestProofCiAgainst | grep 'compile actions' | cut -c1-330

echo "PROOF == what the test action got, from Bazel's own execution log, against the list and the digests in the keys"
for target in //packages/envoy/internal/ciphertoken:ciphertoken_test $cold //packages/envoy/cmd/ci-report:ci-report_test //packages/envoy/internal/dispatch/specform/ste:ste_test //packages/envoy/internal/oidc:oidc_test //packages/envoy/cmd/merge-bot-check:merge-bot-check_test; do
  dir=$out/${target##*:}
  bazel test "${job[@]}" "${testing[@]}" --nocache_test_results --execution_log_json_file="$dir/log.json" "$target" 2>&1 | grep -E 'PASSED|FAILED|TIMEOUT|ERROR' || true
  python3 - "$dir" "$target" <<'PY'
import json, sys
at, target = sys.argv[1:]
dec, text, i, spawns = json.JSONDecoder(), open(at + '/log.json').read(), 0, []
while i < len(text):
    if text[i].isspace(): i += 1; continue
    o, i = dec.raw_decode(text, i)
    if o.get('mnemonic') == 'TestRunner' and o.get('targetLabel', '').lstrip('@') == target: spawns.append(o)
if not spawns: print('PROOF    UNKNOWN: the log holds no test action of', target); sys.exit()
got = {}
for f in spawns[0]['inputs']:
    p = f['path']
    if '.runfiles/' in p: p = p.split('.runfiles/', 1)[1]
    got[p] = (f.get('digest') or {}).get('hash', '')
listed, sources = {}, {}
for line in open(at + '/runfiles.txt'):
    f = line.rstrip('\n').split('\t')
    if len(f) != 5: continue
    p = f[3].split('/bin/', 1)[1] if f[0] == 'made' else f[3]
    p = p[len('external/'):] if p.startswith('external/') else '_main/' + p
    listed[f[4] or p] = f
    if f[0] == 'source': sources[p] = f[3]
held = dict(l[len('file '):].rstrip('\n').rsplit(' ', 1) for l in open(at + '/held.txt') if l.startswith('file '))
only_got = sorted(p for p in got if p not in listed and not any(p.startswith(d + '/') for d, f in listed.items() if f[1] == 'directory'))
only_listed = sorted(p for p in listed if p not in got and not any(g.startswith(p + '/') for g in got))
same = [p for p, f in sources.items() if f in held and got.get(p) == held[f]]
wrong = [p for p, f in sources.items() if f in held and p in got and got[p] != held[f]]
finer = [f for p, f in sources.items() if f not in held]
print('PROOF    %s: %d inputs of the action, %d on the list; only the action has %s; only the list has %s' % (target, len(got), len(listed), only_got[:8], only_listed[:8]))
print('PROOF       files whose digest in the keys is the one Bazel gave the action: %d, another: %d %s; not by content: %d, of which no Go file: %s' % (len(same), len(wrong), wrong[:4], len(finer), [f for f in finer if not f.endswith('.go')][:5]))
PY
done

echo "PROOF == the sweep"
bazel query 'kind("^(sh_test|service_test|timed_service_test) rule$", rdeps(//tools/... + //packages/envoy/..., kind("go_test_binary rule", //tools/... + //packages/envoy/...), 2)) except attr(name, "_shards_test$", //tools/... + //packages/envoy/...)' 2>/dev/null | sort > "$out/sweep.txt" || true
wc -l < "$out/sweep.txt"
{ echo 'kind(rule, deps(set('; cat "$out/sweep.txt"; echo ')))'; } > "$out/sweep.query"
{ echo 'set('; cat "$out/sweep.txt"; echo ')'; } > "$out/list.query"
bazel cquery --config=ci --keep_going "${edges[@]}" --query_file="$out/sweep.query" > "$RUNNER_TEMP/sweep.json" 2> "$out/sweep.err" || tail -5 "$out/sweep.err"
bazel cquery --config=ci --keep_going --output=starlark --starlark:file=tools/testkeys/runfiles.bzl --query_file="$out/list.query" > "$RUNNER_TEMP/runfiles.txt" 2> "$out/list.err" || tail -5 "$out/list.err"
bazel mod dump_repo_mapping "" > "$RUNNER_TEMP/repos.json"
SWEEP_BAZEL=$(bazel info output_base)
export SWEEP_BAZEL SWEEP_ROOT=$PWD SWEEP=$RUNNER_TEMP/sweep.json SWEEP_TARGETS=$out/sweep.txt SWEEP_RUNFILES=$RUNNER_TEMP/runfiles.txt SWEEP_REPOS=$RUNNER_TEMP/repos.json
proof TestSweep

echo "PROOF == the list against Bazel's execution log, for every 25th target"
awk 'NR % 25 == 1' "$out/sweep.txt" > "$out/sample.txt"
bazel test "${job[@]}" --test_timeout=60,300,900,4200 --keep_going --nocache_test_results --execution_log_json_file="$RUNNER_TEMP/wide.json" --target_pattern_file="$out/sample.txt" > "$out/wide.log" 2>&1 || true
grep -E '^Executed|^//.*(FAILED|TIMEOUT|NO STATUS)' "$out/wide.log" | cut -c1-160 | sed 's/^/PROOF    /' || true
python3 - "$RUNNER_TEMP/wide.json" "$RUNNER_TEMP/runfiles.txt" "$out/sample.txt" <<'PY'
import collections, json, sys
log, runfiles, sample = sys.argv[1:]
want = set(open(sample).read().split())
listed, t = collections.defaultdict(dict), None
for line in open(runfiles):
    f = line.rstrip('\n').split('\t')
    if f[0] == 'target': t = f[1].lstrip('@'); continue
    if t not in want or len(f) != 5: continue
    p = f[3].split('/bin/', 1)[1] if f[0] == 'made' else f[3]
    p = p[len('external/'):] if p.startswith('external/') else '_main/' + p
    listed[t][f[4] or p] = f
dec, i, done = json.JSONDecoder(), 0, set()
text = open(log).read()
extra, less, shapes = collections.Counter(), collections.Counter(), collections.Counter()
while i < len(text):
    if text[i].isspace(): i += 1; continue
    o, i = dec.raw_decode(text, i)
    t = o.get('targetLabel', '').lstrip('@')
    if o.get('mnemonic') != 'TestRunner' or t not in want or t in done: continue
    done.add(t)
    got = {(p.split('.runfiles/', 1)[1] if '.runfiles/' in p else p) for p in (x['path'] for x in o['inputs'])}
    dirs = [d + '/' for d, f in listed[t].items() if f[1] == 'directory']
    more = {p for p in got if p not in listed[t] and not p.startswith(tuple(dirs) or ('\0',))}
    miss = {p for p in listed[t] if p not in got and not any(g.startswith(p + '/') for g in got)}
    extra.update(more); less.update(miss); shapes[(len(more), len(miss))] += 1
print('PROOF    targets asked %d, with a test action in the log and compared %d, not compared: %s' % (len(want), len(done), sorted(want - done)[:6]))
print('PROOF    (files that only the action has, files that only the list has): how many targets:', dict(shapes))
print('PROOF    only the action has:', extra.most_common(12)); print('PROOF    only the list has:', less.most_common(6))
PY

echo "PROOF == a second run of the capture script"
code=0
tools/testkeys/testdata/bazel/capture.sh "$out/fixtures" > "$out/capture.log" 2>&1 || code=$?
grep -E 'PASSED|FAILED|TIMEOUT|ERROR' "$out/capture.log" || true
echo "PROOF    capture.sh: exit $code"
for f in "$out"/fixtures/*; do
  if cmp -s "$f" "tools/testkeys/testdata/bazel/${f##*/}"; then echo "PROOF    ${f##*/}: the same as the one in the tree"; else echo "PROOF    ${f##*/}: differs from the one in the tree"; fi
done
rm -rf "$out"/*/store "$out"/*/aquery.json "$out"/*/log.json "$out"/*/cquery.json

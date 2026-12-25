#!/usr/bin/env bash
# ci-measure.sh LABEL...: c-list's uncached measurement, run by legion-remote-test --sh at the repository root of
# a checkout at HEAD (--class build-nosandbox --cpus 4 --mem 16Gi --request-limits). It makes a scratch commit with
# a one-line change to a Go file of packages/envoy/internal/bus, sets up Bazel as ci.yaml's setup-bazel does (the
# bazelisk, Bazel and bazel-diff rows of .github/ci-tools.yaml, its home and sandbox lines, its host go; no remote
# cache; new, empty GOCACHE and GOMODCACHE), stages the base files, selects the affected targets against HEAD with bazel-diff as ci.yaml's selection
# step does, and runs that step's bazel build and bazel test over them with --noremote_accept_cached, no disk
# cache, and --jobs=4 --local_resources=cpu=4 --local_resources=memory=8192. Tests tagged requires-docker are left
# out (the Job has no test Docker) and named. It prints MEASURE lines: the wall time of build and test, the
# selection's size, the tests left out, each LABEL's executed time from its bep.json, and the test outcomes.
set -euo pipefail
labels=("$@")
say() { printf 'MEASURE %s\n' "$*"; }
export RUNNER_TEMP=${RUNNER_TEMP:-$(mktemp -d)} GITHUB_WORKSPACE=${GITHUB_WORKSPACE:-$PWD}
export GITHUB_ENV=${GITHUB_ENV:-$RUNNER_TEMP/github_env} GITHUB_PATH=${GITHUB_PATH:-$RUNNER_TEMP/github_path}
touch "$GITHUB_ENV" "$GITHUB_PATH"
act=$PWD/.github/actions/setup-bazel
apply_env() {
  while IFS= read -r line; do [[ $line == *=* ]] && export "${line?}"; done < "$GITHUB_ENV"
  while IFS= read -r dir; do [[ -n $dir ]] && PATH=$dir:$PATH; done < "$GITHUB_PATH"
  : > "$GITHUB_ENV"; : > "$GITHUB_PATH"
}
head_sha=$(git rev-parse HEAD)
file=packages/envoy/internal/bus/kv_ensure.go
printf '\n// c-list measurement: a one-line change.\n' >> "$file"
git -c user.name=tester -c user.email=tester@invalid commit -qam "scratch: one-line bus change for c-list's measurement"
scratch=$(git rev-parse HEAD)
say "head $head_sha scratch $scratch file $file"
export TESTED_SHA=$scratch LEGION_BASE_SHA=$head_sha LEGION_BASE_KIND=pull-request REGISTRY_MODE=head
export REGISTRY_BASE_SHA=$head_sha REGISTRY_HEAD_SHA=$scratch BEP_DIR=$RUNNER_TEMP/bazel-bep
mkdir -p "$BEP_DIR"
. .github/scripts/ci-tools.sh
bin=$RUNNER_TEMP/bazel-bin
mkdir -p "$bin"
ci_tools_fetch bazelisk "$bin/bazel"
chmod +x "$bin/bazel"
version=$(ci_tools_field bazel version)
digest=$(ci_tools_digest bazel)
home=$RUNNER_TEMP/bazelisk
mkdir -p "$home/downloads/sha256/$digest/bin" "$home/downloads/metadata/bazelbuild"
ci_tools_fetch bazel "$home/downloads/sha256/$digest/bin/bazel"
chmod +x "$home/downloads/sha256/$digest/bin/bazel"
printf '%s' "$digest" > "$home/downloads/metadata/bazelbuild/bazel-$version-linux-x86_64"
export BAZELISK_HOME=$home BAZELISK_VERIFY_SHA256=$digest
ci_tools_fetch bazel-diff "$bin/bazel-diff"
chmod +x "$bin/bazel-diff"
export PATH=$bin:$PATH
mkdir -p /tmp/legion-bazel/repository-cache
GITHUB_ACTION_PATH=$act bash "$act/home-rc.sh"
GITHUB_ACTION_PATH=$act bash "$act/host-go.sh"
apply_env
export GOCACHE=$RUNNER_TEMP/measure-gocache GOMODCACHE=$RUNNER_TEMP/measure-gomodcache GOROOT=$(go env GOROOT)
rm -rf "$GOCACHE" "$GOMODCACHE"; mkdir -p "$GOCACHE" "$GOMODCACHE"
say "GOCACHE $GOCACHE and GOMODCACHE $GOMODCACHE, new and empty"
if unshare --user --map-root-user true; then say "user namespaces: yes"; else say "user namespaces: NO (ci.yaml's setup fails here)"; fi
if [[ ${MEASURE_NO_LINUX_SANDBOX:-} == 1 ]]; then
  bash "$act/sandbox-rc.sh" | sed -E '/^build --spawn_strategy=/s/(^|[=,])linux-sandbox(,|$)/\1processwrapper-sandbox\2/' >> "$HOME/.bazelrc"
  say "sandbox lines with processwrapper-sandbox in place of linux-sandbox: $(grep -- --spawn_strategy= "$HOME/.bazelrc")"
else
  bash "$act/sandbox-rc.sh" >> "$HOME/.bazelrc"
fi
for cache in "$GOCACHE" "$GOMODCACHE"; do mkdir -p "$cache"; echo "build --sandbox_writable_path=$cache" >> "$HOME/.bazelrc"; done
python3 bazel/stage-change-base.py --fetch-missing-blobs "$LEGION_BASE_SHA" "$RUNNER_TEMP/change-base"
export LEGION_BASE_SNAPSHOTS=$RUNNER_TEMP/change-base
scratchdir=$(mktemp -d "$RUNNER_TEMP/bazel-diff.XXXXXXXX")
selected=$RUNNER_TEMP/affected-targets.txt
shared=$(python3 .github/scripts/ci-selection-inputs.py shared "$LEGION_BASE_SHA" "$TESTED_SHA")
if [[ -n $shared ]]; then
  say "shared input changed ($shared): select all"; printf '//...\n' > "$selected"
else
  git worktree add --quiet --detach "$scratchdir/base" "$LEGION_BASE_SHA"
  bazel_bin=$(command -v bazel)
  bazel-diff generate-hashes --workspacePath "$scratchdir/base" --bazelPath "$bazel_bin" \
    --bazelStartupOptions=--batch --bazelStartupOptions="--output_base=$scratchdir/base-output" \
    --bazelCommandOptions=--config=ci --partialGraph "$scratchdir/base.json"
  bazel-diff generate-hashes --workspacePath "$PWD" --bazelPath "$bazel_bin" \
    --bazelCommandOptions=--config=ci --partialGraph --baseHashes "$scratchdir/base.json" \
    --partialGraphRebuildPattern go.mod,go.sum,go.work.sum "$scratchdir/head.json"
  bazel-diff get-impacted-targets --startingHashes "$scratchdir/base.json" \
    --finalHashes "$scratchdir/head.json" --targetType Rule --output "$selected"
fi
say "selected target patterns $(wc -l < "$selected")"
grep -E '^@?@?//' "$selected" | sed -E 's/^@@?//' | sort -u > "$RUNNER_TEMP/selected-main.txt"
q() { printf '%s\n' "$1" > "$RUNNER_TEMP/q.query"; bazel query --config=ci --keep_going --query_file="$RUNNER_TEMP/q.query" 2> "$RUNNER_TEMP/q.err" | sort; tail -1 "$RUNNER_TEMP/q.err" >&2; }
set_expr="set($(sed 's/.*/"&"/' "$RUNNER_TEMP/selected-main.txt" | paste -sd ' '))"
smalltests=$(q "attr(size, small, tests($set_expr)) except attr(tags, '\\bmanual\\b', tests($set_expr))" || true)
docker=$(q "attr(tags, '\\brequires-docker\\b', attr(size, small, tests($set_expr))) except attr(tags, '\\bmanual\\b', tests($set_expr))" || true)
envoy_small=$(q "attr(size, small, tests(//packages/envoy/...)) except attr(tags, '\\bmanual\\b', tests(//packages/envoy/...))" | grep -c . || true)
say "selected small non-manual tests $(printf '%s\n' "$smalltests" | grep -c . || true) of $envoy_small small non-manual Envoy tests"
say "left out for want of test Docker: $(printf '%s\n' "$docker" | grep -c . || true): $(printf '%s ' $docker)"
flags=(--config=ci --remote_download_minimal --skip_incompatible_explicit_targets
  "--repo_env=LEGION_BASE_SHA=$LEGION_BASE_SHA" "--repo_env=LEGION_BASE_KIND=$LEGION_BASE_KIND"
  "--repo_env=REGISTRY_MODE=$REGISTRY_MODE" "--repo_env=REGISTRY_BASE_SHA=$REGISTRY_BASE_SHA"
  "--repo_env=REGISTRY_HEAD_SHA=$REGISTRY_HEAD_SHA" "--build_metadata=COMMIT_SHA=$TESTED_SHA"
  --build_metadata=REPO_URL=https://github.com/cybermonklabs/legion --jobs=64
  --noremote_accept_cached --disk_cache= --jobs=4 --local_resources=cpu=4 --local_resources=memory=8192)
started=$(date +%s.%N)
bazel build "${flags[@]}" "--target_pattern_file=$selected" --build_tag_filters=-manual \
  --build_event_json_file="$BEP_DIR/build.json"
built=$(date +%s.%N)
status=0
bazel test "${flags[@]}" "--target_pattern_file=$selected" --build_tests_only \
  --test_tag_filters=-manual,-requires-docker --test_size_filters=small --test_timeout=60,300,900,4200 \
  --build_event_json_file="$BEP_DIR/bep.json" || status=$?
ended=$(date +%s.%N)
say "bazel test exit $status"
say "wall build $(python3 -c "print(round($built-$started,1))") s, test $(python3 -c "print(round($ended-$built,1))") s, total $(python3 -c "print(round($ended-$started,1))") s"
python3 - "$BEP_DIR/bep.json" "${labels[@]}" <<'PY'
import json, sys
path, labels = sys.argv[1], sys.argv[2:]
res, summ = {}, {}
for line in open(path):
    if not line.strip():
        continue
    ev = json.loads(line); eid = ev.get('id', {})
    if 'testResult' in eid:
        tr = ev.get('testResult', {}); info = tr.get('executionInfo', {})
        ms = tr.get('testAttemptDurationMillis')
        if ms is None:
            d = tr.get('testAttemptDuration') or '0s'
            ms = float(d.rstrip('s')) * 1000
        res.setdefault(eid['testResult']['label'], []).append((tr.get('status'), float(ms), bool(tr.get('cachedLocally')), bool(info.get('cachedRemotely'))))
    elif 'testSummary' in eid:
        summ[eid['testSummary']['label']] = ev.get('testSummary', {}).get('overallStatus')
status = {}
for l, s in summ.items():
    status[s] = status.get(s, 0) + 1
print('MEASURE test summaries', status)
print('MEASURE failed', ' '.join(sorted(l for l, s in summ.items() if s not in ('PASSED',))))
total = 0
for l in labels:
    ex = [r for r in res.get(l, []) if not r[2] and not r[3]]
    t = sum(r[1] for r in ex) / 1000
    total += t
    print('MEASURE label %s summary=%s executed=%d time=%.1f s' % (l, summ.get(l), len(ex), t))
print('MEASURE labels summed time %.1f s' % total)
PY

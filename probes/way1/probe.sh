#!/usr/bin/env bash
# Scratch, never merged (INFRA-9656). The vet of packages/envoy/internal/dispatch/api on the parent of the probe's
# commit (arm "before") and with a.patch (arm "after"), against CI's cache read-only: what the vet tests read, times
# after an edit, and planted mistakes. Stores each build's log, execution log and what the vet test said.
# Usage: probe.sh NAME
set -uo pipefail
name=$1
here=$(dirname "$(readlink -f "$0")")
root=$(git -C "$here" rev-parse --show-toplevel)
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
work=/work/cache/way1 out=/work/cache/way1/out tree=/work/cache/way1/tree-before
say() { printf 'TWIN %s %s\n' "$(date -u +%FT%TZ)" "$*"; }
fail() { say "FAILED: $*"; exit 1; }
mkdir -p "$work/home" "$work/tmp" "$work/bin" "$out" || fail "no work directory"
cp -a /work/bazel-repository-cache "$work/repository-cache" || fail "no repository cache"
head=$(git -C "$root" rev-parse HEAD^)
for arm in before after; do git -C "$root" worktree add --quiet --detach "$work/tree-$arm" "$head" || fail "no worktree"; done
say "$name tree=$head; CPUs $(cut -d' ' -f1-2 /sys/fs/cgroup/cpu.max), memory $(< /sys/fs/cgroup/memory.max), $(grep -m1 'model name' /proc/cpuinfo)"
curl -fsSL -o "$work/bin/bazel" https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 &&
  echo "bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  $work/bin/bazel" | sha256sum -c --quiet &&
  chmod +x "$work/bin/bazel" || fail "no Bazel"
base=$head
(cd "$root" && python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$work/change-base") || fail "no base snapshots"
sandbox=processwrapper-sandbox
if unshare --user --map-root-user true 2> /dev/null; then sandbox=linux-sandbox; fi
{
  echo "startup --host_jvm_args=-Xmx6g"
  echo "common:ci --color=no"
  echo 'common:ci --repo_env=GOPROXY=https://proxy.golang.org|direct'
  echo "common --repository_cache=$work/repository-cache"
  echo "common --repo_contents_cache=$work/repo-contents"
  echo "common --remote_cache=grpc://127.0.0.1:18902"
  # The pod's daemon uploads nothing. What this pod ran is kept in the pod.
  echo "common --remote_upload_local_results=true"
  echo "common --disk_cache=$work/disk-cache"
  echo "common --remote_local_fallback"
  echo "common --incompatible_remote_local_fallback_for_remote_cache"
  echo "common --remote_timeout=120s"
  echo "common --remote_retries=3"
  echo "common --remote_retry_max_delay=1s"
  echo "common --experimental_circuit_breaker_strategy=failure"
  echo "common --experimental_remote_failure_rate_threshold=10"
  echo "common --experimental_remote_failure_window_interval=60s"
  echo "common --experimental_remote_min_call_count_to_compute_failure_rate=10"
  echo "common --remote_max_connections=1"
  echo "common --remote_max_concurrency_per_connection=100"
  echo "build --spawn_strategy=worker,$sandbox,local"
} > "$work/home/.bazelrc"
(exec 3<> /dev/tcp/127.0.0.1/18902) 2> /dev/null || fail "the pod has no cache daemon"
store() {
  local file
  for file in "$@"; do /work/bin/rt-store put "$file" "$name/$(basename "$file")" || say "not stored: $file"; done
}
beats() {
  local log
  while sleep 180; do
    log=$(ls -t "$out"/*.log 2> /dev/null | head -1)
    [[ -z $log ]] || printf 'TWIN beat %s %s: %s\n' "$(date -u +%T)" "$(basename "$log")" "$(tail -n 1 "$log" | cut -c1-200)"
  done
}
beats & beating=$!
trap 'kill $beating 2> /dev/null' EXIT

run() { # <case> <CPUs> <memory in MB> <target>...
  local which=$1 cpus=$2 memory=$3 status=0 started
  shift 3
  started=$(date +%s)
  (cd "$tree" && env -i PATH="$work/bin:/usr/local/bin:/usr/bin:/bin" HOME="$work/home" USER=runner \
    TMPDIR="$work/tmp" LEGION_BASE_SHA="$base" LEGION_BASE_KIND=pull-request LEGION_BASE_SNAPSHOTS="$work/change-base" \
    REGISTRY_MODE=head REGISTRY_BASE_SHA="$base" REGISTRY_HEAD_SHA="$head" CI=true GITHUB_ACTIONS=true \
    timeout --kill-after=30s 5400 bazel --output_user_root="$work/root-${tree##*-}" ${verb:-test} --keep_going --config=ci --remote_download_toplevel \
    --nobuild_runfile_links "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request --repo_env=REGISTRY_MODE=head \
    "--repo_env=REGISTRY_BASE_SHA=$base" "--repo_env=REGISTRY_HEAD_SHA=$head" --lockfile_mode=off \
    --jobs=64 "--local_resources=cpu=$cpus" "--local_resources=memory=$memory" --test_output=all --subcommands \
    ${extra:-} "--execution_log_compact_file=$out/$which-exec.binpb.zst" -- "$@") > "$out/$which.log" 2>&1 || status=$?
  say "$which: exit $status after $(($(date +%s) - started)) s: $(grep -E 'processes:|total action|Elapsed time|Critical' "$out/$which.log" | tr '\n' ' ')"
  # What the vet test or the compiler said of a planted file, each line once.
  grep -E '[Pp]lant|dentityCacheOff|import cycle|dependency cycle|does not vet' "$out/$which.log" | grep -vE '^(INFO|TWIN|ERROR|  *\(cd|.*-src |SUBCOMMAND|.*Analyzing)' | cut -c1-230 | sort | uniq -c | head -n 60 | sed "s/^/TWIN    $which: /"
  grep -E '^ERROR' "$out/$which.log" | cut -c1-260 | head -n 8 | sed "s/^/TWIN    $which: /"
  grep -qE 'Inconsistent filesystem|no such package|No test targets were found|is not visible from|failed; build aborted|Analysis of target' "$out/$which.log" && say "$which: UNKNOWN, Bazel did not load or analyze every target"
  gzip -kf "$out/$which.log"
  store "$out/$which.log.gz" "$out/$which-exec.binpb.zst"
  return 0
}
# Each arm has a tree and a Bazel server of its own: a server that has seen a package's directory fails when the directory goes.
prepare() { # <before|after> <plant or none> [text]: a clean tree of that arm, with the scratch vet test, and the plant
  tree=$work/tree-$1
  git -C "$tree" checkout --quiet -- . && git -C "$tree" clean -fdq packages bazel || fail "no clean tree"
  local read='"//packages/envoy/internal/dispatch/api:vet_inputs"'
  if [[ $1 == after ]]; then git -C "$tree" apply "$here/a.patch" || fail "a.patch does not apply"; read='"//packages/envoy/internal/dispatch/api:vet_findings", "//packages/envoy/internal/dispatch/api/outside:vet_inputs"'; fi
  { echo 'load("//bazel/go:vet.bzl", "go_vet_test")'; cat "$tree/packages/envoy/BUILD.bazel"; sed "s|@READ@|$read|" "$here/targets.txt"; } > "$work/tmp/BUILD" && cp "$work/tmp/BUILD" "$tree/packages/envoy/BUILD.bazel"
  if [[ $2 != none ]]; then python3 "$here/plant.py" "$tree" "$2" "${3:-}" || fail "plant $2"; fi
}
steps() { # <case>: the steps that ran, by kind and by what they are for
  python3 "$here/steps.py" "$out/$1.log" | sed "s/^/TWIN    $1: /"
}
probe=//packages/envoy:probe_api
api=//packages/envoy/internal/dispatch/api
vets="//packages/envoy:go_vet_linux //packages/envoy:code_rules_vet //packages/envoy:go_vet_darwin"
twin() { sed "s/^/TWIN    $1: /"; }

# 1. Which file each finding that a vet test reads was looked for in, in each setting; no build.
for arm in before after unlinted; do
  if [[ $arm == unlinted ]]; then
    # The control: a test file that the new package's test leaves out must show as a lost pair.
    prepare after none; sed -i '/"write_recipients_test.go",/d' "$tree/packages/envoy/internal/dispatch/api/outside/BUILD.bazel"
  else prepare $arm none; fi
  verb=aquery run "$arm-read" 8 20000 "mnemonic('CollectNogoFindings', $probe)"
  verb=aquery run "$arm-lints" 8 20000 "outputs('.*/internal/dispatch/api/.*_nogo', mnemonic('RunNogo', deps($probe)))"
  [[ $arm == before ]] || python3 "$here/pairs.py" "$tree" "$out/before" "$out/$arm" | twin "pairs before, $arm"
done

# 2. The vet alone, and what ci builds for api: every target below api, with the test programs, and the three whole vet tests.
for arm in before after; do prepare $arm none; run "$arm-clean" 16 30000 $probe; verb=build run "$arm-all-clean" 16 30000 $api/... $vets; done
for turn in 1 2; do
  for arm in before after; do
    if [[ $turn == 1 ]]; then
    prepare $arm edit-library "$arm $turn"; run "$arm-edit-library-$turn" 4 8000 $probe; steps "$arm-edit-library-$turn"
    prepare $arm edit-test "$arm $turn"; run "$arm-edit-test-$turn" 4 8000 $probe; steps "$arm-edit-test-$turn"
    fi
    # The same edits with another text, so that nothing of the vet alone is reused.
    prepare $arm edit-library "$arm all $turn"; verb=build run "$arm-all-library-$turn" 4 8000 $api/... $vets; steps "$arm-all-library-$turn" | awk 'NR < 40'
    prepare $arm edit-test "$arm all $turn"; verb=build run "$arm-all-test-$turn" 4 8000 $api/... $vets; steps "$arm-all-test-$turn" | awk 'NR < 40'
  done
done

# 3. The tests: the same names, and the new target alone.
names() { # <file> <target>: the names that a built test program lists
  local path
  verb=build run "list-$1" 16 30000 "$2"
  verb="cquery --output=files" run "file-$1" 16 30000 "$2"
  path=$(grep -E "^(bazel-out|/).*/${2##*:}$" "$out/file-$1.log" | head -n 1)
  [[ -n $path ]] || say "UNKNOWN: no program for $2"
  (cd "$work/tmp" && env -i PATH=/usr/bin:/bin HOME="$work/home" TMPDIR="$work/tmp" "$tree/$path" -test.list . ) > "$out/$1.names" 2> "$out/$1.names-err" || say "list of $1: exit $?"
}
prepare before none; names before-api $api:api_test_inner
prepare after none; names after-api $api:api_test_inner; names after-outside $api/outside:outside_test_inner
python3 "$here/names.py" "$out/before-api.names" "$out/after-api.names" "$out/after-outside.names" | twin names
store "$out"/*.names
for turn in 1 2 3; do
  extra=--cache_test_results=no run "outside-test-$turn" 4 8000 $api/outside:outside_test
  cp "$(find -L "$tree/bazel-testlogs/packages/envoy/internal/dispatch/api/outside/outside_test" -name test.xml | head -n 1)" "$out/outside-$turn.xml" && store "$out/outside-$turn.xml"
  grep -E '^//packages/envoy/internal/dispatch/api/outside:outside_test ' "$out/outside-test-$turn.log" | twin "outside $turn"
  python3 - "$out/outside-$turn.xml" "$out/after-outside.names" << 'PY' | twin "outside $turn"
import re, sys, xml.etree.ElementTree as E
listed = {l.strip() for l in open(sys.argv[2]) if l.startswith("Test")}; ran = {}
for c in E.parse(sys.argv[1]).iter("testcase"):
    if "/" not in c.get("name"): ran[c.get("name")] = (float(c.get("time") or 0), [k.tag for k in c])
print(len(listed), "listed,", len(ran), "ran, not run:", sorted(listed - set(ran)), "not passed:", {k: v[1] for k, v in ran.items() if {"failure", "error", "skipped"} & set(v[1])}, "slowest:", sorted(((v[0], k) for k, v in ran.items()), reverse=True)[:4])
PY
done
run after-checks 16 30000 $api:api_test_shards_test $api:api_test_shard_2 $api:api_reads_rest_on_test $api/apitest:apitest_test //:gazelle_test
grep -E '^//.* (PASSED|FAILED|TIMEOUT|NO STATUS)' "$out/after-checks.log" | twin checks

# What only the compiler finds: a test program of api and the new package's find it.
prepare after compiler; verb=build run after-compiler-tests 16 30000 $api:api_issue_list_filters_test_inner $api/outside:outside_test_inner
grep -E 'missing function body' "$out/after-compiler-tests.log" | sort -u | cut -c1-200 | twin compiler-tests

# 4. The mistakes. Each of them in both arms. `lint` makes a directory, so it comes last (see prepare).
for plant in types-internal types-external export export-real helper cycle compiler unlisted lint; do
  for arm in before after; do prepare $arm $plant; run "$arm-$plant" 16 30000 $probe > "$out/$arm-$plant.said"; grep -E 'TWIN [0-9]|plant' "$out/$arm-$plant.said" | head -n 3; done
  python3 "$here/found.py" "$out/before-$plant.log" "$out/after-$plant.log" | twin "found $plant"
done
# 5. The inventory of the tests, as ci runs it, over two commits.
git -C "$tree" checkout --quiet -- . && git -C "$tree" clean -fdq packages bazel && git -C "$tree" apply "$here/a.patch" || fail "no clean tree"
git -C "$tree" add -A bazel docs packages && git -C "$tree" -c user.name=probe -c user.email=probe@example.invalid commit --quiet -m after || fail "no commit"
(cd "$tree" && env -i PATH="$work/bin:/usr/local/bin:/usr/bin:/bin" HOME="$work/home" USER=runner TMPDIR="$work/tmp" CI=true LEGION_BASE_SHA="$base" timeout 1800 bash bazel/check-inventory.sh) > "$out/inventory.log" 2>&1
say "inventory: exit $?"; tail -n 12 "$out/inventory.log" | cut -c1-240 | twin inventory; gzip -kf "$out/inventory.log"; store "$out/inventory.log.gz"
say "memory.peak $(cat /sys/fs/cgroup/memory.peak 2> /dev/null), events $(tr '\n' ' ' < /sys/fs/cgroup/memory.events)"
say end
# A test that fails shows its log.
exit 1

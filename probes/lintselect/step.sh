#!/usr/bin/env bash
# Scratch, never merged (INFRA-9656). Runs the "Build and test" step of the commit before it, as its
# ci.yaml writes it (block.sh, taken from that commit), with real Bazel against CI's cache read-only.
# Usage: step.sh NAME edits|ordinary|own|heap|ends CPUS MEMORY_MB
#   edits, ordinary  the selection and the step after two edits of one analyzer: the first run after a change of
#         the rules, without the hour's limit, and an ordinary edit after it, in a new output directory.
#   own   the step for //..., with no lint in any cache: the run of the change itself.
#   heap  what Bazel holds once it has analyzed the lint of every package, on this tree and on its parent.
#   ends  a short selection, and a pass that ends well, finds something beside a failed test, is cut off
#         in the middle, loses its server, and has no time to start.
set -uo pipefail
name=$1 mode=rulesoff cpus=$3 memory=$4
here=$(dirname "$(readlink -f "$0")")
root=$(git -C "$here" rev-parse --show-toplevel)
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
work=/work/cache/lint-step out=/work/cache/lint-step/out tree=/work/cache/lint-step/tree
say() { printf 'STEP %s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/steps.txt"; }
fail() { say "FAILED: $*"; exit 1; }
mkdir -p "$work/home" "$work/tmp" "$work/bin" "$out" || fail "no work directory"
cp -a /work/bazel-repository-cache "$work/repository-cache" || fail "no repository cache"
cat > "$work/stamp.py" <<'PY'
import datetime, sys
for line in sys.stdin:
    print(datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f0Z"), line, end="", flush=True)
PY
# The tree under test is the parent of the probe's commit, with the whole history.
head=$(git -C "$root" rev-parse HEAD^)
git -C "$root" worktree add --quiet --detach "$tree" "$head" || fail "no worktree"
say "$name mode=$mode tree=$head; CPUs $(cut -d' ' -f1-2 /sys/fs/cgroup/cpu.max), memory $(< /sys/fs/cgroup/memory.max), $(grep -m1 'model name' /proc/cpuinfo)"
# The time limits are for the slower machine of the hosted runners' kind. Another one measures nothing here.
if [[ $mode == edits || $mode == ordinary ]] && ! grep -m1 'model name' /proc/cpuinfo | grep -q 8481C; then fail "UNKNOWN: not an Intel 8481C"; fi
curl -fsSL -o "$work/bin/bazel" https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 &&
  echo "bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  $work/bin/bazel" | sha256sum -c --quiet &&
  chmod +x "$work/bin/bazel" || fail "no Bazel"
# The commit of main that the tree under test holds.
base=$(< "$here/base.txt")
(cd "$root" && python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$work/change-base") || fail "no base snapshots"
sandbox=processwrapper-sandbox
if unshare --user --map-root-user true 2> /dev/null; then sandbox=linux-sandbox; fi
{
  echo "startup --host_jvm_args=-Xmx4g"
  echo "startup --host_jvm_args=-Xlog:gc,gc+cpu:file=$work/out/gc-%p.log:utctime,uptime"
  echo "startup --output_user_root=$work/root"
  echo "common:ci --color=no"
  echo 'common:ci --repo_env=GOPROXY=https://proxy.golang.org|direct'
  echo "common --repository_cache=$work/repository-cache"
  echo "common --repo_contents_cache=$work/repo-contents"
  echo "common --remote_cache=grpc://127.0.0.1:18902"
  echo "common --remote_upload_local_results=false"
  # ci stores what it ran in the shared store, where its rerun finds it. This pod's daemon uploads nothing
  # and keeps 4 GB, so what the pod ran is kept here; other results still come from the shared store.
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
  # After the workspace's own build:ci lines: a pod's HOST_RAM and HOST_CPUS are its node's.
  echo "build:ci --local_resources=cpu=$cpus"
  echo "build:ci --local_resources=memory=$memory"
  # The line that setup-bazel adds, with the digest that CI's test keys hold.
  bash "$tree/.github/actions/setup-bazel/sandbox-rc.sh" | sed -n '$p'
} > "$work/home/.bazelrc"
grep -q '^test --test_env=LEGION_TEST_SANDBOX=' "$work/home/.bazelrc" || fail "no sandbox line"
read -r url digest < <(python3 -I - "$tree/.github/ci-tools.yaml" <<'PY2'
import re, sys
for row in open(sys.argv[1]).read().split("\n  - name: ")[1:]:
    if row.split("\n", 1)[0].strip() == "bazel-diff":
        print(re.search(r"^    primary: (\S+)$", row, re.M).group(1), re.search(r"^    digest: (\S+)$", row, re.M).group(1))
PY2
)
curl -fsSL --retry 5 -o "$work/bin/bazel-diff" "$url" && echo "$digest  $work/bin/bazel-diff" | sha256sum -c --quiet && chmod +x "$work/bin/bazel-diff" || fail "no bazel-diff"
(exec 3<> /dev/tcp/127.0.0.1/18902) 2> /dev/null || fail "the pod has no cache daemon"

store() {
  local file
  for file in "$@"; do /work/bin/rt-store put "$file" "$name/$(basename "$file")" || say "not stored: $file"; done
}
beats() {
  local beat
  while sleep 240; do
    beat=$work/tmp/beat-$(date -u +%H%M%S).txt
    { ls -t "$out"/*.log | head -1; tail -n 2 "$(ls -t "$out"/*.log | head -1)"; } > "$beat" 2>&1
    /work/bin/rt-store put "$beat" "$name/beat/$(basename "$beat")"
    rm -f "$beat"
  done
}
beats > "$work/tmp/beats.log" 2>&1 & beating=$!
# Every 10 s: the time, the container's CPU use and throttling, its memory, how long its tasks waited for a CPU, for
# memory and for the disk, and the CPU time of the Bazel server alone (utime and stime, in ticks).
pressures() {
  local pid
  while sleep 10; do
    pid=$(cat "$work"/root/*/server/server.pid.txt 2> /dev/null | head -1)
    { date -u +%FT%TZ
      grep -E '^(usage_usec|nr_throttled|throttled_usec) ' /sys/fs/cgroup/cpu.stat
      echo "current $(cat /sys/fs/cgroup/memory.current)"
      grep -E '^(anon|file|workingset_refault_file|pgmajfault) ' /sys/fs/cgroup/memory.stat
      for kind in cpu memory io; do sed "s/^/$kind-/" "/sys/fs/cgroup/$kind.pressure"; done
      echo "server $(cut -d' ' -f14,15 "/proc/$pid/stat")"
    } 2> /dev/null | tr '\n' '\t'
    echo
  done > "$out/pressure.tsv"
}
pressures & pressing=$!
trap 'kill $beating $pressing 2> /dev/null' EXIT

analyzer=packages/envoy/internal/lint/lockwaits/lockwaits.go
heap() { # <case>: the most heap that Bazel's collector left in use, and the most it had before a collection
  python3 -I - "$1" "$out"/gc-*.log <<'PYTHON'
import re
import sys
after, before, full = [], [], 0
for path in sys.argv[2:]:
    for line in open(path):
        found = re.search(r"(Pause \w+)[^\n]* (\d+)M->(\d+)M\((\d+)M\)", line)
        if found:
            before.append(int(found[2]))
            after.append(int(found[3]))
            full += found[1] == "Pause Full"
print(f"STEP    heap {sys.argv[1]}: UNKNOWN, no collection read" if not after else
      f"STEP    heap {sys.argv[1]}: {len(after)} collections, {full} full; most in use after one {max(after)} MB, before one {max(before)} MB")
PYTHON
  local log
  for log in "$out"/gc-*.log; do gzip -c "$log" > "$out/$1-$(basename "$log").gz" && store "$out/$1-$(basename "$log").gz"; done
  mv "$out"/gc-*.log "$work/tmp/" 2> /dev/null
  cp "$out/pressure.tsv" "$out/$1-pressure.tsv" && store "$out/$1-pressure.tsv"
}
edit() { # <lines>: that many more lines at the top of one analyzer. The program holds line numbers and not the
  # comments' words, so another number of lines makes another lint program (check_program says whether it did).
  local n
  git -C "$tree" checkout -- "$analyzer"
  { for ((n = 0; n < $1; n++)); do echo "// planted by step.sh"; done; cat "$tree/$analyzer"; } > "$work/tmp/edited" && cp "$work/tmp/edited" "$tree/$analyzer"
}
check_program() { # <case>: whether an earlier case had the same lint program, whose results would be served
  local program digest
  program=$(find "$work/root" -path '*/bin/bazel/go/nogo_full_actual_/nogo_full_actual' -type f 2> /dev/null | head -1)
  if [[ -z $program ]]; then say "$1: lint program UNKNOWN, no file found"; return; fi
  digest=$(sha256sum < "$program" | cut -c1-16)
  if grep -qx "$digest" "$work/tmp/programs" 2> /dev/null; then say "$1: INVALID, an earlier case had the lint program $digest"; else say "$1: a new lint program, $digest"; fi
  echo "$digest" >> "$work/tmp/programs"
}
choose() { # <case>: what the selection step of ci.yaml names for the edited tree, on the server that the build then uses
  local temp=$work/select-$1 edited started
  started=$(date +%s)
  mkdir -p "$temp"
  git -C "$tree" -c user.name=probe -c user.email=probe@invalid commit --quiet --all --message "an edited analyzer" || fail "$1: no commit"
  edited=$(git -C "$tree" rev-parse HEAD)
  (cd "$tree" && env -i PATH="$work/bin:/usr/local/bin:/usr/bin:/bin" HOME="$work/home" USER=runner TMPDIR="$work/tmp" \
    BAZEL_REPOSITORY_CACHE="$work/repository-cache" CI=true GITHUB_ACTIONS=true GITHUB_WORKSPACE="$tree" RUNNER_TEMP="$temp" GITHUB_ENV="$temp/env" BAZEL="$work/bin/bazel" \
    TESTED_SHA="$edited" LEGION_BASE_SHA="$head" LEGION_BASE_KIND=pull-request LEGION_SELECT_ALL= \
    LEGION_BASE_SNAPSHOTS="$work/change-base" REGISTRY_MODE=head REGISTRY_BASE_SHA="$base" REGISTRY_HEAD_SHA="$head" \
    bash --noprofile --norc -e -o pipefail "$here/select.sh") > "$out/$1-select.log" 2>&1 || { tail -n 20 "$out/$1-select.log"; fail "$1: the selection step failed"; }
  store "$out/$1-select.log"
  cp "$temp/affected-targets.txt" "$work/tmp/selected-$1.txt" && cp "$work/tmp/selected-$1.txt" "$out/$1-selected.txt" && store "$out/$1-selected.txt"
  say "$1: selected $(wc -l < "$temp/affected-targets.txt") after $(($(date +%s) - started)) s; $(grep -cxE '(@@?)?//bazel/go:nogo' "$temp/affected-targets.txt") line names the lint program"
  # The edit stays in the tree, on the commit under test.
  git -C "$tree" reset --quiet "$head"
  chmod -R u+w "$temp" && rm -rf "$temp" && git -C "$tree" worktree prune
}
step() { # <case> <selection file> [sed expression on the step]...: the step, its exit, and what it said of the lint
  local case=$1 selection=$2 status=0 started temp=$work/temp-$1
  shift 2
  rm -rf "$temp" && mkdir -p "$temp"
  cp "$selection" "$temp/affected-targets.txt"
  cp "$here/block.sh" "$work/tmp/block-$case.sh"
  local change
  for change in "$@"; do
    sed "$change" "$work/tmp/block-$case.sh" > "$work/tmp/changed"
    ! cmp -s "$work/tmp/changed" "$work/tmp/block-$case.sh" || fail "$case: '$change' changes nothing"
    cp "$work/tmp/changed" "$work/tmp/block-$case.sh"
  done
  started=$(date +%s)
  say "$case starts, $(wc -l < "$selection") targets selected"
  (cd "$tree" && env -i PATH="$work/bin:/usr/local/bin:/usr/bin:/bin" HOME="$work/home" USER=runner TMPDIR="$work/tmp" \
    BAZEL_REPOSITORY_CACHE="$work/repository-cache" CI=true GITHUB_ACTIONS=true GITHUB_WORKSPACE="$tree" RUNNER_TEMP="$temp" BEP_DIR="$temp/bazel-bep" \
    GITHUB_EVENT_NAME=pull_request GITHUB_REPOSITORY=cybermonklabs/legion GITHUB_RUN_ID=1 GITHUB_RUN_ATTEMPT=1 GITHUB_JOB=ci \
    TESTED_SHA="$head" LEGION_SELECTION_COMPLETE="$head" LEGION_BASE_SHA="$base" LEGION_BASE_KIND=pull-request \
    LEGION_BASE_SNAPSHOTS="$work/change-base" REGISTRY_MODE=head REGISTRY_BASE_SHA="$base" REGISTRY_HEAD_SHA="$head" \
    bash --noprofile --norc -e -o pipefail "$work/tmp/block-$case.sh") 2>&1 |
    python3 "$work/stamp.py" > "$out/$case.log"
  status=${PIPESTATUS[0]}
  say "$case: the step ended with $status after $(($(date +%s) - started)) s"
  grep -E 'The lint of every package|INFO: Elapsed time|processes:|Executed [0-9]+ out of|FATAL|Server terminated' "$out/$case.log" | cut -d' ' -f2- | cut -c1-330 | sed 's/^/STEP    /' | tee -a "$out/steps.txt"
  # Each command's targets and how they ended, before the record renames the files.
  local events
  for events in build bep tests lint lint-tests; do
    [[ -f $temp/bazel-bep/$events.json ]] || continue
    python3 -I "$here/bep_targets.py" "$temp/bazel-bep/$events.json" > "$out/$case-$events-targets.tsv"
    say "$case: $events: $(cut -f2,3 "$out/$case-$events-targets.tsv" | sort | uniq -c | tr -s ' \t' ' ' | tr '\n' ';')"
    gzip -f "$out/$case-$events-targets.tsv" && store "$out/$case-$events-targets.tsv.gz"
  done
  (cd "$tree" && env RUNNER_TEMP="$temp" BEP_DIR="$temp/bazel-bep" TESTED_SHA="$head" \
    bash .github/scripts/ci-build-and-test.sh record producer "$case") &&
    python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); print("STEP    record:", {k: r[k] for k in ("command","termination","exit_code","event_file","tests_judged")}, len(r["failed_targets"]), "failed targets")' \
      "$temp/bazel-bep/ci-failed-targets.json"
  gzip -f "$out/$case.log"
  store "$out/$case.log.gz"
  local file
  for file in "$temp"/bazel-bep/*-exec.binpb.zst; do
    [[ -f $file ]] && cp "$file" "$out/$case-$(basename "$file")" && store "$out/$case-$(basename "$file")"
  done
  gzip -c "$temp/bazel-bep/lint.json" > "$out/$case-lint.json.gz" 2> /dev/null && store "$out/$case-lint.json.gz"
}


# main with #15219 (the commit under test), without and with the rules_go patch for equal lints, for one edit from a
# merge. Each side gets one lint program of its own by comment lines in the daemon's check, so that no cache of ci
# holds a lint of this probe.
barrier=packages/daemon/internal/daemon/barriercensus/barriercensus.go
clean() { git -C "$tree" reset --quiet --hard "$head" && git -C "$tree" clean -fdq || fail "no clean tree"; }
mark() { # FILE LINES: comment lines at the top of FILE
  local n
  [[ -f $tree/$1 ]] || fail "no $1"
  { for ((n = 0; n < $2; n++)); do echo "// planted by the probe"; done; echo; cat "$tree/$1"; } > "$work/tmp/marked" && cp "$work/tmp/marked" "$tree/$1"
}
patch_tree() { git -C "$tree" apply "$@" || fail "no patch: $*"; }
state() { # today|equal before|after
  clean
  if [[ $1 == equal ]]; then patch_tree "$here/patch-alone.patch"; mark "$barrier" 7; else mark "$barrier" 5; fi
  if [[ $2 == before ]]; then patch_tree "$here/before-normal.patch"; else
    # Lines that no merge has: no cache holds a compile of the edited package or of its readers.
    mark "$(< "$here/file-normal.txt")" 3
  fi
}
stop() { # end the server and take away its output directory
  (cd "$tree" && env -i PATH="$work/bin:/usr/bin:/bin" HOME="$work/home" bazel shutdown)
  say "disk with this output directory: $(df -B1G --output=used,avail /work | tail -n 1 | tr -s ' ') GiB used and free; output $(du -sBG "$work/root" 2> /dev/null | cut -f1)"
  chmod -R u+w "$work/root" && rm -rf "$work/root"
  store "$out/steps.txt"
  sleep 15
}
long='s/ci_bazel_prepare 3590/ci_bazel_prepare 14000/'
fill() { # STATE: every lint and compile of the tree before the edit, and no test binary
  state "$1" before
  mkdir -p "$work/kept-$1"
  ln -sfn "$work/kept-$1" "$work/disk-cache"
  # shellcheck disable=SC2016 # The step expands them.
  step "fill-$1" "$here/selected-normal.txt" "$long" 's/phases=(test-build test build)/phases=(build)/' 's/^  keep_going=0$/  keep_going=1/' \
    's|"$patterns" --build_tag_filters=-manual|& --output_groups=_validation|'
  # The tests that read findings of other tag sets and platforms hold them as inputs, not as validations.
  grep -E ':(go_vet|code_rules_vet)' "$here/selected-normal.txt" > "$work/tmp/vets.txt" || fail "no vet test selected"
  step "fill-$1-vets" "$work/tmp/vets.txt" "$long" 's/phases=(test-build test build)/phases=(build)/' 's/^  keep_going=0$/  keep_going=1/'
  stop
  say "kept $1: $(du -sBG "$work/kept-$1" | cut -f1)"
}
timed() { # STATE NUMBER: the two builds of ci's step after the edit, in a new output directory, from what the fill kept
  local case=normal-$1-$2 sweeping
  state "$1" after
  cp -al "$work/kept-$1" "$work/kept-run" || fail "no copy of the cache"
  ln -sfn "$work/kept-run" "$work/disk-cache"
  # A new large file, such as a test binary, is in the output directory already. Only the fill's files have a second name.
  while sleep 20; do find "$work/kept-run" -type f -links 1 -size +20M -mmin +0.3 -delete 2> /dev/null; done & sweeping=$!
  # shellcheck disable=SC2016
  step "$case" "$here/selected-normal.txt" "$long" 's/phases=(test-build test build)/phases=(test-build build)/' 's/^  keep_going=0$/  keep_going=1/' \
    's|"$patterns" --build_tests_only --test_tag_filters=-manual|& --execution_log_compact_file="$BEP_DIR/test-build-exec.binpb.zst"|'
  kill "$sweeping"
  stop
  rm -rf "$work/kept-run"
}
fill today
fill equal
timed today 1
timed equal 1
timed equal 2
timed today 2
say "memory.peak $(cat /sys/fs/cgroup/memory.peak 2> /dev/null), events $(tr '\n' ' ' < /sys/fs/cgroup/memory.events)"
df -h /work | tail -1
say end
store "$out/steps.txt"
# A test that fails shows its log.
exit 1

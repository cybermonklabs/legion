#!/usr/bin/env bash
# pass.sh LABELS_FILE: build, then run once, uncached, every test that LABELS_FILE lists; then run each
# one that failed alone, here and at the base (RT_SECOND_ROOT). Each phase has a limit of its own and
# prints its progress, so that a slow one still leaves its evidence in the log.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
candidate=$PWD base=${RT_SECOND_ROOT:?} labels=$PWD/${1:?} evidence=/work/evidence work=${RUNNER_TEMP:?}/pass
mkdir -p "$work" "$evidence"
tool=$work/bazel
curl -sSfL --retry 5 --max-time 300 -o "$tool" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $tool" | sha256sum -c -
chmod +x "$tool"
export BAZELISK_HOME=$work/bazelisk
flags=(--config=ci --keep_going --nocache_test_results --runs_per_test=1 --flaky_test_attempts=1 --disk_cache= --remote_cache= --noremote_accept_cached)
# phase NAME SECONDS SIDE BAZEL_ARGUMENT...: one Bazel command with its log in $evidence/NAME.log.
phase() {
  local name=$1 limit=$2 side=$3 started=$SECONDS status=0 watcher
  shift 3
  while sleep 240; do echo "PROGRESS $name $((SECONDS - started)) s: $(tr '\r' '\n' <"$evidence/$name.log" | grep -E '^\[|^(FAIL|TIMEOUT)' | tail -1 | cut -c1-160)"; done &
  watcher=$!
  (cd "${!side}" && exec timeout -k 60 "$limit" "$tool" --output_base="$work/$side" "$@") >"$evidence/$name.log" 2>&1 || status=$?
  kill "$watcher" 2>/dev/null || true
  wait "$watcher" 2>/dev/null || true
  echo "FACT $name exit $status after $((SECONDS - started)) s"
  return "$status"
}
summary() { grep -E '^//.* (PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY|INCOMPLETE)' "$1" || true; }

echo "FACT candidate=$(git rev-parse HEAD) base=$(git -C "$base" rev-parse HEAD) labels=$(wc -l <"$labels") libc=$(getconf GNU_LIBC_VERSION) cpus=$(nproc) shm=$(df -m --output=avail /dev/shm | tail -1)MiB"
for side in candidate base; do
  (cd "${!side}" && timeout 600 /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts) >"$evidence/bun-$side.log" 2>&1 || echo "FACT bun install failed at $side"
done
phase build 3600 candidate build "${flags[@]}" --config=test-env --config=ci-test-env --target_pattern_file="$labels" || tail -40 "$evidence/build.log"
archive=$work/candidate/execroot/_main/$(cd "$candidate" && "$tool" --output_base="$work/candidate" cquery "${flags[@]}" --config=test-env --config=ci-test-env --output=files //bazel/postgres:dispatch_snapshot 2>/dev/null || true)
echo "FACT archive $(sha256sum <"$archive" | cut -d' ' -f1) cpu=$(sed -n 's/^model name[^:]*: //p' /proc/cpuinfo | head -1) boot=$(cut -c1-8 /proc/sys/kernel/random/boot_id)"
phase test 3600 candidate test "${flags[@]}" --build_event_json_file="$evidence/bep.json" --target_pattern_file="$labels" || true
summary "$evidence/test.log" | sed 's/^/RESULT /'
{ grep -E '^Executed|^ERROR' "$evidence/test.log" || true; } | head -20 | sed 's/^/FACT /'
summary "$evidence/test.log" | { grep -v ' PASSED' || true; } | awk '{print $1}' >"$evidence/failed"
while read -r label; do
  path=${label#//} name=${label##*:}
  mkdir -p "$evidence/failed-logs/$name"
  cp -rL "$work/candidate/execroot/_main/bazel-out/k8-fastbuild/testlogs/${path%%:*}/$name/." "$evidence/failed-logs/$name/" 2>/dev/null || true
  echo "=== $label"
  tail -c 3000 "$evidence/failed-logs/$name/test.log" 2>/dev/null || true
done <"$evidence/failed"
if [[ -s $evidence/failed ]]; then
  for side in candidate base; do
    phase "alone-$side" 1500 "$side" test "${flags[@]}" --local_test_jobs=1 --target_pattern_file="$evidence/failed" || true
    summary "$evidence/alone-$side.log" | sed "s/^/ALONE $side /"
  done
fi

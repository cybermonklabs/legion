#!/usr/bin/env bash
# paired.sh PROFILE [LABEL...]: the same tests at the base (RT_SECOND_ROOT) and at this checkout, on
# this machine, in the order base, candidate, candidate, base. Both sides are built before the first
# test, and each round runs alone with the same flags, so the two sides get the same load.
# PROFILE cluster: 16 CPUs, six tests at once, sandboxes on the disk.
# PROFILE hosted: 4 CPUs, sandboxes and test directories in memory, as on GitHub's machine.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
candidate=$PWD base=${RT_SECOND_ROOT:?} profile=${1:?} evidence=/work/paired
shift
labels=("$@")
if [[ $# == 0 ]]; then
  labels=(//packages/envoy/internal/dispatch/api:api_{dispatch_cli,norace_counted}_test //packages/envoy/internal/dispatch/delivery:delivery_test)
  for shard in $(seq 2 16); do labels+=("//packages/envoy/internal/dispatch/delivery:delivery_test_shard_$shard"); done
fi
work=${RUNNER_TEMP:?}/pairwork
mkdir -p "$work" "$evidence"
tool=$work/bazel
curl -sSfL --retry 5 -o "$tool" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $tool" | sha256sum -c -
chmod +x "$tool"
export BAZELISK_HOME=$work/bazelisk
case $profile in
  cluster) pin=() flags=(--jobs=6 --local_test_jobs=6 --local_resources=cpu=16 --local_resources=memory=32768) ;;
  hosted)
    memory=/dev/shm/paired
    mkdir -p "$memory/sandbox" "$memory/tests"
    pin=(taskset -c "$(python3 -c 'import os; print(",".join(map(str, sorted(os.sched_getaffinity(0))[:4])))')")
    flags=(--jobs=64 --local_resources=cpu=4 --local_resources=memory=8192 "--sandbox_base=$memory/sandbox" "--test_tmpdir=$memory/tests")
    ;;
  *) echo "paired.sh: no profile $profile" >&2; exit 2 ;;
esac
flags+=(--config=ci --keep_going --nocache_test_results --runs_per_test=1 --flaky_test_attempts=1 --disk_cache= --remote_cache= --noremote_accept_cached)
bazel() { local side=$1; shift; (cd "${!side}" && "${pin[@]}" "$tool" --output_base="$work/$side" "$@"); }
echo "FACT base=$(git -C "$base" rev-parse HEAD) candidate=$(git rev-parse HEAD) profile=$profile labels=${#labels[@]}"
echo "FACT libc=$(getconf GNU_LIBC_VERSION) cpu=$(sed -n 's/^model name[^:]*: //p' /proc/cpuinfo | head -1) cpus=$(nproc) shm=$(df -m --output=avail /dev/shm | tail -1)MiB"
for side in base candidate; do
  if command -v bun >/dev/null; then
    (cd "${!side}" && /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts) >"$evidence/bun-$side.log" 2>&1 || echo "FACT bun install failed at $side"
  fi
  started=$SECONDS
  # The tests' own flags, so that the test rounds build nothing.
  pin_was=("${pin[@]}") pin=()
  bazel "$side" build "${flags[@]}" --jobs=HOST_CPUS --local_resources=cpu=HOST_CPUS --config=test-env --config=ci-test-env "${labels[@]}" >"$evidence/build-$side.log" 2>&1 || { tail -60 "$evidence/build-$side.log"; exit 1; }
  pin=("${pin_was[@]}")
  bazel "$side" shutdown
  echo "FACT built $side in $((SECONDS - started)) s"
done
archive=$work/candidate/execroot/_main/$(bazel candidate cquery --config=ci --output=files //bazel/postgres:dispatch_snapshot 2>/dev/null)
echo "FACT candidate archive $(sha256sum <"$archive" | cut -d' ' -f1)"
for side in base candidate; do echo "FACT migrations $side $(git -C "${!side}" rev-parse HEAD:packages/envoy/internal/dispatch/store/migrations)"; done
round=0
for side in ${PAIRED_ORDER:-base candidate candidate base}; do
  round=$((round + 1)) out=$evidence/$round-$side
  mkdir -p "$out"
  bazel "$side" build "${flags[@]}" --config=test-env --config=ci-test-env "${labels[@]}" >"$out/warm.log" 2>&1
  sync
  grep -H . /proc/pressure/{cpu,io,memory} >"$out/pressure-before" 2>/dev/null || true
  started=$EPOCHREALTIME status=0
  bazel "$side" test "${flags[@]}" --build_event_json_file="$out/bep.json" --execution_log_compact_file="$out/exec.zst" "${labels[@]}" >"$out/test.log" 2>&1 || status=$?
  ended=$EPOCHREALTIME
  grep -H . /proc/pressure/{cpu,io,memory} >"$out/pressure-after" 2>/dev/null || true
  echo "FACT round $round $side exit $status seconds $(((${ended/./} - ${started/./}) / 1000000))"
  for label in "${labels[@]}"; do
    path=${label#//}
    mkdir -p "$out/logs/${label##*:}"
    cp -rL "$work/$side/execroot/_main/bazel-out/k8-fastbuild/testlogs/${path%%:*}/${label##*:}/." "$out/logs/${label##*:}/" 2>/dev/null || echo "FACT no logs of $label in round $round"
  done
  bazel "$side" shutdown
done
python3 proof/paired.py "$evidence"

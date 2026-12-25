#!/usr/bin/env bash
# Usage: row317-fix-check.sh <out dir> <base checkout>
#
# At the checkout this runs in (the head) and at <base checkout>:
#   1. the head links //bazel/sh:test_path_refuse with the patched toolchain and runs it, and the
#      patched zig-wrapper.zig passes its own tests under the Zig the toolchain fetched;
#   2. each side links //bazel/sh:test_path_refuse three times from an empty Zig cache, and the
#      CppLink action's time is read from Bazel's profile;
#   3. the build graph of each Bazel target a release workflow builds is searched for a link
#      action, and every go_binary and cc_binary under the shipped commands is built and started.
set -u -o pipefail

out=${1:?out dir}
base_ws=${2:?base checkout}
head_ws=$(pwd)
mkdir -p "$out"

bindir=$(mktemp -d "${RUNNER_TEMP:-/tmp}/row317-bin.XXXXXXXX")
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
bazel_row=bazel
[[ $(uname -m) == aarch64 ]] && bazel_row=bazel-aarch64
ci_tools_fetch "$bazel_row" "$bindir/bazel" || exit 2
chmod 755 "$bindir/bazel"

bz() { (cd "$1" && shift && "$bindir/bazel" --host_jvm_args=-Xmx6g "$@"); }

echo "== head $(git -C "$head_ws" rev-parse HEAD), base $(git -C "$base_ws" rev-parse HEAD)"
echo "nproc $(nproc), cpu.max $(cat /sys/fs/cgroup/cpu.max 2>/dev/null)"

echo "== 1. head: link and run //bazel/sh:test_path_refuse"
bz "$head_ws" build --config=ci //bazel/sh:test_path_refuse 2>&1 | tail -n 30
echo "build exit ${PIPESTATUS[0]}"
exec_root=$(bz "$head_ws" info --config=ci execution_root)
output_base=$(bz "$head_ws" info --config=ci output_base)
refuse=$exec_root/$(bz "$head_ws" cquery --config=ci --output=files //bazel/sh:test_path_refuse 2>/dev/null)
"$refuse"
echo "test_path_refuse exit $? (127 expected)"
zig_config=$output_base/external/hermetic_cc_toolchain++toolchains+zig_config
echo "zig version: $("$zig_config/zig" version)"
wrapper_src=$output_base/external/hermetic_cc_toolchain+/toolchain/zig-wrapper.zig
grep -n -E 'pub fn main|process.replace' "$wrapper_src"
zig_test=$(mktemp -d "${RUNNER_TEMP:-/tmp}/row317-zigtest.XXXXXXXX")
(cd "$zig_test" && ZIG_GLOBAL_CACHE_DIR=$zig_test/cache ZIG_LOCAL_CACHE_DIR=$zig_test/cache \
  "$zig_config/zig" test "$wrapper_src")
echo "zig test zig-wrapper.zig exit $?"
bz "$head_ws" shutdown

echo "== 2. cold link: base and head, three times each, from an empty Zig cache"
printf 'side\trun\tcpplink_ms\tbuild_exit\n' >"$out/cold-link.tsv"
for run in 1 2 3; do
  for side in base head; do
    ws=$head_ws
    [[ $side == base ]] && ws=$base_ws
    bz "$ws" clean >/dev/null 2>&1
    rm -rf /tmp/zig-cache
    prof=$out/profile-$side-$run.json
    bz "$ws" build --config=ci --disk_cache= --noremote_accept_cached --profile="$prof" \
      //bazel/sh:test_path_refuse >"$out/build-$side-$run.log" 2>&1
    rc=$?
    ms=$(python3 - "$prof" <<'PY'
import json, sys
events = json.load(open(sys.argv[1]))
events = events["traceEvents"] if isinstance(events, dict) else events
durs = [e["dur"] for e in events if e.get("ph") == "X" and "Linking bazel/sh/test_path_refuse" in e.get("name", "")]
print(round(max(durs) / 1000) if durs else "none")
PY
)
    printf '%s\t%s\t%s\t%s\n' "$side" "$run" "$ms" "$rc" | tee -a "$out/cold-link.tsv"
    bz "$ws" shutdown
  done
done

echo "== 3a. link actions in the build graph of the Bazel targets a release workflow builds"
grep -rhoE 'bazel (build|run) [^|;&]*//[^ "]+' "$head_ws/.github/workflows" | sort -u
for target in //bazel/images/nats-hub:index; do
  echo "-- $target"
  bz "$head_ws" aquery --config=ci "mnemonic('CppLink|GoLink', deps($target))" --output=summary 2>&1 | tail -n 12
done

echo "== 3b. the go_binary of each command a release workflow or image ships, as Bazel links it"
binaries=(
  //packages/daemon/cmd/legion:legion
  //packages/daemon/cmd/legiond:legiond
  //packages/envoy/cmd/listener:listener
  //packages/envoy/cmd/envoy-probe:envoy-probe
  //packages/envoy/cmd/dispatch:dispatch
  //packages/envoy/cmd/cipherd:cipherd
  //packages/envoy/cmd/cipher:cipher
  //packages/envoy/cmd/event-jobs:event-jobs
  //packages/envoy/cmd/intake-receiver:intake-receiver
  //packages/envoy/cmd/merge-window:merge-window
  //packages/envoy/infra/cmd/envoy-infra:envoy-infra
  //tools/moves/cmd/legion-carry:legion-carry
)
bz "$head_ws" aquery --config=ci "mnemonic('GoLink', set(${binaries[*]}))" --output=jsonproto 2>/dev/null >"$out/golink.json"
python3 - "$out/golink.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
targets = {t["id"]: t["label"] for t in d.get("targets", [])}
for a in d.get("actions", []):
    args = a.get("arguments", [])
    extld = args[args.index("-extld") + 1] if "-extld" in args else "none"
    print(f"{targets.get(a['targetId'])}: GoLink -extld {extld}")
PY
bz "$head_ws" build --config=ci --keep_going "${binaries[@]}" >"$out/build-binaries.log" 2>&1
echo "build exit $?"
tail -n 15 "$out/build-binaries.log"
printf 'target\tinterp\tlinker\tstart_exit\tfirst_line\n' >"$out/binaries.tsv"
for t in "${binaries[@]}"; do
  f=$exec_root/$(bz "$head_ws" cquery --config=ci --output=files "$t" 2>/dev/null | head -n 1)
  if [[ ! -f $f || ! -x $f ]]; then
    printf '%s\tnot built\t\t\t\n' "$t" | tee -a "$out/binaries.tsv"
    continue
  fi
  interp=$(readelf -lW "$f" 2>/dev/null | grep -oE 'interpreter: [^]]+' | head -n 1)
  linker=$(readelf -p .comment "$f" 2>/dev/null | grep -oE 'Linker: LLD [0-9.]+' | head -n 1)
  timeout 10 "$f" --help </dev/null >"$out/start.out" 2>&1
  rc=$?
  first=$(head -n 1 "$out/start.out")
  printf '%s\t%s\t%s\t%s\t%s\n' "$t" "${interp:-static}" "${linker:-none}" "$rc" "$first" | tee -a "$out/binaries.tsv"
done
bz "$head_ws" shutdown
echo "== done"

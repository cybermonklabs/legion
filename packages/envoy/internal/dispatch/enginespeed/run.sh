#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
work=${WORK:-/work/tmp/speed}
OUT=${OUT:-/work/out/speed}
mkdir -p "$work/llvm" "$work/tmp" "$OUT"

layer=sha256:e2b9f0ff250b0d9a4bb8bbe80c303fcac9ea81702e44671deba8705736adb82f
if ! [[ -x $work/llvm/bin/clang ]]; then
  token=$(curl -fsS "https://ghcr.io/token?scope=repository:cybermonklabs/legion/ci:pull" | sed 's/.*"token":"\([^"]*\)".*/\1/')
  curl -fsSL -H "Authorization: Bearer $token" -o "$work/llvm.tgz" "https://ghcr.io/v2/cybermonklabs/legion/ci/blobs/$layer"
  echo "${layer#sha256:}  $work/llvm.tgz" | sha256sum -c -
  tar -xzf "$work/llvm.tgz" --strip-components=2 -C "$work/llvm" opt/llvm
fi
export CGO_ENABLED=1 CC=$work/llvm/bin/clang CXX=$work/llvm/bin/clang++ TMPDIR=$work/tmp GOFLAGS=
export CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -fuse-ld=lld -nostdlib++'

{
  grep -m1 'model name' /proc/cpuinfo
  echo "processors: $(nproc); cgroup: $(cat /sys/fs/cgroup/cpu.max 2>/dev/null || true); kernel: $(uname -r)"
  git -C "$here" rev-parse HEAD || true
} | tee "$OUT/machine.txt"
cd "$here/../../.."
[[ -z ${ENGINE_FILE:-} ]] || cp "$here/$ENGINE_FILE" internal/dispatch/mdengine/engine.js
sha256sum internal/dispatch/mdengine/engine.js | tee -a "$OUT/machine.txt"
go build -o "$work/enginespeed" ./internal/dispatch/enginespeed
if [[ ${1:-} == limits ]]; then
  shift
  go test ./internal/dispatch/mdengine -count=1 -v 2>&1 | tee "$OUT/limits.txt"
fi
read -ra settings <<<"${SETTINGS:-as-built}"
number=0
for flags in "$@"; do
  number=$((number + 1))
  last=0
  [[ $flags != *'{start}'* ]] || last=$((${STARTS:-10} - 1))
  for start in $(seq 0 "$last"); do
    for setting in "${settings[@]}"; do
      each=${flags//'{start}'/$start}
      [[ $start == 0 ]] || each=${each//-compare/}
      [[ $setting == as-built ]] || each+=" -v8 $setting"
      echo "=== run $number: $each"
      eval "\"$work/enginespeed\" $each -raw \"$OUT/raw-$number-$start$setting.tsv\"" 2>&1 | tee -a "$OUT/run-$setting-$number.txt"
    done
  done
done
for setting in "${settings[@]}"; do
  echo "=== verdict: $setting"
  cat "$OUT"/run-"$setting"-*.txt | "$work/enginespeed" -mode verdict
done

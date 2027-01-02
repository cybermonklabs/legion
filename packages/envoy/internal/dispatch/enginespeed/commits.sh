#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
work=${WORK:-/work/tmp/speed}
OUT=${OUT:-/work/out/speed}
bash "$here/run.sh"
export CGO_ENABLED=1 CC=$work/llvm/bin/clang CXX=$work/llvm/bin/clang++ TMPDIR=$work/tmp GOFLAGS=
export CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -fuse-ld=lld -nostdlib++'
read -ra commits <<<"$COMMITS"
for commit in "${commits[@]}"; do
  if ! [[ -d $work/$commit ]]; then
    git init -q "$work/$commit"
    git -C "$work/$commit" fetch -q --depth 1 https://github.com/cybermonklabs/legion.git "$commit"
    git -C "$work/$commit" checkout -q FETCH_HEAD
  fi
  (cd "$work/$commit/packages/envoy" && go build -o "$work/enginespeed-$commit" ./internal/dispatch/enginespeed)
done
for start in $(seq 0 $((${STARTS:-10} - 1))); do
  for commit in "${commits[@]}"; do
    echo "=== run $start: commit -v8 $commit"
    (cd "$here/../../.." && eval "\"$work/enginespeed-$commit\" ${1//'{start}'/$start}") 2>&1 | tee -a "$OUT/commit-$commit.txt"
  done
done
for commit in "${commits[@]}"; do
  echo "=== verdict: $commit"
  "$work/enginespeed-${commits[-1]}" -mode verdict <"$OUT/commit-$commit.txt"
done

#!/bin/bash
# Measures uploads with the editor's code in V8 and with the Go copy. usage: limits.sh <uploads of each kind>
cd "$(dirname "$0")/../../../.." || exit 1
work=${WORK:-/work/tmp/limits}; mkdir -p "$work/llvm" "$work/tmp"
layer=sha256:e2b9f0ff250b0d9a4bb8bbe80c303fcac9ea81702e44671deba8705736adb82f
if ! [ -x "$work/llvm/bin/clang" ]; then
  token=$(curl -fsS "https://ghcr.io/token?scope=repository:cybermonklabs/legion/ci:pull" | sed 's/.*"token":"\([^"]*\)".*/\1/')
  curl -fsSL -H "Authorization: Bearer $token" -o "$work/llvm.tgz" "https://ghcr.io/v2/cybermonklabs/legion/ci/blobs/$layer"
  echo "${layer#sha256:}  $work/llvm.tgz" | sha256sum -c - && tar -xzf "$work/llvm.tgz" --strip-components=2 -C "$work/llvm" opt/llvm
fi
bash internal/dispatch/docupload/scratch_engine/bundle.sh || exit 1
export CGO_ENABLED=1 CC=$work/llvm/bin/clang CXX=$work/llvm/bin/clang++ TMPDIR=$work/tmp
export CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -fuse-ld=lld -nostdlib++'
grep -m1 'model name' /proc/cpuinfo; echo "processors $(nproc)"
go test -tags limits,editorengine -c -o /tmp/limits.test ./internal/dispatch/docupload || exit 1
cd internal/dispatch/docupload && LIMITS_ONLY="${LIMITS_ONLY:-$(cat scratch_engine/only 2>/dev/null)}" LIMITS_COUNT=${LIMITS_COUNT:-60} /tmp/limits.test -test.timeout 40m -test.run TestLimits 2>&1 | cut -c1-700

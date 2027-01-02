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
git fetch -q --depth 1 https://github.com/cybermonklabs/legion 3370623f76 2>/dev/null || git fetch -q --depth 1 https://github.com/cybermonklabs/legion refs/heads/infra-10564/measure
git checkout -q FETCH_HEAD -- internal/dispatch/mdengine && rm -f internal/dispatch/mdengine/limits_test.go
cp internal/dispatch/docupload/scratch_engine/engine.js internal/dispatch/mdengine/engine.js
export CGO_ENABLED=1 CC=$work/llvm/bin/clang CXX=$work/llvm/bin/clang++ TMPDIR=$work/tmp
export CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -fuse-ld=lld -nostdlib++'
go get github.com/tommie/v8go@v0.45.0 2>&1 | tail -3
grep -m1 'model name' /proc/cpuinfo; echo "processors $(nproc)"
measure() { go test -tags limits -c -o /tmp/limits.test ./internal/dispatch/docupload; }
measure || { export GOWORK=off GOFLAGS=-mod=mod; measure; } || exit 1
cd internal/dispatch/docupload && LIMITS_COUNT=${LIMITS_COUNT:-60} /tmp/limits.test -test.timeout 40m -test.run TestLimits 2>&1 | cut -c1-700

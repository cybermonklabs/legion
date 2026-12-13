#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
mode=${1:?use small or full}
case "$mode" in small|full) ;; *) echo 'use small or full' >&2; exit 2 ;; esac
: "${RT_SECOND_ROOT:?the runner must supply --second-ref}"
: "${RT_STORE:?the runner must supply --store-key}"
: "${DISPATCH_TEST_DATABASE_URL:?the runner must supply its isolated Postgres}"
: "${RT_ARTIFACTS:=/work/capture-out}"
w=6cece6d2631cdcae657df24b08c873a9acc6e08d
work=$(mktemp -d "${TMPDIR:?}/identifier-capture.XXXXXXXX")
mkdir -p "$work/build" "$RT_ARTIFACTS/private"
if "$RT_STORE" get warning-build.tar.gz "$work/warning-build.tar.gz"; then
  tar -xzf "$work/warning-build.tar.gz" -C "$work/build"
  test "$(cat "$work/build/COMMIT")" = "$w"
  echo 'capture build reused'
else
  test "$(git -c safe.directory='*' -C "$RT_SECOND_ROOT" rev-parse HEAD)" = "$w"
  started=$SECONDS
  # The second checkout can belong to another uid; go build's VCS stamp runs git there.
  GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=safe.directory GIT_CONFIG_VALUE_0='*' \
    CGO_ENABLED=0 GOOS=linux go -C "$RT_SECOND_ROOT/packages/envoy" build \
    -ldflags "-X main.buildCommit=$w -X github.com/sjawhar/envoy/internal/buildversion.commit=$w" \
    -o "$work/build/envoy-dispatch" ./cmd/dispatch
  printf '%s\n' "$w" >"$work/build/COMMIT"
  printf '{"build_seconds":%s}\n' "$((SECONDS-started))" >"$work/build/timing.json"
  go version -m "$work/build/envoy-dispatch" >"$work/build/go-build-info.txt"
  sha256sum "$work/build/envoy-dispatch" >"$work/build/binary.sha256"
  tar -czf "$work/warning-build.tar.gz" -C "$work/build" .
  "$RT_STORE" put "$work/warning-build.tar.gz" warning-build.tar.gz
fi
cp "$work/build/timing.json" "$work/build/go-build-info.txt" "$work/build/binary.sha256" "$RT_ARTIFACTS/"
CAPTURE_W_BIN="$work/build/envoy-dispatch" CAPTURE_OUT="$RT_ARTIFACTS" CAPTURE_MODE="$mode" \
  go -C "$root/packages/envoy" test -tags e2e ./cmd/dispatch/identifiercapture -run '^TestCaptureIdentifierRefusalFixtures$' -count=1 -v -timeout=50m

#!/usr/bin/env bash
set -euo pipefail
if [ $# -ne 1 ]; then
  echo "usage: connection-marks.sh <golangci-lint>  (go run ./cmd/dispatch-modules build-golangci-lint <path> builds the pinned one)" >&2
  exit 2
fi
cd "$(dirname "$0")/.."
export GOWORK=off
config=.golangci-connections.yml
failed=0
"$1" run --config "$config" ./... || failed=1
left_out=$(sed -nE "s|^ *- path: \^(.*) # a test's own database, in no program of the image\$|\1|p" "$config")
if [ -z "$left_out" ]; then
  echo "connection-marks: $config names no path of a test's own database" >&2
  exit 2
fi
module=$(go list -m)
programs=$(sed -nE 's|^.*[[:space:]]go[[:space:]]+build[[:space:]].*[[:space:]](\./cmd/[a-z-]+)([[:space:]].*)?$|\1|p' docker/Dockerfile | sort -u)
if [ -z "$programs" ]; then
  echo "connection-marks: docker/Dockerfile names no program that it builds" >&2
  exit 2
fi
for program in $programs; do
  dir=.
  [ -d "$program" ] || dir=infra
  packages=$(cd "$dir" && go list -deps "$program")
  while read -r package; do
    if [[ "${package#"$module"/}/" =~ ^$left_out ]]; then
      echo "connection-marks: $program of the image contains $package, which $config leaves out as a test's own database" >&2
      failed=1
    fi
  done <<<"$packages"
  echo "connection-marks: $program contains $(wc -l <<<"$packages") packages"
done
exit "$failed"

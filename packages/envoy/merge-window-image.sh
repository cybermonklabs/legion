#!/usr/bin/env bash
# packages/envoy/merge-window-image.sh: the harness of //packages/envoy:merge_window_image, a
# requires-docker test (bazel/sh/defs.bzl). It builds the merge window worker's image in the test's
# Docker with bazel/images/build-offline.sh, which reads each base image from the one the test
# loaded and each named context from the test's runfiles, under a tag of this run's own,
# legion-merge-window:test-<random>, and removes that image when it is done, whether the build
# passed or failed. The build's failure is the test's failure. The image is published nowhere:
# release-envoy-listener.yaml builds the image it releases from the same Dockerfile.
#
# Usage: packages/envoy/merge-window-image.sh <docker buildx build argument>... <context>
# It runs from the root of its harness copy (bazel/sh/harness.sh), where build-offline.sh is at
# bazel/images/build-offline.sh.
# Exit: build-offline.sh's status, or 1 when the build passed and its image could not be removed;
# 2 a usage error.
# packages/envoy/merge-window-image.test.sh tests it.
set -euo pipefail

name=merge-window-image.sh
if [ "$#" -eq 0 ]; then
  echo "usage: $name <docker buildx build argument>... <context>" >&2
  exit 2
fi

scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/merge-window-image.XXXXXXXX")
tag="legion-merge-window:test-${scratch##*.}"
cleanup() {
  local status=$?
  if docker image inspect "$tag" >/dev/null 2>&1; then
    docker image rm "$tag" >/dev/null || {
      echo "$name: the image $tag could not be removed" >&2
      [ "$status" -ne 0 ] || status=1
    }
  fi
  rm -rf "$scratch"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

echo "$name: building under $tag"
bash bazel/images/build-offline.sh --tag "$tag" "$@"

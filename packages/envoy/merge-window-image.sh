#!/usr/bin/env bash
# packages/envoy/merge-window-image.sh: the build that //packages/envoy:merge_window_image runs. It
# sets MERGE_WINDOW_IMAGE to legion-merge-window:<the checkout's HEAD>, the tag the merge window
# image's CI job gave its build (legion-merge-window:<the commit it built>), and runs
# `docker buildx build --tag "$MERGE_WINDOW_IMAGE"` with its own arguments: the build's options, its
# Dockerfile and its context. The target's args name those, so that
# .github/scripts/check-image-trigger-paths.sh reads the build from them.
#
# Usage: packages/envoy/merge-window-image.sh <docker buildx build argument>...
# It runs from the root of its checkout, wherever it is started.
# Exit: docker's status; 1 when the checkout has no HEAD commit to tag the image with (the message
# names MERGE_WINDOW_IMAGE, and docker does not run); 2 a usage error.
# packages/envoy/merge-window-image.test.sh tests it.
set -euo pipefail

name=merge-window-image.sh
if [ $# -eq 0 ]; then
  echo "usage: $name <docker buildx build argument>..." >&2
  exit 2
fi
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

head=$(git rev-parse --verify --quiet 'HEAD^{commit}') || {
  echo "$name: MERGE_WINDOW_IMAGE cannot be set: $PWD has no HEAD commit (git rev-parse HEAD), whose id tags the image legion-merge-window:<commit>" >&2
  exit 1
}
export MERGE_WINDOW_IMAGE="legion-merge-window:$head"
echo "$name: MERGE_WINDOW_IMAGE=$MERGE_WINDOW_IMAGE"
exec docker buildx build --tag "$MERGE_WINDOW_IMAGE" "$@"

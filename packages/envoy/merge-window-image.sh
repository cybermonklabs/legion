#!/usr/bin/env bash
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

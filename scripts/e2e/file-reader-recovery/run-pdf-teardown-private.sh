#!/usr/bin/env bash
set -euo pipefail
pinned=$1
tree=$2
bundle_generation=$3
bundle_digest=$4
patch_name=$5
patch_generation=$6
patch_digest=$7
selector=$8
shift 8
root="${LEGION_VIEWER_WORKDIR:?}"
driver=$(base64 -w0 "$root/check-pdf-teardown-private.sh")
printf -v args '%q ' "$pinned" "$tree" ef8fa44d7196436af17d4c15063608d3c4f26187 309f9cade8b88b348008364eab242b2e2849a646 "$selector"
exec env -u GIT_INDEX_FILE "$LEGION_REMOTE_TEST" \
  --ref 422e5eecb3967f589544a99875c9f0ee0dede5a7 \
  --owner "${LEGION_BUILD_OWNER:?}" --project "${LEGION_BUILD_PROJECT:?}" --browser --cpus 8 --mem 12Gi --deadline 1800 \
  --artifacts /work/out \
  --input "viewer.bundle=${LEGION_VIEWER_INPUT_PREFIX:?}/$pinned.bundle#$bundle_generation@$bundle_digest" \
  --input "pdf-tests.patch=${LEGION_VIEWER_INPUT_PREFIX:?}/verification/$patch_name#$patch_generation@$patch_digest" \
  --out "$root/viewer-pdf-teardown-${pinned:0:8}.log" "$@" \
  --sh "set -euo pipefail; printf %s $driver | base64 -d | bash -s -- $args"

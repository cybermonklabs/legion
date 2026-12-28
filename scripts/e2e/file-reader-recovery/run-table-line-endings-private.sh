#!/usr/bin/env bash
set -euo pipefail
pinned=$1
tree=$2
bundle_generation=$3
bundle_digest=$4
patch_name=$5
patch_generation=$6
patch_digest=$7
shift 7
root="${LEGION_VIEWER_WORKDIR:?}"
driver=$(base64 -w0 "$root/check-table-line-endings-private.sh")
printf -v args '%q ' "$pinned" "$tree"
exec env -u GIT_INDEX_FILE "$LEGION_REMOTE_TEST" \
  --ref 422e5eecb3967f589544a99875c9f0ee0dede5a7 \
  --owner "${LEGION_BUILD_OWNER:?}" --project "${LEGION_BUILD_PROJECT:?}" --browser --cpus 8 --mem 12Gi --deadline 1800 \
  --artifacts /work/out \
  --input "viewer.bundle=${LEGION_VIEWER_INPUT_PREFIX:?}/$pinned.bundle#$bundle_generation@$bundle_digest" \
  --input "table-tests.patch=${LEGION_VIEWER_INPUT_PREFIX:?}/verification/$patch_name#$patch_generation@$patch_digest" \
  --input "table-timing.e2e.ts=${LEGION_VIEWER_INPUT_PREFIX:?}/verification/49bc600c43f1-table-timing.e2e.ts#1798412443478623@49bc600c43f141419dd2e919dd732bf80f91fd8eafc106e5a351bd49bad77767" \
  --out "$root/viewer-table-line-endings-${pinned:0:8}.log" "$@" \
  --sh "set -euo pipefail; printf %s $driver | base64 -d | bash -s -- $args"

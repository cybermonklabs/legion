#!/usr/bin/env bash
set -euo pipefail
root="${LEGION_VIEWER_WORKDIR:?}"
driver=$(base64 -w0 "$root/check-html-media-private.sh")
exec env -u GIT_INDEX_FILE "$LEGION_REMOTE_TEST" \
  --ref 422e5eecb3967f589544a99875c9f0ee0dede5a7 \
  --owner "${LEGION_BUILD_OWNER:?}" --project "${LEGION_BUILD_PROJECT:?}" --browser --cpus 8 --mem 12Gi --deadline 1200 \
  --artifacts /work/out \
  --input "viewer.bundle=${LEGION_VIEWER_INPUT_PREFIX:?}/97b59648d62806f9e7126de8d42b3faf5766f120.bundle#1798412026779514@efe93b92f032c1b7cf5597e9fbd06f7f323ea860b167d74203ca4ced5b0f99e2" \
  --out "$root/viewer-html-media-97b59648.log" "$@" \
  --sh "set -euo pipefail; printf %s $driver | base64 -d | bash -s -- 97b59648d62806f9e7126de8d42b3faf5766f120 6990a2ec3fd1958df71ed3b30b24edbb3b19d93b"

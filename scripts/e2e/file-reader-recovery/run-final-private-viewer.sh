#!/usr/bin/env bash
set -euo pipefail

root="${LEGION_VIEWER_WORKDIR:?}"
driver=$(base64 -w0 "$root/check-viewer-composition.sh")
markdown=$(base64 -w0 "$root/measure-verified-markdown.e2e.ts")
table=$(base64 -w0 "$root/measure-verified-table.e2e.ts")
exec env -u GIT_INDEX_FILE "$LEGION_REMOTE_TEST" \
  --ref 422e5eecb3967f589544a99875c9f0ee0dede5a7 \
  --owner "${LEGION_BUILD_OWNER:?}" --project "${LEGION_BUILD_PROJECT:?}" --browser --cpus 8 --mem 12Gi --deadline 3000 \
  --artifacts /work/out \
  --input "viewer.bundle=${LEGION_VIEWER_INPUT_PREFIX:?}/ee2fdbeb5cac452d9bd80524f45a5a3e3274224a.bundle#1798396831686605@b08caa31781b1f6e866a28be0159d9a7bee562ac590f643c6d6f94a346b91b2a" \
  --out "$root/viewer-composition-ee2fdbeb5.log" "$@" \
  --sh "set -euo pipefail; printf %s $driver | base64 -d | bash -s -- ee2fdbeb5cac452d9bd80524f45a5a3e3274224a c3bc8df7a0acf2f71e6de725884cac0be3a68d88 $markdown $table"

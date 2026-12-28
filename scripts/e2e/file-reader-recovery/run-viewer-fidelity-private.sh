#!/usr/bin/env bash
set -euo pipefail
phase=$1
pinned=$2
tree=$3
generation=$4
digest=$5
shift 5
root="${LEGION_VIEWER_WORKDIR:?}"
driver=$(base64 -w0 "$root/check-viewer-fidelity-private.sh")
inputs=(--input "viewer.bundle=${LEGION_VIEWER_INPUT_PREFIX:?}/$pinned.bundle#$generation@$digest")
case "$phase" in
  red)
    inputs+=(--input "viewer-red.patch=${LEGION_VIEWER_INPUT_PREFIX:?}/verification/f48a00202404-viewer-red.patch#1798412483857297@f48a0020240463e967d9eddc38893dc1bb297fa3c3b3f3b4570a1ff4e6d28dda")
    selectors='invalid CSV quoting|sorts adjacent 64-bit integers|displays exact JSON number tokens|displays a line break|formats and keeps raw HTML inert|fallback reports why text is unavailable|a long Markdown file preserves its paragraphs'
    printf -v args '%q ' "$phase" "$pinned" "$tree" "$selectors"
    ;;
  green)
    inputs+=(--input "markdown-timing.e2e.ts=${LEGION_VIEWER_INPUT_PREFIX:?}/verification/369b52388c89-markdown-timing.e2e.ts#1798412443393938@369b52388c8960c87d6a8ade16e9709e424e529814892e9a368231e2b1cf0946"
      --input "table-timing.e2e.ts=${LEGION_VIEWER_INPUT_PREFIX:?}/verification/49bc600c43f1-table-timing.e2e.ts#1798412443478623@49bc600c43f141419dd2e919dd732bf80f91fd8eafc106e5a351bd49bad77767"
      --input "object-store-witness.patch=${LEGION_VIEWER_INPUT_PREFIX:?}/verification/3df9f41bb6c1-object-store-witness.patch#1798412443569013@3df9f41bb6c11b5917537daa35b5e81128575be1afd418af854fcfdeb34f99b4")
    printf -v args '%q ' "$phase" "$pinned" "$tree"
    ;;
  *) exit 64 ;;
esac
exec env -u GIT_INDEX_FILE "$LEGION_REMOTE_TEST" \
  --ref 422e5eecb3967f589544a99875c9f0ee0dede5a7 \
  --owner "${LEGION_BUILD_OWNER:?}" --project "${LEGION_BUILD_PROJECT:?}" --browser --cpus 8 --mem 12Gi --deadline 1800 \
  --artifacts /work/out "${inputs[@]}" \
  --out "$root/viewer-fidelity-$phase-${pinned:0:8}.log" "$@" \
  --sh "set -euo pipefail; printf %s $driver | base64 -d | bash -s -- $args"

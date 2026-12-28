#!/usr/bin/env bash
set -euo pipefail
pinned=$1
tree=$2
bundle_generation=$3
bundle_digest=$4
tsv_generation=$5
tsv_digest=$6
html_selector=$7
pdf_count=$8
shift 8
root="${LEGION_VIEWER_WORKDIR:?}"
driver=$(base64 -w0 "$root/check-disposable-viewer-private.sh")
printf -v args '%q ' "$pinned" "$tree" "$html_selector" "$pdf_count"
receipt=$root/viewer-disposable-${pinned:0:8}.launch.log
if [[ "${1:-}" == "--dry-run" ]]; then
  receipt=$root/viewer-disposable-${pinned:0:8}.admission.log
fi
inputs=(--input "viewer.bundle=${LEGION_VIEWER_INPUT_PREFIX:?}/$pinned.bundle#$bundle_generation@$bundle_digest")
if [[ "$tsv_generation" != 0 ]]; then
  inputs+=(--input "tsv-timing.e2e.ts=${LEGION_VIEWER_INPUT_PREFIX:?}/verification/${tsv_digest:0:12}-tsv-timing.e2e.ts#$tsv_generation@$tsv_digest")
fi
env -u GIT_INDEX_FILE "$LEGION_REMOTE_TEST" \
  --ref 422e5eecb3967f589544a99875c9f0ee0dede5a7 \
  --owner "${LEGION_BUILD_OWNER:?}" --project "${LEGION_BUILD_PROJECT:?}" --browser --cpus 8 --mem 12Gi --deadline 1800 \
  --artifacts /work/out \
  "${inputs[@]}" \
  --out "$root/viewer-disposable-${pinned:0:8}.log" "$@" \
  --sh "set -euo pipefail; printf %s $driver | base64 -d | bash -s -- $args" 2>&1 | tee "$receipt"

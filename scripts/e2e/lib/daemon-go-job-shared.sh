#!/usr/bin/env bash
# daemon-go-job-shared.sh <object> <generation> <sha256> <file>: puts at <file> the build Job's copy
# of a shared input (the snapshot pack, the Go module cache, nats-server), which the client keeps at
# <object> of generation <generation> in its bucket, held to <sha256>. Many Jobs read each of these,
# so a Job reads it from the bucket of its own cluster's region, gs://$BUILD_IO_BUCKET (which the
# cluster gives each build pod), at the same object name, and the bytes cross no region. Where that
# copy is missing or holds other bytes, the Job reads the client's object and writes it there for the
# next Job, create-only. scripts/e2e/daemon-go-job.sh puts this file in the Job's tools.tar.
set -euo pipefail
object=$1 generation=$2 sha256=$3 file=$4
check() { printf '%s  %s\n' "$sha256" "$file" | sha256sum --check --status; }
regional=''
[ -z "${BUILD_IO_BUCKET:-}" ] || regional="gs://$BUILD_IO_BUCKET/${object#gs://*/}"
if [ -n "$regional" ] && gcloud storage cp "$regional" "$file" 2>/dev/null && check; then
  echo "shared input: $regional"
  exit 0
fi
gcloud storage cp "$object#$generation" "$file"
check || { echo "$object#$generation is not the copy of sha256 $sha256 that the client read" >&2; exit 1; }
echo "shared input: $object#$generation"
if [ -n "$regional" ] && [ "$regional" != "$object" ]; then
  gcloud storage cp --if-generation-match=0 --custom-metadata="sha256=$sha256" "$file" "$regional" 2>/dev/null || true
fi

#!/usr/bin/env bash
# A regional copy is keyed by the pinned digest, so a rebuilt archive cannot replace bytes
# a submitted Job already expects. Only snapshots and module archives use sliding expiry.
set -euo pipefail
object=$1 generation=$2 sha256=$3 file=$4 policy=${5:-fixed}
check() { printf '%s  %s\n' "$sha256" "$file" | sha256sum --check --status; }
regional=''
time_flags=()
if [ -n "${BUILD_IO_BUCKET:-}" ]; then
  name=${object#gs://*/}
  if [ "$policy" = refresh ]; then
    name=daemon-go-cache/${name#out/builds/}
    time_flags=("--custom-time=$(date -u +%Y-%m-%dT%H:%M:%SZ)")
  fi
  regional="gs://$BUILD_IO_BUCKET/$name.sha256-$sha256"
fi
if [ -n "$regional" ] && gcloud storage cp "$regional" "$file" 2>/dev/null && check; then
  if [ "$policy" = refresh ]; then
    gcloud storage objects update "$regional" "${time_flags[@]}" >&2 ||
      echo "could not refresh regional cache: $regional" >&2
  fi
  echo "shared input: $regional"
  exit 0
fi
source="$object#$generation"
if gcloud storage cp "$source" "$file"; then
  check || { echo "$source is not the copy of sha256 $sha256 that the client read" >&2; exit 1; }
else
  status=$?
  [ "$policy" = refresh ] || exit "$status"
  source=$object
  if ! gcloud storage cp "$source" "$file" || ! check; then
    echo "no copy of $object matches the submitted sha256 $sha256" >&2
    exit 75
  fi
fi
echo "shared input: $source"
if [ -n "$regional" ]; then
  gcloud storage cp --if-generation-match=0 --custom-metadata="sha256=$sha256" "${time_flags[@]}" "$file" "$regional" 2>/dev/null || true
fi

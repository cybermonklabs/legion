#!/usr/bin/env bash
# A regional copy is keyed by the pinned digest, so a rebuilt archive cannot replace bytes
# a submitted Job already expects. Only snapshots and module archives use sliding expiry;
# nats-server and jj stay pinned to the selected source generation.
set -euo pipefail
object=$1 generation=$2 sha256=$3 file=$4 policy=${5:-fixed}
check() {
  local actual
  actual=$(sha256sum < "$file") || return 2
  [ "${actual%% *}" = "$sha256" ]
}
current_generation() {
  local gen
  gen=$(gcloud storage objects describe "$1" --format='value(generation)') &&
    [[ $gen =~ ^[0-9]+$ ]] && printf '%s\n' "$gen"
}
renew() {
  gcloud storage objects update "$1#$2" "${time_flags[@]}" --if-generation-match="$2" >&2 ||
    echo "could not refresh $3 cache: $1#$2" >&2
}
regional=''
time_flags=()
if [ "$policy" = refresh ]; then
  time_flags=("--custom-time=$(date -u +%Y-%m-%dT%H:%M:%SZ)")
fi
if [ -n "${BUILD_IO_BUCKET:-}" ]; then
  name=${object#gs://*/}
  if [ "$policy" = refresh ]; then
    name=daemon-go-cache/${name#out/builds/}
  fi
  regional="gs://$BUILD_IO_BUCKET/$name.sha256-$sha256"
fi
regional_read=$regional regional_generation='' refill_generation=0
if [ -n "$regional" ] && [ "$policy" = refresh ]; then
  regional_read=''
  if regional_generation=$(current_generation "$regional" 2>/dev/null); then
    # The version the pod downloads must be the one it protected from expiry.
    renew "$regional" "$regional_generation" regional
    regional_read="$regional#$regional_generation"
  fi
fi
if [ -n "$regional_read" ] && gcloud storage cp "$regional_read" "$file" 2>/dev/null; then
  check_status=0
  check || check_status=$?
  if [ "$check_status" -eq 0 ]; then
    echo "shared input: $regional_read"
    exit 0
  fi
  if [ "$check_status" -eq 1 ] && [ -n "$regional_generation" ]; then
    # Repair the rejected version only if a concurrent writer has not already replaced it.
    refill_generation=$regional_generation
  fi
fi
source="$object#$generation"
status=0 current=''
gcloud storage cp "$source" "$file" || status=$?
if [ "$status" -ne 0 ]; then
  [ "$policy" = refresh ] || exit "$status"
  if ! current=$(current_generation "$object") || ! gcloud storage cp "$object#$current" "$file"; then
    echo "no copy of $object matches the submitted sha256 $sha256" >&2
    exit 75
  fi
  source="$object#$current"
fi
check || { echo "$source is not the copy of sha256 $sha256 that the client read" >&2; exit 1; }
if [ -n "$current" ]; then
  renew "$object" "$current" source
fi
echo "shared input: $source"
if [ -n "$regional" ]; then
  gcloud storage cp --if-generation-match="$refill_generation" --custom-metadata="sha256=$sha256" "${time_flags[@]}" "$file" "$regional" 2>/dev/null || true
fi

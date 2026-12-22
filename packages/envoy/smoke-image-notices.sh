#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 4 ]; then
  echo "usage: smoke-image-notices.sh SHIPPED_COMBINED BUILT_COMBINED SHIPPED_WEB BUILT_WEB" >&2
  exit 2
fi
while [ "$#" -gt 0 ]; do
  shipped=$1 expected=$2
  shift 2
  # The collectors validate the license types and require their texts. Refuse a
  # shipped file with no license section before comparing it to their output.
  if ! awk '/^License: [^[:space:]]/ { found=1 } END { exit !found }' "$shipped"; then
    echo "no license data in $shipped" >&2
    exit 1
  fi
  cmp -- "$shipped" "$expected"
done

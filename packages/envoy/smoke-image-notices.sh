#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 5 ]; then
  echo "usage: smoke-image-notices.sh SHIPPED_COMBINED BUILT_COMBINED SHIPPED_WEB BUILT_WEB EMBEDDED_LICENSE" >&2
  exit 2
fi
if ! awk 'NR == FNR { license=license $0 "\n"; next } { text=text $0 "\n" }
  END { exit license == "" || index(text, license) == 0 }' "$5" "$1"; then
  echo "missing embedded license text from $5 in $1" >&2
  exit 1
fi
while [ "$#" -gt 1 ]; do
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

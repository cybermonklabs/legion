#!/usr/bin/env bash
set -euo pipefail

(($# >= 3)) || {
  echo "usage: release-fetch.sh <archive> <sha256> <url>..." >&2
  exit 2
}
archive=$1
sha256=$2
urls=("${@:3}")
last=$((${#urls[@]} - 1))
trap 'rm -f -- "$archive"' EXIT

for i in "${!urls[@]}"; do
  url=${urls[i]}
  rm -f -- "$archive"
  status=0
  curl -fsSL --retry "$((i == last ? 5 : 2))" --retry-all-errors --connect-timeout 30 --speed-limit 1024 --speed-time 60 \
    -o "$archive" "$url" || status=$?
  if ((status)); then
    echo "dispatch_release_fetch: $url: curl exit $status" >&2
    continue
  fi
  if ! served=$(sha256sum <"$archive"); then
    echo "dispatch_release_fetch: $url: no SHA-256 of the bytes it served" >&2
    continue
  fi
  served=${served%% *}
  if [[ $served == "$sha256" ]]; then
    trap - EXIT
    exit 0
  fi
  echo "dispatch_release_fetch: $url: served bytes of SHA-256 $served, not $sha256" >&2
done
echo "dispatch_release_fetch: no URL served the bytes of SHA-256 $sha256" >&2
exit 1

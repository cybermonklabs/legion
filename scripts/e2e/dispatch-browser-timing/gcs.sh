#!/usr/bin/env bash
# gcs.sh put <file> <object> | get <object> <file> | list <prefix>, against the Cloud Storage bucket
# $BUCKET names, with the token of this machine's Google identity from the metadata server.
# put prints "<object> <generation> <size>", and list prints one such line for each object under
# the prefix.
set -euo pipefail
: "${BUCKET:?BUCKET names the bucket}"
enc() { printf '%s' "$1" | sed 's,/,%2F,g'; }
tok=$(curl -fsS -H 'Metadata-Flavor: Google' \
  "http://${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1/instance/service-accounts/default/token" |
  jq -r .access_token)
api=https://storage.googleapis.com
case "${1:-}" in
  put)
    curl -fsS -H @/dev/fd/3 -H 'Content-Type: application/octet-stream' -X POST --data-binary "@$2" \
      "$api/upload/storage/v1/b/$BUCKET/o?uploadType=media&name=$(enc "$3")" 3<<< "Authorization: Bearer $tok" |
      jq -r '"\(.name) \(.generation) \(.size)"'
    ;;
  get)
    curl -fsS -H @/dev/fd/3 -o "$3" "$api/storage/v1/b/$BUCKET/o/$(enc "$2")?alt=media" 3<<< "Authorization: Bearer $tok"
    ;;
  list)
    page=""
    while :; do
      answer=$(curl -fsS -H @/dev/fd/3 \
        "$api/storage/v1/b/$BUCKET/o?prefix=$(enc "$2")${page:+&pageToken=$page}" 3<<< "Authorization: Bearer $tok")
      jq -r '.items[]? | "\(.name) \(.generation) \(.size)"' <<< "$answer"
      page=$(jq -r '.nextPageToken // empty' <<< "$answer")
      [ -n "$page" ] || break
    done
    ;;
  *)
    echo 'usage: gcs.sh put <file> <object> | get <object> <file> | list <prefix>' >&2
    exit 2
    ;;
esac

#!/usr/bin/env bash
# The one Cloud Storage client of the driver and its Jobs, against the bucket $BUCKET names, with the
# token of this machine's Google identity from the metadata server. drive.sh sources it, and puts it
# first in each Job's one `bash -c` argument, before common.sh.
#   gcs_put <file> <object>              writes the file and prints "<object> <generation> <size>"
#   gcs_get <object> <file> [generation] reads the object, at that generation when one is given
#   gcs_list <prefix>                    prints "<object> <generation> <size>" for each object under it
# Run as a command, it takes the same words: gcs.sh put|get|list ....

gcs__enc() { printf '%s' "$1" | sed 's,/,%2F,g'; }

gcs__token() {
  curl -fsS -H 'Metadata-Flavor: Google' \
    "http://${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1/instance/service-accounts/default/token" |
    jq -r .access_token
}

gcs_put() {
  local tok
  tok=$(gcs__token) || return 1
  curl -fsS -H @/dev/fd/3 -H 'Content-Type: application/octet-stream' -X POST --data-binary "@$1" \
    "https://storage.googleapis.com/upload/storage/v1/b/${BUCKET:?BUCKET names the bucket}/o?uploadType=media&name=$(gcs__enc "$2")" \
    3<<< "Authorization: Bearer $tok" | jq -r '"\(.name) \(.generation) \(.size)"'
}

gcs_get() {
  local tok
  tok=$(gcs__token) || return 1
  curl -fsS -H @/dev/fd/3 -o "$2" \
    "https://storage.googleapis.com/storage/v1/b/${BUCKET:?BUCKET names the bucket}/o/$(gcs__enc "$1")?alt=media${3:+&generation=$3}" \
    3<<< "Authorization: Bearer $tok"
}

gcs_list() {
  local tok page="" answer
  tok=$(gcs__token) || return 1
  while :; do
    answer=$(curl -fsS -H @/dev/fd/3 \
      "https://storage.googleapis.com/storage/v1/b/${BUCKET:?BUCKET names the bucket}/o?prefix=$(gcs__enc "$1")${page:+&pageToken=$page}" \
      3<<< "Authorization: Bearer $tok") || return 1
    jq -r '.items[]? | "\(.name) \(.generation) \(.size)"' <<< "$answer"
    page=$(jq -r '.nextPageToken // empty' <<< "$answer")
    [ -n "$page" ] || return 0
  done
}

if [ "${BASH_SOURCE[0]:-}" = "$0" ]; then
  set -euo pipefail
  case "${1:-}" in
    put) gcs_put "$2" "$3" ;;
    get) gcs_get "$2" "$3" "${4:-}" ;;
    list) gcs_list "$2" ;;
    *)
      echo 'usage: gcs.sh put <file> <object> | get <object> <file> [generation] | list <prefix>' >&2
      exit 2
      ;;
  esac
fi

#!/usr/bin/env bash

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

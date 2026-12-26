# gcs.sh (after lib.sh): the build bucket's objects, read and written with the pod's own account.
: "${COPY_BUCKET:?COPY_BUCKET must name the private object bucket}"
readonly COPY_BUCKET

# gcs_curl CURL_ARGS...: curl with the pod's metadata-server token as its Authorization header, read
# in a bash of its own and passed on fd 3, so no argument and no variable of this shell holds it.
gcs_curl() {
  bash -s -- "$@" <<'GCS_CURL'
set -o pipefail
tok=$(curl -fsS -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token) || exit 1
curl -fsS --retry 5 --retry-all-errors -H @/dev/fd/3 "$@" 3<<EOF
Authorization: Bearer $tok
EOF
GCS_CURL
}

# fetch_object "<object> <generation> <sha256>" <file>: the object at that generation, refused unless
# its sha256 is the one given.
fetch_object() {
  local object generation want got
  read -r object generation want <<< "$1"
  gcs_curl -o "$2" "https://storage.googleapis.com/storage/v1/b/$COPY_BUCKET/o/$(jq -rn --arg s "$object" '$s | @uri')?alt=media&generation=$generation" ||
    fail "fetch gs://$COPY_BUCKET/$object#$generation"
  got=$(sha256sum "$2" | cut -d' ' -f1)
  [ "$got" = "$want" ] || fail "gs://$COPY_BUCKET/$object#$generation: sha256 $got, want $want"
  say "FETCHED gs://$COPY_BUCKET/$object#$generation sha256=$got bytes=$(stat -c %s "$2")"
}

# upload_object <file> <object>: the file as that object, printed as the "<object> <generation>
# <sha256>" that fetch_object takes, read back from the bucket's own answer.
upload_object() {
  local answer generation md5
  answer=$(gcs_curl -X POST -H 'Content-Type: application/octet-stream' -T "$1" \
    "https://storage.googleapis.com/upload/storage/v1/b/$COPY_BUCKET/o?uploadType=media&name=$(jq -rn --arg s "$2" '$s | @uri')") ||
    fail "upload $1 to gs://$COPY_BUCKET/$2"
  generation=$(jq -r .generation <<< "$answer")
  md5=$(jq -r .md5Hash <<< "$answer" | base64 -d | od -An -tx1 | tr -d ' \n')
  [ "$md5" = "$(md5sum "$1" | cut -d' ' -f1)" ] || fail "gs://$COPY_BUCKET/$2#$generation holds other bytes than $1 (md5 $md5)"
  say "UPLOADED gs://$COPY_BUCKET/$2 generation=$generation sha256=$(sha256sum "$1" | cut -d' ' -f1) bytes=$(stat -c %s "$1") pin='$2 $generation $(sha256sum "$1" | cut -d' ' -f1)'"
}

#!/bin/bash
# usage: QFILE=query.sql bash prod.sh
umask 077
unset PGPASSWORD
set -o pipefail
d=$(mktemp -d /dev/shm/legion-dispatch-read.XXXXXX) || exit 1
private_cleanup() {
  trap '' HUP INT TERM
  trap - EXIT
  rm -rf -- "$d" || { [ "$1" -ne 0 ] || set -- 1; }
  exit "$1"
}
trap 'private_cleanup "$?"' EXIT
case $(trap) in *"'' SIGHUP"* | *"'' HUP"* | *"'' 1"*) ;; *) trap 'private_cleanup 129' HUP ;; esac
trap 'private_cleanup 130' INT
trap 'private_cleanup 143' TERM
private=$(realpath -e -- "$d") || exit 1
physical=$(pwd -P && printf .) || exit 1
physical=${physical%??}
tree=$physical
while [ "$tree" != / ] && [ ! -e "$tree/.git" ]; do tree=${tree%/*}; tree=${tree:-/}; done
[ -e "$tree/.git" ] || tree=''
for saved in "${TMPDIR:-/tmp}" "${physical%/}" "$tree"; do
  [ -n "$saved" ] || continue
  saved=$(realpath -m -- "$saved" && printf .) || exit 1
  saved=${saved%??}
  case "$private/" in "${saved%/}/"*) echo 'sign-in directory is inside a saved folder' >&2; exit 1 ;; esac
done
curl -sSf -H 'Metadata-Flavor: Google' "http://${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1/instance/service-accounts/default/token" \
  | jq -r '"Authorization: Bearer " + .access_token' \
  | curl -sSf -X POST -H @- -H 'Content-Type: application/json' \
      -d '{"scope":["https://www.googleapis.com/auth/sqlservice.login"]}' \
      https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/legion-dispatch-read@theorem-agent-infra.iam.gserviceaccount.com:generateAccessToken \
  | jq -r '"*:*:*:*:" + .accessToken' > "$d/pgpass" || exit 1
PGPASSFILE=$d/pgpass psql -X -q -w -v ON_ERROR_STOP=1 --single-transaction -c 'SET TRANSACTION READ ONLY' -f - "host=10.54.0.3 port=5432 dbname=dispatch user=legion-dispatch-read@theorem-agent-infra.iam sslmode=require" < "$QFILE"

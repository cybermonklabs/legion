#!/usr/bin/env bash
# gs.sh <bucket> <object> <file>: read one object as the pod's own account, the one gcloud uses, with little memory
set -euo pipefail
M=http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default
curl -sS -m 15 -H 'Metadata-Flavor: Google' "$M/token" | sed -n 's/.*"access_token":"\([^"]*\)".*/Authorization: Bearer \1/p' |
  curl -sS -m 600 -H @- -o "$3" -w 'http %{http_code} %{size_download} bytes\n' "https://storage.googleapis.com/storage/v1/b/$1/o/${2//\//%2F}?alt=media"

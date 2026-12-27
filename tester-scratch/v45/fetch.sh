#!/usr/bin/env bash
# fetch.sh <log or launch file> <dir>: downloads the archive that a Job's log names, as the pod's own identity, and checks its sha256.
set -euo pipefail
L=$(grep -hE 'stored as gs://' "$1" | tail -1); U=$(grep -oE 'gs://[^ ,]+artifacts.tar.gz' <<<"$L"); S=$(grep -oE 'sha256 [0-9a-f]{64}' <<<"$L" | cut -d' ' -f2)
mkdir -p "$2"; cd "$2"; A=$(curl -sSf -m 10 -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token)
curl -sSf -m 50 -H @<(printf 'Authorization: Bearer %s' "$A") "https://storage.googleapis.com/${U#gs://}" -o artifacts.tar.gz; [ "$(sha256sum artifacts.tar.gz | cut -d' ' -f1)" = "$S" ] || { echo "sha256 differs"; exit 1; }
tar xzf artifacts.tar.gz; echo "$U $S"

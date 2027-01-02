#!/usr/bin/env bash
# usage: fetch.sh <name> <run>   fetches pod.log of a run into w/<name>.pod and prints the verdicts, with little memory
cd /legion/scratch/tmp/fd-tester7/w; T=$(curl -sS -m 5 -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token 2>/dev/null | jq -r '.access_token // empty' 2>/dev/null); [ -n "$T" ] || T=$(timeout 20 gcloud auth print-access-token 2>/dev/null)
c=$(curl -sS -m 15 -o $1.pod -w '%{http_code}' -H @<(printf 'Authorization: Bearer %s' "$T") "https://storage.googleapis.com/storage/v1/b/theorem-build-io/o/out%2Flegion%2F$2%2Fpod.log?alt=media"); printf '%(%H:%M:%SZ)T http=%s\n' -1 $c; [ "$c" = 200 ] || { rm -f $1.pod; exit 0; }
cd / && timeout 40 python3 -I /legion/scratch/tmp/fd-tester7/t/v4.py $1 | cut -c1-1000

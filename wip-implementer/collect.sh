#!/bin/bash
# usage: collect.sh: fetches the pod.log of each run of kept.txt that has one and prints its result
cd "$(dirname "$0")"; mkdir -p pods; BUCKET=$(cat bucket.name)
T=$(gcloud auth print-access-token 2>/dev/null) || { echo "no token"; exit 1; }
while read n run; do [ -s pods/$n.log ] && continue
 c=$(curl -sS -m 120 -o pods/$n.part -w '%{http_code}' -H @<(printf 'Authorization: Bearer %s' "$T") "https://storage.googleapis.com/storage/v1/b/$BUCKET/o/out%2Flegion%2F$run%2Fpod.log?alt=media")
 [ "$c" = 200 ] && mv pods/$n.part pods/$n.log || { rm -f pods/$n.part; echo "$n answers $c"; }
done < kept.txt
while read n run; do [ -s pods/$n.log ] || continue
 t=$(tr -d '\026' < pods/$n.log); echo "$n $(grep -aoE 'LEGION_REMOTE_TEST_EXIT=[0-9]+' <<<"$t" | tail -1) passed $(grep -aE '^//\S+ .*PASSED in' <<<"$t" | awk '{print $1}' | sort -u | wc -l)$(grep -aE '^//\S+ .*(FAILED|TIMEOUT|NO STATUS)' <<<"$t" | sort -u | sed -E 's/ +/ /g;s/^/ RED /' | cut -c1-200 | tr '\n' ';')"; done < kept.txt

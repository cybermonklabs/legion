#!/usr/bin/env bash
# the tenfold load once, with the resident memory of each broker process sampled every half second
set -uo pipefail
export GOMAXPROCS=8
work=$(mktemp -d)
printf 'LOAD_HEAD %s\n' "$(git rev-parse HEAD)"
go -C packages/envoy build -tags testhooks -buildvcs=true -o "$work/cipherd" ./cmd/cipherd || exit 1
( while :; do for d in /proc/[0-9]*; do [ "$(readlink "$d/exe" 2>/dev/null)" = "$work/cipherd" ] || continue; awk -v p="${d#/proc/}" '/^VmRSS|^VmHWM/{print p, $1, $2}' "$d/status" 2>/dev/null; done; sleep 0.5; done > "$work/memory" ) &
sampler=$!
REVOCATION_CHECK_SCALAR_SECONDS=6 CIPHER_BINARY="$work/cipherd" CIPHER_COMMIT=$(git rev-parse HEAD) REVOCATION_CHECK_SUMMARY="$work/tenfold.jsonl" bash packages/envoy/scripts/revocation-check.sh tenfold
rc=$?
kill "$sampler"
printf 'LOAD_EXIT %d\n' "$rc"
awk '{k=$1" "$2; if ($3>m[k]) m[k]=$3; n[k]++} END{for (k in m) print "BROKER_MEMORY", k, "max_kB", m[k], "samples", n[k]}' "$work/memory" | sort
[ ! -f "$work/tenfold.jsonl" ] || { echo LOAD_SUMMARY_BEGIN; cat "$work/tenfold.jsonl"; echo LOAD_SUMMARY_END; }
exit "$rc"

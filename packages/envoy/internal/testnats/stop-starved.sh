#!/usr/bin/env bash
# stop-starved.sh <head checkout> <checkout of the merge with #13739>: the same count with too little CPU and a busy disk:
# 12 test processes on 2 CPUs, beside 8 writers that sync each write to the same disk
set -uo pipefail
head=$1 merged=$2
out=$(mktemp -d)
export out
echo "head $(git -C "$head" log -1 --format='%H %s')"
echo "merged $(git -C "$merged" log -1 --format='%H %s')"
echo "store directory: $(df -hT "${TEST_TMPDIR:-$TMPDIR}" | tail -1)"
for side in head merged; do
	echo "$PLANT" | base64 -d | gunzip >"${!side}/packages/envoy/internal/testnats/zz_stop_count_test.go"
	(cd "${!side}/packages/envoy" && go test -c -o "$out/$side.test" ./internal/testnats/ && CGO_ENABLED=1 go test -race -c -o "$out/$side.race" ./internal/testnats/) || exit 1
done
writers=()
for w in 1 2 3 4 5 6 7 8; do
	(while :; do dd if=/dev/zero of="$TMPDIR/busy.$w" bs=1M count=64 oflag=dsync conv=notrunc 2>/dev/null; done) &
	writers+=($!)
done
trap 'kill "${writers[@]}" 2>/dev/null' EXIT
count() { # <side> <binary suffix> <consumers> <workers> <processes> <seconds>
	rm -f "$out"/p.*.log
	(
		cd "${!1}/packages/envoy/internal/testnats" || exit 1
		export COUNT_CONSUMERS=$3 COUNT_WORKERS=$4 COUNT_SECONDS=$6
		for p in $(seq "$5"); do
			taskset -c 0,1 "$out/$1.$2" -test.run '^TestCountStops$' -test.count=1 -test.parallel=64 -test.timeout=3600s >"$out/p.$p.log" 2>&1 &
		done
		wait
	)
	echo "$1 $2 consumers=$3 workers=$4 processes=$5 seconds=$6 $(cat "$out"/p.*.log | awk -F'[= ]' '/^COUNT /{s+=$3; r+=$5; f+=$7; n++} END {print "reports=" n+0, "stops=" s+0, "reached_the_acknowledgement=" r+0, "failed=" f+0}') not_empty=$(cat "$out"/p.*.log | grep -c 'directory not empty')"
	cat "$out"/p.*.log | grep 'directory not empty' | sed -E 's/testnats[0-9]+/testnatsN/g; s/^ +//' | cut -c1-300 | sort | uniq -c | sort -rn | sed -n '1,12p'
	cat "$out"/p.*.log | grep -E '_test.go:[0-9]+:|nats.go:[0-9]+:|panic:' | grep -v 'directory not empty' | sed -E 's/testnats[0-9]+/testnatsN/g; s/127\.[0-9.]+:[0-9]+/ADDR/g; s/[0-9.]+(m|ms|s)\b/T/g; s/^ +//' | cut -c1-260 | sort | uniq -c | sort -rn | sed -n '1,8p'
}
for round in 1 2; do
	for side in head merged; do
		count $side test 1 8 12 420
		count $side test 20 8 12 420
		count $side race 5 8 12 300
	done
done
echo "STARVED COUNT DONE"

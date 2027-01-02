#!/usr/bin/env bash
set -euo pipefail
root=$(git rev-parse --show-toplevel)
base=${ZZ_BASE:-/work/tmp/zz}
dir=$base/move
mkdir -p "$base/bin" "$base/server" "$dir"
public_url=https://github.com/nats-io/nats-server/releases/download/v2.15.4/nats-server-v2.15.4-linux-amd64.tar.gz
public_sha=f18e89a0646174fef4eae3ba9f6e8bec96f277657f089f1c2e6b51d3f37b9d85
say() { echo "== $(date -u +%H:%M:%S) $*"; }

say "machine: $(nproc) CPUs for this run, $(uname -r), $(grep -m1 'model name' /proc/cpuinfo)"
df -h "$base" | tail -n 1
(cd "$root/packages/envoy" && GOFLAGS=-buildvcs=false go build -o "$base/bin/zz-base" ./internal/zzpages)
curl -fsSL --retry 5 -o "$base/server/server.tar.gz" "$public_url"
echo "$public_sha  $base/server/server.tar.gz" | sha256sum -c -
tar -xzf "$base/server/server.tar.gz" -C "$base/server" --strip-components=1
"$base/server/nats-server" --version

one() {
	GOMAXPROCS=${ZZ_SERVER_PROCS:-6} GOMEMLIMIT=8GiB "$base/server/nats-server" -c "$dir/s$1-$2.conf" -l "$dir/s$1-$2.log" &
	echo $! >"$dir/s$1-$2.pid"
}
healthy() {
	for _ in $(seq 600); do
		curl -fsS "http://127.0.0.1:18${1}2$2/healthz" >/dev/null 2>&1 && return
		sleep 0.1
	done
	say "server $1-$2 is not healthy"
}
for set in 2 3; do
	for i in 1 2 3; do
		cat >"$dir/s$set-$i.conf" <<CONF
server_name: s$set-$i
listen: 127.0.0.1:14${set}2$i
http: 127.0.0.1:18${set}2$i
jetstream { store_dir: "$dir/s$set-$i", max_memory_store: 1GiB, max_file_store: 100GiB, sync_interval: always }
cluster { name: zz$set, listen: 127.0.0.1:16${set}2$i, routes: [nats://127.0.0.1:16${set}21, nats://127.0.0.1:16${set}22, nats://127.0.0.1:16${set}23] }
CONF
		one $set $i
	done
done
for set in 2 3; do for i in 1 2 3; do healthy $set $i; done; done
sleep 3
ends="-urls nats://127.0.0.1:14221,nats://127.0.0.1:14222,nats://127.0.0.1:14223 -olds nats://127.0.0.1:14321,nats://127.0.0.1:14322,nats://127.0.0.1:14323 -dir $dir"
zz() {
	local command=$1
	shift
	GOMAXPROCS=${ZZ_PROCS:-10} "$base/bin/zz-base" "$command" $ends "$@"
}
runs() { [[ -r /proc/$1/stat && $(sed 's/.*) //' "/proc/$1/stat" 2>/dev/null) != Z* && -n $(sed 's/.*) //' "/proc/$1/stat" 2>/dev/null) ]]; }
trouble() {
	local signal=$1 n=0 i set began
	sleep "${ZZ_FIRST:-15}"
	while [[ -e $dir/trouble ]]; do
		i=$((n % 3 + 1)) n=$((n + 1)) began=$(date +%s%3N)
		for set in 2 3; do kill "-$signal" "$(cat "$dir/s$set-$i.pid")" || true; done
		for set in 2 3; do while runs "$(cat "$dir/s$set-$i.pid")"; do sleep 0.05; done; done
		sleep "${ZZ_DOWN:-2}"
		for set in 2 3; do one $set $i; done
		for set in 2 3; do healthy $set $i; done
		say "server $i of both sets was away for $(($(date +%s%3N) - began)) ms ($signal)"
		sleep "${ZZ_UP:-6}"
	done
}
zz moveseed -messages "${ZZ_MESSAGES:-60000}"
while IFS= read -r line; do
	line=${line## }
	[[ -n $line ]] || continue
	say "$line"
	signal=
	if [[ $line == INT* || $line == KILL* ]]; then
		read -r signal line <<<"$line"
		touch "$dir/trouble"
		trouble "$signal" &
		loop=$!
	fi
	zz move $line || say "this part of the plan FAILED: $line"
	if [[ -n $signal ]]; then
		rm -f "$dir/trouble"
		wait "$loop" || true
		sleep 5
	fi
done < <(tr ';' '\n' <<<"${ZZ_PLAN:--label steady}")
for set in 2 3; do for i in 1 2 3; do kill -INT "$(cat "$dir/s$set-$i.pid")" || true; done; done
sleep 3
for set in 2 3; do
	for i in 1 2 3; do
		grep -E '\[(WRN|ERR|FTL)\]' "$dir/s$set-$i.log" | sed -E 's/^.*\[(WRN|ERR|FTL)\] //; s/[0-9]+/<n>/g' | sort | uniq -c | sort -rn | head -n 5 | sed "s/^/s$set-$i /" || true
	done
done
say "end"

#!/usr/bin/env bash
set -euo pipefail
root=$(git rev-parse --show-toplevel)
base=${ZZ_BASE:-/work/tmp/zz}
bin=$base/bin
mkdir -p "$bin"
fill=${ZZ_FILL:-0.95} roles=${ZZ_ROLES:-2027} leases=${ZZ_LEASES:-25000}
harness_procs=${ZZ_PROCS:-16}
public_url=https://github.com/nats-io/nats-server/releases/download/v2.15.4/nats-server-v2.15.4-linux-amd64.tar.gz
public_sha=f18e89a0646174fef4eae3ba9f6e8bec96f277657f089f1c2e6b51d3f37b9d85
source_sha=c713341c8a3a9a5c00bb4f652bc0495bc752bd15336585ee51f1df781c949b96
say() { echo "== $(date -u +%H:%M:%S) $*"; }

build() {
	local name=$1 tree=$2
	(cd "$tree/packages/envoy" && GOFLAGS=-buildvcs=false go build -o "$bin/zz-$name" ./internal/zzpages)
}
copy() {
	mkdir -p "$base/tree-$1"
	git -C "$root" archive HEAD | tar -x -C "$base/tree-$1"
	echo "$base/tree-$1"
}
if [[ ! -x $bin/zz-base ]]; then
	say "building the rig"
	build base "$root"
	tree=$(copy try5)
	sed -i 's/^\treadTry    = time.Second$/\treadTry    = 5 * time.Second/' "$tree/packages/envoy/internal/rolemailbox/jsstore/jsstore.go"
	grep -n 'readTry    = 5' "$tree/packages/envoy/internal/rolemailbox/jsstore/jsstore.go"
	build try5 "$tree"
	tree=$(copy outcomes16)
	(cd "$tree" && GIT_CEILING_DIRECTORIES="$base" git apply -p1 "$root/packages/envoy/internal/zzpages/zz_outcomes16.patch")
	grep -n 'asked.SetLimit' "$tree/packages/envoy/internal/rolemailbox/rolemailbox.go"
	build outcomes16 "$tree"
fi
"$bin/zz-base" size

fetch() {
	local name=$1 dir=$base/server-$1
	mkdir -p "$dir"
	if [[ $name == public ]]; then
		curl -fsSL --retry 5 -o "$dir/server.tar.gz" "$public_url"
		echo "$public_sha  $dir/server.tar.gz" | sha256sum -c -
		tar -xzf "$dir/server.tar.gz" -C "$dir" --strip-components=1
	elif [[ $name == slow ]]; then
		curl -fsSL --retry 5 -o "$dir/source.tar.gz" https://github.com/nats-io/nats-server/archive/refs/tags/v2.15.4.tar.gz
		echo "$source_sha  $dir/source.tar.gz" | sha256sum -c -
		mkdir -p "$dir/source" && tar -xzf "$dir/source.tar.gz" -C "$dir/source" --strip-components=1
		cp "$root/packages/envoy/internal/zzpages/zz_slow.go.txt" "$dir/source/server/zz_slow.go"
		sed -i 's/^\tn, err := io.ReadFull(f, buf\[:sz\])$/\tzzSlow(sz)\n&/' "$dir/source/server/filestore.go"
		[[ $(grep -c '^	zzSlow(sz)$' "$dir/source/server/filestore.go") == 1 ]]
		grep -n -B 2 -A 2 'zzSlow(sz)' "$dir/source/server/filestore.go"
		(cd "$dir/source" && GOWORK=off GOFLAGS='-buildvcs=false -mod=mod' CGO_ENABLED=0 go build -trimpath -ldflags '-s -w' -o "$dir/nats-server" .)
	else
		local token object
		token=$(curl -fsS -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | sed 's/.*"access_token":"\([^"]*\)".*/\1/')
		object=$(printf %s "$ZZ_NEW_OBJECT" | sed 's,/,%2F,g')
		curl -fsS --retry 5 -H "Authorization: Bearer $token" -o "$dir/nats-server" "https://storage.googleapis.com/storage/v1/b/$ZZ_NEW_BUCKET/o/$object?alt=media"
		echo "$ZZ_NEW_SHA  $dir/nats-server" | sha256sum -c - >/dev/null && echo "the new build has the checksum that was given"
	fi
	chmod +x "$dir/nats-server"
	"$dir/nats-server" --version
}

dir= server= pids=()
start() {
	local sync=$1 i
	pids=()
	for i in 1 2 3; do
		cat >"$dir/n$i.conf" <<CONF
server_name: n$i
listen: 127.0.0.1:1422$i
http: 127.0.0.1:1822$i
jetstream { store_dir: "$dir/n$i", max_memory_store: 1GiB, max_file_store: 315GiB, sync_interval: "$sync" }
cluster { name: zz, listen: 127.0.0.1:1622$i, routes: [nats://127.0.0.1:16221, nats://127.0.0.1:16222, nats://127.0.0.1:16223] }
CONF
		GOMAXPROCS=8 GOMEMLIMIT=32135MiB "$server" -c "$dir/n$i.conf" -l "$dir/n$i.log" &
		pids+=($!)
		echo $! >"$dir/n$i.pid"
	done
	for i in 1 2 3; do
		for _ in $(seq 600); do
			curl -fsS "http://127.0.0.1:1822$i/healthz" >/dev/null 2>&1 && break
			sleep 1
		done
		curl -fsS "http://127.0.0.1:1822$i/healthz"
	done
	echo
}
halt() {
	kill -INT "${pids[@]}" 2>/dev/null || true
	wait "${pids[@]}" 2>/dev/null || true
}
export ZZ_ENDS="-urls nats://127.0.0.1:14221,nats://127.0.0.1:14222,nats://127.0.0.1:14223 -monitors http://127.0.0.1:18221,http://127.0.0.1:18222,http://127.0.0.1:18223"
zz() {
	local which=$1 command=$2
	shift 2
	GOMAXPROCS=$harness_procs "$bin/zz-$which" "$command" -dir "$dir" $ZZ_ENDS "$@"
}

plan=${ZZ_PLAN:-base -layout quiet -steps 0,1,8,32,128,256,2x256}
say "machine: $(nproc) CPUs for this run, $(uname -r), $(grep -m1 'model name' /proc/cpuinfo)"
df -h "$base" | tail -n 1
for name in ${ZZ_BUILDS:-public}; do
	say "server: $name"
	fetch "$name"
done
for name in ${ZZ_BUILDS:-public}; do
	dir=$base/store-$name server=$base/server-$name/nats-server
	mkdir -p "$dir"
	start 2m
	sleep 3
	zz base seed -fill "$fill" -roles "$roles" -leases "$leases"
	say "$name: the servers stop, and start again with each write on disk before its answer"
	halt
	start always
	sleep 5
	zz base lead
	zz base check
	du -sh "$dir"/n1 "$dir"/n2 "$dir"/n3
	zz base drop
	while IFS= read -r line; do
		line=${line## }
		[[ -n $line ]] || continue
		read -r which rest <<<"$line"
		say "$name: $line"
		command=ladder
		[[ $rest == -* ]] || read -r command rest <<<"$rest"
		zz "$which" "$command" -label "$name/$which" $rest || say "$name: this part of the plan FAILED: $line"
		zz base lead || true
	done < <(tr ';' '\n' <<<"$plan")
	halt
	say "$name: what the servers wrote, without what names the build"
	for i in 1 2 3; do
		grep -i -E 'slow consumer|stale connection|maxpending' "$dir/n$i.log" | sed -E 's/^.*\[INF\] //; s/127[0-9.:]+//' | sort | uniq -c | sort -rn | head -n 6 | sed "s/^/n$i closed: /" || true
		grep -E '\[(WRN|ERR|FTL)\]' "$dir/n$i.log" | sed -E 's/^.*\[(WRN|ERR|FTL)\] //; s/[0-9]+/<n>/g' | sort | uniq -c | sort -rn | head -n 12 | sed "s/^/n$i /" || true
	done
	rm -rf "$dir"
done
say "end"

#!/usr/bin/env bash
# Never merged: INFRA-8857 t-spikes step 1. Records what the test Docker allows a requires-docker
# test whose paths are the sandbox's: visual-run.sh's docker run (host network, --ipc=host, --user,
# --cpus/--memory, a bind mount of a copied tree) taking a screenshot of a page served from the
# test's loopback, a host-network container started as packages/envoy/infra/host/live_test.go
# starts the listener, the e2e harness's Postgres on a bind-mounted socket directory, and the
# egress each of them gets. Every probe is recorded; none stops the run.
set -uo pipefail

out=${TEST_UNDECLARED_OUTPUTS_DIR:?}
report=$out/report.txt
: > "$report"
log() { printf '%s\n' "$*" | tee -a "$report"; }
# try <name> <command...>: run it, keep its output, and record its status and seconds.
try() {
  local name=$1 start=$SECONDS status
  shift
  "$@" > "$out/$name.out" 2>&1
  status=$?
  log "== $name status=$status seconds=$((SECONDS - start))"
  head -n 60 "$out/$name.out" | sed 's/^/   /' | tee -a "$report"
  return 0
}
containers=()
pids=()
cleanup() {
  for c in "${containers[@]}"; do docker rm -f "$c" > /dev/null 2>&1; done
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null; done
}
trap cleanup EXIT

log "id: $(id)"
log "DOCKER_HOST=${DOCKER_HOST:-} LEGION_TEST_NET_CGROUP=${LEGION_TEST_NET_CGROUP:-}"
log "cgroup: $(cat /proc/self/cgroup)"
log "ip_local_port_range: $(cat /proc/sys/net/ipv4/ip_local_port_range)"
log "TEST_TMPDIR=$TEST_TMPDIR realpath=$(realpath "$TEST_TMPDIR") TMPDIR=${TMPDIR:-}"
try docker-version docker version
try docker-images docker images --format '{{.Repository}}:{{.Tag}} {{.ID}} {{.Size}}'
try findmnt-tmpdir findmnt -T "$TEST_TMPDIR"
try findmnt-tmp findmnt -T /tmp

# The copied tree: real files under TEST_TMPDIR, as harness.sh's copy is.
tree=$TEST_TMPDIR/tree
mkdir -p "$tree"
cp -RL "$PWD/scratch/spike/site/." "$tree/"
chmod -R a+rwX "$tree"

# The page, served on the test's loopback from a port-0 listener, which the kernel binds in the
# local port range that the closed cgroup admits on loopback.
python3 -u -m http.server 0 --bind 127.0.0.1 --directory "$tree" > "$out/http.log" 2>&1 &
pids+=($!)
port=
for _ in $(seq 1 50); do
  port=$(sed -n 's/.* port \([0-9]*\) .*/\1/p' "$out/http.log" | head -n 1)
  [ -n "$port" ] && break
  sleep 0.2
done
log "page server port: ${port:-none}"
try page-from-test curl -sS -o /dev/null -w '%{http_code}\n' "http://127.0.0.1:$port/index.html"

# visual-run.sh's flags, with headless Chromium of the Playwright image in place of its node run,
# writing into the bind-mounted copied tree as the test's own uid and gid.
shot() {
  docker run --rm --network host --ipc=host --user "$(id -u):$(id -g)" --cpus 2 --memory 4g \
    -v "$tree:$tree" -w "$tree" -e HOME=/tmp "$SPIKE_PLAYWRIGHT" sh -c '
      set -e
      chrome=$(ls -d /ms-playwright/chromium-*/chrome-linux*/chrome 2>/dev/null | head -n 1)
      echo "chrome=$chrome uid=$(id -u) gid=$(id -g)"
      "$chrome" --headless=new --no-sandbox --disable-gpu --hide-scrollbars \
        --force-device-scale-factor=1 --window-size=800,600 --screenshot="$0" "$1"' \
    "$tree/$1" "http://127.0.0.1:$port/index.html"
}
try shot-1 shot shot-1.png
try shot-2 shot shot-2.png
try shot-files ls -ln "$tree"
try shot-sums sha256sum "$tree/shot-1.png" "$tree/shot-2.png"
cp "$tree"/shot-*.png "$out/" 2>/dev/null

# Other mounts: the runfiles tree itself (links into the execroot) and a directory under the
# sandbox's /tmp.
try mount-runfiles docker run --rm -v "$TEST_SRCDIR/_main/scratch/spike/site:/site:ro" "$SPIKE_BUSYBOX" sh -c 'ls -la /site; head -c 40 /site/index.html'
mkdir -p /tmp/spike-tmp && echo from-the-test > /tmp/spike-tmp/marker
try mount-tmp docker run --rm -v /tmp/spike-tmp:/x:ro "$SPIKE_BUSYBOX" sh -c 'ls -la /x; cat /x/marker'

# A host-network container listening on a loopback port of the local port range, started as
# live_test.go starts the listener (networkMode host), and the test reaching it.
hport=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
mkdir -p "$TEST_TMPDIR/www" && echo hello > "$TEST_TMPDIR/www/index.html" && chmod -R a+rX "$TEST_TMPDIR/www"
try hostnet-start docker run -d --name spike-hostnet --network host -v "$TEST_TMPDIR/www:/www:ro" "$SPIKE_BUSYBOX" httpd -f -p "127.0.0.1:$hport" -h /www
containers+=(spike-hostnet)
for _ in $(seq 1 50); do curl -sf "http://127.0.0.1:$hport/index.html" > /dev/null && break; sleep 0.2; done
try hostnet-from-test curl -sS -m 5 "http://127.0.0.1:$hport/index.html"
try hostnet-inspect docker inspect -f '{{.HostConfig.NetworkMode}} {{.HostConfig.CgroupParent}} {{.State.Status}}' spike-hostnet

# Egress: from the test, from a host-network container and from a bridged one.
try egress-test curl -sS -m 5 -o /dev/null -w '%{http_code}\n' http://1.1.1.1/
try egress-hostnet docker run --rm --network host "$SPIKE_BUSYBOX" wget -T 5 -q -O /dev/null http://1.1.1.1/
try egress-bridge docker run --rm "$SPIKE_BUSYBOX" wget -T 5 -q -O /dev/null http://1.1.1.1/
# A listener on a loopback port below the local port range, which the closed cgroup refuses on
# loopback: from the test and from a host-network container.
python3 -u -m http.server 8099 --bind 127.0.0.1 --directory "$tree" > "$out/http-8099.log" 2>&1 &
pids+=($!)
sleep 1
try low-port-from-test curl -sS -m 5 -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8099/index.html
try low-port-from-hostnet docker run --rm --network host "$SPIKE_BUSYBOX" wget -T 5 -q -O /dev/null http://127.0.0.1:8099/index.html
try low-port-listener cat "$out/http-8099.log"

# The e2e harness's Postgres: bridged, --user postgres, its socket directory a bind mount of a
# directory under TEST_TMPDIR, no TCP address.
sock=$TEST_TMPDIR/pg-sock
mkdir -p "$sock" && chmod 0777 "$sock"
try pg-start docker run -d --name spike-pg --user postgres -v "$sock:/var/run/postgresql" \
  -e POSTGRES_PASSWORD=dispatch -e POSTGRES_DB=spike -e POSTGRES_INITDB_ARGS=--no-sync \
  "$SPIKE_PG" -c listen_addresses=
containers+=(spike-pg)
start=$SECONDS
until [ -S "$sock/.s.PGSQL.5432" ] && pg_isready -q -h "$sock" -p 5432; do
  [ $((SECONDS - start)) -lt 90 ] || break
  sleep 0.5
done
log "pg ready after $((SECONDS - start)) s"
try pg-isready pg_isready -h "$sock" -p 5432
try pg-socket ls -ln "$sock"
try pg-query psql -h "$sock" -p 5432 -U postgres -d spike -Atc 'select version()'
try pg-state docker inspect -f '{{.State.Status}} exit={{.State.ExitCode}} error={{.State.Error}} oom={{.State.OOMKilled}}' spike-pg
try pg-logs docker logs --tail 60 spike-pg
try pg-socket-in-container docker exec spike-pg ls -la /var/run/postgresql
try pg-ready-in-container docker exec spike-pg pg_isready
try pg-path command -v pg_isready psql

log "done"
exit 0

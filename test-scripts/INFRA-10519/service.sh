#!/usr/bin/env bash
# service.sh pg|github|nats|buckets|stack|listener|stop: one service of the rig. pg, github, nats and stack run in the foreground, each as a service of its own.
set -euo pipefail
K=$(cd "$(dirname "$0")" && pwd) RIG=${RIG:-$TMPDIR/rig-10519}; export RIG
P=$RIG/pg B=$(ls -d /usr/lib/postgresql/*/bin | sort -V | tail -1) N=127.208.231.115 bin=$RIG/builds/current/stackout/bin
case $1 in
pg) if [ ! -d "$P" ]; then "$B/initdb" -D "$P" -U legion_test -A trust -E UTF8 --locale=C.UTF-8 >/dev/null
  printf '%s\n' "listen_addresses='127.0.0.1'" port=5544 "unix_socket_directories='$P'" fsync=off full_page_writes=off synchronous_commit=off max_connections=300 log_statement=all log_error_verbosity=verbose "log_line_prefix='%m [%p] %a/%d/%e '" logging_collector=on "log_directory='$P'" "log_filename='pg.log'" log_rotation_age=0 log_rotation_size=0 >>"$P/postgresql.conf"; fi
  exec "$B/postgres" -D "$P" ;;
github) cd "$RIG/src/packages/dispatch/e2e"; FAKE_GITHUB_PORT=18921 exec bun fake-github.ts ;;
nats) "$bin/natsd" -a $N -p 34403 -js -store_dir "$RIG/nats-store" 2>&1 | tee "$RIG/natsd.log" ;;
buckets) "$bin/fixturebuckets" -url nats://$N:34403 -ci-evidence -private-projects ;;
stack) export LEGION_TEST_PG_DSN="postgres://legion_test@127.0.0.1:5544/postgres?sslmode=disable" DEV_STACK_LOG_DIR=$RIG/stack-logs
  exec bash "$RIG/src/packages/envoy/scripts/dev-stack.sh" --binaries "$bin" ;;
listener) install -m 755 "$bin/listener" "$RIG/builds/listener"; K=$K bun -e 'const S = await import(process.env.K + "/rig.mjs"); await S.startListener(); await S.until("the listener", async () => (await fetch("http://127.0.0.1:" + S.LISTENER + "/healthz")).status === 200, 60000); console.log("the listener answers on " + S.LISTENER); process.exit(0)' ;;
stop) for f in "$RIG"/*.pid; do [ -e "$f" ] || continue; p=$(cat "$f"); if grep -qa "$RIG/builds/" "/proc/$p/cmdline" 2>/dev/null; then kill "$p"; echo "stopped $(basename "$f" .pid)"; fi; done ;;
esac

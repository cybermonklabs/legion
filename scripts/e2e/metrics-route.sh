#!/usr/bin/env bash
# Needs: a loopback PostgreSQL server, prebuilt daemon and Dispatch binaries, NATS, and a prepared Oh My Pi profile with compatible Legion and Envoy plugins
set +x
set -euo pipefail
umask 077
root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-metrics-route.XXXXXXXX")
evidence=$work
mkdir -p "$work/logs" "$work/state" "$work/xdg"
timeout_hook=
check=setup
note() { printf '   %s\n' "$*"; }
fail() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 1; }
refuse() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 2; }
. "$root/scripts/e2e/lib/rig.sh"
daemon_pid='' daemon_keeper_pid='' dispatch_pid='' github_pid='' nats_pid=''
dispatch_created='' daemon_created=''
dispatch_dsn='' daemon_dsn='' dispatch_port='' daemon_port=''
dispatch_db=smoke_dispatch_$$_${work##*.}
daemon_db=smoke_daemon_$$_${work##*.}
cleanup() {
  local status=$? p
  trap - EXIT
  set +e
  for p in "$daemon_pid" "$dispatch_pid" "$github_pid" "$nats_pid" "$daemon_keeper_pid"; do
    if [ -n "$p" ]; then
      stop_pid "$p"
      if [ "${started_at[$p]:-gone}" != gone ] && [ "$(proc_start "$p")" = "${started_at[$p]}" ]; then
        printf 'cleanup could not stop pid %s\n' "$p" >&2
        status=1
      else
        wait "$p" 2>/dev/null || true
      fi
    fi
  done
  if [ -n "$daemon_created" ]; then
    psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "drop database \"$daemon_db\" with (force)" >"$work/logs/drop-daemon.log" 2>&1 || status=1
  fi
  if [ -n "$dispatch_created" ]; then
    psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "drop database \"$dispatch_db\" with (force)" >"$work/logs/drop-dispatch.log" 2>&1 || status=1
  fi
  rm -f -- "$work/legion.yaml" "$work/app.key" "$work/github.key" "$work/dispatch-token" "$work/operator-token"
  if [ "$status" -eq 0 ]; then
    printf 'PASS: daemon metrics and profiler (evidence: %s)\n' "$work"
  else
    printf 'FAIL at %s (evidence: %s)\n' "$check" "$work" >&2
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
[[ $work =~ ^/[A-Za-z0-9_./-]+$ ]] || refuse 'TMPDIR must be an absolute path using letters, digits, _, ., / or -'
require_test_pg_dsn python3 psql curl jq openssl tmux git jj gh
for name in LEGION_SMOKE_BIN LEGION_SMOKE_DISPATCH_BIN LEGION_OMP_PATH LEGION_E2E_NATS_BIN; do
  value=${!name:-}
  [ -n "$value" ] && [ -x "$value" ] || refuse "$name must name an executable built beforehand"
done
bash "$root/scripts/e2e/lib/built-from.sh" "$root" "$LEGION_SMOKE_BIN" || refuse 'daemon binary does not match this checkout'
[ -n "${LEGION_SMOKE_HOME:-}" ] && [ -d "$LEGION_SMOKE_HOME/.omp" ] || refuse 'LEGION_SMOKE_HOME must name a dedicated Oh My Pi home with real compatible plugins and model configuration'
[ "$(realpath "$LEGION_SMOKE_HOME")" != "$(realpath "$HOME")" ] || refuse 'LEGION_SMOKE_HOME must not be the operator home'
[ -n "${LEGION_SMOKE_PROFILE:-}" ] || refuse 'LEGION_SMOKE_PROFILE must name the prepared profile'
if command -v mise >/dev/null 2>&1; then
  PATH="$(real_bin_path "$work/realbin" tmux git jj gh):$PATH"
fi
run_database_url_env dispatch_dsn LEGION_TEST_PG_DSN "$dispatch_db" 'the proof creates and drops two databases' || refuse "$dispatch_dsn"
run_database_url_env daemon_dsn LEGION_TEST_PG_DSN "$daemon_db" 'the proof creates and drops two databases' || refuse "$daemon_dsn"
psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "create database \"$dispatch_db\" strategy file_copy" >"$work/logs/create-dispatch.log" 2>&1 || fail 'cannot create Dispatch database'
dispatch_created=1
psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "create database \"$daemon_db\" strategy file_copy" >"$work/logs/create-daemon.log" 2>&1 || fail 'cannot create daemon database'
daemon_created=1
psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "alter database \"$dispatch_db\" set jit = off" -c "alter database \"$daemon_db\" set jit = off" >"$work/logs/database-settings.log" 2>&1 || fail 'cannot disable JIT'
check=services
start_process nats "$LEGION_E2E_NATS_BIN" -js -a 127.0.0.1 -p -1 -sd "$work/nats"
until_true 60 'NATS readiness' grep -q 'Server is ready' "$work/logs/nats.log"
nats_port=$(report_port "$work/logs/nats.log" 'Listening for client connections on [^ ]*:')
nats_url="nats://127.0.0.1:$nats_port"
printf 'smoke-dispatch-%s\n' "${work##*.}" >"$work/dispatch-token"
printf 'smoke-operator-%s\n' "${work##*.}" >"$work/operator-token"
settings=(PATH="$PATH" HOME="$work" DATABASE_URL="$dispatch_dsn" DISPATCH_AGENT_TOKEN="$(<"$work/dispatch-token")" DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_LISTEN_HOST=127.0.0.1 NATS_URLS="$nats_url" DISPATCH_WEB_DIST="$root/packages/dispatch/web/dist")
setting_flags "${settings[@]}"
start_held dispatch dispatch_port DISPATCH_LISTEN_FD "${setting_flags[@]}" --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- "$LEGION_SMOKE_DISPATCH_BIN"
dispatch_url="http://127.0.0.1:$dispatch_port"
await_start dispatch "$dispatch_pid" 180 'Dispatch readiness' curl -fsS --max-time 2 "$dispatch_url/api/v1"
until_true 60 'Dispatch NATS connection' bash -c "curl -fsS --max-time 2 \"\$1/healthz\" | jq -e '.ok and .nats'" _ "$dispatch_url"
project=METRICS
curl -fsS --max-time 15 -H 'X-Dispatch-User: smoke' -H 'Content-Type: application/json' -d '{"key":"METRICS","name":"Metrics proof"}' "$dispatch_url/api/v1/projects" >"$work/project.json" || fail 'cannot create project'
# Only GitHub App identity reads use this local dependency fixture; no request is forwarded.
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=api.github.com' -addext 'subjectAltName=DNS:api.github.com' -keyout "$work/github.key" -out "$work/github.crt" >"$work/logs/certificate.log" 2>&1 || fail 'cannot make certificate'
openssl genrsa -out "$work/app.key" 2048 >"$work/logs/app-key.log" 2>&1 || fail 'cannot make App key'
cat >"$work/github.py" <<'PY'
import http.server
import socketserver
import ssl
import sys
cert, key, port_file = sys.argv[1:]
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain(cert, key)
class HTTP(http.server.BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'
    def do_GET(self):
        if self.path == '/app':
            body = b'{"slug":"metrics-proof"}'
        elif self.path.startswith('/app/installations?'):
            body = b'[]'
        else:
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(body)))
        self.send_header('Connection', 'close')
        self.end_headers()
        self.wfile.write(body)
        self.close_connection = True
class Proxy(socketserver.StreamRequestHandler):
    def handle(self):
        if self.rfile.readline(8192) != b'CONNECT api.github.com:443 HTTP/1.1\r\n':
            self.wfile.write(b'HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n')
            return
        while self.rfile.readline(8192) not in (b'\r\n', b''):
            pass
        self.wfile.write(b'HTTP/1.1 200 Connection Established\r\n\r\n')
        self.wfile.flush()
        with context.wrap_socket(self.connection, server_side=True) as conn:
            HTTP(conn, self.client_address, self.server)
class Server(socketserver.ThreadingTCPServer):
    daemon_threads = True
with Server(('127.0.0.1', 0), Proxy) as server:
    with open(port_file, 'w', encoding='ascii') as f:
        f.write(str(server.server_address[1]))
    server.serve_forever()
PY
start_process github python3 "$work/github.py" "$work/github.crt" "$work/github.key" "$work/github.port"
until_true 30 'local GitHub fixture' test -s "$work/github.port"
github_port=$(<"$work/github.port")
keep_port daemon_keeper daemon_port
read -r stream_port profiler_port < <(python3 -c 'import socket; s=[socket.socket(),socket.socket()]; [x.bind(("127.0.0.1",0)) for x in s]; print(*(x.getsockname()[1] for x in s))')
# YAML single-quoted scalars escape embedded single quotes by doubling them.
daemon_yaml=${daemon_dsn//\'/\'\'}
work_yaml=${work//\'/\'\'}
cat >"$work/legion.yaml" <<EOF
project: $project
port: $daemon_port
worker_stream_port: $stream_port
profiler_port: $profiler_port
postgres_dsn: '$daemon_yaml'
state_dir: '$work_yaml/state'
operator_token_file: '$work_yaml/operator-token'
nats_urls: [$nats_url]
dispatch_url: $dispatch_url
dispatch_token_file: '$work_yaml/dispatch-token'
projects:
  $project: {}
github_apps:
  one_app_for_both_roles: true
  implement:
    app_id: '1'
    private_key_command: "cat '$work_yaml/app.key'"
  review:
    app_id: '1'
    private_key_command: "cat '$work_yaml/app.key'"
EOF
check=daemon
settings=(PATH="$PATH" HOME="$LEGION_SMOKE_HOME" OMP_PROFILE="$LEGION_SMOKE_PROFILE" XDG_STATE_HOME="$work/xdg" LEGION_OMP_PATH="$LEGION_OMP_PATH" HTTPS_PROXY="http://127.0.0.1:$github_port" "NO_PROXY=127.0.0.1,localhost" SSL_CERT_FILE="$work/github.crt")
setting_flags "${settings[@]}"
start_kept daemon daemon_keeper LEGION_LISTEN_FD "${setting_flags[@]}" -- "$LEGION_SMOKE_BIN" start --config "$work/legion.yaml"
await_start daemon "$daemon_pid" 180 'daemon readiness' curl -fsS --max-time 2 "http://127.0.0.1:$daemon_port/readyz"
# A Dispatch issue's own event must reach the daemon's database through NATS.
check=nats-delivery
issue=$(curl -fsS --max-time 15 -H 'X-Dispatch-User: smoke' -H 'Content-Type: application/json' -d '{"project":"METRICS","title":"Metrics smoke proof"}' "$dispatch_url/api/v1/issues" | jq -er '.key') || fail 'cannot create issue'
printf 'Authorization: Bearer %s\n' "$(<"$work/dispatch-token")" | curl -fsS --max-time 15 -H @- "$dispatch_url/api/v1/issues/$issue/events?limit=200" >"$work/events.json" || fail 'cannot read event feed'
event=$(jq -er '[.[] | select(.type == "issue.created") | .id] | if length == 1 then .[0] else error("expected one issue.created") end' "$work/events.json") || fail 'no unique issue-created event'
[[ $event =~ ^[1-9][0-9]*$ ]] || fail 'invalid event id'
processed() {
  local count
  count=$(psql_env daemon_dsn -XAtq -v ON_ERROR_STOP=1 -c "select count(*) from processed_events where source='dispatch' and event_id='dispatch-$event'") || return 1
  [ "$count" = 1 ]
}
until_true 120 'the published issue-created event in the daemon store' processed
check=metrics
curl -q --noproxy '*' -fsS --max-time 5 -D "$work/metrics.headers" "http://127.0.0.1:$daemon_port/metrics" >"$work/metrics.prom" || fail 'unauthenticated scrape failed'
python3 - "$root/packages/daemon/internal/metrics/testdata/catalogue.txt" "$work/metrics.prom" "$work/metrics.headers" "$project" <<'PY' || fail 'metrics catalogue, content type, or project labels differ'
import re, sys
catalogue = {}
for line in open(sys.argv[1], encoding='utf-8'):
    name, kind = line.split()
    if name in catalogue or kind not in {'eager', 'event'}:
        sys.exit('invalid catalogue')
    catalogue[name] = kind
headers = open(sys.argv[3], encoding='utf-8').read().lower()
if not re.search(r'^content-type:\s*text/plain;\s*version=0\.0\.4', headers, re.M):
    sys.exit('not Prometheus text format')
seen, samples = set(), 0
for line in open(sys.argv[2], encoding='utf-8'):
    if line.startswith('# TYPE '):
        seen.add(line.split()[2])
    elif line.strip() and not line.startswith('#'):
        samples += 1
        if not re.search(r'(?:\{|,)project="' + re.escape(sys.argv[4]) + r'"(?:,|\})', line):
            sys.exit('sample missing the project label: ' + line.strip())
missing = {name for name, kind in catalogue.items() if kind == 'eager'} - seen
extra = seen - set(catalogue)
if not catalogue or not samples or missing or extra:
    sys.exit(f'missing eager families={sorted(missing)}; extra families={sorted(extra)}; samples={samples}')
print(f'{len(seen)} families and {samples} labelled samples')
PY
check=profiler
curl --noproxy '*' -fsS --max-time 5 "http://127.0.0.1:$profiler_port/debug/pprof/" >"$work/pprof.html" || fail 'loopback profiler did not answer'
python3 - "$profiler_port" <<'PY' || fail 'non-loopback profiler connection was not refused'
import errno, fcntl, socket, struct, sys
addresses = []
with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as probe:
    for _, name in socket.if_nameindex():
        try:
            result = fcntl.ioctl(probe.fileno(), 0x8915, struct.pack('256s', name.encode()[:15]))
        except OSError:
            continue
        address = socket.inet_ntoa(result[20:24])
        if not address.startswith('127.') and address != '0.0.0.0':
            addresses.append(address)
if not addresses:
    sys.exit('no non-loopback IPv4 address')
with socket.socket() as s:
    s.settimeout(3)
    try:
        s.connect((addresses[0], int(sys.argv[1])))
    except OSError as e:
        if e.errno != errno.ECONNREFUSED:
            raise
        print('profiler refused', addresses[0])
    else:
        sys.exit('profiler accepted a non-loopback connection')
PY
held_only_by "$profiler_port" "$daemon_pid" || fail 'the daemon does not own the profiler listener'
check=shutdown
kill -TERM "$daemon_pid" || fail 'could not signal daemon'
for ((i=0; i<100; i++)); do
  kill -0 "$daemon_pid" 2>/dev/null || break
  sleep 0.2
done
if kill -0 "$daemon_pid" 2>/dev/null; then fail 'daemon did not stop after SIGTERM'; fi
status=0
wait "$daemon_pid" || status=$?
daemon_pid=
[ "$status" = 0 ] || fail "daemon exited $status after SIGTERM"

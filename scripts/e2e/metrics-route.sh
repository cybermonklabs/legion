#!/usr/bin/env bash
# Exercise the daemon's metrics route against a run-local Dispatch, NATS and PostgreSQL.
# See scripts/e2e/docs/metrics-route.md for prerequisites, evidence and the control.
set +x
set -euo pipefail
umask 077

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-metrics-route.XXXXXXXX")
evidence=${METRICS_ROUTE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-metrics-route-evidence.XXXXXXXX")}
mkdir -p "$evidence/logs" "$work/bin" "$work/home" "$work/state" "$work/xdg"
timeout_hook=
check=setup
note() { printf '   %s\n' "$*"; }
fail() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 1; }
refuse() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 2; }
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"

nats_pid= dispatch_pid= daemon_pid= daemon_keeper_pid= github_pid= lock_pid=
dispatch_created= daemon_created=
dispatch_db=metrics_dispatch_$$_${work##*.}
daemon_db=metrics_daemon_$$_${work##*.}
cleanup_metrics() {
  local status=$? p
  trap - EXIT
  set +e
  for p in "$lock_pid" "$daemon_pid" "$dispatch_pid" "$github_pid" "$nats_pid" "$daemon_keeper_pid"; do
    [ -z "$p" ] || stop_pid "$p"
  done
  if [ -n "$daemon_created" ]; then
    psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "drop database \"$daemon_db\" with (force)" >"$evidence/logs/drop-daemon.log" 2>&1 || status=1
  fi
  if [ -n "$dispatch_created" ]; then
    psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "drop database \"$dispatch_db\" with (force)" >"$evidence/logs/drop-dispatch.log" 2>&1 || status=1
  fi
  rm -f -- "$work/legion.yaml" "$work/app.key" "$work/github.key" "$work/dispatch-token" "$work/operator-token"
  printf 'scratch: %s\n' "$work"
  if [ "$status" -eq 0 ]; then
    printf 'metrics route e2e: PASS (evidence: %s)\n' "$evidence"
  else
    printf 'metrics route e2e: FAIL at %s (evidence: %s)\n' "$check" "$evidence" >&2
  fi
  exit "$status"
}
trap cleanup_metrics EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

require_test_pg_dsn go python3 psql curl jq openssl tmux git jj gh
if command -v mise >/dev/null 2>&1; then
  PATH="$(real_bin_path "$work/realbin" tmux git jj gh):$PATH"
fi
require_nats_server
run_database_url_env dispatch_dsn LEGION_TEST_PG_DSN "$dispatch_db" 'the proof creates and drops two databases' || refuse "$dispatch_dsn"
run_database_url_env daemon_dsn LEGION_TEST_PG_DSN "$daemon_db" 'the proof creates and drops two databases' || refuse "$daemon_dsn"
psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "create database \"$dispatch_db\" strategy file_copy" >"$evidence/logs/create-dispatch.log" 2>&1 || fail 'cannot create Dispatch database'
dispatch_created=1
psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "create database \"$daemon_db\" strategy file_copy" >"$evidence/logs/create-daemon.log" 2>&1 || fail 'cannot create daemon database'
daemon_created=1
psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "alter database \"$dispatch_db\" set jit = off" -c "alter database \"$daemon_db\" set jit = off" >"$evidence/logs/database-settings.log" 2>&1 || fail 'cannot disable JIT in the proof databases'

check=build
(cd "$root/packages/daemon" && go build -o "$work/legion" ./cmd/legion) >"$evidence/logs/build-legion.log" 2>&1 || fail 'cannot build legion'
(cd "$root/packages/envoy" && go build -o "$work/dispatch" ./cmd/dispatch) >"$evidence/logs/build-dispatch.log" 2>&1 || fail 'cannot build Dispatch'

check=services
start_process nats "$nats_bin" -js -a 127.0.0.1 -p -1 -sd "$work/nats"
until_true 60 'NATS readiness' grep -q 'Server is ready' "$evidence/logs/nats.log"
nats_port=$(report_port "$evidence/logs/nats.log" 'Listening for client connections on [^ ]*:')
nats_url="nats://127.0.0.1:$nats_port"
printf 'metrics-route-token-%s\n' "${work##*.}" >"$work/dispatch-token"
printf 'metrics-route-operator-%s\n' "${work##*.}" >"$work/operator-token"
settings=(PATH="$PATH" HOME="$work/home" DATABASE_URL="$dispatch_dsn" DISPATCH_AGENT_TOKEN="$(<"$work/dispatch-token")" DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_LISTEN_HOST=127.0.0.1 NATS_URLS="$nats_url" DISPATCH_WEB_DIST="$root/packages/dispatch/web/dist")
setting_flags "${settings[@]}"
start_held dispatch dispatch_port DISPATCH_LISTEN_FD "${setting_flags[@]}" --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- "$work/dispatch"
dispatch_url="http://127.0.0.1:$dispatch_port"
await_start dispatch "$dispatch_pid" 180 'Dispatch readiness' curl -fsS --max-time 2 "$dispatch_url/api/v1"
until_true 60 'Dispatch NATS connection' bash -c 'curl -fsS --max-time 2 "$1/healthz" | jq -e ".ok and .nats"' _ "$dispatch_url"
project=METRICS
curl -fsS --max-time 15 -H 'X-Dispatch-User: smoke' -H 'Content-Type: application/json' -d '{"key":"METRICS","name":"Metrics proof"}' "$dispatch_url/api/v1/projects" >"$evidence/project.json" || fail 'cannot create Dispatch project'

# The real CLI requires GitHub App identities even with no repository. This local CONNECT
# endpoint answers only those identity and empty-installation reads; all other destinations fail.
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=api.github.com' -addext 'subjectAltName=DNS:api.github.com' -keyout "$work/github.key" -out "$work/github.crt" >"$evidence/logs/certificate.log" 2>&1 || fail 'cannot create local GitHub certificate'
openssl genrsa -out "$work/app.key" 2048 >"$evidence/logs/app-key.log" 2>&1 || fail 'cannot create local App key'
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
        line = self.rfile.readline(8192)
        if line != b'CONNECT api.github.com:443 HTTP/1.1\r\n':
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
    allow_reuse_address = False

with Server(('127.0.0.1', 0), Proxy) as server:
    with open(port_file, 'w', encoding='ascii') as f:
        f.write(str(server.server_address[1]))
    server.serve_forever()
PY
start_process github python3 "$work/github.py" "$work/github.crt" "$work/github.key" "$work/github.port"
until_true 30 'local GitHub proxy port' test -s "$work/github.port"
github_port=$(<"$work/github.port")

# The proof launches no worker. The stage-one probe answers only the plugin gate.
cat >"$work/omp" <<'EOF'
#!/bin/sh
if [ "$1" = models ]; then
  echo LEGION_PLUGIN_LOADED=yes >&2
  echo "LEGION_PLUGIN_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-legion/dist/legion.js" >&2
  echo LEGION_PLUGIN_ENVOY_INTERFACE=1 >&2
  echo LEGION_ENVOY_INTERFACE=1 >&2
  echo "LEGION_ENVOY_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-envoy/dist/envoy.js" >&2
  [ -z "${LEGION_PROMPT_AGENTS:-}" ] || echo LEGION_PROMPT_AGENTS=resolved >&2
  [ -z "${LEGION_PROMPT_AGENTS:-}" ] || [ -n "${LEGION_SKIP_AGENT_MODELS:-}" ] || echo LEGION_AGENT_MODELS=resolved >&2
  [ -z "${LEGION_PROMPT_SKILLS:-}" ] || echo LEGION_PROMPT_SKILLS=resolved >&2
  exit 0
fi
exit 1
EOF
chmod 0755 "$work/omp"
plugins="$work/home/.omp/plugins/node_modules/@sjawhar"
mkdir -p "$plugins/pi-legion" "$plugins/pi-envoy"
contract=$(bash "$root/scripts/daemon-contract.sh")
jq --argjson contract "$contract" '.legion.daemonApiVersion = $contract | {name, version, legion}' "$root/packages/pi-legion/package.json" >"$plugins/pi-legion/package.json"
jq '{name, version}' "$root/packages/pi-envoy/package.json" >"$plugins/pi-envoy/package.json"
keep_port daemon_keeper daemon_port
# The profiler cannot adopt a held descriptor; report its bind failure and do not use another listener.
read -r stream_port profiler_port < <(python3 -c 'import socket; s=[socket.socket(),socket.socket()]; [x.bind(("127.0.0.1",0)) for x in s]; print(*(x.getsockname()[1] for x in s))')
daemon_yaml=${daemon_dsn//\'/\'\'}
cat >"$work/legion.yaml" <<EOF
project: $project
port: $daemon_port
worker_stream_port: $stream_port
profiler_port: $profiler_port
postgres_dsn: '$daemon_yaml'
state_dir: $work/state
operator_token_file: $work/operator-token
nats_urls: [$nats_url]
dispatch_url: $dispatch_url
dispatch_token_file: $work/dispatch-token
projects:
  $project: {}
github_apps:
  one_app_for_both_roles: true
  implement:
    app_id: '1'
    private_key_command: "cat '$work/app.key'"
  review:
    app_id: '1'
    private_key_command: "cat '$work/app.key'"
EOF
settings=(PATH="$PATH" HOME="$work/home" XDG_STATE_HOME="$work/xdg" LEGION_OMP_PATH="$work/omp" HTTPS_PROXY="http://127.0.0.1:$github_port" NO_PROXY=127.0.0.1,localhost SSL_CERT_FILE="$work/github.crt")
setting_flags "${settings[@]}"
start_kept daemon daemon_keeper LEGION_LISTEN_FD "${setting_flags[@]}" -- "$work/legion" start --config "$work/legion.yaml"
await_start daemon "$daemon_pid" 180 'daemon readiness' curl -fsS --max-time 2 "http://127.0.0.1:$daemon_port/readyz"
# Scrape once without retry: a missing route must fail at the first request.
curl -fsS --max-time 5 "http://127.0.0.1:$daemon_port/metrics" >"$evidence/first.prom" || fail 'the first unauthenticated metrics scrape failed'

# The boot and its repair are asynchronous to the serving latch.
boot_finished() {
  local count
  count=$(psql_env daemon_dsn -XAtq -v ON_ERROR_STOP=1 -c "select count(*) from processed_events where source='daemon' and (event_id like 'boot:METRICS:%' or event_id like 'owners-acceptance-repair:METRICS:%')") || return 1
  [ "$count" = 2 ]
}
until_true 120 'boot and owner repair facts' boot_finished
psql_env daemon_dsn -XAtq -v ON_ERROR_STOP=1 -c 'select source, event_id from processed_events' | LC_ALL=C sort >"$work/before-marks"
curl -fsS --max-time 5 "http://127.0.0.1:$daemon_port/metrics" >"$evidence/before.prom" || fail 'baseline scrape failed'

metric() {
  python3 - "$1" "$2" <<'PY'
import sys
name = sys.argv[2]
values = []
for line in open(sys.argv[1], encoding='utf-8'):
    if line.startswith(name + '{') or line.startswith(name + ' '):
        if name == 'legion_lock_wait_seconds_total' and 'lock="apply_fact"' not in line:
            continue
        values.append(float(line.split()[-1]))
if len(values) != 1:
    sys.exit(f'{name}: expected one sample, got {len(values)}')
print(values[0])
PY
}
before_facts=$(metric "$evidence/before.prom" legion_facts_applied_total)
before_wait=$(metric "$evidence/before.prom" legion_lock_wait_seconds_total)
: >"$work/issues"
create_issue() {
  local key
  key=$(curl -fsS --max-time 15 -H 'X-Dispatch-User: smoke' -H 'Content-Type: application/json' -d "{\"project\":\"$project\",\"title\":\"Metrics fact $1\"}" "$dispatch_url/api/v1/issues" | jq -er '.key') || fail "cannot create issue $1"
  printf '%s\n' "$key" >>"$work/issues"
}
collect_facts() {
  : >"$work/fact-ids"
  while read -r issue; do
    curl -fsS --max-time 15 -H "Authorization: Bearer $(<"$work/dispatch-token")" "$dispatch_url/api/v1/issues/$issue/events?limit=200" |
      jq -er '.[] | select(.type == "issue.created" or .type == "issue.updated" or .type == "issue.closed" or .type == "artifact.approved" or .type == "artifact.changes_requested" or .type == "artifact.version" or .type == "ask.opened" or .type == "ask.answered" or .type == "ask.resolved" or .type == "ask.handed_back") | "dispatch-\(.id)"' >>"$work/fact-ids" || fail "cannot read fact events of $issue"
  done <"$work/issues"
  sort -u "$work/fact-ids" -o "$work/fact-ids"
}
all_applied() {
  local id
  while read -r id; do
    [[ $id =~ ^dispatch-[1-9][0-9]*$ ]] || return 1
    [ "$(psql_env daemon_dsn -XAtq -v ON_ERROR_STOP=1 -c "select count(*) from processed_events where source='dispatch' and event_id='$id'")" = 1 ] || return 1
  done <"$work/fact-ids"
}
for i in {1..10}; do create_issue "$i"; done
collect_facts
until_true 120 'the first ten issues to apply' all_applied
curl -fsS --max-time 5 "http://127.0.0.1:$daemon_port/metrics" >"$evidence/before-lock.prom" || fail 'pre-lock scrape failed'
before_wait=$(metric "$evidence/before-lock.prom" legion_lock_wait_seconds_total)
# Hold the named transaction lock on a separate connection until explicitly released.
start_process lock psql_env daemon_dsn -Xq -v ON_ERROR_STOP=1 -c "set application_name='metrics-route-lock'" -c "select pg_advisory_xact_lock(hashtext('legion.apply_fact')); select pg_sleep(120)"
lock_held() {
  [ "$(psql_env daemon_dsn -XAtq -v ON_ERROR_STOP=1 -c "select count(*) from pg_locks l join pg_stat_activity a on a.pid=l.pid where a.datname=current_database() and a.application_name='metrics-route-lock' and l.locktype='advisory' and l.granted")" = 1 ]
}
until_true 20 'proof connection to hold apply_fact' lock_held
create_issue 11
lock_waiting() {
  [ "$(psql_env daemon_dsn -XAtq -v ON_ERROR_STOP=1 -c "select count(*) from pg_stat_activity w join pg_stat_activity h on h.pid=any(pg_blocking_pids(w.pid)) where w.datname=current_database() and h.application_name='metrics-route-lock'")" -ge 1 ]
}
until_true 30 'daemon transaction to wait on the proof lock' lock_waiting
wait_grew() {
  local value
  curl -fsS --max-time 5 "http://127.0.0.1:$daemon_port/metrics" >"$evidence/held.prom" || return 1
  value=$(metric "$evidence/held.prom" legion_lock_wait_seconds_total) || return 1
  python3 -c 'import sys; sys.exit(not (float(sys.argv[1]) >= float(sys.argv[2]) + 1))' "$value" "$before_wait"
}
until_true 30 'apply_fact wait counter to grow while the lock is held' wait_grew
lock_held || fail 'the proof lock ended before the held scrape'
psql_env daemon_dsn -XAtq -v ON_ERROR_STOP=1 -c "select pg_terminate_backend(pid) from pg_stat_activity where datname=current_database() and application_name='metrics-route-lock'" >"$evidence/lock-release.txt" || fail 'could not release the proof lock'
stop_pid "$lock_pid"
lock_pid=
for i in {12..20}; do create_issue "$i"; done

collect_facts
fact_count=$(wc -l <"$work/fact-ids")
[ "$fact_count" -ge 20 ] || fail 'the issue event feed did not enumerate at least 20 facts'
until_true 120 'each published fact to commit' all_applied
facts_match() {
  local now
  curl -fsS --max-time 5 "http://127.0.0.1:$daemon_port/metrics" >"$evidence/final.prom" || return 1
  now=$(metric "$evidence/final.prom" legion_facts_applied_total) || return 1
  python3 -c 'import sys; sys.exit(not (float(sys.argv[1]) - float(sys.argv[2]) == int(sys.argv[3])))' "$now" "$before_facts" "$fact_count"
}
until_true 30 'the exact committed fact counter delta' facts_match
psql_env daemon_dsn -XAtq -v ON_ERROR_STOP=1 -c 'select source, event_id from processed_events' | LC_ALL=C sort >"$work/after-marks"
LC_ALL=C comm -13 "$work/before-marks" "$work/after-marks" >"$evidence/new-marks.txt"
python3 - "$work/fact-ids" "$evidence/new-marks.txt" <<'PY' || fail 'unexpected processed marks or missing published facts'
import sys
ids = {line.strip() for line in open(sys.argv[1], encoding='utf-8')}
marks = {line.strip() for line in open(sys.argv[2], encoding='utf-8')}
expected = {'dispatch|' + event for event in ids}
if marks != expected:
    sys.exit(f'missing={sorted(expected - marks)} unexpected={sorted(marks - expected)}')
PY
completed_wait=$(metric "$evidence/final.prom" legion_lock_wait_seconds_total)
python3 -c 'import sys; sys.exit(not (float(sys.argv[1]) >= float(sys.argv[2]) + 1))' "$completed_wait" "$before_wait" || fail 'completed apply_fact wait did not remain in the counter'
printf 'facts: %s; apply_fact wait before %s, completed %s\n' "$fact_count" "$before_wait" "$completed_wait"
python3 - "$root/packages/daemon/internal/metrics/testdata/catalogue.txt" "$evidence/final.prom" <<'PY' || fail 'metrics catalogue or series count mismatch'
import sys
catalogue = {}
for line in open(sys.argv[1], encoding='utf-8'):
    name, kind = line.split()
    catalogue[name] = kind
served, samples = set(), 0
for line in open(sys.argv[2], encoding='utf-8'):
    if line.startswith('# TYPE '):
        served.add(line.split()[2])
    elif line.strip() and not line.startswith('#'):
        samples += 1
missing = set(catalogue) - served
extra = served - set(catalogue)
allowed = {name for name in missing if catalogue[name] == 'event'}
print('allowed unobserved event families:', ', '.join(sorted(allowed)) or '(none)')
print('sample lines:', samples)
if extra or missing != allowed or not served or samples >= 5000:
    sys.exit(f'missing required={sorted(missing-allowed)} extra={sorted(extra)} samples={samples}')
PY
if grep -Fq 'profiler: cannot listen' "$evidence/logs/daemon.log"; then
  fail 'daemon reported that its profiler could not bind'
fi
held_only_by "$profiler_port" "$daemon_pid" || fail 'the daemon does not own the profiler listener'
curl -fsS --max-time 5 "http://127.0.0.1:$profiler_port/debug/pprof/" >"$evidence/pprof.html" || fail 'loopback profiler did not answer'
python3 - "$profiler_port" <<'PY' || fail 'profiler did not refuse the non-loopback connection'
import errno, fcntl, socket, struct, sys
port = int(sys.argv[1])
addresses = []
with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as probe:
    for _, interface in socket.if_nameindex():
        try:
            result = fcntl.ioctl(probe.fileno(), 0x8915, struct.pack('256s', interface.encode()[:15]))
        except OSError:
            continue
        address = socket.inet_ntoa(result[20:24])
        if not address.startswith('127.') and address != '0.0.0.0':
            addresses.append(address)
if not addresses:
    sys.exit('host has no non-loopback IPv4 address')
with socket.socket() as s:
    s.settimeout(3)
    try:
        s.connect((addresses[0], port))
    except OSError as e:
        if e.errno == errno.ECONNREFUSED:
            print('profiler refused', addresses[0])
        else:
            raise
    else:
        sys.exit('profiler accepted a non-loopback connection')
PY

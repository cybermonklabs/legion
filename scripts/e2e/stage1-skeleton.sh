#!/usr/bin/env bash
# Stage 1's gate for the Go coordinator: it boots against a real Postgres, answers /healthz,
# /readyz and GET /legion/v1/state, registers itself, survives a restart against the same store
# with its first boot time intact, refuses a wrong Postgres password at once by the host and never
# by the password, and opens its store behind a proxy that resets its first two connections, by
# trying again 1 s and then 2 s later. A second `legion start` of its project on the same
# database, while it serves, waits on the project's hold and does not serve, and boots once the
# first daemon has stopped, which frees the hold. Every daemon's store is one database the run
# creates for itself on the Postgres it is given and drops at its end, so the database that
# Postgres's DSN names keeps nothing of the run's. Every step is fatal — no `|| true` outside the
# cleanup a trap must never fail on — and the run leaves no container, no database, no daemon, no
# proxy, and nothing in the real state home.
#
# Everything it takes is this run's own: its work directory, its container name, its database, its
# project keys and its ports. Two runs on one box (a CI job and a devbox session, or two sessions)
# do not collide, and neither reports the other as a leftover.
#
# The daemon supervises its agents under tmux, so it refuses to start without what a launch
# needs: tmux on PATH, an operator token file for the spawn surface, and an OMP to run, which its
# plugin gate holds to this daemon's contract before anything else. This proof launches no agent,
# so the OMP it names is a stub that answers the gate's load probe and nothing else, under a home
# of the run's own that holds the checkout's plugin manifest where the gate reads it.
set -euo pipefail

pid=
# lib/rig.sh's start_kept and keep_port set these: each daemon's pid, copied to pid on each start
# (step 4's second daemon's once the first has stopped, which leaves second_daemon_pid empty), and
# its port keeper's.
daemon_pid=
daemon_keeper_pid=
retry_daemon_pid=
retry_keeper_pid=
second_daemon_pid=
second_keeper_pid=
# Step 2's: the port its keeper holds (keep_port), and the proxy it puts in front of Postgres, with
# the port that proxy serves on (read_port_file).
retry_port=
proxy_pid=
proxy_port=
second_port=
ok=
container=legion-e2e-pg-$$
# The run's own database, named where the DSN is read (below), and database_created, which only a
# `create database` that succeeded sets: the drop reads it, so it never names a database the run
# did not make.
database=
database_created=
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e.XXXXXXXX")
# lib/rig.sh's process helpers log each service to $evidence/logs/<name>.log.
evidence=$work
timeout_hook=
mkdir -p "$work/logs"
# cleanup never returns non-zero: a trap that fails under set -e would mask the real status. It
# stops each daemon and keeper that may still run with stop_pid (lib/process-tree.sh), held to the
# start start_process recorded, so a pid the kernel has given another process since gets no
# signal, and the proxy, which the run starts with `&` rather than start_process and so has no
# recorded start, with a SIGTERM, and then waits for each, so none of them still holds a
# connection to the run's database when the trap drops it. The trap drops it only when the run
# created it and its last step has not dropped it yet; a drop that fails here is named, to be done
# by hand, and the run's own status stands. The work directory survives a failure — its state
# documents, refusal log and the logs of the daemons, the proxy and the keepers are the evidence,
# and each log that holds anything is printed — and goes when the run passed.
cleanup() {
  local log process
  local -a processes
  set +e
  processes=("${pid:-}" "${second_daemon_pid:-}" "${daemon_keeper_pid:-}" "${retry_keeper_pid:-}" \
    "${second_keeper_pid:-}")
  for process in "${processes[@]}"; do
    [ -z "$process" ] || stop_pid "$process"
  done
  if [ -n "${proxy_pid:-}" ]; then kill -TERM "$proxy_pid" 2>/dev/null || true; fi
  for process in "${processes[@]}" "${proxy_pid:-}"; do
    [ -z "$process" ] || wait "$process" 2>/dev/null || true
  done
  if [ -n "${database_created:-}" ]; then
    psql_env LEGION_E2E_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "drop database if exists \"$database\" with (force)" \
      >/dev/null || echo "could not drop database $database; drop it by hand" >&2
  fi
  docker rm -f -v "$container" >/dev/null 2>&1 || true
  if [ -n "${ok:-}" ]; then
    rm -rf "$work"
  else
    for log in "$work"/logs/*.log; do
      [ -s "$log" ] || continue
      echo "--- $log"
      cat "$log" || true
    done
    echo "the run's workspace is $work"
  fi
  return 0
}

# stop_daemon: $1 is how it was asked to stop. Bounded, and the exit status read and judged
# (daemon.Run returns 0 on a cancelled context, so a non-zero status is a defect, not a stop).
stop_daemon() {
  for i in $(seq 1 50); do
    kill -0 "$pid" 2>/dev/null || break
    # SIGKILL on the way out: a leaked daemon holds the port and, under $(...) or a pipe, the caller.
    [ "$i" = 50 ] && {
      echo "daemon ignored $1"
      kill -KILL "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      exit 1
    }
    sleep 0.2
  done
  st=0
  wait "$pid" || st=$?
  [ "$st" = 0 ] || {
    echo "daemon exited $st on $1"
    exit 1
  }
  pid=
}

root=$(cd "$(dirname "$0")/../.." && pwd)
trap cleanup EXIT
mkdir -p "$work/state" "$work/xdg" "$work/home"
# The daemon runs from here, so mise resolves its tmux from here too, whatever directory the run
# was started from.
cd "$root/packages/daemon"
# lib/rig.sh's real_bin_path calls it inside $(…), which would swallow a message on stdout.
fail() {
  echo "$*" >&2
  exit 1
}
# wait_healthz [SUFFIX] polls the daemon ($pid) on $port for 10 s. A daemon that exits first stops
# the run at once, naming the daemon's exit status, rather than after the full wait. Each poll has a
# timeout: the port is kept (below), so a daemon that is not serving yet leaves a request queued,
# unanswered, instead of refused.
wait_healthz() {
  local i status=0
  for i in $(seq 1 50); do
    curl -fs --max-time 2 "http://127.0.0.1:$port/healthz" >/dev/null && return 0
    if ! kill -0 "$pid" 2>/dev/null; then
      wait "$pid" || status=$?
      pid= # reaped: cleanup must not signal a number the kernel may reuse
      echo "daemon exited ($status) before it answered /healthz${1:-}"
      exit 1
    fi
    sleep 0.2
  done
  echo "daemon never answered /healthz${1:-}"
  exit 1
}
# held_by_daemon_and_keeper: after a healthy start, the socket the daemon serves on is held by the
# daemon and the keeper alone. The daemon adopts it close-on-exec, so no process it starts (its
# tmux server, a pane) inherits it, and no `legion` CLI call holds it; a process that did would keep
# the port listening, unanswered, after the daemon stops (lib/rig.sh's held_only_by).
held_by_daemon_and_keeper() {
  held_only_by "$port" "$pid" "$daemon_keeper_pid" ||
    fail "the socket the daemon serves on port $port is not held by exactly the daemon ($pid) and its keeper ($daemon_keeper_pid)${1:-}"
}
# readyz_200 [SUFFIX] reads GET /readyz on the daemon ($pid) on $port and requires 200, the answer
# the daemon's one-way serving latch gives from the moment it serves: the boot built its runtime,
# installed its launcher acceptor and began serving (the daemon's servingLatch). While the boot
# runs the daemon answers nothing, because the API is served only once the boot is done; from the
# stop on, a connection the server still holds through its drain gets 503 `stopping`; and nothing
# is read out of the database on the way.
# It polls for 5 s rather than reading once, because the daemon sets the latch on a goroutine of
# its own that starts when the serving goroutine does: /healthz can be answered in the instant
# before that goroutine runs, when /readyz still answers 503 `starting`, and a single read would
# fail a daemon that is about to say so. A daemon that answers /healthz and never latches still
# fails here, which is what this proves.
# The status is read off curl's stdout rather than asserted by curl's -f, so the failure names what
# it got, and the body with it, which says whether the daemon called itself starting or stopping; a
# connection curl never made writes no body and exits non-zero, which the run names 000 and fails
# on the same way.
readyz_200() {
  local i status
  for i in $(seq 1 25); do
    : >"$work/readyz.json" # curl writes nothing here when it never connected, and this is read below
    status=$(curl -sS -o "$work/readyz.json" -w '%{http_code}' --max-time 2 \
      "http://127.0.0.1:$port/readyz") || status=000
    [ "$status" = 200 ] && return 0
    sleep 0.2
  done
  fail "GET /readyz${1:-} answered $status $(cat "$work/readyz.json"), want 200"
}
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# A devbox's first tmux can be a wrapper script or a mise shim. mise runs it from the daemon's
# working directory, under the daemon's tmux environment, which moves the XDG directories under the
# state directory; this run's own HOME (pane_home, below) has the same effect. From a working
# directory under the operator's real HOME, mise then finds that HOME's config as a parent
# directory's config with no trust record, so it exits 1. The daemon's boot scrubs its private tmux
# server's environment (`tmux show-environment`) and reads that exit as a failure, not as no
# server, so boot refuses.
# So when the first tmux is a script or mise itself, the run's PATH, and so the daemon's, starts
# with the real binary (lib/rig.sh, real_bin_path): the one mise names, else, where mise pins no
# tmux, the first real tmux on PATH; any other failure of mise, and no real tmux, fail loudly.
# CI's tmux is the runner's apt binary, which this leaves alone. mise reads which configs are
# trusted under XDG_STATE_HOME, so this runs before the run moves that.
first_tmux=$(command -v tmux || true)
mise_bin=$(command -v mise || true)
if [ -n "$first_tmux" ] && {
  [ "$(head -c 2 "$first_tmux")" = "#!" ] || {
    [ -n "$mise_bin" ] && [ "$(readlink -f "$first_tmux")" = "$(readlink -f "$mise_bin")" ]
  }
}; then
  PATH="$(real_bin_path "$work/realbin" tmux):$PATH"
fi
command -v tmux >/dev/null || {
  echo "tmux is required: the Go daemon supervises under tmux and refuses to start without it"
  exit 1
}
# The run creates its database and drops it with psql (lib/loopback-dsn.sh's psql_env), on a
# Postgres the caller gives and in the devbox's container alike.
command -v psql >/dev/null ||
  fail "psql is required: the run creates a database of its own on the Postgres it is given, and drops it"
export XDG_STATE_HOME="$work/xdg" # the registry lands here, never in the devbox's real one
# daemon_boot counts per project; a fresh key makes boots==1 true on any store. The key, and the
# proxied daemon's key, which is this one with R after it, are each a Dispatch project key of at
# most ten characters, the one shape the loader takes.
project="E2E$(( ($$ + $(date +%s)) % 1000000 ))"
# A port this run holds alone, so a daemon of another run is never mistaken for this one's: a keeper
# holds a socket on a port the kernel chose for the whole run (lib/rig.sh's keep_port), legion.yaml
# names that port, and each start serves on a copy of the socket (LEGION_LISTEN_FD), so the restart
# serves the same port and nothing else can take it in between.
keep_port daemon_keeper port
go build -o "$work/legion" ./cmd/legion
bash "$root/scripts/e2e/lib/built-from.sh" "$root" "$work/legion" | sed 's/^/   /'

# CI passes its service's DSN; the devbox brings its own container on an ephemeral port.
if [ -z "${LEGION_E2E_PG_DSN:-}" ]; then
  docker ps >/dev/null # a broken docker is a failure of this run, not of the daemon
  # ghcr.io/cybermonklabs/legion/ci, the copy of PostgreSQL 18 (.github/ci-images.yaml), the major
  # version CI's service and Cloud SQL run
  docker run -d --name "$container" --cpus 2 --memory 2g --mount type=tmpfs,destination=/var/lib/postgresql \
    -e POSTGRES_USER=legion -e POSTGRES_PASSWORD=legion \
    -e POSTGRES_DB=legion -p 127.0.0.1::5432 ghcr.io/cybermonklabs/legion/ci@sha256:979bccfde35445db618c65107d27d08c6c21339d8dc3ad4c830c6633947be0e4 >/dev/null
  # Over TCP, not the container's unix socket: the entrypoint's bootstrap phase answers on the
  # socket while nothing listens on 5432 yet, and a daemon that connects then is reset.
  for i in $(seq 1 40); do
    docker exec "$container" pg_isready -h 127.0.0.1 -p 5432 -U legion -d legion >/dev/null && break
    [ "$i" = 40 ] && {
      echo "postgres never became ready"
      exit 1
    }
    sleep 0.5
  done
  pgport=$(docker port "$container" 5432/tcp | head -1 | sed 's/.*://')
  LEGION_E2E_PG_DSN="postgres://legion:legion@127.0.0.1:$pgport/legion"
fi

# The run's own database holds every daemon's store: the wrong password's (step 1), the proxied
# daemon's (step 2), the daemon's and its restart's (step 3) and the project's second daemon's
# (step 4). The database the DSN names is only where the run's psql connects to create and drop
# the run's, and the run writes nothing else there, so a Postgres the caller gives keeps no table
# of the run's.
# run_database_url_env (lib/loopback-dsn.sh) reads the DSN with libpq: it refuses a server that is
# not this machine's, and answers the keyword/value connection string libpq reads as the DSN with
# the run's database as its one dbname, so a `?dbname=` the DSN carries names nothing the run
# writes. psql reads PGHOSTADDR, and PGSERVICE with PGSERVICEFILE name an entry that can set
# hostaddr, so the three go before the first connection (require_loopback_dsn there says why).
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
database=legion_e2e_stage1_$$_$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
database_url=''
# Each line from here to the `set -x` below expands a connection string that carries the DSN's
# password, so xtrace is off for them and put back as it was after them: a run under `bash -x`
# traces no part of one.
case $- in *x*) dsn_traced=1 ;; *) dsn_traced=0 ;; esac
set +x
run_database_url_env database_url LEGION_E2E_PG_DSN "$database" "the run creates and drops a database there" ||
  fail "$database_url"
# Steps 1 and 2 write connection strings of their own, and each is that string as libpq reads it
# (lib/loopback-dsn.py's host_and_keywords and connection_string, the functions the rewrite ran):
# step 1's with a wrong password, and step 2's with sslmode=disable (step 2 says why) and without
# the host and the port, for the proxy's to take their place. The host and the port come back for
# the proxy's socket.create_connection, and so does the address, host:port, that step 1's grep
# reads, with a host that holds a colon in brackets, as net.JoinHostPort writes the host the
# daemon's refusal names (internal/store's target). A DSN that names no port means PGPORT, else
# 5432, there as it does to psql and to each daemon. The string reaches python3 in its environment,
# never in its arguments, which /proc/<pid>/cmdline shows, and -B writes no bytecode beside the
# module.
pg=$(DSN=$database_url python3 -B - "$root/scripts/e2e/lib/loopback-dsn.py" <<'EOF'
import importlib.util, os, sys
spec = importlib.util.spec_from_file_location("loopback_dsn", sys.argv[1])
loopback = importlib.util.module_from_spec(spec)
spec.loader.exec_module(loopback)
host, read = loopback.host_and_keywords(os.environ["DSN"], "the run creates and drops a database there")
if not read.get("user") or not read.get("password"):
    sys.exit("LEGION_E2E_PG_DSN must name a user and a password, as libpq reads it: every daemon runs"
             " under the run's own HOME, so no passfile reaches it")
port = read.get("port") or os.environ.get("PGPORT") or "5432"
proxied = {key: value for key, value in read.items() if key not in ("host", "port")}
print(host, port, f"[{host}]:{port}" if ":" in host else f"{host}:{port}",
      loopback.connection_string(dict(read, password="hunter2")),
      loopback.connection_string(dict(proxied, sslmode="disable")), sep="\n")
EOF
)
{ read -r pg_host; read -r pg_port; read -r pg_address; read -r wrong_dsn; read -r proxied_dsn; } <<<"$pg"
# Each string holds spaces and single quotes, so each configuration takes it as a single-quoted
# YAML scalar, in which a single quote is written twice.
daemon_dsn=${database_url//\'/\'\'}
wrong_dsn=${wrong_dsn//\'/\'\'}
proxied_dsn=${proxied_dsn//\'/\'\'}
((dsn_traced == 0)) || set -x

# The create comes after every read of the DSN above, so a DSN they refuse leaves no database
# behind.
psql_env LEGION_E2E_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\"" >/dev/null ||
  fail "could not create database $database in LEGION_E2E_PG_DSN"
database_created=1

# The operator bearer, as the 0600 file operator_token_file names, and the OMP the daemon resolves
# at boot (LEGION_OMP_PATH): a stub that answers the plugin gate's load probe (`omp models
# --extension <probe> --json`) as a pane that loads pi-legion beside pi-envoy does — pi-legion
# loaded, from the package whose manifest the gate read, speaking Envoy plugin interface 1, and
# pi-envoy publishing interface 1 from a file an @sjawhar/pi-envoy manifest owns (the gate holds
# the Envoy entry's file to a manifest of that name) — says why anything else should never have
# run. The gate's contract probe reads the pi-legion manifest where Oh My Pi finds it under the
# pane's HOME and default profile: the daemon runs with HOME=$work/home and neither profile
# variable, and the manifest there is the checkout's name and version with the `legion` block a
# pack writes (lib/pack-plugin.sh), since the checkout's own manifest declares no contract: its
# daemonApiVersion is the one scripts/daemon-contract.sh prints for the working tree, so it
# declares the contract this checkout's daemon requires. The gate also asks the load probe for
# the task agents and skills the role prompts name (LEGION_PROMPT_AGENTS, LEGION_PROMPT_SKILLS)
# and whether each of those agents' models resolves (LEGION_AGENT_MODELS), and the stub answers
# that they all resolve.
(umask 077 && printf 'stage1-operator-%s\n' "$project" >"$work/operator-token")
cat >"$work/omp" <<'EOF'
#!/bin/sh
if [ "$1" = models ]; then
  echo LEGION_PLUGIN_LOADED=yes >&2
  echo "LEGION_PLUGIN_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-legion/dist/legion.js" >&2
  echo LEGION_PLUGIN_ENVOY_INTERFACE=1 >&2
  echo LEGION_ENVOY_INTERFACE=1 >&2
  echo "LEGION_ENVOY_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-envoy/dist/envoy.js" >&2
  [ -n "${LEGION_PROMPT_AGENTS:-}" ] && echo LEGION_PROMPT_AGENTS=resolved >&2
  [ -n "${LEGION_PROMPT_AGENTS:-}" ] && [ -z "${LEGION_SKIP_AGENT_MODELS:-}" ] && echo LEGION_AGENT_MODELS=resolved >&2
  [ -n "${LEGION_PROMPT_SKILLS:-}" ] && echo LEGION_PROMPT_SKILLS=resolved >&2
  exit 0
fi
echo "stage 1 launches no agent" >&2
exit 1
EOF
chmod 0755 "$work/omp"
export LEGION_OMP_PATH="$work/omp"
plugins="$work/home/.omp/plugins/node_modules/@sjawhar"
mkdir -p "$plugins/pi-legion" "$plugins/pi-envoy"
contract=$(bash "$root/scripts/daemon-contract.sh")
jq --argjson contract "$contract" '.legion.daemonApiVersion = $contract | {name, version, legion}' \
  "$root/packages/pi-legion/package.json" >"$plugins/pi-legion/package.json"
jq '{name, version}' "$root/packages/pi-envoy/package.json" >"$plugins/pi-envoy/package.json"
# PATH is handed over by value, as the other e2e scripts hand theirs to the services they start
# through held-port.py: start_kept runs `python3` by name (lib/rig.sh), and the first python3 can
# be a version manager's shim that starts the interpreter with a PATH of its own. mise 2026.10.11's
# python3 shim, in a mise-activated environment, put that environment's PATH in front of the
# entries put first, so the daemon held-port.py starts would find that environment's tmux before
# the real one put first above.
pane_home=(env -u OMP_PROFILE -u PI_PROFILE HOME="$work/home" PATH="$PATH")

# Beyond what boot needs, the file plants what the state's `settings` must show and must not
# (LEGION-791): a review_round_cap the default would not answer, a github_apps block whose
# inline PEM fixture is the App key the state must never print, and an envoy_url carrying userinfo
# at the default host and port, the credential the settings must mask. The loader takes github_apps
# as the workflow configured and then wants projects too (resolveStage3: `projects must declare at
# least one project`, `github_apps is required`), so the two come together; a project's
# repositories are no key of legion.yaml, so its entry is empty. The one project is not this daemon's
# own, so boot resolves no host git, jj or clone credential for it (readTmux reads tools only for
# cfg.Projects[cfg.Project]), and with no dispatch_url there is no workflow and no App token mint
# (openWorkflow): the proof still launches nothing and needs nothing new.
cat >"$work/legion.yaml" <<EOF
project: $project
port: $port
postgres_dsn: '$daemon_dsn'
state_dir: $work/state
operator_token_file: $work/operator-token
admission_p0_bound: 3
review_round_cap: 5
# The wake pacing off (INFRA-976): this proof's waits are bounded, and at the default of 8 wakes a
# minute every wake after the first would spend those waits queueing for its turn.
worker_wakes_per_minute: 0
envoy_url: http://legion:fixture-envoy-password@127.0.0.1:9020
projects:
  FIXTURE: {}
github_apps:
  implement:
    app_id: "1001"
    private_key: |
      -----BEGIN PRIVATE KEY-----
      fixture
      -----END PRIVATE KEY-----
  review:
    app_id: "1002"
    private_key: |
      -----BEGIN PRIVATE KEY-----
      fixture
      -----END PRIVATE KEY-----
EOF

# 1. refuses a wrong password at once, naming the host and never the password. Both paths' servers
#    check passwords, so the answer is 28P01, which the start never tries again: only a connection
#    error is (step 2). Its connection string is the daemons' with a wrong password of its own, so
#    both halves of that assertion mean something wherever this runs. The postgres_dsn line that
#    carries it comes from a here-document, so it reaches no command's arguments.
sed '/^postgres_dsn: /d' "$work/legion.yaml" >"$work/bad.yaml"
cat >>"$work/bad.yaml" <<EOF
postgres_dsn: '$wrong_dsn'
EOF
if "${pane_home[@]}" "$work/legion" start --config "$work/bad.yaml" 2>"$work/refusal.log"; then
  echo "expected refusal"
  exit 1
fi
grep -qF "$pg_address" "$work/refusal.log" || {
  echo "the refusal does not name the host that refused the password"
  exit 1
}
# `! grep …` would be read as a negation set -e ignores (shellcheck SC2251): the assertion could
# never fail. The password must fail the run, so the run says so itself.
grep -q 'hunter2' "$work/refusal.log" && {
  echo "the refusal printed the password"
  exit 1
}

# 2. opens its store through a connection error at the start's first database connection, by
#    trying again 1 s and then 2 s later (c-boot-db-retry case 2). A daemon of its own (its
#    project key, legion.yaml, state directory and port, so step 3's count of boots for $project
#    stays 1) reaches that Postgres through a proxy on 127.0.0.1 that resets its first two
#    connections (SO_LINGER 0) and forwards every one after them. Its connection string is the
#    daemons', with the proxy's host and port and sslmode=disable: under pgx's default, prefer, one
#    attempt can open a TLS connection and then a plain one, which would spend both resets on the
#    first attempt. The proxy writes its port through a rename, as lib/held-port.py does, logs what
#    it does with each connection, and exits 0 on SIGTERM.
keep_port retry_keeper retry_port
python3 - "$pg_host" "$pg_port" "$work/proxy.port" <<'EOF' >>"$work/logs/proxy.log" 2>&1 &
import itertools, os, signal, socket, struct, sys, threading

host, port, port_file = sys.argv[1], int(sys.argv[2]), sys.argv[3]
signal.signal(signal.SIGTERM, lambda signum, frame: sys.exit(0))


def relay(source, sink):
    try:
        while data := source.recv(65536):
            sink.sendall(data)
    except OSError:
        pass
    try:
        sink.shutdown(socket.SHUT_WR)
    except OSError:
        pass


def forward(client):
    with client, socket.create_connection((host, port)) as server:
        back = threading.Thread(target=relay, args=(server, client), daemon=True)
        back.start()
        relay(client, server)
        back.join()


listener = socket.create_server(("127.0.0.1", 0))
with open(f"{port_file}.tmp", "w", encoding="ascii") as written:
    written.write(f"{listener.getsockname()[1]}\n")
os.replace(f"{port_file}.tmp", port_file)
for n in itertools.count(1):
    client, _ = listener.accept()
    if n <= 2:
        client.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
        client.close()
        print(f"connection {n}: reset", flush=True)
        continue
    print(f"connection {n}: forwarded to {host}:{port}", flush=True)
    threading.Thread(target=forward, args=(client,), daemon=True).start()
EOF
proxy_pid=$!
read_port_file "$work/proxy.port" "$proxy_pid" proxy_port ||
  fail "the proxy exited or held no port within ${port_file_seconds}s; see $work/logs/proxy.log"
mkdir -p "$work/retry-state"
# The postgres_dsn line, which carries the password, comes from a here-document, as step 1's does.
sed -f /dev/stdin "$work/legion.yaml" >"$work/retry.yaml" <<EOF
s#^project: .*#project: ${project}R#
s#^port: .*#port: $retry_port#
/^postgres_dsn: /d
s#^state_dir: .*#state_dir: $work/retry-state#
EOF
cat >>"$work/retry.yaml" <<EOF
postgres_dsn: '$proxied_dsn host=127.0.0.1 port=$proxy_port'
EOF
start_kept retry_daemon retry_keeper LEGION_LISTEN_FD -- "${pane_home[@]}" "$work/legion" start --config "$work/retry.yaml"
pid=$retry_daemon_pid
# The two helpers read the daemon's port from $port; the assignment before each call names this
# daemon's for that call alone.
port=$retry_port wait_healthz " behind the proxy"
port=$retry_port readyz_200 " behind the proxy"
# legion start logs JSON lines (slog's JSON handler), and bootprobe.Run logs each wait as one of
# them; fromjson? and objects pass over a line that is no JSON object.
waits=$(jq -Rnr '[inputs | fromjson? | objects
  | select(.msg == "boot probe failed transiently; waiting to run it again" and .probe == "Postgres store")
  | "\(.attempt) \(.retryIn)"] | join(", ")' "$work/logs/retry_daemon.log")
[ "$waits" = "1/10 1s, 2/10 2s" ] ||
  fail "the daemon behind the proxy logged the waits to open its store as '$waits', want '1/10 1s, 2/10 2s', one after each reset"
kill -TERM "$pid"
stop_daemon SIGTERM
kill -TERM "$proxy_pid"
wait "$proxy_pid"
proxy_pid=
kill -TERM "$retry_keeper_pid"
wait "$retry_keeper_pid"
retry_keeper_pid=

# 3. starts, answers, restarts against the same store
start_kept daemon daemon_keeper LEGION_LISTEN_FD -- "${pane_home[@]}" "$work/legion" start --config "$work/legion.yaml"
pid=$daemon_pid
wait_healthz
# The daemon says it is ready, beside the /healthz above and the state read below (INFRA-3169).
# It is read here and after the restart both, never at one boot alone: the latch is one-way and
# the booting process's own, so each start begins unlatched and this read says nothing about the
# next process; /healthz is answered whether or not the latch was set, so a daemon that answers it
# while /readyz never latches is exactly the state this proof exists to catch, and the
# restart reaches serving down the other path — an existing store, a second boot — where it could
# part from this one.
readyz_200
held_by_daemon_and_keeper
"$work/legion" state --json --port "$port" >"$work/state1.json"
jq -e --arg p "$project" \
  '.daemon.project == $p and .daemon.boots == 1 and .admission.cap == 4 and (.issues | length) == 0' \
  "$work/state1.json" || {
  echo "the first boot's state is not the project, boot 1, cap 4 and no issues stage 1 promises"
  exit 1
}
# The deployment's capability report rides the same document (LEGION-578): every row of the table,
# and under tmux with nothing decided the resource-limits row open with the legion.yaml line that
# records a decision — a report, never a refusal, so the daemon served it — and the pool-capacity
# row present, since the tmux runtime runs no probe pod. Both carry `source` "configuration"
# (contract 25): under tmux, resource-limits is what the runtime alone decides and pool-capacity
# reads that tmux runs no probe pod, so neither is boot's measurement; and no live, image or
# withheld row carries `source` at all. The twenty-first row is `claude-code` (INFRA-220): the
# worker image carries Claude Code's pin and the Legion plugin unconditionally — the binary itself
# a pod installs at launch — so every deployment's image is probed for the pin and the plugin,
# this one included. The twenty-second is `repository-cache-room` (INFRA-4036): present, since
# the tmux runtime runs no repository cache, and carrying `source` "caches" (contract 213), the
# repository caches' health reads being where that row is measured from whatever the runtime;
# `legion state` is read from no pod, so nothing narrows the word away here.
jq -e '(.capabilities | length) == 22
  and (.capabilities | map(select(.name == "resource-limits" and .status == "open"
    and .configLine == "capabilities.decided.resource-limits: \"<reason>\""
    and .source == "configuration")) | length) == 1
  and (.capabilities | map(select(.name == "pool-capacity" and .status == "present"
    and .source == "configuration")) | length) == 1
  and (.capabilities | map(select(.name == "repository-cache-room" and .status == "present"
    and .source == "caches")) | length) == 1
  and (.capabilities | map(select((.name != "resource-limits" and .name != "pool-capacity"
    and .name != "secrets" and .name != "model-fallback" and .name != "repository-cache-room")
    and has("source"))) | length) == 0' \
  "$work/state1.json" || {
  echo "the state does not carry the 22-row capability report with resource-limits, pool-capacity and repository-cache-room's sources under tmux"
  exit 1
}
# The daemon's resolved settings ride the same document (LEGION-791, contract 35): the value the
# fixture set over its default, a default the fixture left alone, the runtime, the envoy_url with
# its authority shown as the mark of a URL with credentials (nothing of a userinfo's authority is
# printed, its host included), and none of what the fixture planted as a credential, a credential
# file or an App key — the App rides as its id and installations alone, and nothing anywhere in the
# document reads as a PEM, a DSN of either form (a postgres:// URL, or keyword/value pairs with a
# password=, the form of this daemon's postgres_dsn), the planted password or a `user:password@`
# of any URL.
jq -e '.settings.review_round_cap == 5
  and .settings.worker_boot_timeout_seconds == 120
  and .settings.runtime.name == "tmux"
  and .settings.envoy_url == "http://[a URL with credentials]"
  and ((.settings | has("postgres_dsn") or has("operator_token_file")) | not)
  and ([.. | strings | select(test("BEGIN|PRIVATE KEY|postgres://|password=|fixture-envoy-password|://[^/@ ]+:[^/@ ]+@"))] | length) == 0
  and (.settings.github_apps.implement | keys) == ["app_id", "installations"]' \
  "$work/state1.json" || {
  echo "the state does not carry the resolved settings with the fixture's review_round_cap, the masked envoy_url and no credential, credential file or App key"
  exit 1
}
# The configured P0 bound (INFRA-5636, C3): `legion state`'s `P0:` line names 3 as the bound in
# force and in legion.yaml with none set while the daemon runs, and `legion project set-p0-bound
# --bound 0` is refused by the daemon: it exits 1, not a CLI usage exit 2, with the daemon's
# `400 Bad Request (INVALID_P0_BOUND)` on stderr. Stage 1's
# daemon has no dispatch_url, so it runs no workflow and refuses every valid live change
# P0_BOUND_UNAVAILABLE, and a bound of no whole number from 1 to 2147483647 INVALID_P0_BOUND first;
# this step proves the configured bound and the floor of 1 on the real binary, so it reads the part
# of the `P0:` line that names the bound and no count before it, and no words of the refusal's.
want_p0_bound="P0 bound 3 in force, 3 in legion.yaml; none set while the daemon runs"
p0_state=$("$work/legion" state --port "$port") || fail "legion state --port $port exited $?, want 0"
p0_line=$(grep '^P0: ' <<<"$p0_state" || true)
case "$p0_line" in
*"$want_p0_bound"*) ;;
*) fail "legion state printed P0 line '$p0_line', want one that carries '$want_p0_bound'" ;;
esac
p0_rc=0
"$work/legion" project set-p0-bound --port "$port" --operator-token-file "$work/operator-token" \
  --bound 0 --reason "stage 1 floor check" >"$work/p0-bound-out.log" 2>"$work/p0-bound-err.log" || p0_rc=$?
[ "$p0_rc" = 1 ] ||
  fail "legion project set-p0-bound --bound 0 exited $p0_rc, want 1 (stderr: $(cat "$work/p0-bound-err.log"))"
grep -qF 'the daemon answered 400 Bad Request (INVALID_P0_BOUND): ' "$work/p0-bound-err.log" ||
  fail "legion project set-p0-bound --bound 0 stderr did not name the daemon's 400 INVALID_P0_BOUND: $(cat "$work/p0-bound-err.log")"
"$work/legion" legions --json |
  jq -e --arg p "$project" --argjson port "$port" 'map(select(.team == $p and .port == $port)) | length == 1' || {
  echo "the legions registry does not carry exactly one entry for $project on $port"
  exit 1
}
kill -TERM "$pid"
stop_daemon SIGTERM

start_kept daemon daemon_keeper LEGION_LISTEN_FD -- "${pane_home[@]}" "$work/legion" start --config "$work/legion.yaml"
pid=$daemon_pid
wait_healthz " after restart"
# The restart's own latch, which the first boot's proves nothing about: a second boot, over a store
# that already holds this project, must reach serving and say so, and its 503 would be as invisible
# to the /healthz above as the first boot's would have been.
readyz_200 " after restart"
held_by_daemon_and_keeper " after restart"
"$work/legion" state --json --port "$port" >"$work/state2.json"
jq -e '.daemon.boots == 2' "$work/state2.json" || {
  echo "the restart did not record a second boot"
  exit 1
}
[ "$(jq -r .daemon.firstBootAt "$work/state1.json")" = "$(jq -r .daemon.firstBootAt "$work/state2.json")" ] || {
  echo "firstBootAt changed across the restart: the store is not the same one"
  exit 1
}

# 4. a second `legion start` of the project, while the restarted daemon (A) serves, waits on the
#    project's hold and does not serve, and boots once A has stopped, which frees the hold. The
#    second daemon (B) names A's project and A's postgres_dsn, with a state directory, a port and
#    a keeper of its own, and an XDG_STATE_HOME of its own: under A's, the per-host legions
#    registry would refuse B as already running before its store opened (cmd/legion's
#    registry.Claim), and B would never reach the hold. B's boot tries the hold, then again 1, 2
#    and 4 s later and every 5 s from then on, and logs each refusal, which names the holder's pid,
#    as a wait of the boot probe `project lock`; A lets the hold go before it exits, so B takes it
#    at its next try.
keep_port second_keeper second_port
mkdir -p "$work/second-state" "$work/second-xdg"
# sed takes its script on stdin, as step 2's does.
sed -f /dev/stdin "$work/legion.yaml" >"$work/second.yaml" <<EOF
s#^port: .*#port: $second_port#
s#^state_dir: .*#state_dir: $work/second-state#
EOF
start_kept second_daemon second_keeper LEGION_LISTEN_FD -- "${pane_home[@]}" XDG_STATE_HOME="$work/second-xdg" \
  "$work/legion" start --config "$work/second.yaml"
# second_waited HOLDER succeeds once B's log holds a wait of the boot probe `project lock` whose
# detail, the refusal's text (internal/store's ProjectHeldError), says another live daemon holds
# project $project and names HOLDER as that daemon's pid. B logs JSON lines, as step 2 reads them.
second_waited() {
  jq -Rne --arg p "$project" --arg holder "$1" '[inputs | fromjson? | objects
    | select(.msg == "boot probe failed transiently; waiting to run it again" and .probe == "project lock"
      and ((.detail // "") | startswith("project \($p) is held by another live daemon on this database: ")
        and contains(", pid \($holder), host ")))] | length > 0' "$work/logs/second_daemon.log"
}
second_took() {
  jq -Rne --arg p "$project" --argjson pid "$1" --arg msg "legion daemon took its project's hold" \
    '[inputs | fromjson? | objects | select(.msg == $msg and .project == $p and .pid == $pid)] | length > 0' \
    "$work/logs/second_daemon.log"
}
# await_second PID SECONDS WHAT COMMAND... polls COMMAND every half second for SECONDS of wall time
# while the second daemon, PID, runs, and fails naming WHAT, which the daemon's log was to hold,
# when the time is up, or naming the log the moment the daemon exits. It is not lib/rig.sh's
# await_start: a failure exits inside the helper, so the EXIT trap runs where the helper's locals
# hide this script's variables of the same names, and await_start's local `pid` would have the
# cleanup stop the second daemon in place of the first, which it would leave running.
await_second() {
  local waited_pid=$1 limit=$2 what=$3 began=$SECONDS
  shift 3
  until "$@" >/dev/null 2>&1; do
    kill -0 "$waited_pid" 2>/dev/null ||
      fail "the second daemon exited before its log held $what; see $work/logs/second_daemon.log"
    ((SECONDS - began < limit)) ||
      fail "timed out after ${limit}s waiting for the second daemon's log to hold $what"
    sleep 0.5
  done
}
await_second "$second_daemon_pid" 30 \
  "a wait for project $project's hold naming the first daemon's pid $daemon_pid" second_waited "$daemon_pid"
# B waits and does not serve: it still runs, and a request to its kept port queues unanswered (the
# keeper's socket listens and no process accepts), so curl's time limit is the answer.
kill -0 "$second_daemon_pid" 2>/dev/null ||
  fail "the second daemon exited while the first (pid $daemon_pid) held project $project; see $work/logs/second_daemon.log"
if curl -fs --max-time 2 "http://127.0.0.1:$second_port/healthz" >/dev/null; then
  fail "the second daemon answered /healthz on port $second_port while the first (pid $daemon_pid) held project $project"
fi
kill -TERM "$pid"
stop_daemon SIGTERM
# B is the daemon from here: the helpers read $pid and $port, and the cleanup stops it by $pid.
pid=$second_daemon_pid
second_daemon_pid=
port=$second_port
await_second "$pid" 30 "its take of project $project's hold once the first daemon stopped" second_took "$pid"
wait_healthz " on the second daemon's port once the first stopped"
readyz_200 " on the second daemon's port once the first stopped"
"$work/legion" state --json --port "$port" >"$work/state3.json"
jq -e --arg p "$project" '.daemon.project == $p and .daemon.boots == 3' "$work/state3.json" ||
  fail "the second daemon's state is not project $project's third boot, one more than the restart's"
# legion stop finds the daemon in the legions registry of the XDG_STATE_HOME it runs under: B's.
XDG_STATE_HOME="$work/second-xdg" "$work/legion" stop --config "$work/second.yaml"
stop_daemon "legion stop"
# B's keeper is the step's own, as step 2's is, and exits 0 on SIGTERM.
kill -TERM "$second_keeper_pid"
wait "$second_keeper_pid"
second_keeper_pid=

# 5. drops the run's database, to which nothing of the run's connects any more: every daemon was
#    stopped and waited for (stop_daemon), and so was the proxy. A run that passes leaves none, and
#    a drop that fails fails the run, whose cleanup tries it once more.
psql_env LEGION_E2E_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "drop database \"$database\" with (force)" \
  >/dev/null || fail "could not drop the run's database $database in LEGION_E2E_PG_DSN"
database_created=
ok=1
echo "stage 1 e2e: PASS"

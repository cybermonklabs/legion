#!/usr/bin/env bash
# packages/envoy/scripts/dev-stack.test.sh
#
# Checks dev-stack.sh's credential isolation, callout bootstrap and explicit NATS claim cleanup
# with its shell driver and local stand-ins.
# Each run owns its signing records and the second box's credential stores. PostgreSQL passwords
# reach psql through PGPASSWORD, client-secret files stay private, and no broker, listener,
# Dispatch, env or python3 argument reveals a password or bearer token.
#
# The stand-ins report the startup lines the driver needs without opening network sockets.
# NATS stand-ins share a store and an address lease; the listener starts only after that store is
# provisioned through the live server's endpoint, and an unretained lease is lost at bootstrap stop.
set -euo pipefail
# Give the stack a process group of its own so a failed cleanup can stop its descendants.
set -m

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly project_root
# shellcheck source=packages/envoy/scripts/lib/rig-banner.sh
source "${project_root}/packages/envoy/scripts/lib/rig-banner.sh"
readonly driver="${project_root}/packages/envoy/scripts/dev-stack.sh"
temporary_dir="$(mktemp -d "${TMPDIR:-/tmp}/dev-stack-test.XXXXXX")"
readonly temporary_dir
readonly fake_bin_dir="${temporary_dir}/bin"
mkdir -p "$fake_bin_dir"

# The Postgres server the credential run is told to use. Nothing connects to it: the fake psql
# answers every call.
readonly admin_url='postgres://tester:s3cret@127.0.0.1:5999/postgres?sslmode=disable'
unset DEV_STACK_STOP_GRACE_SECONDS DEV_STACK_READINESS_REQUEST_SECONDS

instance_pid=""
cleanup() {
  # Best-effort: if an assertion fails mid-test, leave no dev-stack.sh instance, and no stub it
  # started, running.
  local pid="$instance_pid"
  if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
    kill -TERM "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  # pkill reads an extended regex. Escape the directory so its characters match literally.
  local pattern=${temporary_dir}/dev-stack. c
  pattern=${pattern//\\/\\\\}
  for c in . '[' ']' '*' '^' '$' '?' '+' '(' ')' '{' '}' '|'; do
    pattern=${pattern//"$c"/\\$c}
  done
  pkill -f "$pattern" 2>/dev/null || true
  rm -rf "$temporary_dir"
}
trap cleanup EXIT

# --- Fake psql: records every call and answers `select current_database()` with the database
# the URL in its first argument connects to,
# as libpq does: a dbname= in the query string wins over the URL's path. ---
cat >"${fake_bin_dir}/psql" <<'EOF'
#!/usr/bin/env bash
printf 'psql %s\n' "$*" >>"${DEV_STACK_TEST_PSQL_CALL_FILE:?}"
# The password psql was handed in its environment, a line a call: dev-stack.sh keeps it out of
# psql's arguments (server_psql), which the line above records.
printf '%s\n' "${PGPASSWORD-}" >>"${DEV_STACK_TEST_PSQL_CALL_FILE}.pgpassword"
if [[ "$*" == *"select current_database()"* ]]; then
  url=$1 query=""
  [[ "$url" == *\?* ]] && query=${url#*\?}
  if [[ "&$query" =~ \&dbname=([^&]+) ]]; then
    printf '%s\n' "${BASH_REMATCH[1]}"
  else
    path=${url%%\?*}
    printf '%s\n' "${path##*/}"
  fi
fi
exit 0
EOF
chmod +x "${fake_bin_dir}/psql"

# --- Fake curl: let the driver's readiness requests succeed without opening a socket. ---
cat >"${fake_bin_dir}/curl" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
chmod +x "${fake_bin_dir}/curl"

# --- Fake env, first on PATH: appends its arguments, one line per call, to the run's own
# DEV_STACK_TEST_ARGV_FILE, and then runs the real env with them. With the fake
# python3 below, which does the same, it is how the run reads every argument list a start
# handed a process: the URL's password must be in none of them. ---
real_env="$(command -v env)"
cat >"${fake_bin_dir}/env" <<EOF
#!/usr/bin/env bash
printf 'env %s\n' "\$*" >>"\$DEV_STACK_TEST_ARGV_FILE"
exec ${real_env} "\$@"
EOF
chmod +x "${fake_bin_dir}/env"

# --- Fake python3, which dev-stack.sh runs as scripts/e2e/lib/held-port.py:
# `keep` writes its own PID to the port file as the port it holds (two concurrent keepers have
# distinct PIDs, as two kernel-chosen ports are distinct) and stays alive, writing that file last
# as the real keeper does, which writes it only once it is serving; it writes the same port at
# its --socket path, which stands in for the socket a server's start is handed. `exec` drops its
# own options and executes the command after `--`, as the real one does once it has put the held
# socket on descriptor 3; with --from, it reads the port that socket path holds and puts it for
# each {port} in the command, as the real one puts the held socket's port. No socket is opened.
# Its --pass branch uses the real interpreter's absolute path to execute the server with exactly
# the named environment, without putting credential values in arguments.
write_fake_python3() {
  local dir="$1" real_python3
  if ! real_python3="$(python3 -I -c 'import sys; print(sys.executable)')"; then
    echo "dev-stack.test.sh: the python3 on PATH could not name its interpreter (sys.executable)" >&2
    exit 1
  fi
  if [[ "$real_python3" != /* || ! -f "$real_python3" || ! -x "$real_python3" ]]; then
    echo "dev-stack.test.sh: the python3 on PATH named its interpreter '$real_python3', which is not an executable file" >&2
    exit 1
  fi
  {
    printf '#!/usr/bin/env bash\nreal_python3=%q\n' "$real_python3"
    cat <<'EOF'
printf 'python3 %s\n' "$*" >>"$DEV_STACK_TEST_ARGV_FILE"
script="${1:-}"
case "$script" in
  */held-port.py) shift ;;
  *)
    echo "fake python3: unexpected script $script" >&2
    exit 2
    ;;
esac
mode="${1:-}"
shift || true
case "$mode" in
  keep)
    port_file="" socket=""
    while [[ $# -gt 0 ]]; do
      case "$1" in
        --port-file)
          port_file="$2"
          shift 2
          ;;
        --socket)
          socket="$2"
          shift 2
          ;;
        --host)
          shift 2
          ;;
        *)
          echo "fake held-port keep: unexpected argument $1" >&2
          exit 2
          ;;
      esac
    done
    [[ -n "$port_file" && -n "$socket" ]] || exit 2
    sleeper=""
    trap 'kill "$sleeper" 2>/dev/null; exit 0' TERM INT
    printf '%s\n' "$$" >"$socket"
    printf '%s\n' "$$" >"$port_file"
    sleep 999999 &
    sleeper=$!
    wait "$sleeper"
    ;;
  exec)
    held="" passed=() pairs=()
    while [[ $# -gt 0 ]]; do
      case "$1" in
        --)
          shift
          break
          ;;
        --from)
          held="$(cat "$2")"
          shift 2
          ;;
        --host | --port-file)
          shift 2
          ;;
        --fd-env)
          pairs+=("$2=3")
          shift 2
          ;;
        --env)
          pairs+=("$2")
          shift 2
          ;;
        --pass)
          passed+=("$2")
          shift 2
          ;;
        *)
          echo "fake held-port exec: unexpected argument $1" >&2
          exit 2
          ;;
      esac
    done
    [[ $# -gt 0 ]] || exit 2
    if [[ -n "$held" ]]; then
      command=()
      for argument in "$@"; do
        command+=("${argument//\{port\}/$held}")
      done
      set -- "${command[@]}"
      for i in "${!pairs[@]}"; do
        pairs[i]="${pairs[i]//\{port\}/$held}"
      done
    fi
    # With --pass, the command's environment is exactly the variables named, each --env pair and
    # the --fd-env name, as the real held-port.py gives it: the real python3 execs it with those
    # values, read from its own environment and in no process's arguments. A bash exec of its own
    # would add SHLVL.
    if [[ ${#passed[@]} -gt 0 ]]; then
      exec "$real_python3" -c 'import os, sys
env = {name: os.environ[name] for name in sys.argv[1].split()}
env.update(pair.split("=", 1) for pair in sys.argv[2].split("\n") if pair)
os.execve(sys.argv[3], sys.argv[3:], env)' "${passed[*]}" "$(printf '%s\n' "${pairs[@]}")" "$@"
    fi
    [[ ${#pairs[@]} -eq 0 ]] || export "${pairs[@]}"
    exec "$@"
    ;;
  *)
    echo "fake held-port: unexpected mode $mode" >&2
    exit 2
    ;;
esac
EOF
  } >"${dir}/python3"
  chmod +x "${dir}/python3"
}
write_fake_python3 "$fake_bin_dir"

# --- Fake go: install the server and client stand-ins the credential run starts. ---
cat >"${fake_bin_dir}/go" <<'EOF'
#!/usr/bin/env bash
out=""
prev=""
packages=()
for arg in "$@"; do
  if [[ "$prev" == "-o" ]]; then
    out="$arg"
  fi
  case "$arg" in ./*) packages+=("$arg") ;; esac
  prev="$arg"
done
if [[ -z "$out" || ${#packages[@]} -eq 0 ]]; then
  echo "fake go: want build -o <dir>/ ./pkg..." >&2
  exit 1
fi
mkdir -p "$out"
for package in "${packages[@]}"; do
  name="${package##*/}"
  target="${out%/}/$name"
  case "$name" in
    dev-oidc-issuer)
      cat >"$target" <<'ISSUER'
#!/usr/bin/env bash
code_clients="" device_clients="" sign_in_as=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --token)
      account_and_file="${2#*=}"
      printf 'fake-token-for-%s\n' "${account_and_file%%=*}" >"${account_and_file#*=}"
      ;;
    --code-flow) secret_and_uri="${2#*=}" && code_clients="$code_clients ${2%%=*}:$(stat -c %a "${secret_and_uri%%=*}"):${secret_and_uri#*=}" ;;
    --device-flow) device_clients="$device_clients ${2%%=*}:$(stat -c %a "${2#*=}")" ;;
    --sign-in-as) sign_in_as="$2" ;;
    *)
      echo "fake dev-oidc-issuer: unexpected argument $1" >&2
      exit 2
      ;;
  esac
  shift 2 || exit 2
done
echo "fake issuer: code-flow$code_clients device-flow$device_clients sign-in-as=$sign_in_as" >&2
echo "dev-oidc-issuer: issuer listening url=http://127.0.0.1:$$" >&2
ISSUER
      ;;
    cipherd)
      cat >"$target" <<'BROKER'
#!/usr/bin/env bash
echo "fake broker: environ=$(tr '\0' '\n' </proc/$$/environ | sed 's/=.*//' | sort | tr '\n' ' ')" >&2
echo "fake broker: cmdline=$(tr '\0' ' ' </proc/$$/cmdline)" >&2
printf '{"time":"2026-01-01T00:00:00Z","severity":"INFO","message":"broker listening","addr":"127.0.0.1:%s"}\n' "$$" >&2
if [[ -n "${BROKER_NATS_URLS:-}" ]]; then
  echo "the NATS auth service is answering" >&2
fi
BROKER
      ;;
    natsd)
      cat >"$target" <<'NATSD'
#!/usr/bin/env bash
set -euo pipefail
run="${0%/bin/*}"
echo "[INF] Starting nats-server" >&2
# PIDs stand for kernel-chosen ports. Each first start claims a non-default loopback host;
# -a reuses it, but only while its owner's lease survives the bootstrap server stopping.
client=$$ host="127.66.$(($$ / 250 % 250 + 1)).$(($$ % 250 + 1))"
owner=$$ explicit=false store="" monitor="" callout=false claim_dir=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    -p) [[ "$2" == -1 ]] || client="$2"; shift 2 ;;
    -a) host="$2"; explicit=true; shift 2 ;;
    -claim-dir) claim_dir="$2"; shift 2 ;;
    -claim-for) owner="$2"; shift 2 ;;
    -store_dir) store="$2"; shift 2 ;;
    -m) monitor="$2"; [[ "$monitor" != -1 ]] || monitor=$((client + 1)); shift 2 ;;
    -callout-keys) callout=true; shift 2 ;;
    *) echo "fake natsd: unexpected argument $1" >&2; exit 2 ;;
  esac
done
mkdir -p "$store"
if [[ "$explicit" == true ]]; then
  [[ -f "$store/claim-owner" && "$host" == "$(<"$store/claim-host")" ]] &&
    kill -0 "$(<"$store/claim-owner")" 2>/dev/null || {
      echo "fake natsd: bootstrap address lease was lost to another stack" >&2
      exit 1
    }
else
  printf '%s\n' "$host" >"$store/claim-host"
  printf '%s\n' "$owner" >"$store/claim-owner"
  if [[ -n "$claim_dir" ]]; then
    mkdir -p -- "$claim_dir"
    chmod 700 "$claim_dir"
    printf '%s\n' "$owner" >"$claim_dir/$host"
    # A normal shutdown must still hold its claim until this process exits.
    trap '[[ -f "$claim_dir/$host" ]] && printf "stopped\n" >"$claim_dir.stopped"' EXIT
  fi
fi
server_cleanup() {
  # A lease owned by the bootstrap server dies with it; one owned by the driver survives.
  if [[ "$(<"$store/claim-owner")" == "$$" ]]; then
    rm -f "$store/claim-owner"
  fi
  rm -f "$run/nats-endpoint" "$run/nats-pid" "$run/nats-open"
}
printf '%s\n' "$store" >"$run/nats-store-path"
printf '%s\n' "$host:$client" >"$run/nats-endpoint"
printf '%s\n' "$$" >"$run/nats-pid"
[[ "$callout" == true ]] || touch "$run/nats-open"
[[ -z "$monitor" ]] || echo "[INF] Starting http monitor on $host:$monitor" >&2
echo "[INF] Listening for client connections on $host:$client" >&2
echo "[INF] Server is ready" >&2
if [[ -n "$claim_dir" ]]; then
  sleeper=""
  trap '[[ -e "$claim_dir.ignore-term" ]] || { kill "$sleeper" 2>/dev/null; server_cleanup; exit 0; }' TERM INT
  # A forced stop can kill this shell without its trap; any remaining sleep ends within 0.1 s.
  while :; do
    sleep 0.1 &
    sleeper=$!
    wait "$sleeper" || true
  done
fi
NATSD
      ;;
    listener)
      cat >"$target" <<'LISTENER'
#!/usr/bin/env bash
run="${0%/bin/*}"
store="$(cat "$run/nats-store-path")"
if [[ ! -f "$store/copied-buckets" ||
  "${NATS_URLS:-}" != "nats://$(cat "$run/nats-endpoint")" ]] ||
  ! kill -0 "$(cat "$run/nats-pid")" 2>/dev/null; then
  echo "fake listener: its NATS has no provisioned copied buckets or is not serving" >&2
  exit 1
fi
printf '{"level":"INFO","msg":"listener API auth: none","nats":"%s"}\n' "${NATS_URLS:-}" >&2
echo "fake listener: environ=$(tr '\0' '\n' </proc/$$/environ | sed 's/=.*//' | sort | tr '\n' ' ')" >&2
echo "fake listener: cmdline=$(tr '\0' ' ' </proc/$$/cmdline)" >&2
# It serves the socket it was handed, whose port held-port.py put in ENVOY_PUBLIC_URL; its own PID
# stands for a port only where it was handed none.
port="${ENVOY_PUBLIC_URL##*:}"
[[ "$port" =~ ^[0-9]+$ ]] || port=$$
printf '{"level":"INFO","msg":"envoy-listener listening","addr":"127.0.0.1:%s"}\n' "$port" >&2
LISTENER
      ;;
    dispatch)
      cat >"$target" <<'DISPATCH'
#!/usr/bin/env bash
echo "fake dispatch: environ=$(tr '\0' '\n' </proc/$$/environ | sed 's/=.*//' | sort | tr '\n' ' ')" >&2
echo "fake dispatch: cmdline=$(tr '\0' ' ' </proc/$$/cmdline)" >&2
port=$$
echo "time=2026-01-01T00:00:00.000Z level=INFO msg=\"dispatch: listening\" addr=127.0.0.1:$port" >&2
DISPATCH
      ;;
    cipher | cipher-helper | natsprobe)
      cat >"$target" <<'CLIENT'
#!/usr/bin/env bash
exit 0
CLIENT
      chmod +x "$target"
      continue
      ;;
    # Provision the live, unauthenticated server's store. The listener consumes this state,
    # so skipping provisioning or addressing a different endpoint prevents startup.
    fixturebuckets)
      cat >"$target" <<'FIXTUREBUCKETS'
#!/usr/bin/env bash
set -euo pipefail
run="${0%/bin/*}"
if [[ $# != 2 || "$1" != -url || "$2" != "nats://$(cat "$run/nats-endpoint")" ||
  ! -f "$run/nats-open" ]] || ! kill -0 "$(cat "$run/nats-pid")" 2>/dev/null; then
  echo "fake fixturebuckets: no unauthenticated NATS at the supplied endpoint" >&2
  exit 1
fi
store="$(cat "$run/nats-store-path")"
touch "$store/copied-buckets"
FIXTUREBUCKETS
      chmod +x "$target"
      continue
      ;;
    *)
      echo "fake go: unhandled build target $package" >&2
      exit 1
      ;;
  esac
  # Stop the stand-in's sleep when the driver stops the server.
  cat >>"$target" <<'IDLE'
sleeper=""
trap 'kill "$sleeper" 2>/dev/null; if declare -F server_cleanup >/dev/null; then server_cleanup; fi; exit 0' TERM INT
sleep 999999 &
sleeper=$!
wait "$sleeper"
IDLE
  chmod +x "$target"
done
EOF
chmod +x "${fake_bin_dir}/go"

# Keep the run's pid for the EXIT cleanup. Its temporary and call files belong
# to this test, and neither database URL variable is inherited from the host.
run_instance() {
  local log_file="$1" psql_call_file="$2"
  shift 2
  : >"$log_file"
  : >"$psql_call_file"
  : >"${psql_call_file}.pgpassword"
  env --default-signal=INT -u LEGION_TEST_PG_DSN -u DATABASE_URL \
    PATH="${fake_bin_dir}:${PATH}" TMPDIR="$temporary_dir" \
    DEV_STACK_TEST_PSQL_CALL_FILE="$psql_call_file" \
    DEV_STACK_TEST_ARGV_FILE="$DEV_STACK_TEST_ARGV_FILE" \
    bash "$driver" --database-url "$admin_url" "$@" >"$log_file" 2>&1 &
  instance_pid=$!
}

wait_for_ready() {
  local log_file="$1"
  for _ in $(seq 1 150); do
    rig_banner_complete "$log_file" "${DEV_STACK_BANNER[@]}" && return 0
    kill -0 "$instance_pid" 2>/dev/null || return 1
    sleep 0.1
  done
  return 1
}

# Bound the cleanup wait; a stack that stays alive is stopped as a process group.
wait_for_exit() {
  local bound=15 pid="$instance_pid" left_running=""
  for _ in $(seq 1 $((bound * 10))); do
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.1
  done
  if kill -0 "$pid" 2>/dev/null; then
    left_running="$(pgrep -a -g "$pid" | cut -c1-200 || true)"
    kill -TERM -"$pid" 2>/dev/null || true
    for _ in $(seq 1 100); do
      kill -0 -"$pid" 2>/dev/null || break
      sleep 0.1
    done
    kill -KILL -"$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
    instance_pid=""
    fail "instance 1 was still running ${bound} s after it was meant to stop: ${left_running:-no process listed}"
  fi
  wait "$pid" 2>/dev/null || true
  instance_pid=""
}

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

# Each reader below ends in `|| true`: under this script's own pipefail a grep that matches
# nothing — the exact regression each caller checks for — exits 1, and head, awk and sed on empty
# input exit 0, so that 1 would become the pipeline's status and trip errexit before the caller's
# own emptiness check could print its diagnostic.
# Read every field after the prefix so a work directory with spaces stays whole.
work_dir_of() { grep -o 'dev-stack: workdir .*' "$1" | head -n1 | cut -d' ' -f3- || true; }
# Decode an export from the complete banner without eval.
exported() {
  rig_banner_value "$1" "${DEV_STACK_BANNER[@]}" "$2"
}
assert_instance_ready() {
  local label="$1" log_file="$2" psql_call_file="$3" exported_value
  if ! wait_for_ready "$log_file"; then
    cat "$log_file" >&2
    fail "$label never reached ready"
  fi
  work_dir="$(work_dir_of "$log_file")"
  [[ -n "$work_dir" && -d "$work_dir" ]] || fail "$label named no work directory"
  # The records file this run's helper keeps its sessions in, under this run's own work
  # directory: a named session's record holds that session's signing key, and the helper keeps
  # its records beside its machine login by default, so a run that exported only a socket would
  # have its helper overwrite the records of the helper installed under the caller's own HOME
  # (dispatch://INFRA-1167).
  exported_value="$(exported "$log_file" AGENT_SECRETS_STATE_FILE)"
  [[ "$exported_value" == "${work_dir}/sessions.json" ]] ||
    fail "$label exported AGENT_SECRETS_STATE_FILE=$exported_value, not a records file of its own under its work directory"

  # The second box's credential stores stay inside this run and apart from the first box's.
  local first_box_paths=" ${work_dir}/keys ${work_dir}/machine.json ${work_dir}/sessions.json ${work_dir}/operator ${work_dir}/helper.sock "
  local box2_paths=" " variable value
  for variable in AGENT_SECRETS_KEY_DIR AGENT_SECRETS_MACHINE_FILE AGENT_SECRETS_STATE_FILE \
    AGENT_SECRETS_SIGNIN_DIR AGENT_SECRETS_OPERATOR_FILE AGENT_SECRETS_HELPER_SOCK; do
    value="$(exported "$log_file" "DEV_STACK_BOX2_${variable}")"
    [[ -n "$value" ]] || fail "$label printed no export DEV_STACK_BOX2_${variable} for its second box"
    [[ "$value" == "${work_dir}/"* ]] ||
      fail "$label put the second box's $variable at $value, outside this run's own work directory"
    [[ "$first_box_paths" != *" $value "* ]] ||
      fail "$label gave the second box $value as its $variable, which is the first box's own path"
    [[ "$box2_paths" != *" $value "* ]] ||
      fail "$label gave the second box one path, $value, as two of its own"
    box2_paths="${box2_paths}${value} "
  done
  # No psql call holds the server's password in its arguments, where `ps -ww` shows it; each was
  # handed it in PGPASSWORD alone.
  ! grep -qF 's3cret' "$psql_call_file" ||
    fail "$label handed psql the server's password in its arguments: $(grep -F 's3cret' "$psql_call_file" | head -n 1)"
  [[ "$(sort -u "${psql_call_file}.pgpassword")" == "s3cret" ]] ||
    fail "$label did not hand every psql call the server's password in PGPASSWORD: $(sort -u "${psql_call_file}.pgpassword" | tr '\n' ' ')"
  # The issuer records the mode of the code-flow client's secret while it starts.
  grep -qE '^fake issuer: code-flow [^ :]+:600:' "${work_dir}/logs/dev-oidc-issuer.log" ||
    fail "$label did not serve the code-flow client with a 0600 secret: $(grep 'fake issuer: code-flow' "${work_dir}/logs/dev-oidc-issuer.log")"
}

log1="${temporary_dir}/instance1.log"
psql_calls1="${temporary_dir}/psql-calls-1"
argv1="${temporary_dir}/argv-1"
: >"$argv1"
DEV_STACK_TEST_ARGV_FILE="$argv1" run_instance "$log1" "$psql_calls1"

assert_instance_ready 'instance 1' "$log1" "$psql_calls1"
work_dir1="$work_dir"
# The broker, the listener and Dispatch are started with exactly the settings env -i gave
# them, and neither the database URL, whose password is s3cret, nor the listener's bearer token
# (the banner's ENVOY_TOKEN) is in any process's arguments: not the broker's, the listener's or
# Dispatch's own (each stub reads its /proc/<pid>/cmdline), and not those of any env or python3
# the run started along the way (the fakes of both record theirs), where env -i put every
# setting.
declare -A want_environ=(
  [broker]="BROKER_ACCESS_TOKEN_SECONDS BROKER_API_ACCOUNTS BROKER_DATABASE_URL BROKER_DISPATCH_SIGNIN BROKER_DRAIN_SECONDS BROKER_EXCHANGE_ACCOUNTS BROKER_EXCHANGE_K8S_AUDIENCE BROKER_GOOGLE_OIDC_AUDIENCE BROKER_GOOGLE_OIDC_ISSUER BROKER_K8S_OIDC_AUDIENCE BROKER_K8S_OIDC_ISSUER BROKER_LISTEN_ADDR BROKER_MACHINE_LOGIN_URL BROKER_MEMORY_SECRETS_FILE BROKER_METRICS_LISTEN_ADDR BROKER_POD_REGISTRARS BROKER_PUBLIC_URL BROKER_SECRETS_PREFIX BROKER_SECRETS_STORE BROKER_SERVICE_LOGINS BROKER_SIGNIN_CLIENT_ID BROKER_SIGNIN_CLIENT_SECRET_FILE BROKER_SIGNIN_DEVICE_AUDIENCE BROKER_SIGNIN_DOMAIN BROKER_SIGNIN_ISSUER BROKER_VM_EXCHANGE_ACCOUNTS BROKER_VM_SERVICES PATH "
  [listener]="ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE ENVOY_AGENT_SECRETS_URL ENVOY_API_TOKEN ENVOY_DISPATCH_PRINCIPAL ENVOY_HOST_BRIDGE ENVOY_LISTEN_FD ENVOY_LISTEN_HOST ENVOY_MACHINE_ID ENVOY_OIDC_AUDIENCE ENVOY_OIDC_ISSUER ENVOY_PUBLIC_URL NATS_URLS PATH "
  [dispatch]="DATABASE_URL DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE DISPATCH_AGENT_SECRETS_URL DISPATCH_AGENT_TOKEN DISPATCH_DEV_SIGNIN DISPATCH_IDENTITY DISPATCH_INSECURE_COOKIE DISPATCH_LISTEN_FD DISPATCH_LISTEN_HOST DISPATCH_SERVER_URL DISPATCH_WEB_DIST ENVOY_ACCOUNT_TOKEN_FILE ENVOY_TOKEN ENVOY_URL HOME NATS_URLS PATH XDG_CACHE_HOME XDG_CONFIG_HOME XDG_DATA_HOME "
)
listener_token="$(exported "$log1" ENVOY_TOKEN)"
[[ -n "$listener_token" ]] || fail "instance 1 exported no ENVOY_TOKEN, so the check cannot look for the listener's token"
for server in broker listener dispatch; do
  got="$(sed -n "s/^fake ${server}: environ=//p" "${work_dir1}/logs/${server}.log" | head -n1 || true)"
  [[ "$got" == "${want_environ[$server]}" ]] ||
    fail "instance 1 started its ${server} with the environment '${got}', not exactly '${want_environ[$server]}'"
  cmdline="$(sed -n "s/^fake ${server}: cmdline=//p" "${work_dir1}/logs/${server}.log" | head -n1 || true)"
  [[ -n "$cmdline" && "$cmdline" != *s3cret* && "$cmdline" != *"$listener_token"* ]] ||
    fail "instance 1's ${server} read no arguments of its own, or holds the database URL's password or the listener's token in them: '${cmdline}'"
done
[[ -s "$argv1" ]] || fail "instance 1 recorded no argument list of its env or python3, so the check reads nothing"
if grep -n s3cret "$argv1" >&2; then
  fail "instance 1 handed the database URL's password to a process's arguments (above, from its fake env and python3)"
fi
if grep -qF -- "$listener_token" "$argv1"; then
  fail "instance 1 handed the listener's bearer token to a process's arguments: $(grep -F -- "$listener_token" "$argv1" | cut -c1-80 | head -n 1)"
fi
printf 'PASS: instance 1 started its broker, listener and Dispatch with exactly the settings env -i gave them, and neither the database URL'"'"'s password nor the listener'"'"'s token in any process'"'"'s arguments\n'

kill -TERM "$instance_pid"
wait_for_exit

# An explicit directory can already belong to the caller and hold another process's claim.
# Both normal and forced NATS shutdown release only this stack's record, after NATS stops.
for shutdown in graceful forced; do
  claim_dir="$temporary_dir/$shutdown claims"
  mkdir -m 700 -- "$claim_dir"
  foreign_claim="$claim_dir/127.0.0.1"
  printf '%s\n' "$$" >"$foreign_claim"
  log="$temporary_dir/$shutdown.log"
  psql_calls="$temporary_dir/$shutdown.psql"
  DEV_STACK_TEST_ARGV_FILE="$argv1" DEV_STACK_STOP_GRACE_SECONDS=1 \
    run_instance "$log" "$psql_calls" --nats-claim-dir "$claim_dir"
  assert_instance_ready "$shutdown claim cleanup" "$log" "$psql_calls"
  nats_url="$(exported "$log" NATS_URLS)"
  claim_host="${nats_url#nats://}"
  claim_host="${claim_host%:*}"
  own_claim="$claim_dir/$claim_host"
  [[ -f "$own_claim" && "$(cat "$own_claim")" == "$instance_pid" ]] ||
    fail "$shutdown stack's NATS did not hold a claim for the stack's PID"
  if [[ "$shutdown" == forced ]]; then
    : >"$claim_dir.ignore-term"
  fi
  kill -TERM "$instance_pid"
  wait_for_exit
  [[ ! -e "$own_claim" ]] || fail "$shutdown cleanup left this stack's NATS claim"
  [[ -d "$claim_dir" && "$(cat "$foreign_claim")" == "$$" ]] ||
    fail "$shutdown cleanup removed the caller's directory or another process's claim"
  if [[ "$shutdown" == graceful ]]; then
    [[ -f "$claim_dir.stopped" ]] || fail "cleanup removed the claim before NATS stopped"
  else
    [[ ! -e "$claim_dir.stopped" ]] || fail "the forced-cleanup fixture did not force NATS to stop"
  fi
  printf 'PASS: %s NATS cleanup released only this stack'"'"'s claim and retained the caller'"'"'s directory\n' "$shutdown"
done

log_callout="${temporary_dir}/callout.log"
psql_calls_callout="${temporary_dir}/psql-calls-callout"
argv_callout="${temporary_dir}/argv-callout"
: >"$argv_callout"
DEV_STACK_TEST_ARGV_FILE="$argv_callout" run_instance "$log_callout" "$psql_calls_callout" --callout
assert_instance_ready 'callout startup' "$log_callout" "$psql_calls_callout"
bootstrap_address="$(sed -n 's/.*Listening for client connections on \([^ ]*\)$/\1/p' "$work_dir/logs/natsd-buckets.log")"
[[ -n "$bootstrap_address" ]] || fail "callout startup reported no bootstrap address"
callout_url="$(exported "$log_callout" NATS_URLS)"
[[ "$callout_url" == "nats://${bootstrap_address%:*}:"* ]] ||
  fail "callout startup moved from its claimed bootstrap host: $bootstrap_address -> $callout_url"
[[ "$(exported "$log_callout" DEV_STACK_CALLOUT)" == 1 &&
  "$(exported "$log_callout" NATS_AUTH)" == broker ]] ||
  fail "callout startup did not export its authenticated stack"
printf 'PASS: callout startup provisions the reported address and retains its lease across bootstrap restart\n'
kill -TERM "$instance_pid"
wait_for_exit

printf 'ALL PASS: dev-stack.test.sh\n'

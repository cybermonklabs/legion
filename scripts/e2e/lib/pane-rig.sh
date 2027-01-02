# shellcheck shell=bash disable=SC2154 # root is the caller's, and <name>_pid is start_process's (see the header)

pane_rig_label=''
pane_rig_why=''
check=setup
check_started=0
work=''
evidence=''
timeout_hook=''

daemon_pid=''
daemon_start=''
daemon_socket=''
outer_socket=''
database=''

legion=''
state_dir=''
daemon_port=''
daemon_url=''
project=''
project_token=''
daemon_home=''
daemon_path=''
pane_path=''
pane_user=''
stub=''
instructions=''
tmux_bin=''
pane_rig_sockets=''
tmux_tmpdir=''
outer_tmpdir=''
nats_url=''
errands_home=''
xdg_config_home=''
pane_rig_clones=''
pane_rig_credentials=''
pane_rig_gate_manifest=''
pane_rig_plugins=.omp/plugins/node_modules/@sjawhar
pane_rig_environment=()
daemon_dsn=''
daemon_pgpassword=''
errands_token=''

pane_rig_legion=''
pane_rig_settings=()
pane_rig_with_project=''

pane_rig_asked=()
pane_rig_deaf=()
pane_rig_hostiles=()
pane_rig_hostile_control=''
pane_rig_gate_pause=3
pane_rig_flood_lines=150
pane_rig_flood_bytes=65536
pane_rig_flood_mark='pane-rig flood line'
pane_rig_long_version_bytes=$((1 << 20))
pane_rig_long_version_mark='pane-rig long version'

nats_version=v2.15.4
nats_envoy=$root/packages/envoy

# shellcheck source-path=SCRIPTDIR source=run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
# shellcheck source-path=SCRIPTDIR source=nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"

begin() {
  check=$1
  check_started=$SECONDS
  echo "== $check"
}
note() { echo "   $*"; }
observed() { echo "   observed: $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
pane_rig_said() {
  [ -z "$work" ] || printf '%s\n' "$pane_rig_why" >"$work/why"
  echo "FAIL $pane_rig_why" >&2
}
refuse() {
  pane_rig_why="$check: $*"
  pane_rig_said
  exit 2
}
fail() {
  pane_rig_why="$check: $*"
  pane_rig_said
  exit 1
}

# shellcheck source-path=SCRIPTDIR source=rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=host-tools.sh
. "$root/scripts/e2e/lib/host-tools.sh"

pane_rig_setup() {
  pane_rig_label=$1
  evidence=${3:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-$2-evidence.XXXXXXXX")}
  mkdir -p "$evidence/logs" "$evidence/answers"
  transcript_to "$evidence/transcript.log"
  work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-$2.$$.XXXXXXXX")
  check_started=$SECONDS
  trap 'pane_rig_cleanup "$?"' EXIT
  export LEGION_E2E_RUN=$work
  state_dir=$work/state
  daemon_home=$work/home
  errands_home=$work/errands
  xdg_config_home=$work/xdg/config
  pane_rig_sockets=$(mktemp -d /tmp/pane-rig.XXXXXX) || fail "no directory under /tmp for the tmux servers' sockets"
  tmux_tmpdir=$pane_rig_sockets/daemon
  outer_tmpdir=$pane_rig_sockets/outer
  instructions=$work/stub/instructions.json
  stub=$work/stub/omp
  pane_rig_hostile_control=$work/stub/hostile-act
  pane_rig_clones=$state_dir/repos/github.com
  pane_rig_credentials=$state_dir/panes/credentials
  mkdir -p "$state_dir" "$daemon_home" "$errands_home" "$xdg_config_home" "$tmux_tmpdir" \
    "$outer_tmpdir" "$work/bin" "$work/pane-bin" "$work/stub"
  project="PANE$((($$ + $(date +%s)) % 100000))"
  project_token=${project,,}
  project_token=${project_token//[^a-z0-9]/}
  daemon_socket=legion-$project_token
  outer_socket=$project_token-outer
  PATH=$(host_tools "$work/host-bin" python3 tmux):$PATH ||
    fail "python3 or tmux has no path of its own; host_tool said why above"
  daemon_path=$(legion_path "$state_dir")
  pane_path=$(legion_path "$state_dir" "$work/pane-bin:$PATH")
  note "the run's work directory is $work, its evidence $evidence"
}

pane_rig_cleanup() {
  local status=$1 log
  if [[ -z $pane_rig_why ]] && [ -s "$work/why" ]; then read -r pane_rig_why <"$work/why"; fi
  pane_rig_teardown "$status"
  if [ "$status" != 0 ] && [ -n "${pane_rig_print_logs:-}" ]; then
    for log in "$evidence"/logs/*; do
      [ -f "$log" ] || continue
      echo "== the last 80 lines of $log"
      tail -n 80 "$log"
    done
  fi
  if [ "$status" != 0 ] && [[ -n $pane_rig_why ]]; then echo "FAIL $pane_rig_why" >&2; fi
  run_verdict "$status" "$pane_rig_label: PASS" "$pane_rig_label: FAIL in $check"
}

pane_rig_teardown() {
  local i
  if [ -n "$daemon_pid" ] && [ -n "$daemon_start" ] && [ "$daemon_start" != gone ]; then
    freeze_if "$daemon_pid" "$daemon_start" TERM || true
    for ((i = 0; i < 100; i++)); do
      pane_rig_exited "$daemon_pid" "$daemon_start" && break
      sleep 0.2
    done
    pane_rig_exited "$daemon_pid" "$daemon_start" ||
      freeze_if "$daemon_pid" "$daemon_start" KILL || true
  fi
  [ -z "$daemon_socket" ] || TMUX_TMPDIR=$tmux_tmpdir tmux -L "$daemon_socket" kill-server >/dev/null 2>&1 || true
  [ -z "$outer_socket" ] || TMUX_TMPDIR=$outer_tmpdir tmux -L "$outer_socket" kill-server >/dev/null 2>&1 || true
  [ -z "$pane_rig_sockets" ] || rm -rf -- "$pane_rig_sockets"
  stop_pid "${daemon_keeper_pid:-}"
  stop_pid "${natsd_pid:-}"
  if [ -n "$database" ]; then
    psql_env LEGION_E2E_PG_DSN -X -q -v ON_ERROR_STOP=1 \
      -c "drop database if exists \"$database\" with (force)" >>"$evidence/logs/psql.log" 2>&1 ||
      echo "the run's database $database was not dropped; see $evidence/logs/psql.log" >&2
  fi
  if [ -n "$work" ]; then
    if run_passed "$1"; then
      rm -rf -- "$work" 2>>"$evidence/logs/teardown.log" ||
        echo "the run's work directory $work keeps entries of another user's, which this user may not remove; see $evidence/logs/teardown.log" >&2
    else
      echo "the run's work directory is $work"
    fi
  fi
  return 0
}

pane_rig_prerequisites() {
  local tool pg_host go_built=yes go_note=''
  begin prerequisites
  if [ -n "${LEGION_TEST_BUILD_LEGION:-}" ] && [ -z "${LEGION_TEST_BUILD_LEGIOND:-}" ]; then
    refuse "LEGION_TEST_BUILD_LEGION names the legion to run, and LEGION_TEST_BUILD_LEGIOND names no legiond for it to exec"
  fi
  if [ -n "${LEGION_TEST_BUILD_LEGION:-}" ] && [ -n "${LEGION_E2E_NATS_BIN:-}" ]; then go_built=''; fi
  for tool in python3 jq tmux psql curl ${go_built:+go}; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  [ -z "${TEST_SRCDIR:-}" ] || LEGION_E2E_PG_DSN=${LEGION_TEST_PG_DSN:-}
  [ -n "${LEGION_E2E_PG_DSN:+set}" ] ||
    refuse "LEGION_E2E_PG_DSN is required: it names the PostgreSQL server this run creates its own database on (postgres://<user>@<host>:<port>/<database>). This script starts no database."
  unset PGHOSTADDR PGSERVICE PGSERVICEFILE
  require_loopback_env pg_host LEGION_E2E_PG_DSN "this run creates and drops a database there" ||
    refuse "$pg_host"
  tmux_bin=$(command -v tmux)
  [ -z "$go_built" ] || go_note="go $(go version | awk '{print $3}'), "
  note "$go_note$("$tmux_bin" -V) at $tmux_bin, store LEGION_E2E_PG_DSN on $pg_host (set; not printed)"
  pass
}

pane_rig_take_build() {
  local runfile=${!1}
  case $runfile in /*) ;; *) runfile=${TEST_SRCDIR:+$TEST_SRCDIR/}$runfile ;; esac
  [ -x "$runfile" ] || fail "$1 names $runfile, which is no executable"
  cp -L -- "$runfile" "$2" || fail "$runfile, which $1 names, could not be copied to $2"
  note "$(basename "$2"): $runfile ($1), sha256 $(sha256sum "$2" | cut -d' ' -f1)"
}

pane_rig_build() {
  begin build
  if [ -n "${LEGION_TEST_BUILD_LEGION:-}" ]; then
    legion=$work/bin/legion
    pane_rig_take_build LEGION_TEST_BUILD_LEGION "$legion"
    pane_rig_take_build LEGION_TEST_BUILD_LEGIOND "$work/bin/legiond"
    note "Bazel built both from this tree and the target handed them over, so this check builds nothing and reads no VCS stamp"
    pass
    return
  fi
  if [ -n "$pane_rig_legion" ]; then
    [ -x "$pane_rig_legion" ] || fail "pane_rig_legion is $pane_rig_legion, which is no executable"
    legion=$pane_rig_legion
    [ -x "$(dirname "$legion")/legiond" ] || fail "no executable legiond beside pane_rig_legion $legion"
    note "the caller built $legion and the legiond beside it and named them to this run; this check builds nothing"
  else
    legion=$work/bin/legion
    go -C "$root/packages/daemon" build -o "$legion" ./cmd/legion ||
      fail "packages/daemon/cmd/legion did not build"
    go -C "$root/packages/daemon" build -o "$work/bin/legiond" ./cmd/legiond ||
      fail "packages/daemon/cmd/legiond did not build"
  fi
  bash "$root/scripts/e2e/lib/built-from.sh" "$root" "$legion" "$(dirname "$legion")/legiond" | sed 's/^/   /'
  pass
}

pane_rig_services() {
  local nats_bin nats_port
  begin services
  require_nats_server
  [ -z "${LEGION_E2E_NATS_BIN:-}" ] || note "the nats-server is $nats_bin, which LEGION_E2E_NATS_BIN names; this check builds none"
  mkdir -p "$work/nats-store"
  start_process natsd "$nats_bin" -js -a 127.0.0.1 -p -1 -sd "$work/nats-store"
  await_start natsd "$natsd_pid" 180 "the nats-server to be ready" \
    grep -q 'Server is ready' "$evidence/logs/natsd.log"
  nats_port=$(report_port "$evidence/logs/natsd.log" 'Listening for client connections on [^ ]*:') ||
    fail "the nats-server logged no client port; see $evidence/logs/natsd.log"
  nats_url=nats://127.0.0.1:$nats_port
  note "JetStream on $nats_url, its store $work/nats-store"

  database=pane_rig_$$_$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
  psql_env LEGION_E2E_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\"" \
    >>"$evidence/logs/psql.log" 2>&1 ||
    fail "the run's own database $database could not be created on the server LEGION_E2E_PG_DSN names; see $evidence/logs/psql.log"
  run_database_url_env daemon_dsn LEGION_E2E_PG_DSN "$database" "this run creates and drops a database there" ||
    fail "$daemon_dsn"
  note "the daemon's store is the run's own database $database"
  pass
}

pane_rig_daemon() {
  local gate_home
  pane_user=${1:-}
  begin daemon
  daemon_pgpassword=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')
  errands_token=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')
  (umask 077 && printf 'pane-rig-operator-%s\n' "$project" >"$work/operator-token")
  pane_rig_write_stub
  if [ -n "$pane_user" ]; then
    gate_home=$(pane_rig_home_of "$pane_user") ||
      fail "$pane_user is the pane user, and this box has no such account: $gate_home"
  else
    gate_home=$daemon_home
    pane_rig_write_plugin_manifests "$gate_home"
  fi
  pane_rig_gate_manifest=$gate_home/$pane_rig_plugins/pi-legion/package.json
  if [ -n "$pane_user" ]; then
    [ -r "$pane_rig_gate_manifest" ] ||
      fail "the pane user $pane_user's own profile holds no pi-legion manifest this run can read at $pane_rig_gate_manifest, and its caller installs one there"
    note "the gate reads $pane_rig_gate_manifest, the pane user's own: $(stat -c '%U %a' "$pane_rig_gate_manifest")"
  fi
  keep_port daemon_keeper daemon_port
  daemon_url=http://127.0.0.1:$daemon_port
  pane_rig_write_config
  if [ -n "$pane_user" ]; then
    pane_rig_open_the_way_down "$work"
    chmod 0755 "$work/bin" "$work/stub" "$stub"
    if [ -z "$(find "$legion" -maxdepth 0 -perm -0005)" ]; then
      chmod 0755 "$legion" || fail "$legion could not be opened for the pane user to run"
    fi
  fi

  pane_rig_start_daemon
  pass
}

pane_rig_daemon_environment() {
  pane_rig_environment=(
    PATH="$daemon_path"
    HOME="$daemon_home"
    TERM=dumb
    TMUX_TMPDIR="$outer_tmpdir"
    XDG_CONFIG_HOME="$xdg_config_home"
    ERRANDS_HOME="$errands_home"
    ERRANDS_TOKEN="$errands_token"
  )
  if [ -z "${pane_rig_keep_pgpassword_out:-}" ]; then
    pane_rig_environment+=(PGPASSWORD="$daemon_pgpassword")
  fi
  pane_rig_environment+=(
    LEGION_POSTGRES_DSN="$daemon_dsn"
    LEGION_OMP_PATH="$stub"
    LEGION_TMUX_PATH="$tmux_bin"
    LEGION_E2E_RUN="$work"
  )
}

pane_rig_start_daemon() {
  pane_rig_launch_daemon
  await_start daemon "$daemon_pid" 180 "the daemon to answer /healthz" \
    curl -fsS --max-time 5 "$daemon_url/healthz"
  note "the daemon serves on $daemon_url; its private tmux server is $daemon_socket under $tmux_tmpdir"
}

pane_rig_sh_quote() {
  local quoted=${1//"'"/"'\\''"}
  printf "'%s'" "$quoted"
}

pane_rig_launch_daemon() {
  local command
  pane_rig_daemon_environment
  command="exec python3 $(pane_rig_sh_quote "$root/scripts/e2e/lib/held-port.py") exec"
  command+=" --from $(pane_rig_sh_quote "${rig_keeper_socket[daemon_keeper]}") --fd-env LEGION_LISTEN_FD"
  command+=" --env TMUX_TMPDIR=$(pane_rig_sh_quote "$tmux_tmpdir") --"
  command+=" $(pane_rig_sh_quote "$legion") start --config $(pane_rig_sh_quote "$work/legion.yaml")"
  command+=" >>$(pane_rig_sh_quote "$evidence/logs/daemon.log") 2>&1"
  read_exec_env
  (exec_with_env "${pane_rig_environment[@]}" -- \
    tmux -L "$outer_socket" -f /dev/null new-session -d -s daemon /bin/sh -c "$command") ||
    fail "the outer tmux server did not start the daemon's session"
  daemon_pid=$(TMUX_TMPDIR=$outer_tmpdir tmux -L "$outer_socket" display-message -p -t daemon '#{pane_pid}') ||
    fail "the outer tmux server names no process for the daemon's session"
  record_start "$daemon_pid" || started_at[$daemon_pid]=gone
  daemon_start=${started_at[$daemon_pid]}
  note "the daemon is pid $daemon_pid in the outer tmux server $outer_socket, so it holds a TMUX of its own"
}

pane_rig_stop_daemon() {
  freeze_if "$daemon_pid" "$daemon_start" TERM ||
    fail "the daemon, pid $daemon_pid at start $daemon_start, could not be sent SIGTERM"
  until_true 120 "the daemon, pid $daemon_pid, to exit on SIGTERM" pane_rig_exited "$daemon_pid" "$daemon_start"
  note "the daemon, pid $daemon_pid, exited on SIGTERM"
  daemon_pid=''
  daemon_start=''
  TMUX_TMPDIR=$outer_tmpdir tmux -L "$outer_socket" kill-server >/dev/null 2>&1 || true
}

pane_rig_exited() { [ "$(proc_start "$1")" != "$2" ]; }

pane_rig_config_check() {
  pane_rig_daemon_environment
  read_exec_env
  (exec_with_env "${pane_rig_environment[@]}" TMUX_TMPDIR="$tmux_tmpdir" -- \
    timeout 120 "$legion" config check --config "$work/legion.yaml") 2>&1
}

pane_rig_open_the_way_down() {
  local at root=${TMPDIR:-/tmp}
  for at in "$1" "$(dirname "$1")" "$root"; do
    case $at in "$root" | "$root"/*) pane_rig_open_for_others "$at" ;; esac
  done
}

pane_rig_open_for_others() {
  [ -n "$(find "$1" -maxdepth 0 -perm -0001)" ] && return 0
  chmod a+x "$1" || fail "$1 could not be opened for the pane user to walk through"
}

pane_rig_home_of() {
  local entry
  entry=$(getent passwd "$1") || {
    echo "getent passwd $1 found no such account"
    return 1
  }
  cut -d: -f6 <<<"$entry"
}

pane_rig_write_stub() {
  pane_rig_write_instructions
  python3 -c 'import sys
print("#!/usr/bin/env python3")
print("INSTRUCTIONS = " + repr(sys.argv[1]))' "$instructions" >"$stub" ||
    fail "the stub Oh My Pi could not be written at $stub"
  cat -- "$root/scripts/e2e/lib/pane-stub.py" >>"$stub" ||
    fail "lib/pane-stub.py could not be appended to the stub Oh My Pi at $stub"
  chmod 0755 "$stub"
  note "the stub Oh My Pi is $stub; its report names the pane's own user and what that user could read"
}

pane_rig_reads() {
  pane_rig_asked=("$@")
  pane_rig_write_instructions
}

pane_rig_ignores_sigterm() {
  pane_rig_deaf+=("$1")
  pane_rig_write_instructions
}

pane_rig_hostile() {
  pane_rig_hostiles+=("$1")
  pane_rig_write_instructions
}

pane_rig_hostile_act() {
  printf '%s\n' "$1" >"$pane_rig_hostile_control.part"
  chmod 0644 "$pane_rig_hostile_control.part"
  mv -f "$pane_rig_hostile_control.part" "$pane_rig_hostile_control"
  note "the hostile stub's word is now $1"
}

pane_rig_hostile_said() {
  local -a found=()
  found=("$(pane_rig_workspace "$1")/hostile-$2"*.json)
  [ -f "${found[0]}" ] || return 1
  cat "${found[0]}"
}

pane_rig_write_instructions() {
  python3 -c 'import json, sys
path, control, clones, credentials, pause, lines, size, mark, version_bytes, version_mark = sys.argv[1:11]
deaf, hostile = int(sys.argv[11]), int(sys.argv[12])
words = sys.argv[13:]
document = {
    "ignore_sigterm": words[:deaf],
    "hostile": {
        "issues": words[deaf:deaf + hostile],
        "control": control,
        "clones": clones,
        "credentials": credentials,
        "pause": float(pause),
        "flood_lines": int(lines),
        "flood_bytes": int(size),
        "flood_mark": mark,
        "long_version_bytes": int(version_bytes),
        "long_version_mark": version_mark,
    },
    "reads": words[deaf + hostile:],
}
with open(path, "w", encoding="utf-8") as writing:
    json.dump(document, writing)
    writing.write("\n")' "$instructions" "$pane_rig_hostile_control" "$pane_rig_clones" \
    "$pane_rig_credentials" "$pane_rig_gate_pause" "$pane_rig_flood_lines" "$pane_rig_flood_bytes" \
    "$pane_rig_flood_mark" "$pane_rig_long_version_bytes" "$pane_rig_long_version_mark" \
    "${#pane_rig_deaf[@]}" "${#pane_rig_hostiles[@]}" \
    ${pane_rig_deaf[@]+"${pane_rig_deaf[@]}"} ${pane_rig_hostiles[@]+"${pane_rig_hostiles[@]}"} \
    ${pane_rig_asked[@]+"${pane_rig_asked[@]}"}
  chmod 0644 "$instructions"
}

pane_rig_write_plugin_manifests() {
  local home=$1 plugins contract
  plugins=$home/$pane_rig_plugins
  contract=$(bash "$root/scripts/daemon-contract.sh") ||
    fail "scripts/daemon-contract.sh did not print the daemon API contract this checkout speaks"
  mkdir -p "$plugins/pi-legion" "$plugins/pi-envoy" ||
    fail "the plugin manifests the gate reads could not be made under $home"
  python3 -c 'import json, os, sys
with open(sys.argv[1], encoding="utf-8") as opened:
    package = json.load(opened)
legion = dict(package.get("legion", {}))
legion["daemonApiVersion"] = int(sys.argv[3])
for skills in legion.get("skills") or []:
    os.makedirs(os.path.join(os.path.dirname(sys.argv[2]), skills), exist_ok=True)
with open(sys.argv[2], "w", encoding="utf-8") as writing:
    json.dump({"name": package["name"], "version": package["version"], "legion": legion}, writing)
' "$root/packages/pi-legion/package.json" "$plugins/pi-legion/package.json" "$contract" ||
    fail "the gate's pi-legion manifest and its skills directories could not be written"
  python3 -c 'import json, sys
with open(sys.argv[1], encoding="utf-8") as opened:
    package = json.load(opened)
with open(sys.argv[2], "w", encoding="utf-8") as writing:
    json.dump({"name": package["name"], "version": package["version"]}, writing)
' "$root/packages/pi-envoy/package.json" "$plugins/pi-envoy/package.json" ||
    fail "the gate's pi-envoy manifest could not be written"
  stub_dispatch_plugin "$plugins" || fail "could not make the Dispatch command for the boot gate"
  chmod -R a+rX "$home/.omp"
  note "the gate reads $plugins/pi-legion/package.json, which declares daemon API contract $contract"
}

pane_rig_write_config() {
  local pane_user_line=''
  [ -z "$pane_user" ] || pane_user_line="    pane_user: $pane_user"
  (
    umask 077
    cat >"$work/legion.yaml" <<EOF
project: $project
port: $daemon_port
postgres_dsn: '${daemon_dsn//\'/\'\'}'
state_dir: $state_dir
operator_token_file: $work/operator-token
nats_urls:
  - $nats_url
# Keep wake pacing off so a start does not wait for a pacing turn.
worker_wakes_per_minute: 0
probe_interval_seconds: 5
# The stub registers no session, and a claim whose agent has not registered by the deadline is
# retired and its pane killed. Every condition here is read of a live pane, so the deadline
# outlasts the run.
worker_boot_timeout_seconds: 600
EOF
    [ "${#pane_rig_settings[@]}" = 0 ] ||
      printf '%s\n' "${pane_rig_settings[@]}" >>"$work/legion.yaml"
    if [ -n "$pane_rig_with_project" ]; then
      cat >>"$work/legion.yaml" <<EOF
projects:
  $project: {}
github_apps:
  implement:
    app_id: "1"
    token_command: "echo 'pane-rig: this run mints no GitHub token' >&2; exit 1"
  review:
    app_id: "2"
    token_command: "echo 'pane-rig: this run mints no GitHub token' >&2; exit 1"
EOF
    fi
    cat >>"$work/legion.yaml" <<EOF
runtime:
  tmux:
$pane_user_line
    pane_env:
      PATH: "$pane_path"
      LEGION_E2E_RUN: "$work"
EOF
  )
}

pane_rig_claims() {
  "$legion" claims "$1" --config "$work/legion.yaml" --operator-token-file "$work/operator-token" "${@:2}"
}

pane_rig_spawn() {
  local answer
  answer=$(pane_rig_claims spawn --json --tree "$1" --issue "$2" --role "$3" \
    2>>"$evidence/logs/legion-cli.log") ||
    fail "the claim on $3 of $2 was not spawned; see $evidence/logs/legion-cli.log"
  printf '%s\n' "$answer" >"$evidence/answers/spawn-$2-$3.json"
  pane_rig_at "$answer" token
}

pane_rig_at() {
  python3 -c 'import json, sys
value = json.loads(sys.argv[1])
for step in sys.argv[2].split("."):
    value = value.get(step) if isinstance(value, dict) else None
    if value is None:
        break
print("" if value is None else value if isinstance(value, str) else json.dumps(value))' "$1" "$2"
}

pane_rig_listed() {
  timeout 60 "$legion" claims list --json --config "$work/legion.yaml" --operator-token-file "$work/operator-token" \
    2>>"$evidence/logs/legion-cli.log"
}

pane_rig_claim() {
  local listed
  listed=$(pane_rig_listed) || return 1
  python3 -c 'import json, sys
for claim in json.loads(sys.argv[1]).get("claims", []):
    if claim.get("token") == sys.argv[2]:
        print(json.dumps(claim))
        break
else:
    sys.exit(1)' "$listed" "$1"
}

pane_rig_pane_pid() {
  local claim incarnation
  claim=$(pane_rig_claim "$1") || return 1
  incarnation=$(pane_rig_at "$claim" locator.incarnation)
  [ -n "$incarnation" ] || return 1
  incarnation_pid "$incarnation"
}

pane_rig_report() {
  local claim workspace
  local -a found=()
  claim=$(pane_rig_claim "$1") || return 1
  workspace=$(pane_rig_workspace "$(pane_rig_at "$claim" issue)")
  found=("$workspace"/pane-report-*.json)
  [ -f "${found[0]}" ] || return 1
  cat "${found[0]}"
}

pane_rig_workspace() { printf '%s\n' "$state_dir/workspaces/$1"; }

pane_rig_stop() {
  pane_rig_claims stop --claim "$1" >>"$evidence/logs/legion-cli.log" 2>&1 ||
    fail "the stop of the claim $1 was refused; see $evidence/logs/legion-cli.log"
}

pane_rig_close() {
  pane_rig_claims close --claim "$1" >>"$evidence/logs/legion-cli.log" 2>&1 ||
    fail "the close of the tree whose root claim is $1 was refused; see $evidence/logs/legion-cli.log"
}

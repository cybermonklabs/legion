#!/usr/bin/env bash
# packages/envoy/scripts/test-postgres.test.sh
#
# Exercises the launcher with a fake Docker client and a controlled workflow fixture. The real
# workflow has a smoke case; fixture cases check input mapping, refusals, status and cleanup.
# The fake cannot establish actual Docker signal handling or volume lifetime.
set -euo pipefail

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly script="${project_root}/packages/envoy/scripts/test-postgres.sh"
readonly settings="${project_root}/.github/scripts/postgres-service-settings.sh"
readonly workflow="${project_root}/.github/workflows/ci-job-envoy-go-race-api.yaml"
temporary_dir="$(mktemp -d)"
readonly temporary_dir
trap 'rm -rf "$temporary_dir"' EXIT
mkdir -p "${temporary_dir}/bin"

# The fake records Docker calls and simulates startup, read-back, ownership and removal.
cat >"${temporary_dir}/bin/docker" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"${FAKE_CALLS:?}"
state=${FAKE_STATE:?}
# hold <gate>: a Docker call that does not answer until <gate> exists. It marks itself held by
# writing its PID to <gate>.ready and, like the Docker client, takes INT and TERM at their default
# action.
hold() {
  python3 - "$1" <<'PY'
import os, pathlib, signal, sys, time
signal.signal(signal.SIGINT, signal.SIG_DFL)
signal.signal(signal.SIGTERM, signal.SIG_DFL)
gate = pathlib.Path(sys.argv[1])
gate.with_suffix(".ready").write_text(str(os.getpid()))
while not gate.exists():
    time.sleep(0.05)
PY
}
case $1 in
  run)
    printf '%s\n' "$@" >"$state/run"
    printf '%s\n' "$PPID" >"$state/reaper"
    readlink "/proc/$PPID/fd/0" "/proc/$PPID/fd/1" >"$state/reaper-pipes" 2>/dev/null || true
    mkdir -p "$state/containers"
    printf '%s\n' 'legion.test-postgres.pid=another-owner' >"$state/containers/sentinel-labelled"
    : >"$state/containers/sentinel-unlabelled"
    name=""
    label=""
    args=("$@")
    for ((i = 0; i < ${#args[@]}; i++)); do
      case ${args[i]} in
        --name) name=${args[i+1]} ;;
        --label) label=${args[i+1]} ;;
      esac
    done
    printf '%s\n' "${POSTGRES_PASSWORD-unset}" >"$state/password"
    printf '%s\n' "${POSTGRES_PASSWORD-unset}" >"$state/client-password"
    for arg in "$@"; do
      case $arg in POSTGRES_PASSWORD=*) printf '%s\n' "${arg#*=}" >"$state/password" ;; esac
    done
    if [ "${FAKE_CONFLICT:-no}" = yes ]; then
      : >"$state/exists"
      : >"$state/foreign"
      printf '%s\n' 'legion.test-postgres.pid=foreign-owner' >"$state/containers/$name"
      echo "docker: name conflict" >&2
      exit 125
    fi
    if [ -n "${FAKE_RUN_GATE:-}" ]; then
      : >"$state/run-waiting"
      while [ ! -e "$FAKE_RUN_GATE" ]; do sleep 0.05; done
    fi
    if [ "${FAKE_RUN_CREATES:-yes}" != no ]; then
      : >"$state/exists"
      printf '%s\n' "$label" >"$state/containers/$name"
      : >"$state/run-created"
    fi
    if [ -n "${FAKE_RUN_STATUS:-}" ]; then
      echo "docker: Error response from daemon: the fake start failed" >&2
      exit "$FAKE_RUN_STATUS"
    fi
    echo 4f6b1c0e2d9a
    ;;
  inspect)
    [ -e "$state/exists" ] || { echo "Error: No such object: ${*: -1}" >&2; exit 1; }
    case $* in
      *'{{.State.Status}}'*) printf '%s\n' "${FAKE_HEALTH:-running healthy}" ;;
      *'{{.HostConfig.ShmSize}}'*)
        if grep -qxF -- --shm-size=1g "$state/run"; then echo 1073741824; else echo 67108864; fi
        ;;
      *) echo "fake docker: unexpected inspect: $*" >&2; exit 2 ;;
    esac
    ;;
  port) printf '127.0.0.1:54321\n' ;;
  exec)
    [ -e "$state/exists" ] || exit 1
    args=("$@")
    for ((i = 0; i < ${#args[@]}; i++)); do
      [ "${args[i]}" = -c ] || continue
      setting=${args[i + 1]#show }
      if [ "$setting" = shared_memory_size ]; then
        echo 199MB
      elif [ -n "${FAKE_SHOW:-}" ] && [ "${FAKE_SHOW%%=*}" = "$setting" ]; then
        printf '%s\n' "${FAKE_SHOW#*=}"
      else
        awk -v name="$setting" 'previous == "-c" && index($0, name "=") == 1 { print substr($0, length(name) + 2) } { previous = $0 }' "$state/run"
      fi
    done
    ;;
  ps)
    shift
    [ "${1:-}" = -aq ] || { echo "fake docker: unsupported ps: $*" >&2; exit 2; }
    shift
    filter=""
    if [ "$#" -ne 0 ]; then
      [ "$#" -eq 2 ] && [ "$1" = --filter ] && [[ $2 == label=*=* ]] || {
        echo "fake docker: unsupported filter: $*" >&2; exit 2;
      }
      filter=${2#label=}
    fi
    # FAKE_PS_GATE holds each lookup until the gate exists, as a daemon that does not answer would,
    # or with FAKE_PS_GATE_FOR=reaper or launcher only that one's lookups; FAKE_PS_DELAY slows each
    # lookup; FAKE_PS_FAIL_AFTER fails every lookup after that many; FAKE_PS_UNREADABLE=yes removes
    # the file a lookup's output went to, when it went to one, so it cannot be read back.
    reaper=$(cat "$state/reaper" 2>/dev/null || true)
    if [ -n "${FAKE_PS_GATE:-}" ] && [ ! -e "$FAKE_PS_GATE" ] \
      && case ${FAKE_PS_GATE_FOR:-all} in
        reaper) [ "$PPID" = "$reaper" ] ;;
        launcher) [ "$PPID" != "$reaper" ] ;;
        *) true ;;
      esac; then
      hold "$FAKE_PS_GATE" || exit $?
    fi
    [ -z "${FAKE_PS_DELAY:-}" ] || sleep "$FAKE_PS_DELAY"
    lookups=$(($(cat "$state/ps-count" 2>/dev/null || echo 0) + 1))
    echo "$lookups" >"$state/ps-count"
    if [ -n "${FAKE_PS_FAIL_AFTER:-}" ] && [ "$lookups" -gt "$FAKE_PS_FAIL_AFTER" ]; then
      echo "Cannot connect to the Docker daemon at unix:///fake.sock. Is the docker daemon running?" >&2
      exit 1
    fi
    for container in "$state"/containers/*; do
      [ -f "$container" ] || continue
      if [ -z "$filter" ] || grep -qxF -- "$filter" "$container"; then
        basename "$container"
      fi
    done
    if [ "${FAKE_PS_UNREADABLE:-no}" = yes ] && [ -f "/proc/$$/fd/1" ]; then
      rm -f -- "$(readlink "/proc/$$/fd/1")"
    fi
    ;;
  logs) echo "fake server: its last log line" ;;
  rm)
    shift
    [ "${1:-}" = -f ] && [ "${2:-}" = -v ] || exit 2
    shift 2
    # The daemon refuses a second removal of a container whose removal is in flight.
    for id in "$@"; do
      if [ -e "$state/removing-$id" ]; then
        echo "Error response from daemon: removal of container $id is already in progress" >&2
        exit 1
      fi
    done
    # FAKE_RM_GATE holds each removal until the gate exists, or only the first FAKE_RM_GATE_FIRST.
    # A held removal that its client's time limit cuts off leaves no removal in flight.
    held=$(($(cat "$state/rm-held" 2>/dev/null || echo 0) + 1))
    if [ -n "${FAKE_RM_GATE:-}" ] && [ "$held" -le "${FAKE_RM_GATE_FIRST:-$held}" ]; then
      echo "$held" >"$state/rm-held"
      for id in "$@"; do : >"$state/removing-$id"; done
      gate_status=0
      trap : TERM
      hold "$FAKE_RM_GATE" || gate_status=$?
      for id in "$@"; do rm -f "$state/removing-$id"; done
      [ "$gate_status" -eq 0 ] || exit "$gate_status"
    fi
    if [ -n "${FAKE_RM_STATUS:-}" ]; then
      echo "Error response from daemon: the fake removal failed" >&2
      exit "$FAKE_RM_STATUS"
    fi
    for id in "$@"; do
      if [ ! -f "$state/containers/$id" ]; then
        echo "No such container: $id" >&2
        exit 1
      fi
      rm -f "$state/containers/$id"
      if [ "$id" = "$(sed -n '/^--name$/{n;p;q;}' "$state/run")" ]; then
        rm -f "$state/exists"
      fi
    done
    printf '%s\n' "$@"
    ;;
  *) echo "fake docker: unexpected command: $*" >&2; exit 2 ;;
esac
EOF
chmod +x "${temporary_dir}/bin/docker"

out="${temporary_dir}/out"
err="${temporary_dir}/err"
calls="${temporary_dir}/calls"
state="${temporary_dir}/state"
seen="${temporary_dir}/seen"
status=0
failures=0
fail() {
  printf 'FAIL: %s\n' "$1"
  printf '  status: %s\n' "$status"
  printf '  stdout: %s\n' "$(cat "$out")"
  printf '  stderr: %s\n' "$(cat "$err")"
  printf '  docker: %s\n' "$(tr '\n' ';' <"$calls")"
  failures=$((failures + 1))
}
pass() { printf 'PASS: %s\n' "$1"; }

# The command each case runs: it records the files it holds open, marks its run among the docker
# calls and writes the two variables it was given to $SEEN.
# shellcheck disable=SC2016 # expanded by the command's own bash
readonly record='for fd in /proc/$$/fd/*; do readlink "$fd"; done >"$FAKE_STATE/command-fds" 2>/dev/null; echo "command ran" >>"$FAKE_CALLS"; printf "%s" "$PPID" >"$FAKE_STATE/launcher"; printf "%s\n%s\n" "$DISPATCH_TEST_DATABASE_URL" "$BROKER_TEST_DATABASE_URL" >"$SEEN"'
# Starts its arguments with INT, TERM and HUP at their default action, which a shell started with
# one of them ignored (a background job, nohup) cannot trap.
readonly default_signals=(python3 -c 'import os, signal, sys
for number in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
    signal.signal(number, signal.SIG_DFL)
os.execvp(sys.argv[1], sys.argv[1:])')

# run_case <launcher> [VAR=value...] -- <command...>: runs bash <launcher> -- <command...> with
# the fake docker and the variables given; sets $status.
run_case() {
  local launcher=$1
  shift
  local -a assignments=()
  while [ "$1" != -- ]; do
    assignments+=("$1")
    shift
  done
  shift
  : >"$out"
  : >"$err"
  : >"$calls"
  rm -rf "$state" "$seen"
  mkdir "$state"
  status=0
  timeout --kill-after=5s 45s env -u POSTGRES_PASSWORD PATH="${temporary_dir}/bin:${PATH}" FAKE_CALLS="$calls" FAKE_STATE="$state" SEEN="$seen" \
    "${assignments[@]}" "${default_signals[@]}" bash "$launcher" -- "$@" >"$out" 2>"$err" || status=$?
  if [ -f "$state/run" ]; then
    local owner
    owner=$(sed -n '/^--label$/{n;p;q;}' "$state/run")
    if [[ ! $owner =~ ^legion\.test-postgres\.pid=[0-9]+-[0-9a-f]{32}$ ]] \
      || ! grep -qxF "ps -aq --filter label=$owner" "$calls" \
      || [ ! -f "$state/containers/sentinel-labelled" ] \
      || [ ! -f "$state/containers/sentinel-unlabelled" ]; then
      fail "run uses its exact ownership label and preserves other containers"
    fi
    if [ -f "$state/launcher" ] && [[ $owner != legion.test-postgres.pid="$(cat "$state/launcher")"-* ]]; then
      fail "ownership label names the launcher process"
    fi
    if [ -s "$state/reaper-pipes" ] && [ -f "$state/command-fds" ] \
      && grep -qxFf "$state/reaper-pipes" "$state/command-fds"; then
      fail "the command holds none of the reaper's pipes"
    fi
  fi
}

# The container the run started, by the --name it gave docker run.
started_name() { sed -n '/^--name$/{n;p;q;}' "$state/run" 2>/dev/null || true; }
# The first line of the docker calls that is exactly $1, or nothing.
call_at() { grep -nxF -- "$1" "$calls" | head -n 1 | cut -d: -f1 || true; }
# The first line of the docker calls that starts with $1, or nothing.
call_starting() { awk -v prefix="$1" 'index($0, prefix) == 1 { print NR; exit }' "$calls"; }
# Succeeds where the run removed the container it started, by its exact name and with its volume,
# and the container is gone.
removed() {
  local name
  name=$(started_name)
  [ -n "$name" ] && [ -n "$(call_at "rm -f -v $name")" ] && [ ! -e "$state/exists" ]
}
# Succeeds where `command ran` comes before the removal: the server outlived the command.
removed_after_command() {
  local ran gone
  ran=$(call_at "command ran")
  gone=$(call_at "rm -f -v $(started_name)")
  [ -n "$ran" ] && [ -n "$gone" ] && [ "$ran" -lt "$gone" ] && [ ! -e "$state/exists" ]
}
# The value after flag $1 in the run's arguments.
after_flag() { sed -n "/^$1\$/{n;p;q;}" "$state/run"; }

# Smoke-test the real workflow without duplicating its parser.

run_case "$script" -- bash -c "$record"
first_name=$(started_name)
read_back_at=$(call_starting "exec $first_name psql -U postgres ")
if [ "$status" -ne 0 ] || [[ ! $first_name =~ ^test-postgres-[0-9a-f]{16}$ ]] \
  || [ ! -s "$seen" ] || [ -z "$read_back_at" ] \
  || [ "$read_back_at" -ge "$(call_at "command ran")" ] || ! removed_after_command \
  || [ -s "$out" ]; then
  fail "real workflow smoke: read back before command and removed after it"
else
  pass "real workflow smoke: read back before command and removed after it"
fi

# The fixture owns its workflow values and the expected behavior below.
tree="${temporary_dir}/tree"
mkdir -p "$tree/packages/envoy/scripts" "$tree/.github/scripts" "$tree/.github/workflows"
cp "$script" "$tree/packages/envoy/scripts/test-postgres.sh"
cp "$settings" "$tree/.github/scripts/postgres-service-settings.sh"
readonly tree_workflow="$tree/.github/workflows/ci-job-envoy-go-race-api.yaml"
fixture_image="example.invalid/fixture@sha256:$(printf '0123456789abcdef%.0s' 1 2 3 4)"
readonly fixture_image
sed -i 's/max_connections=[0-9]*/max_connections=400/' "$tree/.github/scripts/postgres-service-settings.sh"
fixture_command=$(bash "$tree/.github/scripts/postgres-service-settings.sh" --command)
cat >"$tree_workflow" <<EOF
jobs:
  envoy-go-race-api-legs:
    services:
      postgres:
        image: $fixture_image
        env:
          POSTGRES_PASSWORD: fixture
        ports: ["5432:5432"]
        command: $fixture_command
        options: >-
          --shm-size=1g
          --health-cmd "fixture health check"
          --health-retries 7
    env:
      DISPATCH_TEST_DATABASE_URL: postgres://fixture@localhost:5432/dispatch?fixture=one
      BROKER_TEST_DATABASE_URL: postgres://fixture@localhost:5432/broker?fixture=two
EOF
run_case "$tree/packages/envoy/scripts/test-postgres.sh" -- bash -c "$record"
if [ "$status" -ne 0 ] || ! grep -qxF "$fixture_image" "$state/run" \
  || [ "$(after_flag -e)" != POSTGRES_PASSWORD=fixture ] \
  || [ "$(cat "$state/client-password")" != unset ] \
  || [ "$(after_flag --health-cmd)" != "fixture health check" ] \
  || [ "$(after_flag --health-retries)" != 7 ] \
  || ! grep -qxF max_connections=400 "$state/run" \
  || [ "$(cat "$seen" 2>/dev/null)" != "$(printf '%s\n%s' 'postgres://fixture@127.0.0.1:54321/dispatch?fixture=one' 'postgres://fixture@127.0.0.1:54321/broker?fixture=two')" ] \
  || ! removed_after_command; then
  fail "fixture workflow values reach Docker and both command URLs"
else
  pass "fixture workflow values reach Docker and both command URLs"
fi
if [ "$(after_flag --cpus)" != 4 ] || [ -z "$(after_flag --memory)" ]; then
  fail "the server has CI-sized CPU and a memory limit"
else
  pass "the server has CI-sized CPU and a memory limit"
fi


# YAML can decode an escaped NUL, but Bash cannot preserve one in a field.
python3 - "$tree_workflow" <<'PY'
import sys
import yaml
path = sys.argv[1]
with open(path, encoding="utf-8") as f:
    workflow = yaml.safe_load(f)
workflow["jobs"]["envoy-go-race-api-legs"]["env"]["DISPATCH_TEST_DATABASE_URL"] += chr(0) + "fixture"
with open(path, "w", encoding="utf-8") as f:
    yaml.safe_dump(workflow, f)
PY
run_case "$tree/packages/envoy/scripts/test-postgres.sh" -- bash -c "$record"
if [ "$status" -ne 1 ] || grep -q '^run ' "$calls" || ! grep -qF "NUL" "$err"; then
  fail "a workflow value containing NUL: refused before docker runs"
else
  pass "a workflow value containing NUL: refused before docker runs"
fi
cp "$workflow" "$tree_workflow"
cat >"$tree/.github/scripts/postgres-service-settings.sh" <<'EOF'
#!/usr/bin/env bash
printf 'postgres -c x=one\0two\n'
EOF
sed -i 's/^ *command:.*/        command: postgres -c x=onetwo/' "$tree_workflow"
run_case "$tree/packages/envoy/scripts/test-postgres.sh" -- bash -c "$record"
if [ "$status" -ne 1 ] || grep -q '^run ' "$calls" || ! grep -qF "NUL" "$err"; then
  fail "settings output containing NUL: refused before docker runs"
else
  pass "settings output containing NUL: refused before docker runs"
fi
cp "$workflow" "$tree_workflow"
cp "$settings" "$tree/.github/scripts/postgres-service-settings.sh"
for drift in name volume privileged port docker_host path extra_service volumes credentials ports command bad_quote; do
  cp "$workflow" "$tree_workflow"
  python3 - "$tree_workflow" "$drift" <<'PY'
import sys
import yaml
path, drift = sys.argv[1:]
with open(path, encoding="utf-8") as f:
    workflow = yaml.safe_load(f)
job = workflow["jobs"]["envoy-go-race-api-legs"]
service = job["services"]["postgres"]
if drift in ("name", "volume", "privileged", "port"):
    service["options"] += {
        "name": " --name=somebody-else",
        "volume": " -v somebody-elses-data:/var/lib/postgresql",
        "privileged": " --privileged",
        "port": " -p 0.0.0.0:1234:5432",
    }[drift]
elif drift in ("docker_host", "path"):
    service["env"][{"docker_host": "DOCKER_HOST", "path": "PATH"}[drift]] = "/fixture"
elif drift == "extra_service":
    job["services"]["other"] = {"image": "example"}
elif drift == "command":
    service["command"] = "postgres -c max_connections=400"
elif drift == "ports":
    service["ports"] = ["5544:5544"]
elif drift == "bad_quote":
    service["options"] += ' --health-cmd "unterminated'
else:
    service[drift] = ["fixture"] if drift == "volumes" else {"username": "fixture"}
with open(path, "w", encoding="utf-8") as f:
    yaml.safe_dump(workflow, f)
PY
  case $drift in
    name) needle=--name ;;
    volume) needle=-v ;;
    privileged) needle=--privileged ;;
    port) needle=-p ;;
    docker_host) needle=DOCKER_HOST ;;
    path) needle=PATH ;;
    extra_service) needle=other ;;
    bad_quote) needle=services.postgres.options ;;
    *) needle=$drift ;;
  esac
  run_case "$tree/packages/envoy/scripts/test-postgres.sh" -- bash -c "$record"
  if [ "$status" -ne 1 ] || grep -q '^run ' "$calls" || ! grep -qF -- "$needle" "$err"; then
    fail "unsafe or unsupported workflow change $drift: refused before docker runs"
  else
    pass "unsafe or unsupported workflow change $drift: refused before docker runs"
  fi
done
cp "$workflow" "$tree_workflow"

sed -i "s|^\( *image: \).*|\1example.invalid/postgres:18|" "$tree_workflow"
run_case "$tree/packages/envoy/scripts/test-postgres.sh" -- bash -c "$record"
if [ "$status" -ne 1 ] || grep -q '^run ' "$calls" || ! grep -qF "not an image pinned by digest" "$err"; then
  fail "a workflow image named by tag: refused before docker runs"
else
  pass "a workflow image named by tag: refused before docker runs"
fi

run_case "$script" FAKE_SHOW=max_connections=400 -- bash -c "$record"
if [ "$status" -ne 1 ] || [ -n "$(call_at "command ran")" ] || ! removed \
  || ! grep -qF "reports max_connections=400, not" "$err"; then
  fail "a server that reads back max_connections=400: the command never runs, the container is removed"
else
  pass "a server that reads back max_connections=400: the command never runs, the container is removed"
fi

for health in 'running unhealthy' 'exited none'; do
  run_case "$script" FAKE_HEALTH="$health" -- bash -c "$record"
  if [ "$status" -ne 1 ] || [ -n "$(call_at "command ran")" ] || ! removed \
    || ! grep -qF "its state is '$health'" "$err" || ! grep -qF "fake server: its last log line" "$err"; then
    fail "a server whose state is '$health': its log printed, the command never runs, the container is removed"
  else
    pass "a server whose state is '$health': its log printed, the command never runs, the container is removed"
  fi
done

run_case "$script" FAKE_CONFLICT=yes -- bash -c "$record"
if [ "$status" -ne 125 ] || [ ! -e "$state/exists" ] || [ ! -e "$state/foreign" ]; then
  fail "a conflicting container remains untouched"
else
  pass "a conflicting container remains untouched"
fi

run_case "$script" FAKE_RUN_STATUS=125 -- bash -c "$record"
if [ "$status" -ne 125 ] || [ -n "$(call_at "command ran")" ] || ! removed; then
  fail "a docker run that fails after it made the container: its status, the container removed"
else
  pass "a docker run that fails after it made the container: its status, the container removed"
fi

run_case "$script" FAKE_RUN_STATUS=125 FAKE_RUN_CREATES=no -- bash -c "$record"
if [ "$status" -ne 125 ] || [ -n "$(call_at "command ran")" ] || [ -n "$(call_starting "rm ")" ] \
  || grep -qF "test-postgres: removed" "$err" || grep -qF "could not remove" "$err"; then
  fail "a docker run that made no container: its status, no removal"
else
  pass "a docker run that made no container: its status, no removal"
fi

run_case "$script" FAKE_RM_STATUS=1 -- bash -c "$record"
name=$(started_name)
if [ "$status" -ne 1 ] || [ -z "$(call_at "command ran")" ] || [ -z "$(call_at "rm -f -v $name")" ] \
  || ! grep -qF "test-postgres: could not remove $name (Docker may still finish a removal already sent; an empty listing means it has); inspect with: docker ps -a --filter label=legion.test-postgres.pid=" "$err"; then
  fail "a removal that fails: the launcher's own report, and the launcher fails"
else
  pass "a removal that fails: the launcher's own report, and the launcher fails"
fi
# Lifecycle cases that kill the reaper or the launcher, close the launcher's error output, or hold
# a Docker call and signal the launcher meanwhile, each in its own directory under $temporary_dir.
cat >"${temporary_dir}/lifecycle.py" <<'PY'
import argparse, fcntl, os, pathlib, select, signal, subprocess, time

parser = argparse.ArgumentParser()
parser.add_argument("script")
parser.add_argument("root", type=pathlib.Path)
parser.add_argument("case")
parser.add_argument("--signal", choices=["SIGINT", "SIGTERM"])
parser.add_argument("--sigpipe", choices=["default", "ignored"], default="default")
parser.add_argument("--to", choices=["client", "timeout"])
parser.add_argument("--runs", type=int, default=1)
args = parser.parse_args()
case = " ".join([args.case] + ([args.signal] if args.signal else []) + ([f"to {args.to}"] if args.to else [])
                + [f"sigpipe {args.sigpipe}"])


def prepare(directory):
    """Makes the directory of one run: the fake's state, the launcher's TMPDIR, which holds its
    scratch directory while it runs, and the gated command, which writes its PID to
    command-started, then waits for command-gate."""
    global where, state, tmp, command_gate, gated_command
    where = directory
    state = where / "state"
    tmp = where / "tmp"
    command_gate = where / "command-gate"
    for path in (where, state, tmp):
        path.mkdir()
    gated_command = ["python3", "-c", "import os, pathlib, sys, time\n"
                     "pathlib.Path(sys.argv[1]).write_text(str(os.getpid()))\n"
                     "while not pathlib.Path(sys.argv[2]).exists():\n"
                     "    time.sleep(0.05)\n", str(where / "command-started"), str(command_gate)]


prepare(args.root / case.replace(" ", "-"))


def start(command, stderr=None, **env):
    env = dict(os.environ, PATH=str(args.root / "bin") + os.pathsep + os.environ["PATH"],
               FAKE_STATE=str(state), FAKE_CALLS=str(where / "calls"), TMPDIR=str(tmp), **env)
    ignore_sigpipe = args.sigpipe == "ignored"
    return subprocess.Popen(["bash", args.script, "--", *command], env=env, stdout=subprocess.DEVNULL,
                            stderr=stderr or open(where / "stderr", "wb"), start_new_session=True,
                            preexec_fn=(lambda: signal.signal(signal.SIGPIPE, signal.SIG_IGN))
                            if ignore_sigpipe else None)


def start_then_close_stderr(command):
    """Starts the launcher and stops reading its error output once its command runs. The command
    starts only after the launcher's last message before it, so no write of that message, which
    can take more than one, is still pending then."""
    proc = start(command, stderr=subprocess.PIPE)

    def started():
        while select.select([proc.stderr], [], [], 0)[0] and os.read(proc.stderr.fileno(), 65536):
            pass
        return (where / "command-started").exists()

    until("the command", started, proc)
    proc.stderr.close()
    return proc


def until(what, ready, proc, seconds=30):
    """Waits for ready(); proc, when given, must not exit first."""
    deadline = time.monotonic() + seconds
    while not ready():
        if (proc is not None and proc.poll() is not None) or time.monotonic() > deadline:
            raise RuntimeError(f"{case}: {what} did not happen (launcher status {proc and proc.poll()})")
        time.sleep(0.05)


def still_running_after(proc, seconds, what):
    time.sleep(seconds)
    if proc.poll() is not None:
        raise RuntimeError(f"{case}: the launcher exited (status {proc.poll()}) before {what}")


def kill_reaper():
    reaper = int((state / "reaper").read_text())
    os.kill(reaper, signal.SIGKILL)
    deadline = time.monotonic() + 2
    while pathlib.Path(f"/proc/{reaper}").exists() and time.monotonic() < deadline:
        time.sleep(0.05)


def removals():
    calls = where / "calls"
    return sum(line.startswith("rm -f -v ") for line in calls.read_text().splitlines())


def owner():
    lines = (state / "run").read_text().splitlines()
    return lines[lines.index("--label") + 1]


def foreign_kept():
    for name in ("sentinel-labelled", "sentinel-unlabelled"):
        if not (state / "containers" / name).is_file():
            raise RuntimeError(f"{case}: removed foreign container {name}")


def finish(proc, want, removed=True, seconds=30):
    """The launcher's exact status, its container gone (or kept, where removed is False), both
    foreign containers kept and its scratch directory gone; returns the launcher's error output."""
    status = proc.wait(timeout=seconds)
    stderr = (where / "stderr").read_bytes() if (where / "stderr").exists() else b""
    if status != want or (state / "exists").exists() == removed:
        raise RuntimeError(f"{case}: status {status}, want {want}; container remains: "
                           f"{(state / 'exists').exists()}; stderr: {stderr.decode()}")
    foreign_kept()
    if any(tmp.iterdir()):
        raise RuntimeError(f"{case}: the launcher left {[p.name for p in tmp.iterdir()]} in its TMPDIR")
    return stderr


def require(stderr, *present, absent=()):
    for text in present:
        if text.encode() not in stderr:
            raise RuntimeError(f"{case}: stderr lacks {text!r}: {stderr.decode()}")
    for text in absent:
        if text.encode() in stderr:
            raise RuntimeError(f"{case}: stderr holds {text!r}: {stderr.decode()}")


def parent(pid):
    return int(pathlib.Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()[1])


proc = None
try:
    if args.case == "reaper-removal-held":
        # The reaper's removal is held; a group signal, when given, lands meanwhile and cancels
        # nothing.
        rm_gate = where / "rm-gate"
        proc = start(["true"], FAKE_RM_GATE=str(rm_gate))
        until("the reaper's removal", lambda: rm_gate.with_suffix(".ready").exists(), proc)
        if args.signal:
            os.killpg(proc.pid, getattr(signal, args.signal))
            time.sleep(0.3)
        rm_gate.touch()
        finish(proc, 0)
    elif args.case == "launcher-killed-during-command":
        # SIGKILL to the launcher alone: the reaper removes the container and the launcher's
        # scratch directory while the command still runs.
        proc = start(gated_command)
        until("the command", lambda: (where / "command-started").exists(), proc)
        os.kill(proc.pid, signal.SIGKILL)
        proc.wait(timeout=30)
        until("the removal of the container and the scratch directory",
              lambda: not (state / "exists").exists() and not any(tmp.iterdir()), None)
        os.kill(int((where / "command-started").read_text()), 0)
        if removals() != 1:
            raise RuntimeError(f"{case}: {removals()} removals sent")
        foreign_kept()
    elif args.case == "reaper-killed-during-command":
        # The launcher says the reaper failed; Bash's job notice, which quotes the reaper, stays out.
        proc = start(gated_command)
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        stderr = finish(proc, 1)
        if b"test-postgres: the Docker reaper" not in stderr or b"coproc" in stderr or b"Killed" in stderr:
            raise RuntimeError(f"{case}: the launcher's own report, and no job notice: {stderr.decode()}")
    elif args.case == "reaper-killed-during-start":
        # The start is held when the reaper dies; the launcher waits for it, then removes what it made.
        run_gate = where / "run-gate"
        proc = start(["true"], FAKE_RUN_GATE=str(run_gate))
        until("the held start", lambda: (state / "run-waiting").exists(), proc)
        kill_reaper()
        still_running_after(proc, 1, "the start finished")
        run_gate.touch()
        until("the late container", lambda: (state / "run-created").exists(), proc)
        finish(proc, 1)
    elif args.case == "interrupt-after-reaper-death":
        # The start is held; the reaper dies and an interrupt reaches the launcher alone.
        run_gate = where / "run-gate"
        proc = start(["true"], FAKE_RUN_GATE=str(run_gate))
        until("the held start", lambda: (state / "run-waiting").exists(), proc)
        kill_reaper()
        os.kill(proc.pid, signal.SIGINT)
        still_running_after(proc, 1, "the start finished")
        run_gate.touch()
        finish(proc, 130)
    elif args.case == "group-signal-during-fallback":
        # The reaper dies during the command; a group signal lands while the launcher's own
        # removal is in flight.
        rm_gate = where / "rm-gate"
        proc = start(gated_command, FAKE_RM_GATE=str(rm_gate))
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        until("the launcher's removal", lambda: rm_gate.with_suffix(".ready").exists(), proc)
        os.killpg(proc.pid, getattr(signal, args.signal))
        time.sleep(0.3)
        rm_gate.touch()
        finish(proc, 1)
    elif args.case == "broken-stderr-reaper-dead":
        # Nobody reads the launcher's error output once its command runs; then the reaper dies.
        proc = start_then_close_stderr(gated_command)
        kill_reaper()
        command_gate.touch()
        finish(proc, 1)
    elif args.case == "broken-stderr-healthy":
        # Nobody reads the launcher's error output once its command runs; the command passes.
        proc = start_then_close_stderr(gated_command)
        command_gate.touch()
        finish(proc, 0)
    elif args.case == "broken-stderr-interrupt":
        # Nobody reads the launcher's error output once its command runs; then Ctrl-C.
        proc = start_then_close_stderr(gated_command)
        os.killpg(proc.pid, signal.SIGINT)
        finish(proc, 130)
    elif args.case == "removal-races-dead-reaper":
        # The reaper dies while its own removal is in flight; the launcher's removal is refused
        # and the reaper's orphaned one then completes.
        rm_gate = where / "rm-gate"
        proc = start(gated_command, FAKE_RM_GATE=str(rm_gate))
        until("the command", lambda: (where / "command-started").exists(), proc)
        command_gate.touch()
        until("the reaper's removal", lambda: rm_gate.with_suffix(".ready").exists(), proc)
        kill_reaper()
        until("the launcher's removal", lambda: removals() >= 2, proc)
        rm_gate.touch()
        if b"could not remove" in finish(proc, 1):
            raise RuntimeError(f"{case}: a removal that completed was reported as failed")
    elif args.case == "relist-lookup-fails":
        # Every removal fails and the lookup after the first one fails: a failed lookup is
        # reported as one, not as a removal that failed.
        proc = start(gated_command, FAKE_RM_STATUS="1", FAKE_PS_FAIL_AFTER="1")
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        stderr = finish(proc, 1, removed=False)
        require(stderr, f"test-postgres: cannot list {owner()}; inspect with: docker ps -a --filter label={owner()}",
                absent=["could not remove"])
    elif args.case == "relist-deadline":
        # Every removal fails and each lookup takes two seconds: the launcher sends the removal
        # again on each pass and gives up ten seconds after the first one answered, not after a
        # number of lookups.
        proc = start(gated_command, FAKE_RM_STATUS="1", FAKE_PS_DELAY="2")
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        began = time.monotonic()
        stderr = finish(proc, 1, removed=False)
        took = time.monotonic() - began
        require(stderr, "; inspect with: docker ps -a --filter label=", "could not remove")
        if took > 16 or removals() < 2:
            raise RuntimeError(f"{case}: cleanup took {took:.1f} s with {removals()} removals sent")
    elif args.case == "removal-gets-no-answer":
        # The reaper dies; the launcher's first removal gets no answer within its call's limit.
        # The launcher sends it again, and the second one removes the container.
        proc = start(gated_command, FAKE_RM_GATE=str(where / "rm-gate"), FAKE_RM_GATE_FIRST="1")
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        require(finish(proc, 1), "the Docker reaper did not complete", absent=["could not remove"])
        if removals() != 2:
            raise RuntimeError(f"{case}: {removals()} removals sent")
    elif args.case == "interrupt-during-relist":
        # The reaper dies and every removal is refused, so the launcher pauses half a second
        # between passes. One interrupt in a pause neither ends cleanup nor changes its report.
        proc = start(gated_command, FAKE_RM_STATUS="1")
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        until("a refused removal", lambda: removals() >= 1, proc)
        time.sleep(0.2)
        os.killpg(proc.pid, signal.SIGINT)
        stderr = finish(proc, 1, removed=False)
        require(stderr, "cleanup is waiting for Docker", "could not remove ", absent=["stopped waiting"])
    elif args.case == "lookup-gets-no-answer":
        # The launcher's own lookup never answers: its time limit ends it, reported as a failed lookup.
        proc = start(gated_command, FAKE_PS_GATE=str(where / "ps-gate"))
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        began = time.monotonic()
        stderr = finish(proc, 1, removed=False)
        took = time.monotonic() - began
        require(stderr, f"test-postgres: cannot list {owner()}; inspect with:", absent=["could not remove"])
        if took > 16:
            raise RuntimeError(f"{case}: an unanswered lookup held cleanup for {took:.1f} s")
    elif args.case == "confirming-lookup-gets-no-answer":
        # The reaper removes the container and reports it; the lookup by which the launcher
        # confirms that then gets no answer within its limit, as from a slow daemon. The run keeps
        # the command's status and says the removal is unconfirmed.
        proc = start(gated_command, FAKE_PS_GATE=str(where / "ps-gate"), FAKE_PS_GATE_FOR="launcher")
        until("the command", lambda: (where / "command-started").exists(), proc)
        command_gate.touch()
        stderr = finish(proc, 0)
        require(stderr, "test-postgres: docker ps gave no answer within 10 seconds",
                f" removed, and the lookup that confirms it failed; inspect with: docker ps -a --filter label={owner()}",
                absent=["cannot list", "the Docker reaper did not complete"])
    elif args.case == "interrupt-to-cleanup-docker":
        # A SIGINT sent straight to cleanup's held lookup, or to the timeout that runs it, ends
        # that call with status 130: a failed lookup, not an interrupt of cleanup to wait out.
        ps_gate = where / "ps-gate"
        proc = start(gated_command, FAKE_PS_GATE=str(ps_gate))
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        held = ps_gate.with_suffix(".ready")
        until("the held lookup", lambda: held.exists() and held.read_text(), proc)
        target = int(held.read_text())
        if args.to == "timeout":
            target = parent(parent(target))
        comm = pathlib.Path(f"/proc/{target}/comm").read_text().strip()
        if comm != {"client": "python3", "timeout": "timeout"}[args.to]:
            raise RuntimeError(f"{case}: the signal would reach {comm}, PID {target}")
        os.kill(target, signal.SIGINT)
        stderr = finish(proc, 1, removed=False, seconds=5)
        require(stderr, f"test-postgres: cannot list {owner()}; inspect with:", absent=["cleanup is waiting"])
    elif args.case == "interrupt-burst":
        # The reaper dies and the launcher's lookup is held, so cleanup waits; then a SIGINT to the
        # launcher's group every millisecond, from the command on. Each run abandons cleanup
        # exactly once and exits 130 within seconds, with no message from Bash itself.
        first = where
        for run in range(args.runs):
            if run:
                prepare(first.parent / f"{first.name}-{run}")
            proc = start(gated_command, FAKE_PS_GATE=str(where / "ps-gate"))
            until("the command", lambda: (where / "command-started").exists(), proc)
            kill_reaper()
            began = time.monotonic()
            while proc.poll() is None and time.monotonic() - began < 2:
                try:
                    os.killpg(proc.pid, signal.SIGINT)
                except ProcessLookupError:
                    break
                time.sleep(0.001)
            stderr = finish(proc, 130, removed=False, seconds=5)
            if stderr.count(b"test-postgres: stopped waiting for cleanup") != 1 or b"test-postgres.sh:" in stderr:
                raise RuntimeError(f"{case}: run {run}: {stderr.decode()}")
            (where / "ps-gate").touch()
    elif args.case == "lookup-output-unreadable":
        # The launcher cannot read back what its own lookup printed: a failed lookup, not an
        # empty one.
        proc = start(gated_command, FAKE_PS_UNREADABLE="yes")
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        stderr = finish(proc, 1, removed=False)
        require(stderr, f"test-postgres: cannot list {owner()}; inspect with:")
    elif args.case == "second-interrupt-abandons-cleanup":
        # Only the reaper's lookup never answers, so cleanup waits for the reaper; one interrupt
        # does not stop it, a second one does and names the label to inspect, with the container
        # still there, and stops the drain of the reaper's output, the one process of the
        # launcher's group still running. The reaper then finishes on its own.
        ps_gate = where / "ps-gate"
        proc = start(gated_command, FAKE_PS_GATE=str(ps_gate), FAKE_PS_GATE_FOR="reaper")
        until("the command", lambda: (where / "command-started").exists(), proc)
        command_gate.touch()
        until("the held lookup", lambda: ps_gate.with_suffix(".ready").exists(), proc)
        os.killpg(proc.pid, signal.SIGINT)
        still_running_after(proc, 1, "a second interrupt")
        os.killpg(proc.pid, signal.SIGINT)
        stderr = finish(proc, 130, removed=False, seconds=5)
        require(stderr, f"inspect with: docker ps -a --filter label={owner()}")

        def group_gone():
            try:
                os.killpg(proc.pid, 0)
            except ProcessLookupError:
                return True
            return False

        until("the drain's end", group_gone, None, seconds=2)
        ps_gate.touch()
        until("the reaper's own removal", lambda: not (state / "exists").exists(), None)
        foreign_kept()
    elif args.case == "interrupt-while-stderr-blocks":
        # Nobody reads the launcher's error output for a while, as when Ctrl-S pauses a terminal.
        # One interrupt's message then blocks while the confirming lookup is held, and the lookup
        # answers and is reaped before the message is written: the lookup's own status counts,
        # not the interrupt's 130.
        ps_gate, (reader, writer) = where / "ps-gate", os.pipe()
        proc = start(gated_command, stderr=writer, FAKE_PS_GATE=str(ps_gate), FAKE_PS_GATE_FOR="launcher")
        stderr = b""

        def drained(ready):
            global stderr
            while select.select([reader], [], [], 0)[0] and (chunk := os.read(reader, 65536)):
                stderr += chunk
            return ready()

        until("the command", lambda: drained((where / "command-started").exists), proc)
        command_gate.touch()
        until("the held lookup", lambda: drained(ps_gate.with_suffix(".ready").exists), proc)
        # A second opening of the pipe, without blocking, fills it whatever it still holds.
        filler = os.open(f"/proc/self/fd/{writer}", os.O_WRONLY | os.O_NONBLOCK)
        os.write(filler, b"\0" * fcntl.fcntl(filler, getattr(fcntl, "F_GETPIPE_SZ", 1032)))
        os.close(filler)
        os.close(writer)
        os.kill(proc.pid, signal.SIGINT)
        until("the blocked message", lambda: "pipe_write" in pathlib.Path(f"/proc/{proc.pid}/wchan").read_text(), proc)
        ps_gate.touch()
        children = pathlib.Path(f"/proc/{proc.pid}/task/{proc.pid}/children")
        until("the lookup's end", lambda: not children.read_text().strip(), proc)
        while chunk := os.read(reader, 65536):
            stderr += chunk
        (where / "stderr").write_bytes(stderr.replace(b"\0", b""))
        require(finish(proc, 0), "cleanup is waiting for Docker", absent=["the lookup that confirms it failed"])
    else:
        raise RuntimeError("unknown case " + args.case)
finally:
    for gate in ("run-gate", "rm-gate", "command-gate", "ps-gate"):
        (where / gate).touch()
    if proc is not None and proc.poll() is None:
        os.killpg(proc.pid, signal.SIGKILL)
        proc.wait()
PY
while read -ra lifecycle; do
  : >"$out"
  : >"$calls"
  status=0
  timeout --kill-after=5s 90s python3 "${temporary_dir}/lifecycle.py" "$script" "$temporary_dir" "${lifecycle[@]}" \
    </dev/null >"$err" 2>&1 || status=$?
  if [ "$status" -ne 0 ]; then
    fail "lifecycle: ${lifecycle[*]}"
  else
    pass "lifecycle: ${lifecycle[*]}"
  fi
done <<'CASES'
reaper-removal-held
reaper-removal-held --signal SIGINT
reaper-removal-held --signal SIGTERM
launcher-killed-during-command
reaper-killed-during-command
reaper-killed-during-start
interrupt-after-reaper-death
group-signal-during-fallback --signal SIGINT
group-signal-during-fallback --signal SIGTERM
broken-stderr-reaper-dead --sigpipe ignored
broken-stderr-reaper-dead --sigpipe default
broken-stderr-healthy --sigpipe ignored
broken-stderr-healthy --sigpipe default
broken-stderr-interrupt --sigpipe ignored
broken-stderr-interrupt --sigpipe default
removal-races-dead-reaper
relist-lookup-fails
relist-deadline
removal-gets-no-answer
interrupt-during-relist
lookup-gets-no-answer
confirming-lookup-gets-no-answer
interrupt-to-cleanup-docker --to client
interrupt-to-cleanup-docker --to timeout
interrupt-burst --runs 10
lookup-output-unreadable
second-interrupt-abandons-cleanup
interrupt-while-stderr-blocks
CASES


run_case "$script" -- bash -c "$record; exit 7"
if [ "$status" -ne 7 ] || ! removed_after_command; then
  fail "a command that exits 7: the script exits 7, the container removed after it"
else
  pass "a command that exits 7: the script exits 7, the container removed after it"
fi
if [ -z "$first_name" ] || [ "$(started_name)" = "$first_name" ]; then
  fail "two runs: two container names"
else
  pass "two runs: two container names ($first_name, $(started_name))"
fi
run_case "$script" -- exec true
if [ "$status" -ne 127 ] || ! removed; then
  fail "a shell-only exec command: refused as a command and container removed"
else
  pass "a shell-only exec command: refused as a command and container removed"
fi


# The command signals the script, its parent, as Ctrl-C, kill or a closed terminal would, and the
# script acts on it once the command returns.
for signal in INT:130 TERM:143 HUP:129; do
  run_case "$script" -- bash -c "$record; kill -${signal%:*} \"\$PPID\""
  if [ "$status" -ne "${signal#*:}" ] || ! removed_after_command; then
    fail "SIG${signal%:*} during the command: the script exits ${signal#*:}, the container removed"
  else
    pass "SIG${signal%:*} during the command: the script exits ${signal#*:}, the container removed"
  fi
done

for arguments in '' '--' 'true' 'go -- true'; do
  : >"$calls"
  status=0
  read -ra words <<<"$arguments"
  env PATH="${temporary_dir}/bin:${PATH}" FAKE_CALLS="$calls" FAKE_STATE="$state" \
    bash "$script" "${words[@]}" >"$out" 2>"$err" || status=$?
  if [ "$status" -ne 2 ] || [ -s "$calls" ] || ! grep -qF "usage: " "$err"; then
    fail "arguments '$arguments': refused as a usage error before docker runs"
  else
    pass "arguments '$arguments': refused as a usage error before docker runs"
  fi
done

if [ "$failures" -ne 0 ]; then
  printf '%d case(s) failed\n' "$failures"
  exit 1
fi

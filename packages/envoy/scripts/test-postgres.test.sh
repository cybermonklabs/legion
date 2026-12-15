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
readonly workflow="${project_root}/.github/workflows/ci.yaml"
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
    # The reaper's parent: the launcher, unless a program between them forks. Its session, which
    # the child that removes the scratch directory shares.
    sed -n 's/.*) [A-Za-z] \([0-9]*\) .*/\1/p' "/proc/$PPID/stat" >"$state/reaper-parent" 2>/dev/null || true
    sed -n 's/.*) [A-Za-z] [0-9]* [0-9]* \([0-9]*\) .*/\1/p' "/proc/$PPID/stat" >"$state/reaper-session" 2>/dev/null || true
    readlink "/proc/$PPID/fd/0" "/proc/$PPID/fd/1" >"$state/reaper-pipes" 2>/dev/null || true
    # The launcher's TMPDIR as the reaper starts the container, where a case runs with one.
    [ -z "${TMPDIR:-}" ] || ls -A "$TMPDIR" >"$state/tmpdir-at-run" 2>/dev/null || true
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
      *'{{json .HostConfig.Tmpfs}}'*)
        tmpfs=$(sed -n '/^--tmpfs$/{n;p;q;}' "$state/run")
        if [ -n "$tmpfs" ]; then printf '{"%s":"%s"}\n' "${tmpfs%%:*}" "${tmpfs#*:}"; else echo null; fi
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
    # lookup; FAKE_PS_FAIL_AFTER fails every lookup after that many; FAKE_PS_UNREADABLE=yes takes
    # every right from the file a lookup's output went to, when it went to one, so it cannot be
    # read back, also through a descriptor the launcher holds.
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
      chmod 000 "/proc/$$/fd/1"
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
    # FAKE_RM_LOCKS_OUT=yes takes every right from the file a removal's output goes to, when it
    # goes to one, so the next call cannot write its output there.
    if [ "${FAKE_RM_LOCKS_OUT:-no}" = yes ] && [ -f "/proc/$$/fd/1" ]; then
      chmod 000 "/proc/$$/fd/1"
    fi
    printf '%s\n' "$@"
    ;;
  *) echo "fake docker: unexpected command: $*" >&2; exit 2 ;;
esac
EOF
chmod +x "${temporary_dir}/bin/docker"
# The real setsid, but for the first call made with FAKE_SETSID_GATE or FAKE_SESSION_GATE set, the
# coprocess's: it waits for that file before setsid runs, still in the launcher's process group,
# or after it, in a session of its own, before the reaper's Python starts. The gate's .ready file
# then holds the PID of the waiting process, which becomes the reaper.
cat >"${temporary_dir}/bin/setsid" <<'EOF'
#!/usr/bin/env bash
self=$(cd "$(dirname "$0")" && pwd)
real=""
IFS=: read -ra dirs <<<"$PATH"
for dir in "${dirs[@]}"; do
  if [ "$dir" != "$self" ] && [ -x "$dir/setsid" ]; then real=$dir/setsid; break; fi
done
[ -n "$real" ] || { echo "fake setsid: no real setsid on PATH" >&2; exit 127; }
if [ -n "${FAKE_SETSID_GATE:-}" ] && mkdir "$FAKE_SETSID_GATE.claimed" 2>/dev/null; then
  printf '%s\n' "$$" >"$FAKE_SETSID_GATE.pid" && mv "$FAKE_SETSID_GATE.pid" "$FAKE_SETSID_GATE.ready"
  while [ ! -e "$FAKE_SETSID_GATE" ]; do sleep 0.05; done
elif [ -n "${FAKE_SESSION_GATE:-}" ] && mkdir "$FAKE_SESSION_GATE.claimed" 2>/dev/null; then
  exec "$real" bash -c 'printf "%s\n" "$$" >"$1.pid" && mv "$1.pid" "$1.ready"
    while [ ! -e "$1" ]; do sleep 0.05; done; shift; exec "$@"' bash "$FAKE_SESSION_GATE" "$@"
fi
exec "$real" "$@"
EOF
chmod +x "${temporary_dir}/bin/setsid"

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
# one of them ignored (a background job, nohup) cannot trap. START_IGNORED=<signal> then ignores
# one signal and START_BLOCKED=<signal> blocks one, as a parent can pass on to the launcher; the
# launcher sees neither variable.
readonly start_signals=(python3 -c 'import os, signal, sys
for number in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
    signal.signal(number, signal.SIG_DFL)
ignored = os.environ.pop("START_IGNORED", "")
if ignored:
    signal.signal(signal.Signals[ignored], signal.SIG_IGN)
blocked = os.environ.pop("START_BLOCKED", "")
if blocked:
    signal.pthread_sigmask(signal.SIG_BLOCK, {signal.Signals[blocked]})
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
    "${assignments[@]}" "${start_signals[@]}" bash "$launcher" -- "$@" >"$out" 2>"$err" || status=$?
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
    # Nor the scratch directory or its files, which the launcher holds descriptors of.
    if [ -f "$state/command-fds" ] \
      && grep -qE '/test-postgres-[0-9a-f]{16}\.[0-9a-f]{16}(/| |$)' "$state/command-fds"; then
      fail "the command holds no descriptor of the scratch directory or its files"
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
cp "${project_root}/packages/envoy/scripts/test-postgres-reaper.py" "$tree/packages/envoy/scripts/"
cp "$settings" "$tree/.github/scripts/postgres-service-settings.sh"
readonly tree_workflow="$tree/.github/workflows/ci.yaml"
fixture_image="example.invalid/fixture@sha256:$(printf '0123456789abcdef%.0s' 1 2 3 4)"
readonly fixture_image
sed -i 's/max_connections=[0-9]*/max_connections=400/' "$tree/.github/scripts/postgres-service-settings.sh"
fixture_command=$(bash "$tree/.github/scripts/postgres-service-settings.sh" --command)
cat >"$tree_workflow" <<EOF
jobs:
  test-arm64:
    services:
      postgres:
        image: $fixture_image
        env:
          POSTGRES_PASSWORD: fixture
          POSTGRES_HOST_AUTH_METHOD: trust
        ports: ["5432:5432"]
        command: $fixture_command
        options: >-
          --shm-size=1g
          --tmpfs /fixture/data:rw,size=1g
          --health-cmd "fixture health check"
          --health-retries 7
    env:
      DISPATCH_TEST_DATABASE_URL: postgres://fixture@localhost:5432/dispatch?fixture=one
      BROKER_TEST_DATABASE_URL: postgres://fixture@localhost:5432/broker?fixture=two
    steps:
      - run: .github/scripts/postgres-service-settings.sh "\${{ job.services.postgres.id }}" postgres
        env:
          WORKFLOW_SHA: fixture
          DATA_TMPFS: /fixture/data
EOF
run_case "$tree/packages/envoy/scripts/test-postgres.sh" -- bash -c "$record"
if [ "$status" -ne 0 ] || ! grep -qxF "$fixture_image" "$state/run" \
  || [ "$(after_flag -e)" != POSTGRES_PASSWORD=fixture ] \
  || ! grep -qxF POSTGRES_HOST_AUTH_METHOD=trust "$state/run" \
  || [ "$(cat "$state/client-password")" != unset ] \
  || [ "$(after_flag --health-cmd)" != "fixture health check" ] \
  || [ "$(after_flag --health-retries)" != 7 ] \
  || [ "$(after_flag --tmpfs)" != /fixture/data:rw,size=1g ] \
  || ! grep -qF " data_tmpfs=/fixture/data " "$err" \
  || ! grep -qxF max_connections=400 "$state/run" \
  || [ "$(cat "$seen" 2>/dev/null)" != "$(printf '%s\n%s' 'postgres://fixture@127.0.0.1:54321/dispatch?fixture=one' 'postgres://fixture@127.0.0.1:54321/broker?fixture=two')" ] \
  || ! removed_after_command; then
  fail "fixture workflow values reach Docker and both command URLs"
else
  pass "fixture workflow values reach Docker and both command URLs"
fi
# A tmpfs's pages count against the container's memory: 7 GiB, and the fixture's 1 GiB tmpfs.
if [ "$(after_flag --cpus)" != 4 ] || [ "$(after_flag --memory)" != $(((7 + 1) << 30)) ]; then
  fail "the server has CI-sized CPU and a memory limit that holds its tmpfs"
else
  pass "the server has CI-sized CPU and a memory limit that holds its tmpfs"
fi
# The read-back step's DATA_TMPFS reaches CI's read-back: a directory the service mounts no tmpfs
# on fails it before the command runs.
sed -i 's|^\( *DATA_TMPFS: \).*|\1/elsewhere|' "$tree_workflow"
run_case "$tree/packages/envoy/scripts/test-postgres.sh" -- bash -c "$record"
if [ "$status" -ne 1 ] || [ -n "$(call_at "command ran")" ] || ! removed \
  || ! grep -qF "has no tmpfs at /elsewhere" "$err"; then
  fail "a read-back step that names another tmpfs: the command never runs, the container is removed"
else
  pass "a read-back step that names another tmpfs: the command never runs, the container is removed"
fi


# YAML can decode an escaped NUL, but Bash cannot preserve one in a field.
python3 - "$tree_workflow" <<'PY'
import sys
import yaml
path = sys.argv[1]
with open(path, encoding="utf-8") as f:
    workflow = yaml.safe_load(f)
workflow["jobs"]["test-arm64"]["env"]["DISPATCH_TEST_DATABASE_URL"] += chr(0) + "fixture"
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
for drift in name volume privileged port docker_host path extra_service volumes credentials ports command bad_quote tmpfs_size tmpfs_zero tmpfs_last_zero tmpfs_percent tmpfs_octal tmpfs_twice tmpfs_blocks step_env read_back_twice; do
  cp "$workflow" "$tree_workflow"
  python3 - "$tree_workflow" "$drift" <<'PY'
import sys
import yaml
path, drift = sys.argv[1:]
with open(path, encoding="utf-8") as f:
    workflow = yaml.safe_load(f)
job = workflow["jobs"]["test-arm64"]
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
elif drift == "tmpfs_size":
    service["options"] += " --tmpfs /var/run/postgresql:rw"
elif drift == "tmpfs_zero":
    service["options"] += " --tmpfs /var/run/postgresql:rw,size=0"
elif drift == "tmpfs_last_zero":
    service["options"] += " --tmpfs /var/run/postgresql:rw,size=4g,size=0"
elif drift == "tmpfs_percent":
    service["options"] += " --tmpfs /var/run/postgresql:rw,size=50%"
elif drift == "tmpfs_blocks":
    service["options"] += " --tmpfs /var/run/postgresql:rw,size=4g,nr_blocks=0"
elif drift == "tmpfs_octal":
    service["options"] += " --tmpfs /var/run/postgresql:rw,size=010g"
elif drift == "tmpfs_twice":
    service["options"] += " --tmpfs /var/lib/postgresql:rw,size=4g --tmpfs /var/lib/postgresql/:rw,size=1g"
elif drift == "step_env":
    step = next(s for s in job["steps"] if "postgres-service-settings.sh" in s.get("run", ""))
    step["env"]["PGHOST"] = "/fixture"
elif drift == "read_back_twice":
    step = next(s for s in job["steps"] if "postgres-service-settings.sh" in s.get("run", ""))
    job["steps"].append(dict(step))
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
    tmpfs_size) needle="a --tmpfs with no size=" ;;
    tmpfs_zero | tmpfs_last_zero | tmpfs_percent | tmpfs_octal) needle="whose last size= is not a number above 0" ;;
    tmpfs_twice) needle="a second --tmpfs for /var/lib/postgresql" ;;
    tmpfs_blocks) needle="a --tmpfs with an nr_blocks=" ;;
    step_env) needle="read-back step's env has unsupported name 'PGHOST'" ;;
    read_back_twice) needle="has 2 steps that read the settings back" ;;
    *) needle=$drift ;;
  esac
  run_case "$tree/packages/envoy/scripts/test-postgres.sh" -- bash -c "$record"
  if [ "$status" -ne 1 ] || grep -q '^run ' "$calls" || ! grep -qF -- "$needle" "$err"; then
    fail "unsafe or unsupported workflow change $drift: refused before docker runs"
  else
    pass "unsafe or unsupported workflow change $drift: refused before docker runs"
  fi
done
# The service's command: is compared word by word, as CI's check compares it: two spaces between
# its words change nothing.
python3 - "$workflow" "$tree_workflow" <<'PY'
import sys
import yaml
source, path = sys.argv[1:]
with open(source, encoding="utf-8") as f:
    workflow = yaml.safe_load(f)
service = workflow["jobs"]["test-arm64"]["services"]["postgres"]
service["command"] = "  ".join(service["command"].split())
with open(path, "w", encoding="utf-8") as f:
    yaml.safe_dump(workflow, f)
PY
run_case "$tree/packages/envoy/scripts/test-postgres.sh" -- bash -c "$record"
if [ "$status" -ne 0 ] || ! grep -q '^run ' "$calls" || ! removed_after_command; then
  fail "a command: with the same words, two spaces apart: the run starts the server"
else
  pass "a command: with the same words, two spaces apart: the run starts the server"
fi
cp "$workflow" "$tree_workflow"

# The sizes the memory limit adds are the ones the kernel reads: an upper-case unit, a terabyte, a
# petabyte, and the last size= of a repeated list.
for sizes in 'rw,size=4G:11' 'rw,size=1t:1031' 'rw,size=1g,size=2g:9' 'rw,size=1p:1048583'; do
  python3 - "$workflow" "$tree_workflow" "${sizes%%:*}" <<'PY'
import sys
import yaml
source, path, options = sys.argv[1:]
with open(source, encoding="utf-8") as f:
    workflow = yaml.safe_load(f)
service = workflow["jobs"]["test-arm64"]["services"]["postgres"]
service["options"] += " --tmpfs /var/lib/postgresql:" + options
with open(path, "w", encoding="utf-8") as f:
    yaml.safe_dump(workflow, f)
PY
  run_case "$tree/packages/envoy/scripts/test-postgres.sh" -- bash -c "$record"
  if [ "$status" -ne 0 ] || [ "$(after_flag --memory)" != "$(( ${sizes##*:} << 30 ))" ]; then
    fail "a --tmpfs of ${sizes%%:*}: the memory limit adds ${sizes##*:} GiB in all"
  else
    pass "a --tmpfs of ${sizes%%:*}: the memory limit adds ${sizes##*:} GiB in all"
  fi
done
cp "$workflow" "$tree_workflow"

# A step whose run: only names the read-back, in a comment, in an echo or after a trailing #, or
# runs the script with another first argument, is no read-back step, as rule 7 reads it: its env,
# which the launcher would refuse, is not read, and the run goes on with the read-back step's
# DATA_TMPFS. The commented forms are the ones rule 7's own patterns count in a line of their own,
# which only the comment check keeps out: the script run through bash, inside an if, and kept in a
# variable.
for extra in comment command echo trailing commented_bash commented_if commented_assignment; do
  python3 - "$workflow" "$tree_workflow" "$extra" <<'PY'
import sys
import yaml
source, path, extra = sys.argv[1:]
with open(source, encoding="utf-8") as f:
    workflow = yaml.safe_load(f)
read_back = '.github/scripts/postgres-service-settings.sh "${{ job.services.postgres.id }}" postgres'
run = {
    "comment": "# " + read_back + "\ntrue",
    "command": ".github/scripts/postgres-service-settings.sh --command",
    "echo": "echo " + read_back,
    "trailing": "true # " + read_back,
    "commented_bash": "# bash " + read_back + "\ntrue",
    "commented_if": "# if " + read_back + "; then true; fi\ntrue",
    "commented_assignment": "# settings=" + read_back + "\ntrue",
}[extra]
workflow["jobs"]["test-arm64"]["steps"].append({"run": run, "env": {"PGHOST": "/fixture"}})
with open(path, "w", encoding="utf-8") as f:
    yaml.safe_dump(workflow, f)
PY
  run_case "$tree/packages/envoy/scripts/test-postgres.sh" -- bash -c "$record"
  if [ "$status" -ne 0 ] || ! removed_after_command; then
    fail "a step that names the read-back in a $extra: no read-back step, and the run goes on"
  else
    pass "a step that names the read-back in a $extra: no read-back step, and the run goes on"
  fi
done
cp "$workflow" "$tree_workflow"

# A POSIX-mode shell, which POSIXLY_CORRECT in the environment makes, ends at a special builtin
# that fails on a redirection: every exec and : of the launcher that may fail runs through
# command, which takes that away. A plain run passes; so do the lifecycle cases that run again
# with --posix, among them report-unwritable, where a drain's own redirection fails.
run_case "$script" POSIXLY_CORRECT=1 -- bash -c "$record"
if [ "$status" -ne 0 ] || ! removed_after_command; then
  fail "a POSIX-mode shell: the run passes"
else
  pass "a POSIX-mode shell: the run passes"
fi
cp "$workflow" "$tree_workflow"

# A path the reaper did not make is never removed. A stand-in od fixes the random parts, so the
# scratch path is known, and a directory already there with a file in it makes the reaper's mkdir
# fail: the run stops before docker runs, and the directory keeps its file.
mkdir -p "${temporary_dir}/fixed-od" "${temporary_dir}/taken"
cat >"${temporary_dir}/fixed-od/od" <<'EOF'
#!/usr/bin/env bash
# As od -An -N<count> -tx1 prints <count> bytes: 00, 11, 22 and so on.
count=8
for argument; do case $argument in -N*) count=${argument#-N} ;; esac; done
for ((i = 0; i < count; i++)); do printf ' %02x' $((i * 17 % 256)); done
echo
EOF
chmod +x "${temporary_dir}/fixed-od/od"
taken="$(cd "${temporary_dir}/taken" && pwd -P)/test-postgres-0011223344556677.0011223344556677"
mkdir "$taken"
: >"$taken/kept"
run_case "$script" PATH="${temporary_dir}/fixed-od:${temporary_dir}/bin:${PATH}" TMPDIR="${temporary_dir}/taken" \
  -- bash -c "$record"
if [ "$status" -ne 1 ] || [ -e "$state/run" ] || [ ! -f "$taken/kept" ] \
  || ! grep -qF "cannot make the scratch directory $taken: File exists" "$err"; then
  fail "a scratch path that is already there: the run stops before docker runs and removes nothing"
else
  pass "a scratch path that is already there: the run stops before docker runs and removes nothing"
fi

# A python3 first on PATH that starts the program as its child instead of replacing itself: the
# reaper's parent is then not the launcher, and the reaper still keeps the scratch directory until
# the launcher has ended.
mkdir -p "${temporary_dir}/forking-python" "${temporary_dir}/forking-tmp"
# The interpreter itself: a version manager's shim would find this wrapper on PATH again.
printf '#!/bin/sh\n"%s" "$@"\n' "$(python3 -c 'import sys; print(sys.executable)')" \
  >"${temporary_dir}/forking-python/python3"
chmod +x "${temporary_dir}/forking-python/python3"
run_case "$script" PATH="${temporary_dir}/forking-python:${temporary_dir}/bin:${PATH}" \
  TMPDIR="${temporary_dir}/forking-tmp" -- bash -c "$record"
if [ "$status" -ne 0 ] || ! removed_after_command \
  || [ ! -s "$state/reaper-parent" ] || [ "$(cat "$state/reaper-parent")" = "$(cat "$state/launcher")" ] \
  || grep -qE 'No such file or directory|cannot list|did not complete|: line [0-9]+: ' "$err" \
  || [ -n "$(ls -A "${temporary_dir}/forking-tmp")" ]; then
  fail "a python3 that forks: the run passes and leaves no scratch directory"
else
  pass "a python3 that forks: the run passes and leaves no scratch directory"
fi

# A python3 first on PATH that runs the reaper as a background job, which a shell with no job
# control gives /dev/null as its input: the reaper would read that input's immediate end as the
# launcher's end and remove the scratch directory under a live launcher. The handshake stops it
# before it makes a directory or a container.
mkdir -p "${temporary_dir}/background-python" "${temporary_dir}/background-tmp"
cat >"${temporary_dir}/background-python/python3" <<EOF
#!/bin/sh
# Only the reaper, so that the launcher's own readers keep their heredoc on standard input.
case \$* in
  *test-postgres-reaper.py*) "$(python3 -c 'import sys; print(sys.executable)')" "\$@" & wait \$! ;;
  *) exec "$(python3 -c 'import sys; print(sys.executable)')" "\$@" ;;
esac
EOF
chmod +x "${temporary_dir}/background-python/python3"
run_case "$script" PATH="${temporary_dir}/background-python:${temporary_dir}/bin:${PATH}" \
  TMPDIR="${temporary_dir}/background-tmp" -- bash -c "$record"
if [ "$status" -eq 0 ] || [ -e "$state/run" ] || [ -n "$(ls -A "${temporary_dir}/background-tmp")" ] \
  || ! grep -qF "the Docker reaper made nothing" "$err"; then
  fail "a python3 that gives the reaper another input: the run makes no directory and no container"
else
  pass "a python3 that gives the reaper another input: the run makes no directory and no container"
fi

# The temporary directory's path. A directory of it in which another user may rename this user's
# entries is refused before the reaper starts, by name and with the reason: one that its group or
# others may write without the sticky bit, the TMPDIR itself or one above it. In such a directory
# a sitecustomize on PYTHONPATH stands in for the other user: the moment the reaper makes its
# directory, it renames another directory of the user's over it, which a run that went on would
# write into and remove. A sticky directory of the user's, one only the user may write, and /tmp
# pass.
mkdir -p "${temporary_dir}/rename-hook"
cat >"${temporary_dir}/rename-hook/sitecustomize.py" <<'EOF'
import os

real_mkdir = os.mkdir


def mkdir(path, *rest, **options):
    real_mkdir(path, *rest, **options)
    if os.path.basename(os.fspath(path)).startswith("test-postgres-") and os.environ.get("RENAME_OVER"):
        os.rename(os.environ["RENAME_OVER"], path)


os.mkdir = mkdir
EOF
for layout in 'tmpdir 0777' 'tmpdir 0770' 'parent 0777' 'parent 0775'; do
  read -r which mode <<<"$layout"
  base="${temporary_dir}/unsafe-$which-$mode"
  mkdir -p "$base/tmp/keepme"
  printf 'precious\n' >"$base/tmp/keepme/kept"
  base=$(cd "$base" && pwd -P)
  if [ "$which" = tmpdir ]; then unsafe="$base/tmp"; else unsafe=$base; fi
  chmod "$mode" "$unsafe"
  run_case "$script" TMPDIR="$base/tmp" PYTHONPATH="${temporary_dir}/rename-hook" RENAME_OVER="$base/tmp/keepme" \
    -- bash -c "$record"
  if [ "$status" -ne 1 ] || [ -e "$state/run" ] || [ "$(cat "$base/tmp/keepme/kept" 2>/dev/null)" != precious ] \
    || [ "$(ls -A "$base/tmp")" != keepme ] \
    || ! grep -qF "TMPDIR '$base/tmp' is unsafe for the scratch directory: $unsafe has mode $mode: its group or others may write it, and with no sticky bit they may rename any entry in it" "$err"; then
    fail "a TMPDIR whose $which has mode $mode: refused before the reaper starts, naming it"
  else
    pass "a TMPDIR whose $which has mode $mode: refused before the reaper starts, naming it"
  fi
  chmod 0700 "$unsafe"
done
mkdir -p "${temporary_dir}/sticky"
chmod 1777 "${temporary_dir}/sticky"
for safe in "${temporary_dir}/sticky" "$(mktemp -d "${temporary_dir}/private.XXXXXX")" /tmp; do
  run_case "$script" TMPDIR="$safe" -- bash -c "$record"
  name=$(started_name)
  if [ "$status" -ne 0 ] || ! removed_after_command || [ -z "$name" ] \
    || compgen -G "$safe/$name.*" >/dev/null; then
    fail "a TMPDIR of $safe: the run passes and leaves no scratch directory there"
  else
    pass "a TMPDIR of $safe: the run passes and leaves no scratch directory there"
  fi
done

# A TMPDIR this script cannot use at all: a name that holds a newline, which the shell's $() would
# strip, so that the path checked and the path used would differ, and a path that runs through a
# file. Each stops the run before the reaper starts and names what it found.
newline_tmp="${temporary_dir}/newline
tmp"
mkdir -p "$newline_tmp"
run_case "$script" TMPDIR="$newline_tmp" -- bash -c "$record"
if [ "$status" -ne 1 ] || [ -e "$state/run" ] \
  || ! grep -qF "is no directory this script can use: its name holds a newline" "$err"; then
  fail "a TMPDIR whose name holds a newline: refused before the reaper starts"
else
  pass "a TMPDIR whose name holds a newline: refused before the reaper starts"
fi
: >"${temporary_dir}/not-a-directory"
run_case "$script" TMPDIR="${temporary_dir}/not-a-directory/under" -- bash -c "$record"
if [ "$status" -ne 1 ] || [ -e "$state/run" ] \
  || ! grep -qF "${temporary_dir}/not-a-directory is not a directory" "$err"; then
  fail "a TMPDIR under a file: refused before the reaper starts, naming the file"
else
  pass "a TMPDIR under a file: refused before the reaper starts, naming the file"
fi

# The reaper makes nothing unless its first input line is the launcher's handshake, and says why:
# an input that ended first, as a launcher that ended before it wrote the handshake leaves, or
# another first line. Started with its error output closed, it writes nothing to its report. The
# interpreter runs itself: a version manager's shim can open a descriptor that fills the closed 2.
reaper="${project_root}/packages/envoy/scripts/test-postgres-reaper.py"
interpreter=$(python3 -c 'import sys; print(sys.executable)')
for input in ended other closed; do
  : >"$calls"
  rm -rf "${temporary_dir}/reaper-alone"
  mkdir "${temporary_dir}/reaper-alone"
  status=0
  case $input in
    ended) printf '' ;;
    *) printf 'another line\n' ;;
  esac | if [ "$input" = closed ]; then
    env PATH="${temporary_dir}/bin:${PATH}" FAKE_CALLS="$calls" FAKE_STATE="$state" \
      TEST_POSTGRES_SCRATCH="${temporary_dir}/reaper-alone/scratch" TEST_POSTGRES_HANDSHAKE=expected \
      "$interpreter" "$reaper" name owner 15 >"$out" 2>&-
  else
    env PATH="${temporary_dir}/bin:${PATH}" FAKE_CALLS="$calls" FAKE_STATE="$state" \
      TEST_POSTGRES_SCRATCH="${temporary_dir}/reaper-alone/scratch" TEST_POSTGRES_HANDSHAKE=expected \
      "$interpreter" "$reaper" name owner 15 >"$out" 2>"$err"
  fi || status=$?
  case $input in
    ended) why="its input ended before its first line" ;;
    other) why="its first input line is not the launcher's handshake" ;;
    closed) why="" ;;
  esac
  if [ "$status" -ne 1 ] || [ -s "$out" ] || [ -s "$calls" ] || [ -n "$(ls -A "${temporary_dir}/reaper-alone")" ] \
    || { [ -n "$why" ] && ! grep -qF "test-postgres: the Docker reaper made nothing: $why" "$err"; }; then
    fail "a reaper whose input is $input: it makes nothing, says why, and reports nothing"
  else
    pass "a reaper whose input is $input: it makes nothing, says why, and reports nothing"
  fi
done

# Only the service's own image: ci.yaml names images in other jobs, and an anchor on one of those
# lines holds an alias elsewhere in the file.
python3 - "$tree_workflow" <<'PY'
import sys
import yaml
path = sys.argv[1]
with open(path, encoding="utf-8") as f:
    workflow = yaml.safe_load(f)
workflow["jobs"]["test-arm64"]["services"]["postgres"]["image"] = "example.invalid/postgres:18"
with open(path, "w", encoding="utf-8") as f:
    yaml.safe_dump(workflow, f)
PY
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
# lifecycle_case <case> [<option>...]: one run of a case of test-postgres-lifecycle.py, which kills
# the reaper or the launcher, closes or blocks the launcher's error output, or holds a Docker or
# setsid call and signals the launcher meanwhile, in a process and a directory under
# $temporary_dir of its own.
lifecycle_case() {
  : >"$out"
  : >"$calls"
  status=0
  timeout --kill-after=5s 90s python3 "${project_root}/packages/envoy/scripts/test-postgres-lifecycle.py" \
    "$script" "$temporary_dir" "$@" </dev/null >"$err" 2>&1 || status=$?
  if [ "$status" -ne 0 ]; then
    fail "lifecycle: $*"
  else
    pass "lifecycle: $*"
  fi
}
while read -ra lifecycle; do
  lifecycle_case "${lifecycle[@]}"
done <<'CASES'
reaper-removal-held
reaper-removal-held --signal SIGINT
reaper-removal-held --signal SIGTERM
launcher-killed-during-command
launcher-killed-before-reaper-starts
launcher-killed-before-reaper-starts --at session
group-killed-before-reaper-starts
group-killed-before-reaper-starts --at session
terminated-before-reaper-starts
terminated-before-reaper-starts --bash-env
launcher-killed-after-reaper-reports
reaper-stopped-after-report
removal-retried
scratch-name-replaced
scratch-gone-during-cleanup
reaper-input-ends-after-handshake
report-unwritable
report-unwritable --posix
scratch-gone-during-cleanup --posix
reaper-input-ends-after-handshake --posix
child-interrupted-after-report
scratch-name-is-a-link
reaper-fails-after-launcher-killed
reaper-fails-launcher-alive
job-control-inherited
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
lookup-output-unreadable
removal-locks-lookup-output
second-interrupt-abandons-cleanup
interrupt-while-stderr-blocks
CASES
# Each burst lands at another instant, so ten runs.
for run in {0..9}; do
  lifecycle_case interrupt-burst --run "$run"
done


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
# script acts on it once the command returns. Signals can also arrive together, as a supervisor's
# SIGTERM and SIGHUP do (systemd's SendSIGHUP=) or a Ctrl-C and a SIGTERM: the first one's trap
# exits into cleanup while the others are still pending. Cleanup must still wait for the reaper's
# report and for its own Docker calls: the container is removed, by the reaper or, once the reaper
# is dead, by the launcher, and the run prints no shell error and no false report. Nor may it
# matter which signal the launcher's parent ignored or blocked: one the launcher does not use, such
# as USR2, or the third ending signal. The exit status is that of the trap Bash runs first: INT's as
# soon as the command ends, else the lowest-numbered signal's.
# signals_together <start> <status> <signal>...: the case with the reaper alive, then with the
# reaper killed first, the command sending the launcher each <signal> in turn, the launcher started
# with <start> (START_IGNORED=<signal> or START_BLOCKED=<signal>, or - for as the harness was), and
# the script's exit status <status>.
signals_together() {
  local start=() at="" status_wanted=$2 kills="" signal reaper pre report what
  case $1 in
    START_IGNORED=*) start=("$1") at=", ${1#*=} ignored at start" ;;
    START_BLOCKED=*) start=("$1") at=", ${1#*=} blocked at start" ;;
  esac
  shift 2
  what="signals $* together"
  [ "$#" -ne 1 ] || what="SIG$1 during the command"
  for signal in "$@"; do kills+="kill -$signal \"\$PPID\"; "; done
  for reaper in alive dead; do
    pre=""
    report="no false report"
    if [ "$reaper" = dead ]; then
      # shellcheck disable=SC2016 # expanded by the command's own bash
      pre='kill -KILL "$(cat "$FAKE_STATE/reaper")"; sleep 0.3; '
      report="the reaper's death reported"
    fi
    run_case "$script" "${start[@]}" -- bash -c "$record; $pre$kills"
    if [ "$status" -ne "$status_wanted" ] || ! removed_after_command \
      || grep -qE 'No such file or directory|cannot list|: line [0-9]+: ' "$err" \
      || { [ "$reaper" = alive ] && grep -qF 'did not complete its cleanup' "$err"; } \
      || { [ "$reaper" = dead ] && ! grep -qF 'did not complete its cleanup' "$err"; }; then
      fail "$what, reaper $reaper$at: the script exits $status_wanted, the container removed, $report"
    else
      pass "$what, reaper $reaper$at: the script exits $status_wanted, the container removed, $report"
    fi
  done
}
signals_together - 130 INT
signals_together - 143 TERM
signals_together - 129 HUP
for start in - START_IGNORED=SIGUSR2 START_BLOCKED=SIGUSR2; do
  signals_together "$start" 129 HUP TERM
  signals_together "$start" 129 TERM HUP
  signals_together "$start" 130 INT TERM
  signals_together "$start" 130 TERM INT
  signals_together "$start" 130 HUP INT
  signals_together "$start" 130 INT HUP
  signals_together "$start" 130 HUP INT TERM
done
for start in START_IGNORED START_BLOCKED; do
  signals_together "$start=SIGHUP" 130 INT TERM
  signals_together "$start=SIGINT" 129 HUP TERM
  signals_together "$start=SIGTERM" 130 HUP INT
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

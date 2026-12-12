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
    for container in "$state"/containers/*; do
      [ -f "$container" ] || continue
      if [ -z "$filter" ] || grep -qxF -- "$filter" "$container"; then
        basename "$container"
      fi
    done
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
    if [ -n "${FAKE_RM_GATE:-}" ]; then
      for id in "$@"; do : >"$state/removing-$id"; done
      python3 - "$FAKE_RM_GATE" <<'PY' || { gate_status=$?; for id in "$@"; do rm -f "$state/removing-$id"; done; exit "$gate_status"; }
import pathlib, signal, sys, time
signal.signal(signal.SIGINT, signal.SIG_DFL)
signal.signal(signal.SIGTERM, signal.SIG_DFL)
gate = pathlib.Path(sys.argv[1])
gate.with_suffix(".ready").touch()
while not gate.exists():
    time.sleep(0.05)
PY
    fi
    if [ -n "${FAKE_RM_STATUS:-}" ]; then
      for id in "$@"; do rm -f "$state/removing-$id"; done
      echo "Error response from daemon: the fake removal failed" >&2
      exit "$FAKE_RM_STATUS"
    fi
    for id in "$@"; do
      if [ ! -f "$state/containers/$id" ]; then
        rm -f "$state/removing-$id"
        echo "No such container: $id" >&2
        exit 1
      fi
      rm -f "$state/containers/$id"
      if [ "$id" = "$(sed -n '/^--name$/{n;p;q;}' "$state/run")" ]; then
        rm -f "$state/exists"
      fi
      rm -f "$state/removing-$id"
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
  || ! grep -qF "test-postgres: could not remove $name" "$err" || ! grep -qF "inspect with: docker ps -a --filter label=legion.test-postgres.pid=" "$err"; then
  fail "a removal that fails: reported and launcher fails"
else
  pass "a removal that fails: reported and launcher fails"
fi
# The fake removal resets signals, like the Docker client. Signal the launcher's group while the
# removal is paused; the no-signal control must also see a completed removal.
if python3 - "$script" "$temporary_dir" <<'PY'
import os, pathlib, signal, subprocess, sys, time
script, root = sys.argv[1:]
root = pathlib.Path(root)
def assert_foreign(state):
    for name in ("sentinel-labelled", "sentinel-unlabelled"):
        if not (state / "containers" / name).is_file():
            raise RuntimeError("removed foreign container " + name)

for mode in ("control", "SIGINT", "SIGTERM"):
    case = root / ("signal-" + mode)
    case.mkdir()
    state = case / "state"
    state.mkdir()
    calls = case / "calls"
    gate = case / "gate"
    env = dict(os.environ, PATH=str(root / "bin") + os.pathsep + os.environ["PATH"],
               FAKE_STATE=str(state), FAKE_CALLS=str(calls), FAKE_RM_GATE=str(gate))
    proc = subprocess.Popen(["bash", script, "--", "true"], env=env,
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                            start_new_session=True)
    try:
        deadline = time.monotonic() + 30
        while not gate.with_suffix(".ready").exists():
            if proc.poll() is not None or time.monotonic() > deadline:
                raise RuntimeError(mode + ": removal did not start")
            time.sleep(0.05)
        if mode != "control":
            os.killpg(proc.pid, getattr(signal, mode))
        gate.touch()
        if proc.wait(timeout=30) != 0 or (state / "exists").exists():
            raise RuntimeError(mode + ": removal did not complete")
        assert_foreign(state)
    finally:
        gate.touch()
        if proc.poll() is None:
            os.killpg(proc.pid, signal.SIGKILL)
            proc.wait()
case = root / "signal-kill"
case.mkdir()
state = case / "state"
state.mkdir()
calls = case / "calls"
child = case / "child"
env = dict(os.environ, PATH=str(root / "bin") + os.pathsep + os.environ["PATH"],
           FAKE_STATE=str(state), FAKE_CALLS=str(calls))
command = 'import os,sys,time; open(sys.argv[1],"w").write(str(os.getpid())); time.sleep(300)'
proc = subprocess.Popen(["bash", script, "--", "python3", "-c", command, str(child)],
                        env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                        start_new_session=True)
child_pid = None
try:
    deadline = time.monotonic() + 30
    while not child.exists() or not child.read_text() or not (state / "exists").exists():
        if proc.poll() is not None or time.monotonic() > deadline:
            raise RuntimeError("kill: container and command did not start")
        time.sleep(0.05)
    child_pid = int(child.read_text())
    os.kill(proc.pid, signal.SIGKILL)
    proc.wait(timeout=30)
    while (state / "exists").exists():
        if time.monotonic() > deadline:
            raise RuntimeError("kill: reaper did not remove the container")
        time.sleep(0.05)
    os.kill(child_pid, 0)  # The command is still alive when removal completes.
    if "rm -f -v " not in calls.read_text():
        raise RuntimeError("kill: no removal recorded")
    assert_foreign(state)
finally:
    if proc.poll() is None:
        os.kill(proc.pid, signal.SIGKILL)
        proc.wait()
    if child_pid is not None:
        os.kill(child_pid, signal.SIGKILL)
PY
then
  pass "group signals and launcher SIGKILL cannot bypass cleanup"
else
  fail "group signals and launcher SIGKILL cannot bypass cleanup"
fi

# Killing the reaper alone must not leave the server or report a successful launch.
if python3 - "$script" "$temporary_dir" <<'PY'
import os, pathlib, signal, subprocess, sys, time
script, root = sys.argv[1:]
root = pathlib.Path(root)
case = root / "reaper-kill"
case.mkdir()
state = case / "state"
state.mkdir()
calls = case / "calls"
child = case / "child"
gate = case / "gate"
env = dict(os.environ, PATH=str(root / "bin") + os.pathsep + os.environ["PATH"],
           FAKE_STATE=str(state), FAKE_CALLS=str(calls))
command = ('import pathlib,sys,time; pathlib.Path(sys.argv[1]).touch(); '
           'gate=pathlib.Path(sys.argv[2]); '
           'exec("while not gate.exists():\\n time.sleep(0.05)")')
proc = subprocess.Popen(["bash", script, "--", "python3", "-c", command, str(child), str(gate)],
                        env=env, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE,
                        start_new_session=True)
try:
    deadline = time.monotonic() + 30
    while not child.exists() or not (state / "exists").exists() or not (state / "reaper").exists():
        if proc.poll() is not None or time.monotonic() > deadline:
            raise RuntimeError("reaper kill: container and command did not start")
        time.sleep(0.05)
    os.kill(int((state / "reaper").read_text()), signal.SIGKILL)
    gate.touch()
    _, err = proc.communicate(timeout=30)
    # The launcher says the reaper failed; Bash's job notice, which quotes the reaper, stays out.
    if proc.returncode == 0 or (state / "exists").exists() \
            or b"test-postgres: the Docker reaper" not in err or b"coproc" in err or b"Killed" in err:
        raise RuntimeError(f"reaper kill: exit={proc.returncode}, container remains="
                           f"{(state / 'exists').exists()}, stderr={err.decode()}")
    for name in ("sentinel-labelled", "sentinel-unlabelled"):
        if not (state / "containers" / name).is_file():
            raise RuntimeError("reaper kill: removed foreign container " + name)
finally:
    gate.touch()
    if proc.poll() is None:
        os.killpg(proc.pid, signal.SIGKILL)
        proc.wait()
PY
then
  pass "a killed reaper makes the launcher fail and cleans up"
else
  fail "a killed reaper makes the launcher fail and cleans up"
fi

# A killed reaper cannot let an in-flight Docker start create a container after cleanup.
if python3 - "$script" "$temporary_dir" <<'PY'
import os, pathlib, signal, subprocess, sys, time
script, root = sys.argv[1:]
root = pathlib.Path(root)
case = root / "reaper-start-kill"
case.mkdir()
state = case / "state"
state.mkdir()
calls = case / "calls"
gate = case / "gate"
env = dict(os.environ, PATH=str(root / "bin") + os.pathsep + os.environ["PATH"],
           FAKE_STATE=str(state), FAKE_CALLS=str(calls), FAKE_RUN_GATE=str(gate))
proc = subprocess.Popen(["bash", script, "--", "true"], env=env,
                        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                        start_new_session=True)
try:
    deadline = time.monotonic() + 30
    while not (state / "run-waiting").exists():
        if proc.poll() is not None or time.monotonic() > deadline:
            raise RuntimeError("Docker start did not reach the gate")
        time.sleep(0.05)
    os.kill(int((state / "reaper").read_text()), signal.SIGKILL)
    deadline = time.monotonic() + 2
    while proc.poll() is None and time.monotonic() < deadline:
        time.sleep(0.05)
    gate.touch()
    deadline = time.monotonic() + 30
    while not (state / "run-created").exists():
        if time.monotonic() > deadline:
            raise RuntimeError("Docker start did not complete")
        time.sleep(0.05)
    if proc.wait(timeout=30) == 0 or (state / "exists").exists():
        raise RuntimeError("reaper killed during startup: server remains or launcher succeeded")
finally:
    gate.touch()
    if proc.poll() is None:
        os.killpg(proc.pid, signal.SIGKILL)
        proc.wait()
PY
then
  pass "reaper death during startup waits for creation before cleanup"
else
  fail "reaper death during startup waits for creation before cleanup"
fi

# Cases of the lifecycle with the reaper dead, each in its own directory under $temporary_dir.
cat >"${temporary_dir}/lifecycle.py" <<'PY'
import os, pathlib, select, signal, subprocess, sys, time

script, root, case = sys.argv[1], pathlib.Path(sys.argv[2]), sys.argv[3]
where = root / case
where.mkdir()
state = where / "state"
state.mkdir()
command_gate = where / "command-gate"
gated_command = ["python3", "-c", "import pathlib, sys, time\n"
                 "pathlib.Path(sys.argv[1]).touch()\n"
                 "while not pathlib.Path(sys.argv[2]).exists():\n"
                 "    time.sleep(0.05)\n", str(where / "command-started"), str(command_gate)]


def start(command, stderr=None, **env):
    env = dict(os.environ, PATH=str(root / "bin") + os.pathsep + os.environ["PATH"],
               FAKE_STATE=str(state), FAKE_CALLS=str(where / "calls"), **env)
    return subprocess.Popen(["bash", script, "--", *command], env=env, stdout=subprocess.DEVNULL,
                            stderr=stderr or open(where / "stderr", "wb"), start_new_session=True,
                            preexec_fn=preexec)


def until(what, ready, proc, seconds=30):
    deadline = time.monotonic() + seconds
    while not ready():
        if proc.poll() is not None or time.monotonic() > deadline:
            raise RuntimeError(f"{case}: {what} did not happen (launcher status {proc.poll()})")
        time.sleep(0.05)


def kill_reaper():
    reaper = int((state / "reaper").read_text())
    os.kill(reaper, signal.SIGKILL)
    deadline = time.monotonic() + 2
    while pathlib.Path(f"/proc/{reaper}").exists() and time.monotonic() < deadline:
        time.sleep(0.05)


def removals():
    calls = where / "calls"
    return sum(line.startswith("rm -f -v ") for line in calls.read_text().splitlines())


def finish(proc, want):
    status = proc.wait(timeout=30)
    stderr = (where / "stderr").read_bytes() if (where / "stderr").exists() else b""
    if status != want or (state / "exists").exists():
        raise RuntimeError(f"{case}: status {status}, want {want}; container remains: "
                           f"{(state / 'exists').exists()}; stderr: {stderr.decode()}")
    for name in ("sentinel-labelled", "sentinel-unlabelled"):
        if not (state / "containers" / name).is_file():
            raise RuntimeError(f"{case}: removed foreign container {name}")
    return stderr


preexec = None
if case.startswith("broken-stderr-ignored"):
    preexec = lambda: signal.signal(signal.SIGPIPE, signal.SIG_IGN)
proc = None
try:
    if case == "interrupt-after-reaper-death":
        # The start is held; the reaper dies and an interrupt reaches the launcher alone.
        run_gate = where / "run-gate"
        proc = start(["true"], FAKE_RUN_GATE=str(run_gate))
        until("the held start", lambda: (state / "run-waiting").exists(), proc)
        kill_reaper()
        os.kill(proc.pid, signal.SIGINT)
        time.sleep(1)
        if proc.poll() is not None:
            raise RuntimeError(f"{case}: the launcher exited (status {proc.poll()}) before the start finished")
        run_gate.touch()
        finish(proc, 130)
    elif case.startswith("group-signal-during-fallback-"):
        # The reaper dies during the command; a group signal lands while the launcher's own
        # removal is in flight.
        rm_gate = where / "rm-gate"
        proc = start(gated_command, FAKE_RM_GATE=str(rm_gate))
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        until("the launcher's removal", lambda: rm_gate.with_suffix(".ready").exists(), proc)
        os.killpg(proc.pid, getattr(signal, case.rsplit("-", 1)[1]))
        time.sleep(0.3)
        rm_gate.touch()
        finish(proc, 1)
    elif case.startswith("broken-stderr-"):
        # Nobody reads the launcher's error output once its command runs; then the reaper dies.
        proc = start(gated_command, stderr=subprocess.PIPE)
        seen, deadline = b"", time.monotonic() + 30
        while b" serves " not in seen:
            if time.monotonic() > deadline:
                raise RuntimeError(f"{case}: the launcher never said it serves: {seen.decode()}")
            if select.select([proc.stderr], [], [], 0.1)[0]:
                chunk = os.read(proc.stderr.fileno(), 65536)
                if not chunk:
                    raise RuntimeError(f"{case}: the launcher ended: {seen.decode()}")
                seen += chunk
        proc.stderr.close()
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        finish(proc, 1)
    elif case == "removal-races-dead-reaper":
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
    else:
        raise RuntimeError("unknown case " + case)
finally:
    for gate in ("run-gate", "rm-gate", "command-gate"):
        (where / gate).touch()
    if proc is not None and proc.poll() is None:
        os.killpg(proc.pid, signal.SIGKILL)
        proc.wait()
PY
for lifecycle in interrupt-after-reaper-death group-signal-during-fallback-SIGINT \
  group-signal-during-fallback-SIGTERM broken-stderr-ignored broken-stderr-default \
  removal-races-dead-reaper; do
  : >"$out"
  : >"$calls"
  status=0
  python3 "${temporary_dir}/lifecycle.py" "$script" "$temporary_dir" "$lifecycle" >"$err" 2>&1 || status=$?
  if [ "$status" -ne 0 ]; then
    fail "reaper dead: $lifecycle"
  else
    pass "reaper dead: $lifecycle"
  fi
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

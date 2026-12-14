#!/usr/bin/env bash
# packages/envoy/scripts/test-postgres.sh
#
# Runs one command against a private PostgreSQL configured from CI's API race service:
#
#   packages/envoy/scripts/test-postgres.sh -- <command> [<argument>...]
#
# docs/testing/the-server-dispatch_test_database_url-names.md explains server selection,
# lifecycle and recovery. The script needs Docker, setsid, timeout and Python 3 with PyYAML.
set -euo pipefail
shopt -s inherit_errexit
# Job control, which SHELLOPTS=monitor in the environment turns on, starts each job in a process
# group of its own: the reaper's coprocess would lead one, and setsid would then fork the reaper
# away from the launcher, its parent while the launcher lives.
set +m

usage() {
  printf 'usage: %s -- <command> [<argument>...]\n' "$0" >&2
  exit 2
}
if [ "$#" -lt 2 ] || [ "$1" != -- ]; then
  usage
fi
shift

# say <text>...: one line on the error output. A write that fails, as on a full disk, is dropped,
# so that no caller ends under set -e before its next step.
say() { printf 'test-postgres: %s\n' "$*" >&2 || true; }
die() {
  say "$*"
  leave 1
}
# The signals whose main traps end a run. Each way out of the run ignores them first, and none of
# them acts during cleanup, but for cleanup's own handling of interrupts.
readonly ending_signals=(HUP INT TERM)
# leave <status>: exits. The ending signals are ignored first, as every main trap does: once
# cleanup is the EXIT trap, a main trap that ran before cleanup sets its own traps would exit again
# from inside the EXIT trap, and cleanup would not run.
leave() {
  trap '' "${ending_signals[@]}"
  exit "$1"
}

for tool in docker python3 setsid timeout; do
  command -v "$tool" >/dev/null || die "$tool is required"
done

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly root
readonly workflow=.github/workflows/ci-job-envoy-go-race-api.yaml
readonly job=envoy-go-race-api-legs
readonly settings_script=.github/scripts/postgres-service-settings.sh
readonly health_seconds=180
# Each Docker call of cleanup has docker_call_seconds to answer. Cleanup sends a removal again
# until relist_seconds after its first one answered or was cut off.
readonly docker_call_seconds=10
readonly relist_seconds=10
# The API race job shares a four-vCPU runner (internal/dispatch/api/server_test.go).
readonly cpu_limit=4
# The 7 GiB bound is 2.17 times the higher sampled peak; the testing page records both runs.
readonly memory_limit=7g
line="$(
  python3 - "$root/$settings_script" <<'PY'
import subprocess
import sys

result = subprocess.run(["bash", sys.argv[1], "--command"], stdout=subprocess.PIPE)
if result.returncode:
    sys.exit(result.returncode)
if b"\0" in result.stdout:
    sys.exit(f"test-postgres: {sys.argv[1]} --command holds a NUL byte")
sys.stdout.buffer.write(result.stdout)
PY
)"
if ! [[ $line =~ ^postgres( -c [A-Za-z_][A-Za-z0-9_.]*=[^[:space:]]+)+$ ]]; then
  die "$settings_script --command printed '$line', not postgres and its -c <name>=<value> settings"
fi
read -ra server_command <<<"$line"


# The service and the job's environment, one field a line: `image=<reference>`, `env=<name>=<value>`
# for each entry of the service's env:, `option=<word>` for each word of its options: (split as a
# shell splits them, as CI's runner hands them to docker create), then
# `DISPATCH_TEST_DATABASE_URL=<url>` and `BROKER_TEST_DATABASE_URL=<url>` from the job's env:.
fields="$(
  python3 - "$root/$workflow" "$job" "$line" <<'PY'
import re
import shlex
import sys

import yaml

path, job_id, expected_command = sys.argv[1:4]


def refuse(message):
    sys.exit(f"test-postgres: {path}: {message}")


def text(value, where):
    if isinstance(value, bool) or not isinstance(value, (str, int, float)):
        refuse(f"{where} is not a string: {value!r}")
    value = str(value)
    if "${{" in value:
        refuse(f"{where} is an expression, which only CI's runner evaluates: {value}")
    if "\0" in value:
        refuse(f"{where} holds a NUL byte")
    if "\n" in value or "\r" in value:
        refuse(f"{where} holds a line break: {value!r}")
    return value


try:
    with open(path, encoding="utf-8") as handle:
        workflow = yaml.safe_load(handle)
except (OSError, yaml.YAMLError) as error:
    refuse(f"cannot be read: {error}")
job = ((workflow or {}).get("jobs") or {}).get(job_id)
if not isinstance(job, dict):
    refuse(f"holds no job {job_id}")
services = job.get("services")
if not isinstance(services, dict):
    refuse(f"job {job_id} services is not a mapping")
if set(services) != {"postgres"}:
    refuse(f"job {job_id} services must contain only postgres: {list(services)!r}")
service = services["postgres"]
if not isinstance(service, dict):
    refuse(f"job {job_id} declares no services: postgres")
where = f"job {job_id}'s services.postgres"
unknown = set(service) - {"image", "env", "ports", "command", "options"}
if unknown:
    refuse(f"{where} has unsupported field(s): {', '.join(sorted(unknown))}")
if service.get("ports") != ["5432:5432"]:
    refuse(f"{where}.ports must be ['5432:5432']: {service.get('ports')!r}")
if text(service.get("command"), f"{where}.command") != expected_command:
    refuse(f"{where}.command differs from postgres-service-settings.sh --command")
print("image=" + text(service.get("image"), f"{where}.image"))
env = service.get("env") or {}
if not isinstance(env, dict):
    refuse(f"{where}.env is not a mapping")
for name, value in env.items():
    if name not in {"POSTGRES_PASSWORD"}:
        refuse(f"{where}.env has unsupported name {name!r}")
    print(f"env={name}={text(value, f'{where}.env.{name}')}")
try:
    words = shlex.split(text(service.get("options", ""), f"{where}.options"))
except ValueError as error:
    refuse(f"{where}.options cannot be parsed: {error}")
allowed = {"--shm-size", "--health-cmd", "--health-start-period",
           "--health-start-interval", "--health-interval", "--health-timeout", "--health-retries"}
while words:
    word = words.pop(0)
    flag, sep, value = word.partition("=")
    if flag not in allowed:
        refuse(f"{where}.options has unsupported option {flag!r}")
    if not sep:
        if not words:
            refuse(f"{where}.options has no value for {flag}")
        value = words.pop(0)
    if not value or (flag != "--health-cmd" and not re.fullmatch(r"[0-9]+(?:ns|us|ms|s|m|h|b|k|g)?", value, re.I)):
        refuse(f"{where}.options has invalid value for {flag}: {value!r}")
    print("option=" + word)
    if not sep:
        print("option=" + value)
job_env = job.get("env") or {}
for name in ("DISPATCH_TEST_DATABASE_URL", "BROKER_TEST_DATABASE_URL"):
    if name not in job_env:
        refuse(f"job {job_id}'s env: sets no {name}")
    print(f"{name}={text(job_env[name], f'job {job_id} env.{name}')}")
PY
)"

image=""
env_flags=()
options=()
dispatch_url=""
broker_url=""
while IFS= read -r field; do
  case $field in
    image=*) image=${field#image=} ;;
    env=*)
      entry=${field#env=}
      env_flags+=(-e "$entry")
      ;;
    option=*) options+=("${field#option=}") ;;
    DISPATCH_TEST_DATABASE_URL=*) dispatch_url=${field#*=} ;;
    BROKER_TEST_DATABASE_URL=*) broker_url=${field#*=} ;;
    *) die "reading $workflow gave a field of no known kind: $field" ;;
  esac
done <<<"$fields"

if ! [[ $image =~ ^[a-z0-9.-]+(/[a-z0-9._-]+)+@sha256:[0-9a-f]{64}$ ]]; then
  die "$workflow: job $job's services.postgres.image is '$image', not an image pinned by digest (<repository>@sha256:<64 hex>)"
fi
for variable in DISPATCH_TEST_DATABASE_URL BROKER_TEST_DATABASE_URL; do
  if [ "$variable" = DISPATCH_TEST_DATABASE_URL ]; then url=$dispatch_url; else url=$broker_url; fi
  if [[ $url != postgres://*@localhost:5432/* ]]; then
    die "$workflow: job $job's $variable is '$url', which does not name the service at localhost:5432, so this script cannot point it at its own server"
  fi
done


name="test-postgres-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
owner="legion.test-postgres.pid=$$-$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
scratch="${TMPDIR:-/tmp}/$name"
readonly name owner scratch

# The reaper owns the Docker start as well as removal: it waits for an in-flight start before it
# searches for this invocation's random label, and its last line reports that cleanup. It runs in
# another session, so group signals cannot interrupt its Docker clients. Closing the pipe,
# including on SIGKILL, requests cleanup.
#
# The reaper also makes the scratch directory, in its own session, before it starts the container,
# and reports that first. It is given the launcher's PID. After its last report, or an error, it
# waits until its parent is no longer that PID, then removes the directory: the launcher removes it
# as it ends, and after a SIGKILL of the launcher at any point, the reaper does. No scratch
# directory exists before a process that would remove it has left the launcher's process group.
#
# cleanup keeps its files in that directory, so it first waits for the reaper's report that it
# made it, unless the run read that report; without the report it takes no path for the run's.
# It then reads the reaper's output to its end, which also waits for a start in flight when the
# reaper has died, since that start holds the pipe too. It looks the label up again itself, with
# its Docker clients in a session of their own as well, and removes what the reaper left. It
# ignores HUP and TERM. Until its last report it runs every other program in the background,
# where an interrupt cannot kill it, and waits for it there: the first interrupt says how to stop
# waiting, the second one stops and names the label. It reads files with mapfile, since Bash 5.2
# ends a shell under set -e when $(<file) cannot read the file, whatever follows it.

# shellcheck disable=SC2034 # cleanup's INT trap counts in it
interrupts=0
# cleanup's INT trap. It is inline, not a function, since Bash 5.2 corrupts its function scopes
# when a function run as a trap returns while a function's wait is interrupted.
# shellcheck disable=SC2016 # expanded when the trap runs
readonly cleanup_int='interrupts=$((interrupts + 1))
  if [ "$interrupts" -lt 2 ]; then
    say "cleanup is waiting for Docker; interrupt again to stop waiting"
  else
    abandon_cleanup
  fi'
# start_job <variable> <input> <output> <errors> <command>...: starts <command> in the background
# with those files as its standard input, output and error output, and sets <variable> to its PID.
# INT is ignored while Bash forks it, so that an interrupt in that instant cannot kill the job
# before it ignores INT, as a background job does, and until <variable> is set, so that an
# interrupt that stops cleanup finds the PID.
# shellcheck disable=SC2329 # cleanup, run by the EXIT trap, calls it
start_job() {
  local variable=$1
  shift
  trap '' INT
  {
    exec <"$1" >"$2" 2>"$3"
    shift 3
    exec "$@"
  } &
  printf -v "$variable" '%s' "$!"
  # shellcheck disable=SC2064 # cleanup_int holds the trap's text
  trap "$cleanup_int" INT
}
# cleanup_wait <pid>: the status of background job <pid>. An interrupt ends a wait early with
# status 130, and the wait goes on while the job still runs; a job that has ended, also one that
# ended while the interrupt's trap ran, gives its own status, 130 included.
# shellcheck disable=SC2329 # cleanup, run by the EXIT trap, calls it
cleanup_wait() {
  local status
  while :; do
    status=0
    wait "$1" || status=$?
    [ "$status" -eq 130 ] || return "$status"
    if ! kill -0 "$1" 2>/dev/null; then
      status=0
      wait "$1" || status=$?
      return "$status"
    fi
  done
}
# docker_bounded <argument>...: one Docker call of cleanup, in a session of its own so that a
# group signal cannot cancel it, given docker_call_seconds; its output is in $scratch/out and
# $scratch/err.
# shellcheck disable=SC2329 # cleanup, run by the EXIT trap, calls it
docker_bounded() {
  local status=0 job_pid
  start_job job_pid /dev/null "$scratch/out" "$scratch/err" setsid -w timeout -k 2 "$docker_call_seconds" docker "$@"
  cleanup_wait "$job_pid" || status=$?
  case $status in
    124 | 137) printf 'docker %s gave no answer within %s seconds\n' "$1" "$docker_call_seconds" >"$scratch/err" ;;
  esac
  return "$status"
}
# docker_detail: the error output of cleanup's last Docker call, on one line, in cleanup's detail.
# shellcheck disable=SC2329 # cleanup, run by the EXIT trap, calls it
docker_detail() {
  local lines=()
  mapfile -t lines <"$scratch/err" || true
  detail="${lines[*]}"
}
# remove_owned: removes the containers that carry this run's label. It sends the removal again on
# each pass until none is left or relist_seconds have passed since the first removal answered or
# was cut off, so a removal that used up its call's time is still sent again: the daemon refuses a
# removal while another one, such as a dead reaper's, is in flight. A lookup whose output cannot
# be read has failed. When the label is not clear it sets cleanup's problem and detail, except
# that after the reaper reported its removal, a failed first lookup leaves only unconfirmed.
# shellcheck disable=SC2329 # cleanup, run by the EXIT trap, calls it
remove_owned() {
  local deadline="" ids=() job_pid
  while docker_bounded ps -aq --filter "label=$owner"; do
    mapfile -t ids <"$scratch/out" || break
    [ "${#ids[@]}" -ne 0 ] || return 0
    if [ -n "$deadline" ] && [ "$SECONDS" -ge "$deadline" ]; then
      problem="could not remove $name (Docker may still finish a removal already sent; an empty listing means it has)"
      return 0
    fi
    if ! docker_bounded rm -f -v "${ids[@]}"; then
      docker_detail
      start_job job_pid /dev/null /dev/null /dev/null sleep 0.5
      cleanup_wait "$job_pid" || true
    fi
    [ -n "$deadline" ] || deadline=$((SECONDS + relist_seconds))
  done
  docker_detail
  if [ "$reaped" = yes ] && [ -z "$deadline" ]; then
    unconfirmed="the reaper reported $name removed, and the lookup that confirms it failed"
  else
    problem="cannot list $owner"
  fi
}
# The second interrupt during cleanup: stop waiting, leaving the label to inspect. It ignores
# interrupts first, so that a burst of them cannot run it again from within itself.
# shellcheck disable=SC2329 # cleanup's INT trap calls it
abandon_cleanup() {
  trap '' INT
  say "stopped waiting for cleanup; inspect with: docker ps -a --filter label=$owner"
  [ "$scratch_made" != made ] || rm -rf "$scratch"
  # The drain ignores TERM, as cleanup does.
  [ -z "${drain:-}" ] || kill -KILL "$drain" 2>/dev/null || true
  exit 130
}
# shellcheck disable=SC2329 # cleanup runs through the EXIT trap below
cleanup() {
  local result=$? reaped=no problem="" unconfirmed="" detail="" signal
  # When two ending signals arrive together, the first one's main trap exits before Bash runs the
  # trap of the second, which Bash then still holds as pending. Bash ends every wait at once while
  # a signal is pending, with that signal's status, though the signal is ignored by now. It forgets
  # pending signals only in its pass over the pending traps, which a trapped signal sets off: the
  # pass visits every pending signal and forgets each, also one whose trap is now to ignore it.
  # So cleanup traps the ending signals again and sends each of them to itself. Only a signal that
  # could be trapped and delivered can be pending, so sending that same signal again always sets
  # off the pass; any other signal, such as USR2, could fail, since a parent can start the launcher
  # with it ignored, which Bash cannot trap, or blocked, so that it never arrives. An ending signal
  # ignored at the launcher's start stays ignored, and one blocked stays held until cleanup ignores
  # it, which discards it. The trap ignores all three as soon as it runs: a trap that stays in
  # place lets a flood of these signals make Bash run it within itself, deeper and deeper, until
  # Bash crashes. Bash makes the pass right after the kill that sets it off, so its warning about
  # a pending signal it finds ignored goes to /dev/null with the kills' error output.
  trap 'trap "" "${ending_signals[@]}"' "${ending_signals[@]}"
  { for signal in "${ending_signals[@]}"; do kill -"$signal" "$$"; done; } 2>/dev/null
  # The ending signals and an error output nobody reads cannot stop the cleanup below; an
  # interrupt can, through cleanup_int.
  trap '' "${ending_signals[@]}" PIPE
  # shellcheck disable=SC2064 # cleanup_int holds the trap's text
  trap "$cleanup_int" INT
  if [ -n "${reaper_in:-}" ]; then
    local report=()
    exec {reaper_in}>&-
    if [ "$scratch_made" != made ]; then
      # A run interrupted while it read that line leaves the rest of it.
      # shellcheck disable=SC2016 # expanded by the job's own bash
      start_job drain "/dev/fd/$reaper_out" /dev/null /dev/null \
        "$BASH" -c 'IFS= read -r line && [[ made == *"$line" ]]'
      if cleanup_wait "$drain"; then scratch_made=made; fi
      drain=""
    fi
    # A reaper that ended before it made the scratch directory started no container.
    if [ "$scratch_made" = made ]; then
      start_job drain "/dev/fd/$reaper_out" "$scratch/report" /dev/null cat
      cleanup_wait "$drain" || true
      # Once waited for, the drain's PID can belong to another process, which the abandon would kill.
      drain=""
      mapfile -t report <"$scratch/report" || true
      [ "${report[*]: -1}" != "reaped 0" ] || reaped=yes
      remove_owned
      if [ "$reaped" = no ]; then
        say "the Docker reaper did not complete its cleanup; the launcher looked up $owner itself"
        [ "$result" -ne 0 ] || result=1
      fi
      if [ -n "$problem$unconfirmed" ]; then
        [ -z "$detail" ] || say "$detail"
        say "${problem:-$unconfirmed}; inspect with: docker ps -a --filter label=$owner"
        [ -z "$problem" ] || [ "$result" -ne 0 ] || result=1
      fi
    fi
  fi
  # Nothing is left to wait for, and an interrupt would kill rm and end the shell with its status.
  trap '' INT
  [ "$scratch_made" != made ] || rm -rf "$scratch"
  exit "$result"
}
# The reaper's first line: made, once it has made the scratch directory.
scratch_made=""
trap cleanup EXIT
# Each trap ignores the ending signals until cleanup sets its own traps, as leave does, and so does
# the ERR trap before an exit under set -e. Bash runs the ERR trap only for a command that fails
# outside a function; no command inside the functions the run calls before cleanup (say, die,
# not_started, leave) can fail now that say cannot. Bash runs cleanup with these traps still set
# only when a signal this script does not trap ends it, as SIGPIPE does on an error output nobody
# reads.
trap 'trap "" "${ending_signals[@]}" PIPE; exit 129' HUP
trap 'trap "" "${ending_signals[@]}" PIPE; say "interrupted; waiting for Docker startup and cleanup"; exit 130' INT
trap 'trap "" "${ending_signals[@]}" PIPE; exit 143' TERM
trap 'trap "" "${ending_signals[@]}"' ERR

not_started() {
  say "$name did not come up: $1; its last log lines:"
  docker logs --tail 40 "$name" >&2 2>&1 || true
  leave 1
}

say "starting $name: $image, the postgres service of $workflow (job $job), with $line"
coproc REAPER {
  exec setsid python3 -c '
import os
import shutil
import subprocess
import sys
import time

name, owner, scratch, launcher, *args = sys.argv[1:]
launcher = int(launcher)
# Opened first, so that no later step needs a new descriptor to stop writing its report.
devnull = os.open(os.devnull, os.O_WRONLY)


def tell(line):
    try:
        print(line, flush=True)
    except BrokenPipeError:
        os.dup2(devnull, sys.stdout.fileno())


# An error output nobody reads drops these messages; the reaper still reaches its report.
def note(line):
    try:
        print(line, file=sys.stderr, flush=True)
    except OSError:
        os.dup2(devnull, sys.stderr.fileno())


def reaped(code):
    tell(f"reaped {code}")
    sys.exit(code)


try:
    os.mkdir(scratch, 0o700)
except OSError as error:
    note(f"test-postgres: cannot make the scratch directory {scratch}: {error.strerror}")
    sys.exit(1)
start_pipe = None
try:
    tell("made")
    start_pipe = os.dup(sys.stdout.fileno())
    status = subprocess.run(["docker", "run", "-d", "--name", name, "--label", owner, *args],
                            stdout=subprocess.DEVNULL, pass_fds=(start_pipe,)).returncode
    os.close(start_pipe)
    start_pipe = None
    tell(status if status >= 0 else 128 - status)
    sys.stdin.buffer.read()

    listing = subprocess.run(["docker", "ps", "-aq", "--filter", "label=" + owner],
                             capture_output=True, text=True)
    if listing.returncode:
        note(f"test-postgres: cannot list {owner}: {listing.stderr.strip()}")
        reaped(1)
    ids = listing.stdout.split()
    if ids:
        removal = subprocess.run(["docker", "rm", "-f", "-v", *ids], capture_output=True, text=True)
        if removal.returncode:
            note(f"test-postgres: could not remove {name} ({removal.stderr.strip()}); "
                 f"inspect with: docker ps -a --filter label={owner}")
            reaped(1)
        note(f"test-postgres: removed {name} and its anonymous volumes")
    reaped(0)
except Exception as error:
    note(f"test-postgres: the Docker reaper failed: {error}")
    sys.exit(1)
finally:
    # The report ends here, also after an error: every writer of it closes, so the launcher reads
    # to its end. The reaper keeps the scratch directory until the launcher is gone.
    if start_pipe is not None:
        os.close(start_pipe)
    os.dup2(devnull, sys.stdout.fileno())
    while os.getppid() == launcher:
        time.sleep(0.1)
    # The removal opens the directory: the descriptors no longer needed leave it one.
    os.close(devnull)
    os.close(sys.stdin.fileno())
    shutil.rmtree(scratch, ignore_errors=True)
' "$name" "$owner" "$scratch" "$$" --cpus "$cpu_limit" --memory "$memory_limit" "${env_flags[@]}" -p 127.0.0.1::5432 \
    "${options[@]}" "$image" "${server_command[@]}"
}
# shellcheck disable=SC2153 # Bash assigns REAPER_PID for the coprocess.
reaper_pid=$REAPER_PID
# A copy of the reaper's output outlives the coprocess descriptors Bash closes when the reaper dies.
exec {reaper_out}<&"${REAPER[0]}"
reaper_in=${REAPER[1]}
# cleanup reads the reaper's report, not its exit status, so the reaper is no job of this shell
# and its death prints no job notice.
disown "$reaper_pid"
IFS= read -r -u "$reaper_out" scratch_made || die "the Docker reaper ended before it made $scratch"
[ "$scratch_made" = made ] || die "the Docker reaper returned '$scratch_made', not made"
IFS= read -r -u "$reaper_out" run_status || die "the Docker reaper ended before reporting the start"
[[ $run_status =~ ^[0-9]+$ ]] || die "the Docker reaper returned invalid status: $run_status"
[ "$run_status" -eq 0 ] || leave "$run_status"

deadline=$((SECONDS + health_seconds))
while :; do
  state="$(docker inspect -f '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$name")"
  case $state in
    'running healthy') break ;;
    'running starting') ;;
    'running none') not_started "the service's options: give it no health check" ;;
    *) not_started "its state is '$state' (the container's status, then its health)" ;;
  esac
  if ((SECONDS >= deadline)); then
    not_started "it was not healthy ${health_seconds} s after it started"
  fi
  sleep 1
done

published="$(docker port "$name" 5432/tcp)"
port=""
while IFS= read -r address; do
  if [[ $address =~ ^127\.0\.0\.1:([0-9]+)$ ]]; then
    port=${BASH_REMATCH[1]}
    break
  fi
done <<<"$published"
[ -n "$port" ] || die "docker port $name 5432/tcp printed '$published', and no port on 127.0.0.1"

# CI's own read-back step, with no workflow revision named, so it holds the server to this
# checkout's list; it prints the values it read.
if ! env -u WORKFLOW_REPOSITORY -u WORKFLOW_SHA bash "$root/$settings_script" "$name" postgres >&2; then
  die "$name does not run with the settings CI's list asks for (the read-back above names each one)"
fi

DISPATCH_TEST_DATABASE_URL=${dispatch_url/@localhost:5432\//@127.0.0.1:$port/}
BROKER_TEST_DATABASE_URL=${broker_url/@localhost:5432\//@127.0.0.1:$port/}
export DISPATCH_TEST_DATABASE_URL BROKER_TEST_DATABASE_URL
say "$name serves 127.0.0.1:$port; DISPATCH_TEST_DATABASE_URL and BROKER_TEST_DATABASE_URL name it for: $*"
status=0
env -- "$@" || status=$?
leave "$status"

#!/usr/bin/env bash
# packages/envoy/scripts/test-postgres.sh
#
# Runs one command against a private PostgreSQL configured from CI's API race service:
#
#   packages/envoy/scripts/test-postgres.sh -- <command> [<argument>...]
#
# docs/testing/the-server-dispatch_test_database_url-names.md explains server selection,
# lifecycle and recovery. The script needs Docker, setsid and Python 3 with PyYAML.
set -euo pipefail
shopt -s inherit_errexit

usage() {
  printf 'usage: %s -- <command> [<argument>...]\n' "$0" >&2
  exit 2
}
if [ "$#" -lt 2 ] || [ "$1" != -- ]; then
  usage
fi
shift

say() { printf 'test-postgres: %s\n' "$*" >&2; }
die() {
  say "$*"
  exit 1
}

for tool in docker python3 setsid; do
  command -v "$tool" >/dev/null || die "$tool is required"
done

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly root
readonly workflow=.github/workflows/ci-job-envoy-go-race-api.yaml
readonly job=envoy-go-race-api-legs
readonly settings_script=.github/scripts/postgres-service-settings.sh
readonly health_seconds=180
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
readonly name owner

# The reaper owns the Docker start as well as removal: it waits for an in-flight start before it
# searches for this invocation's random label, and its last line reports that cleanup. It runs in
# another session, so group signals cannot interrupt its Docker clients. Closing the pipe,
# including on SIGKILL, requests cleanup.
#
# cleanup then reads the reaper's output to its end, which also waits for a start in flight when
# the reaper has died, since that start holds the pipe too. It looks the label up again itself,
# with its Docker clients in a session of their own as well, and removes what the reaper left.

# Whether no container carries this run's label within ten seconds: the daemon refuses a removal
# while another one, such as a dead reaper's, is still in flight.
# shellcheck disable=SC2329 # cleanup, run by the EXIT trap, calls it
label_cleared() {
  local attempt left
  for ((attempt = 0; attempt < 20; attempt++)); do
    left=$(setsid -w docker ps -aq --filter "label=$owner") || return 1
    [ -n "$left" ] || return 0
    sleep 0.5
  done
  return 1
}
# shellcheck disable=SC2329 # cleanup runs through the EXIT trap below
cleanup() {
  local result=$? report="" ids="" problem=""
  # Neither a signal nor an error output nobody reads can stop the cleanup below.
  trap '' HUP INT TERM PIPE
  if [ -n "${reaper_in:-}" ]; then
    exec {reaper_in}>&-
    report=$(cat <&"$reaper_out") || true
    if ! ids=$(setsid -w docker ps -aq --filter "label=$owner"); then
      problem="cannot list $owner"
    elif [ -n "$ids" ]; then
      # Docker IDs cannot contain whitespace.
      # shellcheck disable=SC2086
      if ! setsid -w docker rm -f -v $ids >/dev/null && ! label_cleared; then
        problem="could not remove $name"
      fi
    fi
    if [ "${report##*$'\n'}" != "reaped 0" ]; then
      say "the Docker reaper did not complete its cleanup; the launcher looked up $owner itself" || true
      [ "$result" -ne 0 ] || result=1
    fi
    if [ -n "$problem" ]; then
      say "$problem; inspect with: docker ps -a --filter label=$owner" || true
      [ "$result" -ne 0 ] || result=1
    fi
  fi
  exit "$result"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'trap "" PIPE; say "interrupted; waiting for Docker startup and cleanup" || true; exit 130' INT
trap 'exit 143' TERM

not_started() {
  say "$name did not come up: $1; its last log lines:"
  docker logs --tail 40 "$name" >&2 2>&1 || true
  exit 1
}

say "starting $name: $image, the postgres service of $workflow (job $job), with $line"
coproc REAPER {
  exec setsid python3 -c '
import os
import subprocess
import sys

name, owner, *args = sys.argv[1:]


def tell(line):
    try:
        print(line, flush=True)
    except BrokenPipeError:
        os.dup2(os.open(os.devnull, os.O_WRONLY), sys.stdout.fileno())


# An error output nobody reads drops these messages; the reaper still reaches its report.
def note(line):
    try:
        print(line, file=sys.stderr, flush=True)
    except OSError:
        os.dup2(os.open(os.devnull, os.O_WRONLY), sys.stderr.fileno())


def reaped(code):
    tell(f"reaped {code}")
    sys.exit(code)


start_pipe = os.dup(sys.stdout.fileno())
status = subprocess.run(["docker", "run", "-d", "--name", name, "--label", owner, *args],
                        stdout=subprocess.DEVNULL, pass_fds=(start_pipe,)).returncode
os.close(start_pipe)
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
' "$name" "$owner" --cpus "$cpu_limit" --memory "$memory_limit" "${env_flags[@]}" -p 127.0.0.1::5432 \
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
IFS= read -r -u "$reaper_out" run_status || die "the Docker reaper ended before reporting the start"
[[ $run_status =~ ^[0-9]+$ ]] || die "the Docker reaper returned invalid status: $run_status"
[ "$run_status" -eq 0 ] || exit "$run_status"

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
exit "$status"

#!/usr/bin/env bash
# packages/envoy/scripts/test-postgres.sh
#
# Runs one command against a PostgreSQL of its own, started as CI starts the `services:` Postgres
# of internal/dispatch/api's tests, and removes that server when the command ends:
#
#   packages/envoy/scripts/test-postgres.sh -- <command> [<argument>...]
#
# From packages/envoy, for one test of the API:
#
#   scripts/test-postgres.sh -- go test ./internal/dispatch/api -run '^TestName$' -count=1
#
# The service is the one that job envoy-go-race-api-legs of
# .github/workflows/ci-job-envoy-go-race-api.yaml declares, and each part of the launch is read
# from where CI reads it, so a change there reaches this script with no edit of its own:
#   - the image, pinned by digest, and the service's `env:` and `options:` (its 1 GiB /dev/shm and
#     its health check), from that job's `services: postgres`, read from the parsed YAML;
#   - the server's settings, from .github/scripts/postgres-service-settings.sh --command, the one
#     list every CI Postgres service's `command:` is held to;
#   - DISPATCH_TEST_DATABASE_URL and BROKER_TEST_DATABASE_URL, from that job's `env:`, each with
#     the service's published localhost:5432 replaced by 127.0.0.1 and the port this run publishes.
# As that service has none, the container has no CPU or memory limit and no tmpfs: a server that
# differs from CI's can fail a test that CI passes
# (docs/testing/the-server-dispatch_test_database_url-names.md gives the measured cases).
#
# Each run starts a container of its own, test-postgres-<16 hex digits>, publishes its port on
# 127.0.0.1 at a free port that docker picks, and waits for the service's health check, the probe
# over TCP that CI's runner waits for before a job's first step. Then it runs CI's read-back step,
# postgres-service-settings.sh <container> postgres, which fails unless each setting and the
# /dev/shm size is the one CI's list asks for. Only then does it run the command, with the two
# variables exported. The command's exit status is this script's.
#
# On every exit (the command's end, a failed step before it, or INT, TERM or HUP) the EXIT trap
# removes the container by its exact name, with its anonymous data volume (docker rm -f -v), and
# says so; a removal that fails is printed with the command that removes it. bash runs a trap once
# its foreground command returns, so a signal sent to this script alone takes effect when the
# command ends; Ctrl-C and a closed terminal signal the whole process group, the command too. A
# SIGKILL leaves the container: `docker ps -a --filter name=test-postgres-` lists what such runs
# left.
#
# Its own lines go to stderr, so the command's stdout is the command's alone. It needs docker and
# python3 with PyYAML. Its test is test-postgres.test.sh (a fake docker).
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

for tool in docker python3; do
  command -v "$tool" >/dev/null || die "$tool is required"
done

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly root
readonly workflow=.github/workflows/ci-job-envoy-go-race-api.yaml
readonly job=envoy-go-race-api-legs
readonly settings_script=.github/scripts/postgres-service-settings.sh
# The longest wait for a healthy service. Docker calls the service unhealthy after its health
# check's start period and five failed probes 10 s apart, 110 s with CI's options; this bound ends
# a wait on a container whose health never moves at all.
readonly health_seconds=180

# The service and the job's environment, one field a line: `image=<reference>`, `env=<name>=<value>`
# for each entry of the service's env:, `option=<word>` for each word of its options: (split as a
# shell splits them, as CI's runner hands them to docker create), then
# `DISPATCH_TEST_DATABASE_URL=<url>` and `BROKER_TEST_DATABASE_URL=<url>` from the job's env:.
fields="$(
  python3 - "$root/$workflow" "$job" <<'PY'
import re
import shlex
import sys

import yaml

path, job_id = sys.argv[1:3]


def refuse(message):
    sys.exit(f"test-postgres: {path}: {message}")


def text(value, where):
    if isinstance(value, bool) or not isinstance(value, (str, int, float)):
        refuse(f"{where} is not a string: {value!r}")
    value = str(value)
    if "${{" in value:
        refuse(f"{where} is an expression, which only CI's runner evaluates: {value}")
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
service = (job.get("services") or {}).get("postgres")
if not isinstance(service, dict):
    refuse(f"job {job_id} declares no services: postgres")
where = f"job {job_id}'s services.postgres"
print("image=" + text(service.get("image"), f"{where}.image"))
env = service.get("env") or {}
if not isinstance(env, dict):
    refuse(f"{where}.env is not a mapping")
for name, value in env.items():
    if not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", str(name)):
        refuse(f"{where}.env names {name!r}, not a variable")
    print(f"env={name}={text(value, f'{where}.env.{name}')}")
for word in shlex.split(text(service.get("options", ""), f"{where}.options")):
    print("option=" + word)
job_env = job.get("env") or {}
for name in ("DISPATCH_TEST_DATABASE_URL", "BROKER_TEST_DATABASE_URL"):
    if name not in job_env:
        refuse(f"job {job_id}'s env: sets no {name}")
    print(f"{name}={text(job_env[name], f'job {job_id} env.{name}')}")
PY
)"

image=""
service_env=()
env_flags=()
options=()
dispatch_url=""
broker_url=""
while IFS= read -r field; do
  case $field in
    image=*) image=${field#image=} ;;
    env=*)
      entry=${field#env=}
      service_env+=("$entry")
      env_flags+=(-e "${entry%%=*}")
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
# Each URL names the service where its ports: publishes it, localhost:5432, which this run points
# at its own port.
for variable in DISPATCH_TEST_DATABASE_URL BROKER_TEST_DATABASE_URL; do
  if [ "$variable" = DISPATCH_TEST_DATABASE_URL ]; then url=$dispatch_url; else url=$broker_url; fi
  if [[ $url != postgres://*@localhost:5432/* ]]; then
    die "$workflow: job $job's $variable is '$url', which does not name the service at localhost:5432, so this script cannot point it at its own server"
  fi
done

line="$(bash "$root/$settings_script" --command)"
if ! [[ $line =~ ^postgres( -c [A-Za-z_][A-Za-z0-9_.]*=[^[:space:]]+)+$ ]]; then
  die "$settings_script --command printed '$line', not postgres and its -c <name>=<value> settings"
fi
read -ra server_command <<<"$line"

name="test-postgres-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
readonly name

# Removes the container whatever came before: `docker rm -f` prints the name of a container it
# removed, nothing where none was made (a docker run that failed before docker create), and fails
# only where it could not remove one, which this reports with the command that removes it; the
# script's exit status stays the command's. It ignores the three signals first, so a second Ctrl-C
# cannot cut the removal short; docker rm inherits that, being a child.
# shellcheck disable=SC2329 # cleanup runs through the EXIT trap below
cleanup() {
  local removed
  trap '' HUP INT TERM
  if removed="$(docker rm -f -v "$name" 2>&1)"; then
    if [ -n "$removed" ]; then
      say "removed $name and its data volume"
    fi
  else
    say "could not remove $name ($removed); remove it with: docker rm -f -v $name"
  fi
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# not_started <reason>: the server did not come up; prints its last log lines, then fails.
not_started() {
  say "$name did not come up: $1; its last log lines:"
  docker logs --tail 40 "$name" >&2 2>&1 || true
  exit 1
}

say "starting $name: $image, the postgres service of $workflow (job $job), with $line"
env "${service_env[@]}" docker run -d --name "$name" "${env_flags[@]}" -p 127.0.0.1::5432 \
  "${options[@]}" "$image" "${server_command[@]}" >/dev/null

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
"$@" || status=$?
exit "$status"

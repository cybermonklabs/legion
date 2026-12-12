#!/usr/bin/env bash
# packages/envoy/scripts/test-postgres.test.sh
#
# Proves test-postgres.sh without Docker. A fake `docker` on PATH plays the one container the
# script starts: it answers the health check and the port, answers CI's read-back from the server
# settings the script started it with, and records every call, so each case asserts what the script
# ran, what the command saw and what the script exited with:
#   - the docker run is exactly the API race job's postgres service of
#     .github/workflows/ci-job-envoy-go-race-api.yaml (its image, env: and options:, as the parsed
#     YAML gives them) with the server's settings from .github/scripts/postgres-service-settings.sh
#     --command, and nothing else: no CPU or memory limit, no tmpfs. A copy of the tree whose two
#     files say otherwise (another digest, another password, a parameter on both URLs,
#     --health-retries 7, max_connections=400) launches what the copy says, so the values come from
#     those two files and not from a copy inside the script. An image that the workflow names by
#     tag is refused before docker runs;
#   - CI's read-back runs before the command, and a server that answers another value than the list
#     asks for stops the run before the command;
#   - the command gets DISPATCH_TEST_DATABASE_URL and BROKER_TEST_DATABASE_URL as the job's env:
#     sets them, on 127.0.0.1 and the published port, and its exit status is the script's;
#   - the container is removed by its exact name with its volume (rm -f -v): after the command,
#     after a failed start, an unhealthy or stopped server or a refused read-back, and after INT,
#     TERM or HUP during the command. A removal that fails is reported with the command that
#     removes it, and the command's status stays the script's; a docker run that made no container
#     reports no removal;
#   - a call without `--` and a command is refused before docker runs.
set -euo pipefail

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly script="${project_root}/packages/envoy/scripts/test-postgres.sh"
readonly settings="${project_root}/.github/scripts/postgres-service-settings.sh"
readonly workflow="${project_root}/.github/workflows/ci-job-envoy-go-race-api.yaml"
temporary_dir="$(mktemp -d)"
readonly temporary_dir
trap 'rm -rf "$temporary_dir"' EXIT
mkdir -p "${temporary_dir}/bin"

# The fake docker. `run` records its arguments one a line in $FAKE_STATE/run and the
# POSTGRES_PASSWORD of its environment in $FAKE_STATE/password, and makes the container
# ($FAKE_STATE/exists) unless FAKE_RUN_CREATES=no; with FAKE_RUN_STATUS it then fails with that
# status, as a start that fails after docker create does. `rm -f` removes the container and prints
# its name, prints nothing where there is none, as docker does, and fails with FAKE_RM_STATUS. The
# health check reports FAKE_HEALTH (default `running healthy`). The read-back's `show` of a setting
# answers the value of the `-c` the container was started with, or FAKE_SHOW's value where
# FAKE_SHOW (<name>=<value>) names it.
cat >"${temporary_dir}/bin/docker" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"${FAKE_CALLS:?}"
state=${FAKE_STATE:?}
case $1 in
  run)
    printf '%s\n' "$@" >"$state/run"
    printf '%s\n' "${POSTGRES_PASSWORD-unset}" >"$state/password"
    [ "${FAKE_RUN_CREATES:-yes}" = no ] || : >"$state/exists"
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
  logs) echo "fake server: its last log line" ;;
  rm)
    if [ -n "${FAKE_RM_STATUS:-}" ]; then
      echo "Error response from daemon: the fake removal failed" >&2
      exit "$FAKE_RM_STATUS"
    fi
    if [ -e "$state/exists" ]; then
      rm -f "$state/exists"
      printf '%s\n' "${*: -1}"
    fi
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

# The command each case runs: it marks its run among the docker calls and writes the two variables
# it was given to $SEEN.
# shellcheck disable=SC2016 # expanded by the command's own bash
readonly record='echo "command ran" >>"$FAKE_CALLS"; printf "%s\n%s\n" "$DISPATCH_TEST_DATABASE_URL" "$BROKER_TEST_DATABASE_URL" >"$SEEN"'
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
  env PATH="${temporary_dir}/bin:${PATH}" FAKE_CALLS="$calls" FAKE_STATE="$state" SEEN="$seen" \
    "${assignments[@]}" "${default_signals[@]}" bash "$launcher" -- "$@" >"$out" 2>"$err" || status=$?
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

# ci_service <workflow>: what the postgres service of job envoy-go-race-api-legs in <workflow>
# gives, read from the parsed YAML, one a line: `image=<reference>`, `env=<name>=<value>` for each
# entry of its env:, `option=<word>` for each word of its options:, then
# `DISPATCH_TEST_DATABASE_URL=<url>` and `BROKER_TEST_DATABASE_URL=<url>` from the job's env:.
ci_service() {
  python3 - "$1" <<'PY'
import shlex
import sys

import yaml

with open(sys.argv[1], encoding="utf-8") as handle:
    job = yaml.safe_load(handle)["jobs"]["envoy-go-race-api-legs"]
service = job["services"]["postgres"]
print("image=" + service["image"])
for name, value in (service.get("env") or {}).items():
    print(f"env={name}={value}")
for word in shlex.split(service.get("options", "")):
    print("option=" + word)
for name in ("DISPATCH_TEST_DATABASE_URL", "BROKER_TEST_DATABASE_URL"):
    print(f"{name}={job['env'][name]}")
PY
}
# field_of <service lines> <key>: the value of the first line `<key>=<value>`.
field_of() { sed -n "s/^$2=//p" <<<"$1" | head -n 1; }
# want_run <service lines> <name> <server word...>: the docker run, one argument a line, that
# starts container <name> as the service lines say, with those server words: the name, each env:
# entry by name alone (its value goes in docker's environment), the port, the options, the image,
# the server's command line, and nothing else.
want_run() {
  local service=$1 name=$2 line entry image=""
  shift 2
  local -a want=(run -d --name "$name") options=()
  while IFS= read -r line; do
    case $line in
      image=*) image=${line#image=} ;;
      env=*)
        entry=${line#env=}
        want+=(-e "${entry%%=*}")
        ;;
      option=*) options+=("${line#option=}") ;;
    esac
  done <<<"$service"
  want+=(-p 127.0.0.1::5432 "${options[@]}" "$image" "$@")
  printf '%s\n' "${want[@]}"
}
# local_url <url>: CI's URL with the service's localhost:5432 replaced by the fake's published port.
local_url() { printf '%s' "${1/@localhost:5432\//@127.0.0.1:54321/}"; }

# What CI's workflow and settings script give.
ci=$(ci_service "$workflow")
read -ra ci_settings <<<"$(bash "$settings" --command)"
ci_image=$(field_of "$ci" image)
ci_password=$(field_of "$ci" env=POSTGRES_PASSWORD)
want_seen="$(local_url "$(field_of "$ci" DISPATCH_TEST_DATABASE_URL)")"$'\n'"$(local_url "$(field_of "$ci" BROKER_TEST_DATABASE_URL)")"
if [ -z "$ci_image" ] || [ -z "$ci_password" ] || [ "${#ci_settings[@]}" -lt 3 ] || [[ $want_seen != *127.0.0.1:54321* ]]; then
  printf 'FAIL: %s and %s gave no service to compare with: %s / %s\n' "$workflow" "$settings" "$ci" "${ci_settings[*]}"
  exit 1
fi

run_case "$script" -- bash -c "$record"
first_name=$(started_name)
read_back_at=$(call_starting "exec $first_name psql -U postgres ")
if [ "$status" -ne 0 ] || [ "$(cat "$state/run")" != "$(want_run "$ci" "$first_name" "${ci_settings[@]}")" ] \
  || ! grep -qxF -- --shm-size=1g "$state/run" || [ "$(after_flag --health-cmd)" != "pg_isready -h 127.0.0.1 -U postgres" ] \
  || [ "$(cat "$state/password")" != "$ci_password" ] || [[ ! $first_name =~ ^test-postgres-[0-9a-f]{16}$ ]] \
  || [ "$(cat "$seen" 2>/dev/null)" != "$want_seen" ] || [ -z "$read_back_at" ] \
  || [ "$read_back_at" -ge "$(call_at "command ran")" ] || ! removed_after_command \
  || ! grep -qF "postgres: $first_name: fsync=off" "$err" || ! grep -qxF "test-postgres: removed $first_name and its data volume" "$err" \
  || [ -s "$out" ]; then
  fail "CI's service exactly (image, env, options, settings; no limit): launched, read back, the command run with both URLs, the container removed after it"
else
  pass "CI's service exactly (image, env, options, settings; no limit): launched, read back, the command run with both URLs, the container removed after it"
fi

# A copy of the tree whose workflow and settings script say otherwise.
tree="${temporary_dir}/tree"
mkdir -p "$tree/packages/envoy/scripts" "$tree/.github/scripts" "$tree/.github/workflows"
cp "$script" "$tree/packages/envoy/scripts/test-postgres.sh"
cp "$settings" "$tree/.github/scripts/postgres-service-settings.sh"
cp "$workflow" "$tree/.github/workflows/ci-job-envoy-go-race-api.yaml"
readonly tree_workflow="$tree/.github/workflows/ci-job-envoy-go-race-api.yaml"
fixture_image="${ci_image%@*}@sha256:$(printf '0123456789abcdef%.0s' 1 2 3 4)"
readonly fixture_image
sed -i 's/max_connections=[0-9]*/max_connections=400/' "$tree/.github/scripts/postgres-service-settings.sh"
# The URLs take a parameter of their own rather than another password, so no line here writes a
# URL's credentials.
sed -i -e "s|^\( *image: \).*|\1$fixture_image|" -e 's/POSTGRES_PASSWORD: .*/POSTGRES_PASSWORD: fixture/' \
  -e 's/sslmode=disable$/sslmode=disable\&application_name=fixture/' -e 's/--health-retries [0-9]*/--health-retries 7/' "$tree_workflow"
fixture=$(ci_service "$tree_workflow")
read -ra fixture_settings <<<"$(bash "$tree/.github/scripts/postgres-service-settings.sh" --command)"
fixture_seen="$(local_url "$(field_of "$fixture" DISPATCH_TEST_DATABASE_URL)")"$'\n'"$(local_url "$(field_of "$fixture" BROKER_TEST_DATABASE_URL)")"
readonly fixture_seen
if [[ " ${fixture_settings[*]} " != *" max_connections=400 "* ]] || [ "$(field_of "$fixture" image)" != "$fixture_image" ] \
  || [ "$(field_of "$fixture" env=POSTGRES_PASSWORD)" != fixture ] || [[ $fixture != *$'option=--health-retries\noption=7'* ]] \
  || [ "$(grep -c '@127.0.0.1:54321/.*&application_name=fixture$' <<<"$fixture_seen")" -ne 2 ]; then
  printf 'FAIL: the copy of the tree did not take its edits: %s / %s\n' "$fixture" "${fixture_settings[*]}"
  exit 1
fi
run_case "$tree/packages/envoy/scripts/test-postgres.sh" -- bash -c "$record"
if [ "$status" -ne 0 ] || [ "$(cat "$state/run")" != "$(want_run "$fixture" "$(started_name)" "${fixture_settings[@]}")" ] \
  || [ "$(after_flag --health-retries)" != 7 ] || grep -qxF max_connections=1030 "$state/run" \
  || [ "$(cat "$state/password")" != fixture ] || [ "$(cat "$seen" 2>/dev/null)" != "$fixture_seen" ] \
  || ! grep -qF "max_connections=400" "$err" || ! removed_after_command; then
  fail "a tree whose workflow and settings list say otherwise: launched with that digest, password, --health-retries 7 and max_connections=400"
else
  pass "a tree whose workflow and settings list say otherwise: launched with that digest, password, --health-retries 7 and max_connections=400"
fi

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

run_case "$script" FAKE_RUN_STATUS=125 -- bash -c "$record"
if [ "$status" -ne 125 ] || [ -n "$(call_at "command ran")" ] || ! removed; then
  fail "a docker run that fails after it made the container: its status, the container removed"
else
  pass "a docker run that fails after it made the container: its status, the container removed"
fi

run_case "$script" FAKE_RUN_STATUS=125 FAKE_RUN_CREATES=no -- bash -c "$record"
if [ "$status" -ne 125 ] || [ -n "$(call_at "command ran")" ] || [ -z "$(call_at "rm -f -v $(started_name)")" ] \
  || grep -qF "test-postgres: removed" "$err" || grep -qF "could not remove" "$err"; then
  fail "a docker run that made no container: its status, a removal by name that reports nothing"
else
  pass "a docker run that made no container: its status, a removal by name that reports nothing"
fi

run_case "$script" FAKE_RM_STATUS=1 -- bash -c "$record"
name=$(started_name)
if [ "$status" -ne 0 ] || [ -z "$(call_at "command ran")" ] || [ -z "$(call_at "rm -f -v $name")" ] \
  || ! grep -qF "test-postgres: could not remove $name" "$err" || ! grep -qF "remove it with: docker rm -f -v $name" "$err"; then
  fail "a removal that fails: reported with the command that removes the container, the command's status kept"
else
  pass "a removal that fails: reported with the command that removes the container, the command's status kept"
fi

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

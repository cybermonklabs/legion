#!/usr/bin/env bash
set -euo pipefail

repository=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
script=$repository/scripts/e2e/host-records-pod-kind.sh
lib=$repository/scripts/e2e/lib/kind-sandbox.sh
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/host-records-pod-kind-test.XXXXXXXX")
hung=()
finish_test() {
  local p comm
  for p in "${hung[@]}"; do
    comm=$(cat "/proc/$p/comm" 2>/dev/null) || continue
    [ "$comm" != sleep ] || kill -KILL "$p" 2>/dev/null || true
  done
  rm -rf -- "$work"
}
trap finish_test EXIT
# shellcheck source=bazel/sh/test-lib.sh
source "$repository/bazel/sh/test-lib.sh"

head=0123456789abcdef0123456789abcdef01234567
other=89abcdef0123456789abcdef0123456789abcdef
image_id=sha256:1ac8204f475c5a2bbb22a0a96e7081bff3ddd0c850d94100cf2ec0d9229a71fb
digest_image=ghcr.io/cybermonklabs/legion-worker@sha256:0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0
claude_pin=2.1.355
omp_build=18.18.6-sami.20261229-194819
real_timeout=$(command -v timeout)
bin=$work/bin
mkdir -p "$bin"

cat >"$bin/docker" <<'SH'
#!/bin/sh
set -eu
fx=$FIXTURE
printf '%s|%s\n' "${BOUNDED_LIMIT:--}" "$*" >>"$fx/docker.log"
mode() { if [ -e "$fx/fault.$1" ]; then cat "$fx/fault.$1"; fi; }
apply() {
  case $(mode "$1") in
    fail) exit 1 ;;
    keep) exit 0 ;;
    hang) printf '%s\n' "$$" >>"$fx/hung.pids"; exec sleep 60 ;;
    hang-hard) printf '%s\n' "$$" >>"$fx/hung.pids"; trap '' TERM; exec sleep 60 ;;
    hang-once) rm -f "$fx/fault.$1"; printf '%s\n' "$$" >>"$fx/hung.pids"; exec sleep 60 ;;
  esac
}
option() {
  want=$1
  shift
  while [ $# -gt 1 ]; do
    if [ "$1" = "$want" ]; then printf '%s\n' "$2"; return; fi
    shift
  done
}
case $1 in
  pull) apply pull ;;
  image) apply image-inspect; cat "$fx/inspect.json" ;;
  run)
    entry=$(option --entrypoint "$@")
    if [ "$2" = -d ]; then key=pg; elif [ -n "$entry" ]; then key=read; else echo "unexpected container: $*" >&2; exit 99; fi
    name=$(option --name "$@")
    name=${name:-unnamed-$key}
    envfile=$(option --env-file "$@")
    if [ -n "$envfile" ]; then printf '%s %s\n' "$(stat -c %a "$envfile")" "$name" >>"$fx/envfiles.log"; fi
    : >"$fx/containers/$name"
    apply "$key"
    if [ "$key" = pg ]; then echo 5e1f0c0ffee5e1f0c0ffee5e1f0c0ffee5e1f0c0ffee5e1f0c0ffee5e1f0c0f; exit 0; fi
    for last in "$@"; do :; done
    case $entry in
      /opt/legion/bin/legion) out=version.txt ;;
      /opt/omp/bin/omp) out=omp-version.txt ;;
      cat) out=$(printf '%s' "${last#/opt/legion/}" | tr / -) ;;
      *) echo "unexpected read: $*" >&2; exit 99 ;;
    esac
    rm -f "$fx/containers/$name"
    cat "$fx/reads/$out" ;;
  exec)
    case $3 in
      pg_isready) apply pg_isready ;;
      crictl) apply crictl; cat "$fx/node-image.json" ;;
      *) echo "unexpected exec: $*" >&2; exit 99 ;;
    esac ;;
  inspect)
    apply inspect
    case $3 in
      *'"kind"'*) echo '{"IPAddress":"172.18.0.9","Gateway":"172.18.0.1"}' ;;
      *) echo 'postgres container: {}' ;;
    esac ;;
  network) apply network; echo '[]' ;;
  port) apply port; echo 127.0.0.1:54321 ;;
  logs) apply logs; echo 'postgres log' ;;
  rm)
    apply rm
    for name in "$@"; do :; done
    rm -f "$fx/containers/$name" ;;
  ps)
    apply ps
    filter=$(option --filter "$@")
    name=${filter#name=^/}
    name=${name%\$}
    if [ -e "$fx/containers/$name" ]; then echo "c0ffee-$name"; fi ;;
  *) echo "unexpected docker call: $*" >&2; exit 99 ;;
esac
SH

cat >"$bin/kind" <<'SH'
#!/bin/sh
set -eu
fx=$FIXTURE
printf '%s|%s\n' "${BOUNDED_LIMIT:--}" "$*" >>"$fx/kind.log"
case "$1 $2" in
  'get clusters')
    [ ! -e "$fx/fault.kind-get" ] || exit 1
    if [ -e "$fx/fault.kind-relist" ] && grep -q '|delete cluster ' "$fx/kind.log"; then
      relist=$(cat "$fx/fault.kind-relist")
      rm -f "$fx/fault.kind-relist"
      case $relist in
        hang) printf '%s\n' "$$" >>"$fx/hung.pids"; exec sleep 60 ;;
        *) echo 'kind stand-in: the listing after the delete fails' >&2; exit 1 ;;
      esac
    fi
    found=
    for cluster in "$fx"/clusters/*; do
      [ -e "$cluster" ] || continue
      echo "${cluster##*/}"
      found=1
    done
    [ -n "$found" ] || echo 'No kind clusters found.' >&2 ;;
  'delete cluster')
    if [ -e "$fx/fault.kind-delete" ] && [ "$(cat "$fx/fault.kind-delete")" = keep ]; then exit 0; fi
    if [ -e "$fx/fault.kind-delete" ] && [ "$(cat "$fx/fault.kind-delete")" = after-removal ]; then rm -f "$fx/clusters/$4"; fi
    if [ -e "$fx/fault.kind-delete" ]; then printf '%s\n' "$$" >>"$fx/hung.pids"; exec sleep 60; fi
    rm -f "$fx/clusters/$4" ;;
  'load docker-image')
    if [ -e "$fx/fault.kind-load" ]; then printf '%s\n' "$$" >>"$fx/hung.pids"; exec sleep 60; fi ;;
  *) echo "unexpected kind call: $*" >&2; exit 99 ;;
esac
SH

cat >"$bin/kubectl" <<'SH'
#!/bin/sh
printf '%s|%s\n' "${BOUNDED_LIMIT:--}" "$*" >>"$FIXTURE/kubectl.log"
if [ -e "$FIXTURE/fault.kubectl" ]; then printf '%s\n' "$$" >>"$FIXTURE/hung.pids"; exec sleep 60; fi
case " $* " in *' get pods '*) echo '{"items":[]}' ;; *) echo 'kubectl output' ;; esac
SH

cat >"$bin/bun" <<'SH'
#!/bin/sh
set -eu
if [ "${HOST_RECORDS_VALIDATE_ONLY:-}" = 1 ]; then
  host=
  previous=
  for arg in "$@"; do
    if [ "$previous" = --host ]; then host=$arg; fi
    previous=$arg
  done
  case $host in
    pi) echo '{"schedules":[{"host":"pi"}]}' ;;
    claude) echo '{"schedules":[{"host":"claude"}]}' ;;
    *) echo '{"schedules":[{"host":"claude"},{"host":"pi"}]}' ;;
  esac
  exit 0
fi
if [ -e "$FIXTURE/fault.relay" ]; then printf '%s\n' "$$" >>"$FIXTURE/relay.pids"; fi
printf '%s\n' "$LEGION_TEST_PG_DSN" >"$FIXTURE/relay.dsn"
if [ -e "$FIXTURE/fault.relay" ]; then exec sleep 60; fi
SH

cat >"$bin/git" <<'SH'
#!/bin/sh
echo "$FIXTURE_HEAD"
SH

printf '#!%s\n' "$BASH" >"$bin/timeout"
cat >>"$bin/timeout" <<'SH'
set -eu
foreground=
if [ "${3:-}" = --foreground ]; then
  foreground=--foreground
  kill_flag=$1 kill_after=$2
  shift 3
  set -- "$kill_flag" "$kill_after" "$@"
fi
if [ "$#" -lt 5 ] || [ "$1" != -k ] || [ "$2" != 10 ] || [ "$3" != --verbose ]; then
  echo "timeout stand-in: want -k 10 [--foreground] --verbose [--] LIMIT COMMAND, got: $*" >&2
  exit 125
fi
shift 3
ends=none
if [ "$1" = -- ]; then
  ends=--
  shift
fi
if [ "$#" -lt 2 ]; then
  echo "timeout stand-in: want a LIMIT and a COMMAND after the options, got: $*" >&2
  exit 125
fi
asked=$1
shift
call=$*
call=${call//$'\n'/ }
now=${EPOCHREALTIME//[!0-9]/}
printf '%s|%s\n' "$asked" "$call" >>"$FIXTURE/timeout.log"
printf '%s|%s|%s\n' "${now:0:13}" "$asked" "$call" >>"$FIXTURE/started.log"
printf '%s|%s|%s\n' "${foreground:-none}" "$ends" "$1" >>"$FIXTURE/foreground.log"
limit=$asked
if [ "$limit" -gt "$FIXTURE_SHORT" ]; then limit=$FIXTURE_SHORT; fi
export BOUNDED_LIMIT=$asked
exec "$REAL_TIMEOUT" -k 1 $foreground --verbose "$limit" "$@"
SH

for tool in go npm psql curl python3 socat setsid sha256sum sha512sum tar zstd; do
  printf '#!/bin/sh\nexit 0\n' >"$bin/$tool"
done
chmod +x "$bin"/*

lockfile() {
  printf '{"packages":{"":{"dependencies":{"@anthropic-ai/claude-code":"%s"}},"node_modules/@anthropic-ai/claude-code":{"version":"%s"}}}\n' "$1" "$2"
}

setup() {
  fx=$work/$1
  mkdir -p "$fx/containers" "$fx/clusters" "$fx/reads" "$fx/tmp" "$fx/repo/scripts/e2e/lib"
  cp "$script" "$fx/repo/scripts/e2e/host-records-pod-kind.sh"
  mkdir -p "$fx/repo/bazel/images"
  cp "$repository/bazel/images/images.MODULE.bazel" "$fx/repo/bazel/images/"
  cp "$repository/scripts/e2e/lib/postgres-image.sh" "$fx/repo/scripts/e2e/lib/"
  {
    cat "$lib"
    printf '%s\n' \
      'kind_sandbox_install_kind() { kind_bin=$(command -v kind); }' \
      'kind_sandbox_create() { kind_cluster=$1 kind_context=kind-$1 kind_kubeconfig=$2/kubeconfig kind_node=$1-control-plane; : >"$FIXTURE/clusters/$1"; }' \
      'kind_sandbox_install_agent_sandbox() { :; }' \
      'kind_sandbox_install_gvisor() { :; }' \
      'kind_sandbox_load_image() { :; }'
  } >"$fx/repo/scripts/e2e/lib/kind-sandbox.sh"
  printf '%s\n' "$claude_pin" >"$fx/repo/.claude-code-pin"
  printf 'github:cybermonklabs/oh-my-pi@%s\n' "$omp_build" >"$fx/repo/.omp-pin"
  printf '[{"Id":"%s","Config":{"Labels":{"org.opencontainers.image.revision":"%s","dev.legion.omp-version":"%s"}}}]\n' \
    "$image_id" "$head" "$omp_build" >"$fx/inspect.json"
  printf '{"status":{"id":"%s","repoDigests":[]},"info":{"imageSpec":{}}}\n' "$image_id" >"$fx/node-image.json"
  printf 'legion 1.2.3 commit %s\n' "$head" >"$fx/reads/version.txt"
  printf '{"dependencies":{"@anthropic-ai/claude-code":"%s"}}\n' "$claude_pin" >"$fx/reads/claude-code-package.json"
  lockfile "$claude_pin" "$claude_pin" >"$fx/reads/claude-code-package-lock.json"
  printf '%s\n' "$head" >"$fx/reads/claude-envoy-dist-build-commit"
  printf '%s\n' "$head" >"$fx/reads/pi-envoy-dist-build-commit"
  printf 'omp/%s\n' "$omp_build" >"$fx/reads/omp-version.txt"
  short=30
  image_env=(LEGION_E2E_LOCAL_IMAGE="host-records-worker:$head")
  extra_env=()
}

start() {
  set -m
  env -u LEGION_E2E_IMAGE -u LEGION_E2E_LOCAL_IMAGE -u HOST_RECORDS_VALIDATE_ONLY -u HOST_RECORDS_PREFLIGHT_ONLY \
    FIXTURE="$fx" FIXTURE_HEAD="$head" FIXTURE_SHORT="$short" REAL_TIMEOUT="$real_timeout" \
    PATH="$bin:$PATH" TMPDIR="$fx/tmp" "${image_env[@]}" "${extra_env[@]}" \
    bash "$fx/repo/scripts/e2e/host-records-pod-kind.sh" "$@" --case conformance --evidence-dir "$fx/evidence" \
    >"$fx/out" 2>"$fx/err" &
  pid=$!
  set +m
}

finish() {
  local tenths=0 p f
  while kill -0 "$pid" 2>/dev/null; do
    if [ "$tenths" -ge 450 ]; then
      kill -KILL -- "-$pid" 2>/dev/null || true
      break
    fi
    sleep 0.1
    tenths=$((tenths + 1))
  done
  ended_ms=$(date +%s%3N)
  status=0
  wait "$pid" || status=$?
  [ "$tenths" -lt 450 ] || status=unfinished
  for f in "$fx/hung.pids" "$fx/relay.pids"; do
    if [ -e "$f" ]; then
      while read -r p; do hung+=("$p"); done <"$f"
    fi
  done
}

run_case() {
  start "$@"
  finish
}

wait_for() {
  local tenths=0
  until [ -e "$1" ]; do
    [ "$tenths" -lt 300 ] || return 1
    sleep 0.1
    tenths=$((tenths + 1))
  done
}

lines() { if [ -e "$1" ]; then grep -c -- "$2" "$1" || true; else echo 0; fi; }

every_docker_call_bounded() {
  local total unbounded
  total=$(lines "$fx/docker.log" '.')
  unbounded=$(lines "$fx/docker.log" '^-|')
  if [ "$total" -eq 0 ]; then echo "UNKNOWN: no docker call was logged in $fx/docker.log" >&2; echo false; return; fi
  is "$unbounded" 0
}

pg_name() { sed -n 's/^[^|]*|run -d --name \([^ ]*\) .*/\1/p' "$fx/docker.log"; }

empty_dir() { [ -z "$(ls -A "$1")" ] && echo true || echo false; }

no_work_dir() { if compgen -G "$fx/tmp/host-records-kind.*" >/dev/null; then echo false; else echo true; fi; }

no_capture_file() { if compgen -G "$fx/tmp/kind-sandbox-capture.*" >/dev/null; then echo false; else echo true; fi; }

reads_made() { lines "$fx/docker.log" '|run --rm --name host-records-read-'; }

stopped() {
  local p alive
  if [ ! -s "$1" ]; then
    echo "UNKNOWN: no process was recorded in $1" >&2
    echo false
    return
  fi
  for _ in $(seq 30); do
    alive=
    while read -r p; do if kill -0 "$p" 2>/dev/null; then alive=$p; fi; done <"$1"
    if [ -z "$alive" ]; then echo true; return; fi
    sleep 0.1
  done
  echo false
}

running() {
  local p state
  live=0 recorded=0 ran_file=$1
  if [ -s "$1" ]; then
    while read -r p; do
      recorded=$((recorded + 1))
      { read -r state <"/proc/$p/stat"; } 2>/dev/null || continue
      state=${state##*) }
      [ "${state%% *}" = Z ] || live=$((live + 1))
    done <"$1"
  fi
}

ran_at_stop() {
  if [ "$recorded" -eq 0 ]; then echo "UNKNOWN: no process was recorded in $ran_file before the stop"; fi
  check "$1 ($live of the $recorded processes it recorded alive, want all and 1 or more)" \
    "$([ "$recorded" -gt 0 ] && [ "$live" -eq "$recorded" ] && echo true || echo false)"
}

await_call() {
  local tenths=0
  until { [ "$(lines "$fx/docker.log" "$1")" -gt 0 ] && [ -s "$fx/hung.pids" ]; } || [ "$tenths" -ge 300 ]; do
    sleep 0.1
    tenths=$((tenths + 1))
  done
  sleep 0.5
  sent_ms=$(date +%s%3N)
  running "$fx/hung.pids"
}

stop_to_cleanup() {
  local what=$1 stop=$2 name=$3 at rest first='' last='' gap longest=0 shown=UNKNOWN
  if [ -n "$stop" ] && [ -s "$fx/started.log" ]; then
    while IFS='|' read -r at rest; do
      [ "$at" -ge "$stop" ] || continue
      if [ -z "$first" ]; then
        first=$((at - stop))
      else
        gap=$((at - last))
        [ "$gap" -le "$longest" ] || longest=$gap
      fi
      last=$at
    done <"$fx/started.log"
  fi
  if [ -z "$first" ]; then
    echo "UNKNOWN: no bounded call started after the $name in $fx/started.log"
  else
    gap=$((ended_ms - last))
    [ "$gap" -le "$longest" ] || longest=$gap
    shown=${longest}ms
  fi
  check "$what: cleanup starts at once, not at the call's deadline (its first bounded call ${first:-UNKNOWN}ms after the $name, want under 5000ms)" \
    "$([ -n "$first" ] && [ "$first" -lt 5000 ] && echo true || echo false)"
  check "$what: cleanup never stops between its steps (its longest wait between bounded calls, or from its last call to the run's end, $shown, want under 5000ms)" \
    "$([ -n "$first" ] && [ "$longest" -lt 5000 ] && echo true || echo false)"
}

cleanup_timing() {
  local what=$1
  ran_at_stop "$what: the call it stops still runs just before the signal"
  check "$what: the call's process is stopped" "$(stopped "$fx/hung.pids")"
  stop_to_cleanup "$what" "$sent_ms" signal
}

preflight_cases() {
  echo "image preflight"
  for selection in "$@"; do
    setup "preflight-$selection"
    extra_env=(HOST_RECORDS_PREFLIGHT_ONLY=1)
    if [ "$selection" = both ]; then run_case; else run_case --host "$selection"; fi
    case $selection in both) want=6 ;; pi) want=3 ;; claude) want=4 ;; esac
    check "$selection: preflight passes" "$(is "$status" 0)"
    check "$selection: $want reads" "$(is "$(reads_made)" "$want")"
    check "$selection: every read is limited, bounded and by image ID" \
      "$(is "$(lines "$fx/docker.log" "^120|run --rm --name host-records-read-[0-9]* --cpus 1 --memory 512m --entrypoint [^ ]* $image_id ")" "$want")"
    check "$selection: preflight.txt names every comparison" "$(is "$(wc -w <<<"$(sed -n 's/^compared=//p' "$fx/evidence/images/preflight.txt")")" "$want")"
    check "$selection: no cluster and no PostgreSQL" "$(is "$(lines "$fx/docker.log" '|run -d ')$(lines "$fx/kind.log" '.')" 00)"
    check "$selection: no read container remains" "$(empty_dir "$fx/containers")"
  done
}

part_preflight_both() { preflight_cases both; }

part_preflight_pi() { preflight_cases pi; }

part_preflight_claude() { preflight_cases claude; }

part_omitted_read() {
  setup omitted-read
  extra_env=(HOST_RECORDS_PREFLIGHT_ONLY=1)
  mutant=$fx/repo/scripts/e2e/host-records-pod-kind.sh
  before=$(wc -l <"$mutant")
  sed -i -e '/^  image_read pi-envoy-dist-build-commit /d' -e '/^  built_from_head pi-envoy-dist-build-commit /d' \
    -e '/^  compared+=(pi-envoy-dist-build-commit)$/d' "$mutant"
  check "omitted read: the mutant drops one read and its comparison" "$(is "$(wc -l <"$mutant")" $((before - 3)))"
  run_case
  check "omitted read: refused" "$(is "$status" 2)"
  check "omitted read: the read count names it" "$(contains "$(<"$fx/err")" 'the image preflight read (version.txt claude-code-package.json')"
}

part_wrong_image() {
  setup wrong-image
  extra_env=(HOST_RECORDS_PREFLIGHT_ONLY=1)
  printf '[{"Id":"%s","Config":{"Labels":{"org.opencontainers.image.revision":"%s","dev.legion.omp-version":"%s"}}}]\n' \
    "$image_id" "$other" "$omp_build" >"$fx/inspect.json"
  run_case
  check "wrong image: refused" "$(is "$status" 2)"
  check "wrong image: by its OCI revision" "$(contains "$(<"$fx/err")" 'OCI source revision does not equal the checkout commit')"
  check "wrong image: no read ran" "$(is "$(reads_made)" 0)"
}

part_lockfile_version() {
  setup lockfile-version
  extra_env=(HOST_RECORDS_PREFLIGHT_ONLY=1)
  lockfile "$claude_pin" 2.1.354 >"$fx/reads/claude-code-package-lock.json"
  run_case --host claude
  check "lockfile of another version: refused" "$(is "$status" 2)"
  check "lockfile of another version: named" "$(contains "$(<"$fx/err")" 'package-lock.json does not install Claude Code')"
}

part_lockfile_invalid() {
  setup lockfile-invalid
  extra_env=(HOST_RECORDS_PREFLIGHT_ONLY=1)
  echo 'not json' >"$fx/reads/claude-code-package-lock.json"
  run_case --host claude
  check "invalid lockfile: refused" "$(is "$status" 2)"
}

part_omp_build() {
  setup omp-build
  extra_env=(HOST_RECORDS_PREFLIGHT_ONLY=1)
  printf '[{"Id":"%s","Config":{"Labels":{"org.opencontainers.image.revision":"%s","dev.legion.omp-version":"%s"}}}]\n' \
    "$image_id" "$head" "${omp_build%%-*}-sami.20261228-000000" >"$fx/inspect.json"
  run_case --host pi
  check "another Oh My Pi build of the release: refused" "$(is "$status" 2)"
  check "another Oh My Pi build of the release: named" "$(contains "$(<"$fx/err")" 'dev.legion.omp-version label')"
  for printed in "${omp_build%%-*}" "${omp_build%%-*}-sami.20261228-000000"; do
    setup "omp-version-$printed"
    extra_env=(HOST_RECORDS_PREFLIGHT_ONLY=1)
    printf 'omp/%s\n' "$printed" >"$fx/reads/omp-version.txt"
    run_case --host pi
    check "an omp that prints omp/$printed: refused" "$(is "$status" 2)"
    check "an omp that prints omp/$printed: named" "$(contains "$(<"$fx/err")" "--version is not omp/$omp_build, the Oh My Pi build .omp-pin pins")"
  done
}

part_read_hang() {
  setup read-hang
  extra_env=(HOST_RECORDS_PREFLIGHT_ONLY=1)
  short=2
  echo hang >"$fx/fault.read"
  run_case --host pi
  check "hung read: fails" "$(is "$status" 1)"
  check "hung read: names its deadline" "$(contains "$(<"$fx/err")" 'did not finish within 120s')"
  check "hung read: its container is removed" "$(empty_dir "$fx/containers")"
}

part_pull_hang() {
  setup pull-hang
  image_env=(LEGION_E2E_IMAGE="$digest_image")
  extra_env=(HOST_RECORDS_PREFLIGHT_ONLY=1)
  short=2
  echo hang >"$fx/fault.pull"
  run_case --host pi
  check "hung pull: fails" "$(is "$status" 1)"
  check "hung pull: bounded at 1800s" "$(is "$(lines "$fx/timeout.log" "^1800|docker pull $digest_image\$")" 1)"
  check "hung pull: names the pull" "$(contains "$(<"$fx/err")" 'pull the candidate image')"
}

part_full() {
  echo "run and cleanup"
  setup full
  run_case --host pi
  pg=$(pg_name)
  check "full run: passes" "$(is "$status" 0)"
  check "full run: PostgreSQL was named host-records-pg-<pid>" "$(contains "$pg" '^host-records-pg-[0-9][0-9]*$')"
  check "full run: every Docker call has a deadline" "$(every_docker_call_bounded)"
  check "full run: the env file was mode 600" "$(is "$(<"$fx/envfiles.log")" "600 $pg")"
  check "full run: the relay got the published port" "$(contains "$(<"$fx/relay.dsn")" '@127.0.0.1:54321/postgres')"
  check "full run: removal was proven by an exact-name listing" "$(is "$(lines "$fx/docker.log" "^60|ps -aq --no-trunc --filter name=^/$pg\\$\$")" 1)"
  check "full run: no container remains" "$(empty_dir "$fx/containers")"
  check "full run: the cluster is deleted" "$(empty_dir "$fx/clusters")"
  check "full run: kind deleted the run's cluster once" "$(is "$(lines "$fx/kind.log" '|delete cluster --name host-records-[0-9]* ')" 1)"
  check "full run: every kind and kubectl call had a deadline" \
    "$(is "$(lines "$fx/kind.log" '^-|')$(lines "$fx/kubectl.log" '^-|')" 00)"
  check "full run: kind load had a deadline of 1800s" "$(is "$(lines "$fx/kind.log" '^1800|load docker-image host-records-worker:')" 1)"
  bounded_calls=$(lines "$fx/foreground.log" '.')
  if [ "$bounded_calls" -eq 0 ]; then echo "UNKNOWN: no bounded call was logged in $fx/foreground.log"; fi
  check "full run: every deadline runs its call in timeout's own process group (no --foreground)" \
    "$([ "$bounded_calls" -gt 0 ] && [ "$(lines "$fx/foreground.log" '^none|')" -eq "$bounded_calls" ] && echo true || echo false)"
  check "full run: no captured output file is left" "$(no_capture_file)"
  check "full run: every deadline ends timeout's options with -- before the limit" \
    "$([ "$bounded_calls" -gt 0 ] && [ "$(lines "$fx/foreground.log" '^[^|]*|--|')" -eq "$bounded_calls" ] && echo true || echo false)"
  check "full run: the work directory is gone" "$(no_work_dir)"
  check "full run: the teardown ran under 600s" "$(is "$(lines "$fx/kind.log" '^600|delete cluster --name host-records-[0-9]* ')" 1)"
}

rm_cases() {
  for fault in "$@"; do
    setup "rm-$fault"
    echo "$fault" >"$fx/fault.rm"
    run_case --host pi
    pg=$(pg_name)
    case $fault in keep) said='docker rm -f -v that exits 0 and leaves the container' ;; fail) said='docker rm -f -v that fails' ;; esac
    check "$said: the run fails" "$(is "$status" 1)"
    check "$said: names the container" "$(contains "$(<"$fx/err")" "container $pg is still present")"
  done
}

part_rm_keep() { rm_cases keep; }

part_rm_fail() { rm_cases fail; }

part_ps_fail() {
  setup ps-fail
  echo fail >"$fx/fault.ps"
  run_case --host pi
  pg=$(pg_name)
  check "unreadable listing: the run fails" "$(is "$status" 1)"
  check "unreadable listing: names the container" "$(contains "$(<"$fx/err")" "could not list containers, so container $pg may remain")"
}

part_rm_hang() {
  setup rm-hang
  short=2
  echo hang-hard >"$fx/fault.rm"
  run_case --host pi
  pg=$(pg_name)
  check "docker rm that ignores TERM: the run fails" "$(is "$status" 1)"
  check "docker rm that ignores TERM: killed after its deadline" "$(contains "$(<"$fx/err")" 'sending signal KILL')"
  check "docker rm that ignores TERM: names the container" "$(contains "$(<"$fx/err")" "container $pg is still present")"
}

part_logs_hang() {
  setup logs-hang
  short=2
  echo hang >"$fx/fault.logs"
  run_case --host pi
  check "hung docker logs: the run still passes" "$(is "$status" 0)"
  check "hung docker logs: postgres.log names its deadline" "$(contains "$(<"$fx/evidence/postgres.log")" 'docker logs host-records-pg-[0-9]* did not finish within 60s')"
  check "hung docker logs: no container remains" "$(empty_dir "$fx/containers")"
}

part_probe_hang() {
  setup probe-hang
  short=2
  echo hang-once >"$fx/fault.pg_isready"
  run_case --host pi
  check "a hung readiness probe: the next probe runs and the run passes" "$(is "$status" 0)"
  probes=$(lines "$fx/timeout.log" '|docker exec host-records-pg-[0-9]* pg_isready ')
  check "a hung readiness probe: a second probe ran" "$([ "$probes" -ge 2 ] && echo true || echo false)"
  check "a hung readiness probe: no probe asks for more than 10s" "$(is "$(lines "$fx/timeout.log" '^\([0-9]\|10\)|docker exec host-records-pg-[0-9]* pg_isready ')" "$probes")"
}

part_pg_hang() {
  setup pg-hang
  short=2
  echo hang >"$fx/fault.pg"
  run_case --host pi
  check "hung PostgreSQL start: the run fails" "$(is "$status" 1)"
  check "hung PostgreSQL start: named" "$(contains "$(<"$fx/err")" 'start the isolated PostgreSQL container')"
  check "hung PostgreSQL start: the container it made is removed" "$(empty_dir "$fx/containers")"
  check "hung PostgreSQL start: the work directory and its env file are gone" "$(no_work_dir)"
}

part_teardown_hang() {
  setup teardown-hang
  short=2
  touch "$fx/fault.kind-delete"
  run_case --host pi
  check "hung kind delete: the run fails" "$(is "$status" 1)"
  check "hung kind delete: names the delete and its deadline" \
    "$(contains "$(<"$fx/err")" '^could not delete kind cluster host-records-[0-9]* (.*kind delete cluster --name host-records-[0-9]* .* did not finish within 600s); delete it with: ')"
  check "hung kind delete: names the cluster" "$(contains "$(<"$fx/err")" 'kind cluster host-records-[0-9]* is still present')"
  check "hung kind delete: PostgreSQL is still removed" "$(empty_dir "$fx/containers")"
}

part_teardown_hang_after_removal() {
  setup teardown-hang-after-removal
  short=2
  echo after-removal >"$fx/fault.kind-delete"
  run_case --host pi
  check "a kind delete that removes the cluster, then hangs: the run fails" "$(is "$status" 1)"
  check "a kind delete that removes the cluster, then hangs: names the cluster, the delete and its deadline" \
    "$(contains "$(<"$fx/err")" '^could not delete kind cluster host-records-[0-9]* (.*kind delete cluster --name host-records-[0-9]* .* did not finish within 600s); delete it with: ')"
  check "a kind delete that removes the cluster, then hangs: the cluster is gone, so only the deletion's own status fails the run" "$(empty_dir "$fx/clusters")"
  check "a kind delete that removes the cluster, then hangs: PostgreSQL is still removed" "$(empty_dir "$fx/containers")"
}

part_delete_kept() {
  setup delete-kept
  echo keep >"$fx/fault.kind-delete"
  run_case --host pi
  what='a kind delete that exits 0 and leaves the cluster'
  check "$what: the run fails" "$(is "$status" 1)"
  check "$what: names the cluster that kind still lists" \
    "$(contains "$(<"$fx/err")" '^kind still lists kind cluster host-records-[0-9]* after its delete; delete it with: .* delete cluster --name host-records-[0-9]*$')"
  check "$what: the cluster is still there" "$(is "$(empty_dir "$fx/clusters")" false)"
  check "$what: PostgreSQL is still removed" "$(empty_dir "$fx/containers")"
  check "$what: the work directory is still removed" "$(no_work_dir)"
}

delete_unlisted_cases() {
  for fault in "$@"; do
    setup "delete-unlisted-$fault"
    short=2
    echo "$fault" >"$fx/fault.kind-relist"
    run_case --host pi
    case $fault in
      hang) what='a listing after the kind delete that passes its deadline' said='kind get clusters did not finish within 60s' ;;
      fail) what='a listing after the kind delete that fails' said='kind stand-in: the listing after the delete fails' ;;
    esac
    check "$what: the run fails" "$(is "$status" 1)"
    check "$what: names the cluster and the listing's failure" \
      "$(contains "$(<"$fx/err")" "^could not list kind clusters after deleting kind cluster host-records-[0-9]* (.*$said), so it may remain; delete it with: ")"
    check "$what: PostgreSQL is still removed" "$(empty_dir "$fx/containers")"
    check "$what: the work directory is still removed" "$(no_work_dir)"
  done
}

part_delete_unlisted_hang() { delete_unlisted_cases hang; }

part_delete_unlisted_fail() { delete_unlisted_cases fail; }

part_load_hang() {
  setup load-hang
  short=2
  touch "$fx/fault.kind-load"
  run_case --host pi
  check "hung kind load: the run fails" "$([ "$status" != 0 ] && [ "$status" != unfinished ] && echo true || echo false)"
  check "hung kind load: names the load and its deadline" \
    "$(contains "$(<"$fx/err")" '^.*kind load docker-image host-records-worker:[0-9a-f]* --name host-records-[0-9]* did not finish within 1800s$')"
  check "hung kind load: the cluster is deleted" "$(empty_dir "$fx/clusters")"
  check "hung kind load: no container remains" "$(empty_dir "$fx/containers")"
  check "hung kind load: the work directory is gone" "$(no_work_dir)"
}

part_term_pg() {
  setup term-pg
  echo hang >"$fx/fault.pg"
  start --host pi
  await_call '|run -d --name host-records-pg-'
  kill -TERM -- "-$pid" 2>/dev/null || true
  finish
  check "TERM during the PostgreSQL start: exits 143" "$(is "$status" 143)"
  cleanup_timing "TERM during the PostgreSQL start"
  check "TERM during the PostgreSQL start: no container remains" "$(empty_dir "$fx/containers")"
  check "TERM during the PostgreSQL start: the cluster is deleted" "$(empty_dir "$fx/clusters")"
  check "TERM during the PostgreSQL start: the work directory is gone" "$(no_work_dir)"
}

part_term() {
  setup term
  touch "$fx/fault.relay"
  start --host pi
  wait_for "$fx/relay.dsn" || true
  running "$fx/relay.pids"
  kill -TERM -- "-$pid" 2>/dev/null || true
  finish
  check "TERM during the relay: exits 143" "$(is "$status" 143)"
  ran_at_stop "TERM during the relay: the relay still runs just before the TERM"
  check "TERM during the relay: no container remains" "$(empty_dir "$fx/containers")"
  check "TERM during the relay: the cluster is deleted" "$(empty_dir "$fx/clusters")"
  check "TERM during the relay: the work directory is gone" "$(no_work_dir)"
}

part_term_twice() {
  setup term-twice
  short=2
  touch "$fx/fault.relay"
  echo hang >"$fx/fault.logs"
  start --host pi
  wait_for "$fx/relay.dsn" || true
  running "$fx/relay.pids"
  kill -TERM -- "-$pid" 2>/dev/null || true
  ran_at_stop "a second TERM during cleanup: the relay still runs just before the first TERM"
  until { [ "$(lines "$fx/docker.log" '|logs ')" -gt 0 ] && [ -s "$fx/hung.pids" ]; } || ! kill -0 "$pid" 2>/dev/null; do sleep 0.1; done
  running "$fx/hung.pids"
  kill -TERM "$pid" 2>/dev/null || true
  finish
  check "a second TERM during cleanup: exits 143" "$(is "$status" 143)"
  ran_at_stop "a second TERM during cleanup: the cleanup's hung docker logs call still runs just before the second TERM"
  check "a second TERM during cleanup: cleanup goes on to remove the container" "$(empty_dir "$fx/containers")"
  check "a second TERM during cleanup: the work directory is gone" "$(no_work_dir)"
}

term_pid_cases() {
  for during in "$@"; do
    setup "term-pid-$during"
    echo hang >"$fx/fault.$during"
    case $during in
      pg) pattern='|run -d --name host-records-pg-' what='the PostgreSQL start' ;;
      port) pattern='|port host-records-pg-' what='the captured port read' ;;
    esac
    start --host pi
    await_call "$pattern"
    kill -TERM "$pid" 2>/dev/null || true
    finish
    check "TERM to the PID alone during $what: exits 143" "$(is "$status" 143)"
    cleanup_timing "TERM to the PID alone during $what"
    check "TERM to the PID alone during $what: no container remains" "$(empty_dir "$fx/containers")"
    check "TERM to the PID alone during $what: the cluster is deleted" "$(empty_dir "$fx/clusters")"
    check "TERM to the PID alone during $what: no captured output file is left" "$(no_capture_file)"
    check "TERM to the PID alone during $what: the work directory is gone" "$(no_work_dir)"
  done
}

part_term_pid_pg() { term_pid_cases pg; }

part_term_pid_port() { term_pid_cases port; }

term_read_cases() {
  for target in "$@"; do
    setup "term-$target-read"
    extra_env=(HOST_RECORDS_PREFLIGHT_ONLY=1)
    echo hang >"$fx/fault.read"
    start --host pi
    await_call '|run --rm --name host-records-read-'
    case $target in
      pid) kill -TERM "$pid" 2>/dev/null || true ;;
      group) kill -TERM -- "-$pid" 2>/dev/null || true ;;
    esac
    finish
    check "TERM to the $target during an image read: exits 143" "$(is "$status" 143)"
    cleanup_timing "TERM to the $target during an image read"
    check "TERM to the $target during an image read: the reader container is removed" "$(empty_dir "$fx/containers")"
    check "TERM to the $target during an image read: its removal was proven by an exact-name listing" \
      "$(is "$(lines "$fx/docker.log" '^60|ps -aq --no-trunc --filter name=^/host-records-read-[0-9]*\$$')" 1)"
    check "TERM to the $target during an image read: no captured output file is left" "$(no_capture_file)"
  done
}

part_term_read_pid() { term_read_cases pid; }

part_term_read_group() { term_read_cases group; }

term_burst_cases() {
  for during in "$@"; do
    setup "term-burst-$during"
    echo hang >"$fx/fault.$during"
    case $during in
      pg) pattern='|run -d --name host-records-pg-' what='a burst of TERMs to the PID alone during the PostgreSQL start' ;;
      read) pattern='|run --rm --name host-records-read-' what='a burst of TERMs to the PID alone during an image read' extra_env=(HOST_RECORDS_PREFLIGHT_ONLY=1) ;;
    esac
    start --host pi
    await_call "$pattern"
    for _ in $(seq 200); do kill -TERM "$pid" 2>/dev/null || break; done
    finish
    check "$what: exits 143" "$(is "$status" 143)"
    cleanup_timing "$what"
    check "$what: no container remains" "$(empty_dir "$fx/containers")"
    check "$what: no captured output file is left" "$(no_capture_file)"
    case $during in
      pg)
        check "$what: cleanup ran once (one cluster deletion)" "$(is "$(lines "$fx/kind.log" '|delete cluster --name host-records-[0-9]* ')" 1)"
        check "$what: the cluster is deleted" "$(empty_dir "$fx/clusters")"
        check "$what: the work directory is gone" "$(no_work_dir)"
        ;;
      read)
        check "$what: the reader's removal was proven by an exact-name listing" \
          "$(is "$(lines "$fx/docker.log" '^60|ps -aq --no-trunc --filter name=^/host-records-read-[0-9]*\$$')" 1)"
        ;;
    esac
  done
}

part_term_burst_pg() { term_burst_cases pg; }

part_term_burst_read() { term_burst_cases read; }

parts=(wrong-image omitted-read lockfile-invalid pull-hang teardown-hang read-hang delete-kept full logs-hang term preflight-both preflight-pi preflight-claude ps-fail omp-build lockfile-version rm-hang rm-keep rm-fail term-read-pid term-read-group teardown-hang-after-removal term-twice probe-hang term-pg term-burst-pg term-burst-read pg-hang load-hang delete-unlisted-hang delete-unlisted-fail term-pid-pg term-pid-port)
selected=()
case ${1:-} in
  '') selected=("${parts[@]}") ;;
  */*)
    if ! [[ $1 =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] || ((BASH_REMATCH[1] > BASH_REMATCH[2])); then
      echo "usage: $0 [n/K | <part>], with 1 <= n <= K" >&2
      exit 2
    fi
    part_n=${BASH_REMATCH[1]} part_k=${BASH_REMATCH[2]}
    for index in "${!parts[@]}"; do
      ((index % part_k != part_n - 1)) || selected+=("${parts[$index]}")
    done
    ;;
  *) for part in "${parts[@]}"; do [ "$part" != "$1" ] || selected=("$part"); done ;;
esac
if [ "${#selected[@]}" -eq 0 ]; then
  echo "UNKNOWN: $1 selects no part, so nothing was checked; the parts: ${parts[*]}" >&2
  exit 2
fi
for part in "${selected[@]}"; do "part_${part//-/_}"; done
summary "host-records-pod-kind.sh preflight, deadlines and cleanup${1:+, $1: ${selected[*]}}"

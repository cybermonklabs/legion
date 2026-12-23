#!/usr/bin/env bash
set -euo pipefail

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly script="${project_root}/packages/envoy/scripts/dev-postgres.sh"

fail() {
  printf 'FAIL: %s\n' "$1" >&2
  exit 1
}

real_docker="$(command -v docker)" || fail 'docker is required for the runtime test'
readonly real_docker
loaded="${DEV_POSTGRES_RUNTIME_IMAGE_TAG:?the target passes the loaded image tag}"
readonly loaded
pinned="$(sed -n 's/^image="\(.*\)"$/\1/p' "$script")"
readonly pinned
[ -n "$pinned" ] || fail "no pinned image found in $script"
expected_url="$(sed -n 's/^database_url="\(.*\)"$/\1/p' "$script")"
readonly expected_url
[ -n "$expected_url" ] || fail "no database URL found in $script"
digest="${pinned##*@sha256:}"
[ "$digest" != "$pinned" ] || fail "dev-postgres.sh pins $pinned, which names no digest"
[ "${loaded##*-}" = "${digest:0:8}" ] ||
  fail "dev-postgres.sh pins $pinned, but the loaded image is $loaded, which is not that digest's tag"
"$real_docker" image inspect "$loaded" >/dev/null || fail "the loaded image $loaded is not in this Docker"

temporary_dir="$(mktemp -d)"
readonly temporary_dir
readonly container="dispatch-pg-rt-$$-${RANDOM}"
readonly old_container="${container}-old"
owned=()
cleanup() {
  if [ "${#owned[@]}" -gt 0 ]; then
    "$real_docker" rm -f -v "${owned[@]}" >/dev/null 2>&1 || true
  fi
  rm -rf "$temporary_dir"
}
trap cleanup EXIT
for name in "$container" "$old_container"; do
  if "$real_docker" container inspect "$name" >/dev/null 2>&1; then
    fail "a container named $name already exists; this run removes only containers it created"
  fi
done

mkdir -p "${temporary_dir}/bin"
cat >"${temporary_dir}/bin/docker" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
refuse() {
  echo "runtime docker wrapper: refused $1" >&2
  exit 125
}
args=()
add_name() {
  case "$1" in
    dispatch-pg) args+=("${DEV_POSTGRES_RUNTIME_CONTAINER:?}") ;;
    127.0.0.1:55432:5432) args+=("127.0.0.1::5432") ;;
    *) args+=("$1") ;;
  esac
}
add_image() {
  [ "$1" = "${DEV_POSTGRES_RUNTIME_PINNED:?}" ] ||
    refuse "image reference $1: only $DEV_POSTGRES_RUNTIME_PINNED maps to the loaded image"
  args+=("${DEV_POSTGRES_RUNTIME_IMAGE_TAG:?}")
}
[ "$#" -gt 0 ] || refuse "a docker call with no command"
case "$1" in
  container)
    [ "${2:-}" = inspect ] || refuse "docker $*"
    args=(container inspect)
    shift 2
    for arg in "$@"; do add_name "$arg"; done
    ;;
  image)
    [ "${2:-}" = inspect ] || refuse "docker $*"
    args=(image inspect)
    shift 2
    while [ "$#" -gt 0 ]; do
      case "$1" in
        -f | --format)
          [ "$#" -ge 2 ] || refuse "docker image inspect $1 with no value"
          args+=("$1" "$2")
          shift 2
          ;;
        -*) refuse "docker image inspect option $1" ;;
        *) add_image "$1"; shift ;;
      esac
    done
    ;;
  run)
    args=(run)
    shift
    while [ "$#" -gt 0 ]; do
      case "$1" in
        -d) args+=("$1"); shift ;;
        --name | --cpus | --memory | --shm-size | -e | -p)
          [ "$#" -ge 2 ] || refuse "docker run $1 with no value"
          args+=("$1")
          add_name "$2"
          shift 2
          ;;
        -*) refuse "docker run option $1" ;;
        *) break ;;
      esac
    done
    [ "$#" -gt 0 ] || refuse "docker run with no image"
    add_image "$1"
    shift
    args+=("$@")
    ;;
  exec | start)
    args=("$1")
    shift
    for arg in "$@"; do add_name "$arg"; done
    ;;
  *) refuse "docker $1: dev-postgres.sh runs only container inspect, image inspect, run, exec and start" ;;
esac
exec "${DEV_POSTGRES_RUNTIME_DOCKER:?}" "${args[@]}"
EOF
chmod +x "${temporary_dir}/bin/docker"

out="${temporary_dir}/out"
err="${temporary_dir}/err"
status=0
run_case() {
  status=0
  env PATH="${temporary_dir}/bin:${PATH}" DEV_POSTGRES_RUNTIME_DOCKER="$real_docker" \
    DEV_POSTGRES_RUNTIME_CONTAINER="$1" DEV_POSTGRES_RUNTIME_PINNED="$pinned" \
    DEV_POSTGRES_RUNTIME_IMAGE_TAG="$loaded" \
    bash "$script" >"$out" 2>"$err" || status=$?
}

require_url() {
  if [ "$status" -ne 0 ] || [ "$(cat "$out")" != "DATABASE_URL=$expected_url" ]; then
    cat "$out" "$err" >&2
    fail "$1: dev-postgres.sh exited $status; want exit 0 and the URL it declares"
  fi
}

wait_ready() {
  for _ in $(seq 1 60); do
    if "$real_docker" exec "$1" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  "$real_docker" logs "$1" >&2 || true
  fail "$1 did not accept TCP connections"
}

psql_in() {
  "$real_docker" exec "$1" psql -h 127.0.0.1 -U postgres -d dispatch -XAt -v ON_ERROR_STOP=1 -c "$2"
}

container_state() {
  "$real_docker" container inspect -f '{{.Id}} {{.State.Running}} {{.State.StartedAt}}' "$1"
}

owned+=("$container")
run_case "$container"
require_url 'creation'
shm_size="$("$real_docker" container inspect -f '{{.HostConfig.ShmSize}}' "$container")"
[ "$shm_size" = 1073741824 ] ||
  fail "the created container has $shm_size bytes of shared memory; want 1073741824"
wait_ready "$container"
preload="$(psql_in "$container" 'show shared_preload_libraries')"
if ! [[ "$preload" =~ (^|,)[[:space:]]*pg_stat_statements[[:space:]]*(,|$) \
     && "$preload" =~ (^|,)[[:space:]]*pg_textsearch[[:space:]]*(,|$) ]]; then
  fail "the created server lacks a required preload: shared_preload_libraries is '$preload'"
fi
max_prepared="$(psql_in "$container" 'show max_prepared_transactions')"
if ! [[ "$max_prepared" =~ ^[0-9]+$ ]] || [ "$max_prepared" -lt 10 ]; then
  fail "the created server reports max_prepared_transactions as '$max_prepared'; want at least 10"
fi
gid="dev_postgres_runtime_$$_${RANDOM}"
psql_in "$container" "begin; select 1; prepare transaction '$gid';" >/dev/null
[ "$(psql_in "$container" "select count(*) from pg_prepared_xacts where gid = '$gid'")" = 1 ] ||
  fail "the created server lists no prepared transaction $gid after preparing it"
psql_in "$container" "rollback prepared '$gid';" >/dev/null
printf 'PASS: creation sets 1 GiB of shared memory, loads both libraries, reports max_prepared_transactions=%s, and prepares and rolls back a real transaction\n' "$max_prepared"

created="$(container_state "$container")"
run_case "$container"
require_url 'reuse'
[ "$(container_state "$container")" = "$created" ] ||
  fail 'reuse replaced, stopped or restarted the created container'
printf 'PASS: reuse prints the URL and keeps the same running container, id and start time\n'

owned+=("$old_container")
docker run -d --name "$old_container" --cpus 2 --memory 2g --shm-size 1g \
  -e POSTGRES_PASSWORD=dispatch -e POSTGRES_DB=dispatch -p 127.0.0.1::5432 "$loaded" \
  -c shared_preload_libraries=pg_stat_statements,pg_textsearch -c pg_textsearch.compress_segments=off >/dev/null
wait_ready "$old_container"
max_prepared="$(psql_in "$old_container" 'show max_prepared_transactions')"
[ "$max_prepared" = 0 ] || fail "the server created without the setting reports max_prepared_transactions as '$max_prepared'; want 0"
old="$(container_state "$old_container")"
run_case "$old_container"
if [ "$status" -ne 1 ] || [ -s "$out" ] \
  || ! grep -qF "but its server reports max_prepared_transactions as '0'; at least 10 is required." "$err" \
  || ! grep -qF 'Then move the old container aside:' "$err" \
  || ! grep -qF pg_dumpall "$err" || ! grep -qF 'Then restore the dump.' "$err"; then
  cat "$out" "$err" >&2
  fail 'a server with no prepared transactions must be refused with exit 1, no URL, its capacity named and the move-aside commands printed'
fi
[ "$(container_state "$old_container")" = "$old" ] ||
  fail 'the refusal replaced, stopped or restarted the container it refused'
printf 'PASS: a server with max_prepared_transactions=0 is refused with its capacity named and the move-aside commands, and stays running as it was\n'

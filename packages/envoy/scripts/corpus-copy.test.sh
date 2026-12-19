#!/usr/bin/env bash
# Tests corpus-copy.sh's container decisions without a network or a Docker daemon.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
script="${CORPUS_COPY_SCRIPT:-$here/corpus-copy.sh}"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"

cat >"$tmp/bin/aws" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_AWS_LOG"
case "$2" in
  ls) printf '0 0 0 fixture.dump\n' ;;
  cp) for arg; do last=$arg; done; : > "$last" ;;
  *) exit 3 ;;
esac
EOF
cat >"$tmp/bin/docker" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_DOCKER_LOG"
case "$1 $2" in
  'container inspect')
    case "$*" in
      *State.Running*) printf '%s\n' "$FAKE_RUNNING" ;;
      *Config.Cmd*) printf '%s\n' "$FAKE_DOCKER_CMD" ;;
      *HostConfig.ShmSize*) printf '%s\n' "$FAKE_SHM" ;;
      *) [ "$FAKE_DOCKER_MISSING" = false ] ;;
    esac ;;
  'start dispatch-corpus-pg'|'run -d') exit 42 ;;
  *) exit 3 ;;
esac
EOF
cat >"$tmp/bin/psql" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_PSQL_LOG"
# The server fails its first FAKE_STARTING tries of `select 1` and answers nothing else before it
# has answered one, as a server still starting does. FAKE_COMPRESSION=error answers the setting's
# read with the error a server that does not load pg_textsearch gives, and unanswered drops the
# connection, each with psql's exit status for it.
case "$*" in
  *' -c select 1')
    tries=$(($(cat "$FAKE_PSQL_LOG.tries" 2>/dev/null || echo 0) + 1))
    printf '%s\n' "$tries" >"$FAKE_PSQL_LOG.tries"
    [ "$tries" -gt "$FAKE_STARTING" ] || exit 2
    : >"$FAKE_PSQL_LOG.ready" ;;
  *'show pg_textsearch.compress_segments'*)
    [ "$FAKE_STARTING" -eq 0 ] || [ -e "$FAKE_PSQL_LOG.ready" ] || exit 2
    case "$FAKE_COMPRESSION" in
      error) printf 'ERROR:  unrecognized configuration parameter "pg_textsearch.compress_segments"\n' >&2; exit 1 ;;
      unanswered) printf 'psql: error: server closed the connection unexpectedly\n' >&2; exit 2 ;;
      *) printf '%s\n' "$FAKE_COMPRESSION" ;;
    esac ;;
  *'select 1 from pg_database'*) printf '%s\n' "$FAKE_DATABASE_EXISTS" ;;
  *) exit 99 ;;
esac
EOF
printf '#!/usr/bin/env bash\nexit 99\n' >"$tmp/bin/pg_restore"
chmod +x "$tmp/bin/"*

# run_case runs the script as the case its first argument names, behind the stand-ins, and sets
# $status. Each FAKE_<NAME>=<value> argument after the name replaces that setting's default:
#   FAKE_DOCKER_MISSING   true where no container exists (default false)
#   FAKE_RUNNING          true where the container runs (default false)
#   FAKE_DOCKER_CMD       the container's Docker command (default [])
#   FAKE_SHM              the container's /dev/shm in bytes (default 1073741824)
#   FAKE_COMPRESSION      the server's answer for the setting, or error or unanswered (default off)
#   FAKE_DATABASE_EXISTS  1 where the server holds the corpus database (default 1)
#   FAKE_STARTING         how many tries of `select 1` the server fails first (default 0)
run_case() {
  local name=$1 setting
  shift
  for setting; do
    case "${setting%%=*}" in
      FAKE_DOCKER_CMD | FAKE_DOCKER_MISSING | FAKE_RUNNING | FAKE_SHM | FAKE_COMPRESSION | FAKE_DATABASE_EXISTS | FAKE_STARTING) ;;
      *)
        printf 'FAIL: run_case %s: %s names no setting of the stand-ins\n' "$name" "$setting" >&2
        exit 1
        ;;
    esac
  done
  mkdir -p "$tmp/$name"
  : >"$tmp/$name/aws.log"
  : >"$tmp/$name/docker.log"
  : >"$tmp/$name/psql.log"
  status=0
  env PATH="$tmp/bin:$PATH" DISPATCH_BACKUP_BUCKET=fixture DISPATCH_CORPUS_DIR="$tmp/$name" \
    FAKE_AWS_LOG="$tmp/$name/aws.log" FAKE_DOCKER_LOG="$tmp/$name/docker.log" FAKE_PSQL_LOG="$tmp/$name/psql.log" \
    FAKE_DOCKER_CMD='[]' FAKE_DOCKER_MISSING=false FAKE_RUNNING=false FAKE_SHM=1073741824 \
    FAKE_COMPRESSION=off FAKE_DATABASE_EXISTS=1 FAKE_STARTING=0 \
    "$@" bash "$script" >"$tmp/$name/out" 2>"$tmp/$name/err" || status=$?
}

for case_name in unflagged substring; do
  command='["postgres"]'
  [ "$case_name" != substring ] || command='["postgres","prefix-pg_textsearch.compress_segments=off"]'
  run_case "$case_name" FAKE_DOCKER_CMD="$command"
  if [ "$status" -ne 1 ] || [ -s "$tmp/$case_name/aws.log" ] || grep -q '^start ' "$tmp/$case_name/docker.log" ||
     ! grep -q 'created without pg_textsearch.compress_segments=off' "$tmp/$case_name/err"; then
    printf 'FAIL: %s stopped container must be refused before download or start\n' "$case_name" >&2
    exit 1
  fi
done
printf 'PASS: stopped containers without the exact flag are refused before download and start\n'

run_case flagged FAKE_DOCKER_CMD='["postgres","-c","pg_textsearch.compress_segments=off"]'
if [ "$status" -ne 42 ] || ! grep -qxF 'start dispatch-corpus-pg' "$tmp/flagged/docker.log" ||
   ! grep -q '^s3 cp ' "$tmp/flagged/aws.log"; then
  printf 'FAIL: a flagged stopped container must reach download and docker start\n' >&2
  exit 1
fi
printf 'PASS: flagged stopped container reaches download and start\n'

run_case absent FAKE_DOCKER_MISSING=true
if [ "$status" -ne 42 ] || ! grep -qE '^run .* -c pg_textsearch\.compress_segments=off$' "$tmp/absent/docker.log"; then
  printf 'FAIL: a new container must be launched with compression off\n' >&2
  exit 1
fi
printf 'PASS: new container launch carries compression-off flag\n'

for database_exists in 1 0; do
  run_case "running-on-$database_exists" FAKE_RUNNING=true FAKE_COMPRESSION=on FAKE_DATABASE_EXISTS="$database_exists"
  if [ "$status" -ne 1 ] || [ -s "$tmp/running-on-$database_exists/out" ] ||
     [ -s "$tmp/running-on-$database_exists/aws.log" ] ||
     ! grep -q 'show pg_textsearch.compress_segments' "$tmp/running-on-$database_exists/psql.log" ||
     ! grep -q 'pg_textsearch.compress_segments' "$tmp/running-on-$database_exists/err"; then
    printf 'FAIL: a running server with compression on must be refused before reuse or download\n' >&2
    exit 1
  fi
done
printf 'PASS: running servers with compression on are refused before reuse or download\n'

run_case running-error FAKE_RUNNING=true FAKE_COMPRESSION=error
if [ "$status" -ne 1 ] || [ -s "$tmp/running-error/aws.log" ] || [ -s "$tmp/running-error/out" ] ||
   ! grep -qxF 'dispatch-corpus-pg on port 55433 answered show pg_textsearch.compress_segments with an error; retain its data and create another corpus container with DISPATCH_CORPUS_CONTAINER and DISPATCH_CORPUS_PORT: ERROR:  unrecognized configuration parameter "pg_textsearch.compress_segments"' "$tmp/running-error/err"; then
  printf 'FAIL: a running server that answers the read of its compression with an error must be refused, printing the error, before reuse or download\n' >&2
  exit 1
fi
printf 'PASS: a running server that answers the read of its compression with an error is refused with that error\n'

run_case running-unanswered FAKE_RUNNING=true FAKE_COMPRESSION=unanswered
if [ "$status" -ne 1 ] || [ -s "$tmp/running-unanswered/aws.log" ] || [ -s "$tmp/running-unanswered/out" ] ||
   ! grep -qxF 'dispatch-corpus-pg on port 55433 did not answer show pg_textsearch.compress_segments; start it again or create another corpus container with DISPATCH_CORPUS_CONTAINER and DISPATCH_CORPUS_PORT' "$tmp/running-unanswered/err"; then
  printf 'FAIL: a running server that does not answer the read of its compression must be refused, naming it, before reuse or download\n' >&2
  exit 1
fi
printf 'PASS: a running server that does not answer the read of its compression is refused with its own line\n'

run_case running-off FAKE_RUNNING=true
# The printed URL is the corpus database on the default port; its fixed dev password is the
# script's, and this test does not restate it.
printed="$(<"$tmp/running-off/out")"
if [ "$status" -ne 0 ] || [ -s "$tmp/running-off/aws.log" ] ||
   ! grep -q 'show pg_textsearch.compress_segments' "$tmp/running-off/psql.log" ||
   [[ "$printed" != 'DATABASE_URL=postgres://postgres:'* ]] ||
   [[ "$printed" != *'@127.0.0.1:55433/dispatch_corpus?sslmode=disable' ]] || [[ "$printed" == *$'\n'* ]]; then
  printf 'FAIL: a running server with compression off and the corpus must be reused\n' >&2
  exit 1
fi
printf 'PASS: running server with compression off and the corpus is reused\n'

# A running server that is still starting fails its first `select 1`: the script waits for it, and
# then reads its setting and reuses the corpus.
run_case running-starting FAKE_RUNNING=true FAKE_STARTING=1
if [ "$status" -ne 0 ] || [ -s "$tmp/running-starting/aws.log" ] || [ "$(<"$tmp/running-starting/psql.log.tries")" -lt 2 ] ||
   [[ "$(<"$tmp/running-starting/out")" != 'DATABASE_URL='* ]]; then
  printf 'FAIL: a running server that is still starting must be waited for, then reused\n' >&2
  exit 1
fi
printf 'PASS: a running server that is still starting is waited for, then reused\n'

# A container with docker's default 64 MiB /dev/shm: docker sets /dev/shm only when it creates a
# container, so it is refused before any download, start or run.
run_case small-shm FAKE_RUNNING=true FAKE_SHM=67108864
if [ "$status" -ne 1 ] || [ -s "$tmp/small-shm/aws.log" ] || grep -qE '^(start|run) ' "$tmp/small-shm/docker.log" ||
   ! grep -qxF 'dispatch-corpus-pg has a /dev/shm of 67108864 bytes, not 1 GiB, and docker sets it only when it creates a container; retain its data and create another corpus container with DISPATCH_CORPUS_CONTAINER and DISPATCH_CORPUS_PORT' "$tmp/small-shm/err"; then
  printf 'FAIL: a container with a 64 MiB /dev/shm must be refused before download, start or run\n' >&2
  exit 1
fi
printf 'PASS: a container with a 64 MiB /dev/shm is refused before download, start or run\n'

# control_must_fail runs this harness against the disposable copy in $tmp/control with one guard
# removed, and fails unless the run fails with expected, the failure of the guard's own case: a
# nonzero exit from an unrelated error is not evidence that the assertion caught it.
control_must_fail() {
  local what=$1 expected=$2
  if env CORPUS_COPY_SCRIPT="$tmp/control/corpus-copy.sh" bash "$0" >"$tmp/control/out" 2>"$tmp/control/err"; then
    printf 'FAIL: %s guard removal escaped the test\n' "$what" >&2
    exit 1
  fi
  if ! grep -qF "$expected" "$tmp/control/err"; then
    printf 'FAIL: %s control failed for an unexpected reason\n' "$what" >&2
    cat "$tmp/control/err" >&2
    exit 1
  fi
}

# Run this harness against disposable copies with each guard removed; the control runs set
# CORPUS_COPY_SCRIPT, so they run no controls of their own.
if [ -z "${CORPUS_COPY_SCRIPT:-}" ]; then
  mkdir -p "$tmp/control/lib"
  cp "$script" "$tmp/control/corpus-copy.sh"
  cp "$here/lib/pg-url.sh" "$tmp/control/lib/"
  printf 'pg_container_compression_off() { return 0; }\n' >"$tmp/control/lib/pg-compression.sh"
  control_must_fail stopped-container 'FAIL: unflagged stopped container must be refused before download or start'

  cp "$here/lib/pg-compression.sh" "$tmp/control/lib/pg-compression.sh"
  # mutant_must_fail writes the script with needle replaced by replacement as the control's copy,
  # and runs it through control_must_fail.
  mutant_must_fail() {
    local what=$1 needle=$2 replacement=$3 expected=$4 original mutant
    original="$(<"$script")"
    mutant="${original/"$needle"/"$replacement"}"
    if [ "$mutant" = "$original" ]; then
      printf 'FAIL: could not remove the %s guard for the control\n' "$what" >&2
      exit 1
    fi
    printf '%s\n' "$mutant" >"$tmp/control/corpus-copy.sh"
    control_must_fail "$what" "$expected"
  }
  mutant_must_fail running-server 'if [ "$compression" != off ]; then' 'if false; then' \
    'FAIL: a running server with compression on must be refused before reuse or download'
  mutant_must_fail starting-server 'wait_for_server || true' ':' \
    'FAIL: a running server that is still starting must be waited for, then reused'
  mutant_must_fail small-shm 'if [ "$shm_size" -lt 1073741824 ]; then' 'if false; then' \
    'FAIL: a container with a 64 MiB /dev/shm must be refused before download, start or run'
  printf 'PASS: removing any of the four guards makes its behavioral assertion fail\n'
fi

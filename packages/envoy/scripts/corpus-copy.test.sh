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
      *) [ "$FAKE_DOCKER_MISSING" = false ] ;;
    esac ;;
  'start dispatch-corpus-pg'|'run -d') exit 42 ;;
  *) exit 3 ;;
esac
EOF
cat >"$tmp/bin/psql" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_PSQL_LOG"
case "$*" in
  *'show pg_textsearch.compress_segments'*) [ "$FAKE_COMPRESSION" != error ] || exit 99; printf '%s\n' "$FAKE_COMPRESSION" ;;
  *'select 1 from pg_database'*) printf '%s\n' "$FAKE_DATABASE_EXISTS" ;;
  *) exit 99 ;;
esac
EOF
printf '#!/usr/bin/env bash\nexit 99\n' >"$tmp/bin/pg_restore"
chmod +x "$tmp/bin/"*

run_case() {
  local name=$1 command=$2 missing=$3 running=${4:-false} compression=${5:-off} database_exists=${6:-1}
  mkdir -p "$tmp/$name"
  : >"$tmp/$name/aws.log"
  : >"$tmp/$name/docker.log"
  : >"$tmp/$name/psql.log"
  status=0
  env PATH="$tmp/bin:$PATH" DISPATCH_BACKUP_BUCKET=fixture DISPATCH_CORPUS_DIR="$tmp/$name" \
    FAKE_AWS_LOG="$tmp/$name/aws.log" FAKE_DOCKER_LOG="$tmp/$name/docker.log" FAKE_PSQL_LOG="$tmp/$name/psql.log" \
    FAKE_DOCKER_CMD="$command" FAKE_DOCKER_MISSING="$missing" FAKE_RUNNING="$running" \
    FAKE_COMPRESSION="$compression" FAKE_DATABASE_EXISTS="$database_exists" \
    bash "$script" >"$tmp/$name/out" 2>"$tmp/$name/err" || status=$?
}

for case_name in unflagged substring; do
  command='["postgres"]'
  [ "$case_name" != substring ] || command='["postgres","prefix-pg_textsearch.compress_segments=off"]'
  run_case "$case_name" "$command" false
  if [ "$status" -ne 1 ] || [ -s "$tmp/$case_name/aws.log" ] || grep -q '^start ' "$tmp/$case_name/docker.log" ||
     ! grep -q 'created without pg_textsearch.compress_segments=off' "$tmp/$case_name/err"; then
    printf 'FAIL: %s stopped container must be refused before download or start\n' "$case_name" >&2
    exit 1
  fi
done
printf 'PASS: stopped containers without the exact flag are refused before download and start\n'

run_case flagged '["postgres","-c","pg_textsearch.compress_segments=off"]' false
if [ "$status" -ne 42 ] || ! grep -qxF 'start dispatch-corpus-pg' "$tmp/flagged/docker.log" ||
   ! grep -q '^s3 cp ' "$tmp/flagged/aws.log"; then
  printf 'FAIL: a flagged stopped container must reach download and docker start\n' >&2
  exit 1
fi
printf 'PASS: flagged stopped container reaches download and start\n'

run_case absent '[]' true
if [ "$status" -ne 42 ] || ! grep -qE '^run .* -c pg_textsearch\.compress_segments=off$' "$tmp/absent/docker.log"; then
  printf 'FAIL: a new container must be launched with compression off\n' >&2
  exit 1
fi
printf 'PASS: new container launch carries compression-off flag\n'

for database_exists in 1 0; do
  run_case "running-on-$database_exists" '[]' false true on "$database_exists"
  if [ "$status" -ne 1 ] || [ -s "$tmp/running-on-$database_exists/out" ] ||
     [ -s "$tmp/running-on-$database_exists/aws.log" ] ||
     ! grep -q 'show pg_textsearch.compress_segments' "$tmp/running-on-$database_exists/psql.log" ||
     ! grep -q 'pg_textsearch.compress_segments' "$tmp/running-on-$database_exists/err"; then
    printf 'FAIL: a running server with compression on must be refused before reuse or download\n' >&2
    exit 1
  fi
done
printf 'PASS: running servers with compression on are refused before reuse or download\n'

run_case running-unreadable '[]' false true error
if [ "$status" -eq 0 ] || [ -s "$tmp/running-unreadable/aws.log" ] || [ -s "$tmp/running-unreadable/out" ]; then
  printf 'FAIL: a running server whose compression cannot be read must not be reused or downloaded into\n' >&2
  exit 1
fi
printf 'PASS: a running server whose compression cannot be read is refused\n'

run_case running-off '[]' false true off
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

# Run this harness against disposable copies with each guard removed. The named failure must
# appear: a nonzero exit from an unrelated error is not evidence that the assertion caught it.
if [ "${CORPUS_COPY_CONTROL:-0}" != 1 ] && [ -z "${CORPUS_COPY_SCRIPT:-}" ]; then
  mkdir -p "$tmp/control/lib"
  cp "$script" "$tmp/control/corpus-copy.sh"
  cp "$here/lib/pg-url.sh" "$here/lib/pg-compression.sh" "$tmp/control/lib/"
  printf 'pg_container_compression_off() { return 0; }\n' >"$tmp/control/lib/pg-compression.sh"
  if env CORPUS_COPY_CONTROL=1 CORPUS_COPY_SCRIPT="$tmp/control/corpus-copy.sh" bash "$0" >"$tmp/control/out" 2>"$tmp/control/err"; then
    printf 'FAIL: stopped-container guard removal escaped the test\n' >&2
    exit 1
  fi
  if ! grep -qF 'FAIL: unflagged stopped container must be refused before download or start' "$tmp/control/err"; then
    printf 'FAIL: stopped-container control failed for an unexpected reason\n' >&2
    cat "$tmp/control/err" >&2
    exit 1
  fi

  cp "$here/lib/pg-compression.sh" "$tmp/control/lib/pg-compression.sh"
  original="$(<"$script")"
  needle='if [ "$compression" != off ]; then'
  replacement='if false; then'
  mutant="${original/"$needle"/"$replacement"}"
  if [ "$mutant" = "$original" ]; then
    printf 'FAIL: could not remove the running-server guard for the control\n' >&2
    exit 1
  fi
  printf '%s\n' "$mutant" >"$tmp/control/corpus-copy.sh"
  if env CORPUS_COPY_CONTROL=1 CORPUS_COPY_SCRIPT="$tmp/control/corpus-copy.sh" bash "$0" >"$tmp/control/out" 2>"$tmp/control/err"; then
    printf 'FAIL: running-server guard removal escaped the test\n' >&2
    exit 1
  fi
  if ! grep -qF 'FAIL: a running server with compression on must be refused before reuse or download' "$tmp/control/err"; then
    printf 'FAIL: running-server control failed for an unexpected reason\n' >&2
    cat "$tmp/control/err" >&2
    exit 1
  fi
  printf 'PASS: removing either guard makes its behavioral assertion fail\n'
fi

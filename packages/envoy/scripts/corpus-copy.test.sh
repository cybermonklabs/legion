#!/usr/bin/env bash
# Tests corpus-copy.sh's container launch without a network or a Docker daemon.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
script="${CORPUS_COPY_SCRIPT:-$here/corpus-copy.sh}"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"

cat >"$tmp/bin/aws" <<'EOF'
#!/usr/bin/env bash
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
      *State.Running*) printf 'false\n' ;;
      *Config.Cmd*) printf '%s\n' "$FAKE_DOCKER_CMD" ;;
      *) [ "$FAKE_DOCKER_MISSING" = false ] ;;
    esac ;;
  'start dispatch-corpus-pg'|'run -d') exit 42 ;;
  *) exit 3 ;;
esac
EOF
for tool in psql pg_restore; do
  printf '#!/usr/bin/env bash\nexit 99\n' >"$tmp/bin/$tool"
done
chmod +x "$tmp/bin/"*

run_case() {
  local name=$1 command=$2 missing=$3
  mkdir -p "$tmp/$name"
  status=0
  env PATH="$tmp/bin:$PATH" DISPATCH_BACKUP_BUCKET=fixture DISPATCH_CORPUS_DIR="$tmp/$name" \
    FAKE_DOCKER_LOG="$tmp/$name/docker.log" FAKE_DOCKER_CMD="$command" FAKE_DOCKER_MISSING="$missing" \
    bash "$script" >"$tmp/$name/out" 2>"$tmp/$name/err" || status=$?
}

run_case unflagged '["postgres"]' false
if [ "$status" -ne 1 ] || grep -q '^start ' "$tmp/unflagged/docker.log" ||
   ! grep -q 'created without pg_textsearch.compress_segments=off' "$tmp/unflagged/err"; then
  printf 'FAIL: an unflagged stopped container must be refused before docker start\n' >&2
  exit 1
fi
printf 'PASS: unflagged stopped container refused before start\n'

run_case flagged '["postgres","-c","pg_textsearch.compress_segments=off"]' false
if [ "$status" -ne 42 ] || ! grep -qxF 'start dispatch-corpus-pg' "$tmp/flagged/docker.log"; then
  printf 'FAIL: a flagged stopped container must reach docker start\n' >&2
  exit 1
fi
printf 'PASS: flagged stopped container reaches start\n'

run_case absent '[]' true
if [ "$status" -ne 42 ] || ! grep -qE '^run .* -c pg_textsearch\.compress_segments=off$' "$tmp/absent/docker.log"; then
  printf 'FAIL: a new container must be launched with compression off\n' >&2
  exit 1
fi
printf 'PASS: new container launch carries compression-off flag\n'

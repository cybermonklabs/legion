# shellcheck shell=bash

# shellcheck source-path=SCRIPTDIR source=run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"

fail() { printf 'FAIL %s: %s\n' "$stage" "$*" >&2; exit 1; }

finish() {
  local status=$1
  trap - EXIT
  if [ -n "$work" ]; then
    if run_passed "$status"; then
      rm -rf -- "$work" || status=1
      [ "$status" -ne 0 ] || work=''
    else
      rm -rf -- "${work:?}/bin" "$work/tmp" || true
    fi
  fi
  run_verdict "$status" \
    "$run_label e2e: PASS in $((SECONDS - started))s: $run_test passed" \
    "$run_label e2e: FAIL at $stage after $((SECONDS - started))s${work:+ (logs: $work)}"
}

require_executable() {
  if [ -n "$2" ] && { [ ! -f "$2" ] || [ ! -x "$2" ]; }; then
    fail "$1 names $2, which is not an executable file"
  fi
}

absolute_bin() { printf '%s/%s\n' "$(cd -- "$(dirname -- "$1")" && pwd)" "$(basename -- "$1")"; }

dispatch_live_test() {
  run_label=$1
  run_test=$2
  started=$SECONDS
  stage=prerequisites
  work=''
  trap 'finish "$?"' EXIT

  local dsn dispatch_bin name db_host log missing tool
  local -a inherited
  dsn=${LEGION_TEST_PG_DSN:-}
  dispatch_bin=${DISPATCH_BIN:-}

  mapfile -t inherited < <(compgen -e)
  for name in "${inherited[@]}"; do
    case "$name" in
      DISPATCH_* | ENVOY_* | NATS_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
    esac
  done

  require_executable DISPATCH_BIN "$dispatch_bin"
  [ -n "$dsn" ] || fail 'LEGION_TEST_PG_DSN must name a loopback PostgreSQL server with pgvector'
  for tool in go python3; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  db_host=''
  require_loopback_dsn db_host LEGION_TEST_PG_DSN "$dsn" 'the tests make and drop databases there' || fail "$db_host"

  work=$(mktemp -d "${TMPDIR:-/tmp}/${run_label// /-}.XXXXXXXX")
  work=$(cd "$work" && pwd)
  mkdir -p "$work/bin" "$work/tmp"

  stage=build
  if [ -z "$dispatch_bin" ]; then
    dispatch_bin=$work/bin/envoy-dispatch
    go -C "$root/packages/envoy" build -tags testhooks -o "$dispatch_bin" ./cmd/dispatch || fail "the head's ./cmd/dispatch did not build"
  else
    dispatch_bin=$(absolute_bin "$dispatch_bin")
  fi

  stage=tests
  log=$work/go-test.log
  (set -o pipefail
    DISPATCH_TEST_DATABASE_URL="$dsn" \
      DISPATCH_TEST_HEAD_BIN="$dispatch_bin" \
      TMPDIR="$work/tmp" \
      go -C "$root/packages/envoy" test $(nats_server_stamp "$root/packages/envoy") -tags e2e,testhooks -count=1 -v -run "^$run_test\$" -skip '' ./cmd/dispatch 2>&1 | tee "$log"
  ) || fail "go test or its log writer exited $?"
  missing=$(go_tests_passed "$log" "$run_test") || fail "$missing printed no --- PASS line"
  run_end
}

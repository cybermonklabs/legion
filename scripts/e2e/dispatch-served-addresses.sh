#!/usr/bin/env bash




set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup
tests=(TestServedAddressesLive TestTrustedProxyLive)
run="^($(IFS='|'; echo "${tests[*]}"))\$"

begin() {
  check=$1
  echo "== $check"
}
note() { echo "   $*"; }
pass() { echo "ok $check"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"

dispatch_bin=${DISPATCH_BIN:-}
base_bin=${BASE_BIN:-}
base_commit=${BASE_COMMIT:-}
issuer_bin=${ISSUER_BIN:-}
dispatch_cli=${DISPATCH_CLI:-}

mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | SERVED_ADDRESSES_E2E_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

work=''
failed=''
skipped=''

cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  if [ -n "$work" ]; then
    if run_passed "$rc"; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin" "${work:?}/base"
    fi
  fi
  run_verdict "$rc" \
    "dispatch served addresses e2e: PASS in $((SECONDS - started))s: $passed_count subtests passed" \
    "dispatch served addresses e2e: FAIL at $check after $((SECONDS - started))s${failed:+, failing: $failed}${skipped:+, skipped: $skipped}${work:+ (logs: $work)}"
}
passed_count=0
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

begin prerequisites
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  fail "LEGION_TEST_PG_DSN is required: it names a loopback PostgreSQL server the tests make and drop their databases on (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable)"
tools=(go bun python3)
[ -n "$base_bin" ] || tools+=(git tar)
for tool in "${tools[@]}"; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN "the tests make and drop databases there" || fail "$db_host"
for input in DISPATCH_BIN:"$dispatch_bin" BASE_BIN:"$base_bin" ISSUER_BIN:"$issuer_bin"; do
  value=${input#*:}
  if [ -n "$value" ]; then
    [ -x "$value" ] || fail "${input%%:*}=$value is not an executable file"
  fi
done
if [ -n "$dispatch_cli" ]; then
  [ -r "$dispatch_cli" ] || fail "DISPATCH_CLI=$dispatch_cli is not a readable file"
  dispatch_cli=$(cd "$(dirname "$dispatch_cli")" && pwd)/$(basename "$dispatch_cli")
fi
note "database host $db_host (URL not printed)"
pass

begin build
work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-served-addresses.XXXXXXXX")
note "work directory $work"
mkdir -p "$work/bin" "$work/tmp"
if [ -z "$base_bin" ]; then
  if [ -z "$base_commit" ]; then
    head=$(git -C "$root" rev-parse HEAD) || fail 'could not read HEAD'
    base_sha=$(merge_base_with_main "$root" "$head" "$work") ||
      fail "git could not read the merge base of main and $head from origin; set BASE_COMMIT or BASE_BIN for a head that is not on origin"
    [ "$base_sha" != "$head" ] || fail "$head is its own merge base with main; use a branch head or set BASE_COMMIT or BASE_BIN"
    fetch_base_commit "$root" "$base_sha" || fail "could not fetch $base_sha from origin"
    note "base commit $base_sha, the merge base of main and $head"
  else
    base_sha=$(git -C "$root" rev-parse --verify "$base_commit^{commit}" 2>/dev/null) ||
      fail "BASE_COMMIT '$base_commit' names no commit of this repository"
    note "base commit $base_sha"
  fi
fi
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/envoy-dispatch
  go -C "$root/packages/envoy" build -tags testhooks -o "$dispatch_bin" ./cmd/dispatch || fail "./cmd/dispatch did not build"
  note "built envoy-dispatch from $root/packages/envoy"
else
  note "envoy-dispatch is DISPATCH_BIN=$dispatch_bin"
fi
if [ -z "$issuer_bin" ]; then
  issuer_bin=$work/bin/dev-oidc-issuer
  go -C "$root/packages/envoy" build -o "$issuer_bin" ./cmd/dev-oidc-issuer || fail "./cmd/dev-oidc-issuer did not build"
  note "built dev-oidc-issuer from $root/packages/envoy"
else
  note "dev-oidc-issuer is ISSUER_BIN=$issuer_bin"
fi
if [ -z "$base_bin" ]; then
  mkdir -p "$work/base"
  git -C "$root" archive "$base_sha" | tar -x -C "$work/base" || fail "could not take the tree of $base_sha"
  base_bin=$work/bin/envoy-dispatch-base
  go -C "$work/base/packages/envoy" build -tags testhooks -o "$base_bin" ./cmd/dispatch || fail "the base commit's ./cmd/dispatch did not build"
  note "built the base commit's envoy-dispatch from $base_sha"
else
  note "the base commit's envoy-dispatch is BASE_BIN=$base_bin"
fi
if [ -n "$dispatch_cli" ]; then
  note "the dispatch command is DISPATCH_CLI=$dispatch_cli"
else
  note "the dispatch command is this checkout's packages/envoy-client/bin/dispatch.ts"
fi
pass

begin tests
log=$work/go-test.log
status=0
(
  export_test_database_url() {
    local -
    set +x
    export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
  }
  export_test_database_url
  SERVED_ADDRESSES_E2E_DISPATCH_BIN="$dispatch_bin" \
    SERVED_ADDRESSES_E2E_BASE_BIN="$base_bin" \
    SERVED_ADDRESSES_E2E_ISSUER_BIN="$issuer_bin" \
    SERVED_ADDRESSES_E2E_DISPATCH_CLI="$dispatch_cli" \
    TMPDIR="$work/tmp" \
    go -C "$root/packages/envoy" test $("$root/packages/envoy/scripts/nats-server-stamp.sh") -tags e2e -count=1 -v -timeout 30m -run "$run" ./cmd/dispatch
) 2>&1 | tee "$log" || status=$?
failed=$(sed -n 's/^ *--- FAIL: \([^ ]*\) .*/\1/p' "$log" | paste -sd ' ' -)
skipped=$(sed -n 's/^ *--- SKIP: \([^ ]*\) .*/\1/p' "$log" | paste -sd ' ' -)
passed_count=$(grep -c '^  *--- PASS: ' "$log" || true)
[ -z "$failed" ] || fail "the tests failed (go test exited $status)"
[ -z "$skipped" ] || fail "subtests were skipped, so their steps were not run"
missing=$(go_tests_passed "$log" "${tests[@]}") || fail "$missing printed no --- PASS line (go test exited $status)"
[ "$status" -eq 0 ] || fail "go test exited $status with no subtest failed"
pass
run_end

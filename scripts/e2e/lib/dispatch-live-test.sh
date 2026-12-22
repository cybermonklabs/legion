# shellcheck shell=bash
# Sourced by dispatch-capability-checks.sh and dispatch-openapi-document.sh, never run: the whole
# run of a proof that builds this checkout's envoy-dispatch and dev-oidc-issuer and a base build of
# envoy-dispatch, and runs one -tags e2e test of ./cmd/dispatch against them on a loopback
# PostgreSQL server with pgvector. The two proofs differ only in their name and their test, so the
# run is written once here, and a fix to one is a fix to both.
#
# It sources lib/run-verdict.sh, lib/loopback-dsn.sh, lib/merge-base.sh and lib/go-tests-passed.sh
# itself. The caller sets root, the checkout, before it sources this file, and its last statement
# is its call of dispatch_live_test, whose last statement is run_end (lib/run-verdict.sh).

# shellcheck source-path=SCRIPTDIR source=run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"
# shellcheck source-path=SCRIPTDIR source=go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"

# fail names the step and its refusal before the trap writes the final verdict.
fail() { printf 'FAIL %s: %s\n' "$stage" "$*" >&2; exit 1; }

# finish removes the builds and keeps the test logs and the merge base's history on a failure.
finish() {
  local status=$1
  trap - EXIT
  if [ -n "$work" ]; then
    if run_passed "$status"; then
      rm -rf -- "$work" || status=1
      [ "$status" -ne 0 ] || work=''
    else
      rm -rf -- "${work:?}/bin" "$work/base" "$work/tmp" || true
    fi
  fi
  run_verdict "$status" \
    "$run_label e2e: PASS in $((SECONDS - started))s: $run_test passed" \
    "$run_label e2e: FAIL at $stage after $((SECONDS - started))s${work:+ (logs: $work)}"
}

# require_executable fails unless the override named $1, when set to $2, is an executable file.
require_executable() {
  if [ -n "$2" ] && { [ ! -f "$2" ] || [ ! -x "$2" ]; }; then
    fail "$1 names $2, which is not an executable file"
  fi
}

# absolute_bin resolves a validated override before go -C changes the tests' directory.
absolute_bin() { printf '%s/%s\n' "$(cd -- "$(dirname -- "$1")" && pwd)" "$(basename -- "$1")"; }

# dispatch_live_test LABEL TEST runs the proof whose verdict names LABEL ("dispatch capability
# checks") and whose test is TEST, a test of ./cmd/dispatch; its work directory under TMPDIR is
# named for LABEL, with a dash for each space. It reads LEGION_TEST_PG_DSN, DISPATCH_BIN, ISSUER_BIN,
# BASE_BIN and BASE_COMMIT, which each caller's header describes.
dispatch_live_test() {
  run_label=$1
  run_test=$2
  started=$SECONDS
  stage=prerequisites
  work=''
  trap 'finish "$?"' EXIT

  local dsn dispatch_bin base_bin base_commit issuer_bin name db_host head base_sha log missing tool
  local -a inherited tools
  dsn=${LEGION_TEST_PG_DSN:-}
  dispatch_bin=${DISPATCH_BIN:-}
  base_bin=${BASE_BIN:-}
  base_commit=${BASE_COMMIT:-}
  issuer_bin=${ISSUER_BIN:-}

  # The child tests get only their own Dispatch, Envoy and NATS settings. The loopback
  # check must also see the same libpq host inputs as the test that connects to it.
  mapfile -t inherited < <(compgen -e)
  for name in "${inherited[@]}"; do
    case "$name" in
      DISPATCH_* | ENVOY_* | NATS_* | SERVED_ADDRESSES_E2E_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
    esac
  done

  require_executable DISPATCH_BIN "$dispatch_bin"
  require_executable BASE_BIN "$base_bin"
  require_executable ISSUER_BIN "$issuer_bin"
  [ -n "$dsn" ] || fail 'LEGION_TEST_PG_DSN must name a loopback PostgreSQL server with pgvector'
  tools=(go python3)
  [ -n "$base_bin" ] || tools+=(git tar)
  for tool in "${tools[@]}"; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  db_host=''
  require_loopback_dsn db_host LEGION_TEST_PG_DSN "$dsn" 'the tests make and drop databases there' || fail "$db_host"

  work=$(mktemp -d "${TMPDIR:-/tmp}/${run_label// /-}.XXXXXXXX")
  work=$(cd "$work" && pwd)
  mkdir -p "$work/bin" "$work/tmp"
  if [ -z "$base_bin" ]; then
    stage='merge base'
    if [ -z "$base_commit" ]; then
      head=$(git -C "$root" rev-parse HEAD) || fail 'could not read HEAD'
      base_sha=$(merge_base_with_main "$root" "$head" "$work") || fail "git could not read the merge base of main and $head from origin"
      [ "$base_sha" != "$head" ] || fail "$head is its own merge base with main; use a branch head or set BASE_COMMIT or BASE_BIN"
      fetch_base_commit "$root" "$base_sha" || fail "could not fetch $base_sha from origin"
    else
      if ! base_sha=$(git -C "$root" rev-parse --verify --end-of-options "$base_commit^{commit}" 2>/dev/null); then
        [[ $base_commit =~ ^[0-9a-f]{40}$ ]] || fail "BASE_COMMIT '$base_commit' does not name a local commit or a full SHA"
        fetch_base_commit "$root" "$base_commit" || fail "could not fetch BASE_COMMIT $base_commit from origin"
        base_sha=$base_commit
      fi
    fi
    printf 'Base commit: %s\n' "$base_sha"
  fi

  stage=build
  if [ -z "$dispatch_bin" ]; then
    dispatch_bin=$work/bin/envoy-dispatch
    go -C "$root/packages/envoy" build -tags testhooks -o "$dispatch_bin" ./cmd/dispatch || fail "the head's ./cmd/dispatch did not build"
  else
    dispatch_bin=$(absolute_bin "$dispatch_bin")
  fi
  if [ -z "$issuer_bin" ]; then
    issuer_bin=$work/bin/dev-oidc-issuer
    go -C "$root/packages/envoy" build -o "$issuer_bin" ./cmd/dev-oidc-issuer || fail './cmd/dev-oidc-issuer did not build'
  else
    issuer_bin=$(absolute_bin "$issuer_bin")
  fi
  if [ -z "$base_bin" ]; then
    mkdir -p "$work/base"
    (set -o pipefail; git -C "$root" archive "$base_sha" | tar -x -C "$work/base") || fail "could not take the tree of $base_sha"
    base_bin=$work/bin/envoy-dispatch-base
    go -C "$work/base/packages/envoy" build -tags testhooks -o "$base_bin" ./cmd/dispatch || fail "the base commit's ./cmd/dispatch did not build"
  else
    base_bin=$(absolute_bin "$base_bin")
  fi

  stage=tests
  log=$work/go-test.log
  (set -o pipefail
    DISPATCH_TEST_DATABASE_URL="$dsn" \
      SERVED_ADDRESSES_E2E_DISPATCH_BIN="$dispatch_bin" \
      SERVED_ADDRESSES_E2E_BASE_BIN="$base_bin" \
      SERVED_ADDRESSES_E2E_ISSUER_BIN="$issuer_bin" \
      TMPDIR="$work/tmp" \
      go -C "$root/packages/envoy" test -tags e2e -count=1 -v -run "^$run_test\$" ./cmd/dispatch 2>&1 | tee "$log"
  ) || fail "go test or its log writer exited $?"
  missing=$(go_tests_passed "$log" "$run_test") || fail "$missing printed no --- PASS line"
  run_end
}

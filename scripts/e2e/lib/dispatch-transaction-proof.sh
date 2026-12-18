#!/usr/bin/env bash
# The shared driver of the transaction observer and production cause-path proofs. Sourced, never run.
# dispatch_transaction_proof ROOT TEST EVIDENCE ENV_PREFIX VERDICT_LABEL WORK_PREFIX runs one proof
# as the driver's last command, keeping its environment sweep and traps in the driver's shell.

# Called by the driver's traps; the shared body sets this state before installing them.
dispatch_transaction_cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  if [ -n "$work" ]; then
    if run_passed "$rc"; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin"
    fi
  fi
  run_verdict "$rc" \
    "$verdict_label: PASS in $((SECONDS - started))s: $passed_count subtests passed" \
    "$verdict_label: FAIL at $check after $((SECONDS - started))s${failed:+, failing: $failed}${skipped:+, skipped: $skipped}${work:+ (logs: $work)}${evidence:+ (evidence: $evidence)}"
}

dispatch_transaction_proof() {
  proof_root=$1 test_name=$2 evidence=$3 env_prefix=$4 verdict_label=$5 work_prefix=$6
  started=$SECONDS check=setup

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
  # shellcheck source-path=SCRIPTDIR source=loopback-dsn.sh disable=SC1091 # followed under shellcheck -x
  . "$proof_root/scripts/e2e/lib/loopback-dsn.sh"
  # shellcheck source-path=SCRIPTDIR source=go-tests-passed.sh disable=SC1091 # followed under shellcheck -x
  . "$proof_root/scripts/e2e/lib/go-tests-passed.sh"
  # shellcheck source-path=SCRIPTDIR source=run-verdict.sh disable=SC1091 # followed under shellcheck -x
  . "$proof_root/scripts/e2e/lib/run-verdict.sh"

  # Read inputs before the sweep drops every DISPATCH_* variable.
  dsn=${LEGION_TEST_PG_DSN:-} dispatch_bin=${DISPATCH_BIN:-}
  # A Legion pane exports real listeners and credentials; the proof inherits none of them, nor an
  # E2E value of its own prefix that this driver did not set (lib/loopback-dsn.sh).
  mapfile -t inherited < <(compgen -e)
  for name in "${inherited[@]}"; do
    case "$name" in
      DISPATCH_* | ENVOY_* | NATS_* | "${env_prefix}"_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
    esac
  done

  work='' failed='' skipped='' passed_count=0
  trap 'dispatch_transaction_cleanup "$?"' EXIT
  trap 'dispatch_transaction_cleanup 130' INT
  trap 'dispatch_transaction_cleanup 143' TERM

  begin prerequisites
  [ -n "$dsn" ] ||
    fail "LEGION_TEST_PG_DSN is required: it names a loopback PostgreSQL server the test makes and drops its login and database on (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable)"
  for tool in go python3; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  db_host=''
  require_loopback_dsn db_host LEGION_TEST_PG_DSN "$dsn" "the test makes and drops a login and a database there" || fail "$db_host"
  if [ -n "$dispatch_bin" ]; then
    [ -x "$dispatch_bin" ] || fail "DISPATCH_BIN=$dispatch_bin is not an executable file"
  fi
  note "database host $db_host (URL not printed)"
  pass

  begin build
  work=$(mktemp -d "${TMPDIR:-/tmp}/$work_prefix.XXXXXXXX")
  note "work directory $work"
  mkdir -p "$work/bin" "$work/tmp"
  if [ -z "$evidence" ]; then
    evidence=$work/evidence
  fi
  mkdir -p "$evidence"
  evidence=$(cd "$evidence" && pwd)
  note "evidence directory $evidence"
  if [ -z "$dispatch_bin" ]; then
    dispatch_bin=$work/bin/envoy-dispatch
    go -C "$proof_root/packages/envoy" build -o "$dispatch_bin" ./cmd/dispatch || fail "./cmd/dispatch did not build"
    note "built envoy-dispatch from $proof_root/packages/envoy"
  else
    note "envoy-dispatch is DISPATCH_BIN=$dispatch_bin"
  fi
  pass

  begin tests
  log=$evidence/go-test.log
  status=0
  # export is a shell builtin: settings go in go's environment, never in a process's arguments.
  # Each proof's names are written out, so a scan of the drivers reads what each start sets.
  case "$env_prefix" in
    TRANSACTION_OBSERVER_E2E)
      export TRANSACTION_OBSERVER_E2E_DISPATCH_BIN="$dispatch_bin" TRANSACTION_OBSERVER_E2E_EVIDENCE="$evidence"
      ;;
    CAUSE_PATHS_E2E)
      export CAUSE_PATHS_E2E_DISPATCH_BIN="$dispatch_bin" CAUSE_PATHS_E2E_EVIDENCE="$evidence"
      ;;
    *) fail "no transaction-log proof reads the environment prefix $env_prefix" ;;
  esac
  DISPATCH_TEST_DATABASE_URL="$dsn" TMPDIR="$work/tmp" \
    go -C "$proof_root/packages/envoy" test -tags e2e -count=1 -v -timeout 30m -run "^${test_name}\$" ./cmd/dispatch 2>&1 | tee "$log" || status=$?
  # The verdict is the test's own lines; a skip or a missing top-level PASS never passes.
  failed=$(sed -n 's/^ *--- FAIL: \([^ ]*\) .*/\1/p' "$log" | paste -sd ' ' -)
  skipped=$(sed -n 's/^ *--- SKIP: \([^ ]*\) .*/\1/p' "$log" | paste -sd ' ' -)
  passed_count=$(grep -c '^  *--- PASS: ' "$log" || true)
  [ -z "$failed" ] || fail "the test failed (go test exited $status)"
  [ -z "$skipped" ] || fail "subtests were skipped, so their cases were not run"
  missing=$(go_tests_passed "$log" "$test_name") || fail "$missing printed no --- PASS line (go test exited $status)"
  [ "$status" -eq 0 ] || fail "go test exited $status with no subtest failed"
  pass
  run_end
}

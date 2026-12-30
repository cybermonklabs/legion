#!/usr/bin/env bash
# What a script step gets from a whole-form run that cannot pass: people-f4outage-receipt.sh
set -uo pipefail
export PYTHONDONTWRITEBYTECODE=1
failed=0 work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
run() { # NAME DATABASE_URL WANT_RECEIPT
  local status
  mkdir -p "$work/$1"; : >"$work/$1.receipts"
  DATABASE_URL=$2 env -u BROKER_TEST_DATABASE_URL -u LEGION_TEST_PG_DSN TMPDIR="$work/$1" LEGION_E2E_CASE_RECEIPTS="$work/$1.receipts" \
    LEGION_FOLLOWER_CASE=dispatch-outage bash scripts/e2e/login-dispatch-follower.sh </dev/null >"$work/$1.log" 2>&1
  status=$?
  grep -vE '^\s*$|INFO|WARN|^FOLLOWER' "$work/$1.log" | cut -c1-500 | tail -12
  printf 'F4_RECEIPT %s exit %s want 1, receipt "%s" want "%s" after %ss\n' "$1" "$status" "$(cat "$work/$1.receipts")" "$3" "$SECONDS"
  [ "$status" = 1 ] && [ "$(cat "$work/$1.receipts")" = "$3" ] || failed=1
}
run no-database 'postgres://nobody:none@127.0.0.1:1/none?sslmode=disable' ''
overlay=scripts/e2e/lib/login-dispatch-outage.go.txt
sed -i 's/^	o := newOutage(t)$/	o := newOutage(t)\n	t.Fatal("this run is stopped before the outage")/' "$overlay"
git diff --stat -- "$overlay"
run stopped-early "$LEGION_TEST_PG_DSN" dispatch-outage
exit "$failed"

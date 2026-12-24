#!/usr/bin/env bash
set -uo pipefail

order=$PWD/packages/envoy/scripts/forced-order.sh
prepare=$PWD/packages/envoy/scripts/forced-order-prepare.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/forced-order.XXXXXX") || {
  echo "FAIL: mktemp could not make a scratch directory under ${TEST_TMPDIR:-/tmp}" >&2
  exit 1
}
trap 'rm -rf "$work"' EXIT
failures=0

fail() {
  echo "FAIL: $*" >&2
  failures=$((failures + 1))
}

mkdir -p "$work/bin" "$work/workspace/module" "$work/no-module"
cat >"$work/bin/go" <<'GO'
#!/usr/bin/env bash
case "$*" in
  "env GOWORK") printf '%s\n' "$FORCED_ORDER_TEST_WORKSPACE/go.work" ;;
  "work edit -json "*) printf '{"Use":[{"DiskPath":"./module"}],"Replace":null}\n' ;;
  *) echo "stand-in go: unexpected arguments: $*" >&2; exit 2 ;;
esac
GO
cat >"$work/bin/patch" <<'PATCH'
#!/usr/bin/env bash
echo "stand-in patch: unexpected call: $*" >&2
exit 2
PATCH
chmod +x "$work/bin/go" "$work/bin/patch"
printf 'go 1.24\n\nuse ./module\n' >"$work/workspace/go.work"
printf 'module example.com/module\n\ngo 1.24\n' >"$work/workspace/module/go.mod"
export PATH="$work/bin:$PATH" FORCED_ORDER_TEST_WORKSPACE="$work/workspace"

printf 'kept\n' >"$work/kept"
printf 'kept\n' >"$work/kept.sum"
out=$(workfile="$work/kept" bash "$order" -C "$work/no-module" ./x 2>&1)
status=$?
[ "$status" = 1 ] || fail "forced-order.sh on a directory with no go.mod exited $status, want 1: $out"
grep -q 'holds no go.mod' <<<"$out" || fail "forced-order.sh named no missing go.mod: $out"
[ -f "$work/kept" ] && [ -f "$work/kept.sum" ] ||
  fail "forced-order.sh's refusal removed the file the caller's workfile names, or its .sum"

out=$(output="$work/compiled" bash "$prepare" -C "$work/workspace/module" -out "$work/prepared" 2>&1)
status=$?
[ "$status" != 0 ] || fail "forced-order-prepare.sh ran past the stand-in go: $out"
strays=$(find "$work/workspace" -maxdepth 1 -name '.forced-order.*' -print)
[ -z "$strays" ] || fail "forced-order-prepare.sh left a workspace copy beside the workspace: $strays"
[ -f "$work/prepared/go.work" ] || fail "forced-order-prepare.sh wrote no go.work into -out: $out"

exit "$failures"

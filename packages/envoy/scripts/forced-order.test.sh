#!/usr/bin/env bash
# Tests for forced-order.sh and forced-order-prepare.sh run alone, with a stand-in go and patch
# and the declared jq: a refusal that comes before the build's own workspace copy exists removes
# no file that a workfile or output variable of the caller's environment names, and the
# preparation run alone writes its workspace copy into -out, not beside the workspace, whatever
# output the caller exported. Run by //packages/envoy/scripts:forced_order_test from the harness's
# copy of the runfiles' main tree.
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

# The stand-in go answers the two reads that come before the workspace copy: `go env GOWORK`
# names the workspace below, and `go work edit -json` lists its one module. Every later call is a
# read the cases never reach, so it fails, which stops the script at a refusal of its own. Both
# scripts check that patch is on PATH before the refusals the cases reach, and no case reaches a
# patch, so the stand-in patch refuses every call.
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

# forced-order.sh refuses a module directory that holds no go.mod after it set its exit trap.
printf 'kept\n' >"$work/kept"
printf 'kept\n' >"$work/kept.sum"
out=$(workfile="$work/kept" bash "$order" -C "$work/no-module" ./x 2>&1)
status=$?
[ "$status" = 1 ] || fail "forced-order.sh on a directory with no go.mod exited $status, want 1: $out"
grep -q 'holds no go.mod' <<<"$out" || fail "forced-order.sh named no missing go.mod: $out"
[ -f "$work/kept" ] && [ -f "$work/kept.sum" ] ||
  fail "forced-order.sh's refusal removed the file the caller's workfile names, or its .sum"

# The preparation run alone copies the workspace file into -out, and leaves nothing beside the
# workspace, though the caller exported the output forced-order.sh -compile sets.
out=$(output="$work/compiled" bash "$prepare" -C "$work/workspace/module" -out "$work/prepared" 2>&1)
status=$?
[ "$status" != 0 ] || fail "forced-order-prepare.sh ran past the stand-in go: $out"
strays=$(find "$work/workspace" -maxdepth 1 -name '.forced-order.*' -print)
[ -z "$strays" ] || fail "forced-order-prepare.sh left a workspace copy beside the workspace: $strays"
[ -f "$work/prepared/go.work" ] || fail "forced-order-prepare.sh wrote no go.work into -out: $out"

exit "$failures"

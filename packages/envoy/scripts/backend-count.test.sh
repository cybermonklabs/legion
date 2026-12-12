#!/usr/bin/env bash
# packages/envoy/scripts/backend-count.test.sh
#
# Tests backend-count.sh, the counter of each named test's passing runs on each store the registry
# holds, with a stub `go` first on PATH that prints a go test -json report the test writes, so no
# Go test runs. Each control must fail as it states, or this test fails, and each has a run beside
# it the counter must pass, so a counter that fails everything fails here too:
#
#   1. a report whose named test passed on every store the registry holds but memory fails the
#      counter, which prints `memory=0`; the same report with the memory pass added passes,
#      printing `aws=1 gcp=1 memory=1 onepassword=1`;
#   2. a registry directory that holds no store file (BACKEND_COUNT_REGISTRY) prints
#      `UNKNOWN: no registry file` and fails; the real registry, beside it, counts aws, gcp,
#      memory and onepassword;
#   3. the go test the counter runs passes `-tags testhooks`, the envoy module's base tag, which
#      every go test of the module in CI passes: the stub records the arguments it was given.
#
# It prints a PASS: or FAIL: line per property and then `backend-count.test.sh: passed` or
# `backend-count.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: packages/envoy/scripts/backend-count.test.sh
#
# Needs jq.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
COUNTER="$SCRIPT_DIR/backend-count.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

PASSED=0
FAILED=0
judge() { # <0 for a pass> <property> <what was seen>
  if [ "$1" = 0 ]; then
    PASSED=$((PASSED + 1))
    echo "PASS: $2"
  else
    FAILED=$((FAILED + 1))
    echo "FAIL: $2 ($3)"
  fi
}

mkdir -p "$WORK/bin"
cat >"$WORK/bin/go" <<'EOF'
#!/usr/bin/env bash
[ -z "${STUB_ARGS:-}" ] || printf '%s\n' "$@" >"$STUB_ARGS"
cat "$STUB_REPORT"
EOF
chmod +x "$WORK/bin/go"

ev() { jq -nc --arg a "$1" --arg t "$2" '{Action: $a, Package: "github.com/sjawhar/envoy/cmd/cipher", Test: $t}'; }

count() {
  local name="$1"
  shift
  set +e
  env PATH="$WORK/bin:$PATH" "$@" bash "$COUNTER" ./cmd/cipher/ -- TestNamed >"$WORK/$name.out" 2>"$WORK/$name.err"
  echo "$?" >"$WORK/$name.exit"
  set -e
}
seen() { printf 'exit %s, printed %s, stderr %s' "$(cat "$WORK/$1.exit")" "$(tr '\n' '|' <"$WORK/$1.out")" "$(tr '\n' '|' <"$WORK/$1.err")"; }

echo "backend-count.test.sh: control 1, no memory pass" >&2
{ ev pass TestNamed/aws; ev pass TestNamed/gcp; ev pass TestNamed/onepassword; ev pass TestNamed; } >"$WORK/no-memory.json"
count no-memory STUB_REPORT="$WORK/no-memory.json"
judge "$([ "$(cat "$WORK/no-memory.exit")" = 1 ] && grep -qxF 'TestNamed aws=1 gcp=1 memory=0 onepassword=1' "$WORK/no-memory.out" && echo 0 || echo 1)" \
  "control 1: a named test with no memory pass fails the counter, naming memory" "$(seen no-memory)"
{ ev pass TestNamed/aws; ev pass TestNamed/gcp; ev pass TestNamed/memory; ev pass TestNamed/onepassword; ev pass TestNamed; } >"$WORK/every.json"
count every STUB_REPORT="$WORK/every.json"
judge "$([ "$(cat "$WORK/every.exit")" = 0 ] && grep -qxF 'TestNamed aws=1 gcp=1 memory=1 onepassword=1' "$WORK/every.out" && echo 0 || echo 1)" \
  "control 1: the same test with a pass on every store passes" "$(seen every)"

echo "backend-count.test.sh: control 2, no registry file" >&2
mkdir -p "$WORK/empty-registry"
cp "$SCRIPT_DIR/../internal/cipher/secretstore/backends/backends.go" "$WORK/empty-registry/"
count no-registry STUB_REPORT="$WORK/every.json" BACKEND_COUNT_REGISTRY="$WORK/empty-registry"
judge "$([ "$(cat "$WORK/no-registry.exit")" = 1 ] && grep -q '^UNKNOWN: no registry file' "$WORK/no-registry.out" && echo 0 || echo 1)" \
  "control 2: a registry directory holding no store file is UNKNOWN" "$(seen no-registry)"

echo "backend-count.test.sh: control 3, --report reads a report without running go" >&2
set +e
bash "$COUNTER" --report "$WORK/every.json" -- TestNamed >"$WORK/report-ok.out" 2>"$WORK/report-ok.err"
echo "$?" >"$WORK/report-ok.exit"
bash "$COUNTER" --report "$WORK/no-memory.json" -- TestNamed >"$WORK/report-no-mem.out" 2>"$WORK/report-no-mem.err"
echo "$?" >"$WORK/report-no-mem.exit"
bash "$COUNTER" --report "$WORK/missing.json" -- TestNamed >"$WORK/report-missing.out" 2>"$WORK/report-missing.err"
echo "$?" >"$WORK/report-missing.exit"
{ ev pass TestNamed/aws; ev pass TestNamed/gcp; ev pass TestNamed/memory; ev pass TestNamed/onepassword; ev fail TestNamed; } >"$WORK/failed.json"
bash "$COUNTER" --report "$WORK/failed.json" -- TestNamed >"$WORK/report-fail.out" 2>"$WORK/report-fail.err"
echo "$?" >"$WORK/report-fail.exit"
set -e
judge "$([ "$(cat "$WORK/report-ok.exit")" = 0 ] && grep -qxF 'TestNamed aws=1 gcp=1 memory=1 onepassword=1' "$WORK/report-ok.out" && echo 0 || echo 1)" \
  "control 3: --report passes when every store passed" "$(seen report-ok)"
judge "$([ "$(cat "$WORK/report-no-mem.exit")" = 1 ] && grep -qxF 'TestNamed aws=1 gcp=1 memory=0 onepassword=1' "$WORK/report-no-mem.out" && echo 0 || echo 1)" \
  "control 3: --report fails when a store has no pass" "$(seen report-no-mem)"
judge "$([ "$(cat "$WORK/report-missing.exit")" = 1 ] && grep -q 'does not exist' "$WORK/report-missing.err" && echo 0 || echo 1)" \
  "control 3: --report fails on a missing report file" "$(seen report-missing)"
judge "$([ "$(cat "$WORK/report-fail.exit")" = 1 ] && grep -q '^FAIL ' "$WORK/report-fail.err" && echo 0 || echo 1)" \
  "control 3: --report fails when the report holds a failed test" "$(seen report-fail)"

echo "backend-count.test.sh: control 4, the base tag" >&2
count base-tag STUB_REPORT="$WORK/every.json" STUB_ARGS="$WORK/base-tag.args"
judge "$([ "$(cat "$WORK/base-tag.exit")" = 0 ] && [ "$(head -1 "$WORK/base-tag.args")" = test ] &&
  grep -qxF -- '-tags' "$WORK/base-tag.args" && [ "$(grep -A1 -xF -- '-tags' "$WORK/base-tag.args" | tail -1)" = testhooks ] &&
  echo 0 || echo 1)" \
  "control 4: the counter's go test passes -tags testhooks" "$(seen base-tag); arguments $(tr '\n' ' ' <"$WORK/base-tag.args")"

if [ "$FAILED" -ne 0 ]; then
  echo "backend-count.test.sh: failed ($FAILED of $((PASSED + FAILED)))"
  exit 1
fi
echo "backend-count.test.sh: passed"

#!/usr/bin/env bash
# Tests for edited-migrations-step.sh, the step of //packages/envoy:edited_migrations, over two
# stand-in commands that each record their arguments and exit with a given status:
#   - each pair of statuses (0, 0), (1, 0), (0, 1) and (2, 1) runs both commands with their
#     arguments, the second whatever the first returned, and exits 0, 1, 1 and 2, the first
#     non-zero status;
#   - an empty previous release reaches release-order as an empty argument, which release-order
#     refuses by the variable's name;
#   - a call with another count of arguments is a usage error that runs neither command.
#
# Run from anywhere: packages/envoy/scripts/edited-migrations-step.test.sh
set -euo pipefail

script="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/edited-migrations-step.sh"
work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT

passed=0 failed=0
# check <what> <got> <want>
check() {
  if [ "$2" = "$3" ]; then
    echo "  PASS: $1"
    passed=$((passed + 1))
  else
    printf '  FAIL: %s\n    got:  %s\n    want: %s\n' "$1" "$2" "$3"
    failed=$((failed + 1))
  fi
}

# The stand-ins append their name and each argument, in brackets, as one line to $STUB_CALLS, so
# an empty argument shows, and exit with $STUB_EDITED_EXIT and $STUB_RELEASE_EXIT.
cat > "$work/edited-migrations" <<'STUB'
#!/usr/bin/env bash
{ printf edited-migrations; printf ' [%s]' "$@"; echo; } >> "$STUB_CALLS"
exit "$STUB_EDITED_EXIT"
STUB
cat > "$work/release-order" <<'STUB'
#!/usr/bin/env bash
{ printf release-order; printf ' [%s]' "$@"; echo; } >> "$STUB_CALLS"
exit "$STUB_RELEASE_EXIT"
STUB
chmod +x "$work/edited-migrations" "$work/release-order"

# step <edited-migrations' status> <release-order's status> <argument>...: the script over the
# stand-ins with the arguments; its exit status in $status, its output in $out and the stand-ins'
# calls in $calls.
step() {
  local edited=$1 release=$2
  shift 2
  rm -f "$work/calls"
  status=0
  out=$(STUB_CALLS="$work/calls" STUB_EDITED_EXIT=$edited STUB_RELEASE_EXIT=$release bash "$script" "$@" 2>&1) || status=$?
  calls=$(cat "$work/calls" 2> /dev/null || true)
}

base=89abcdef0123456789abcdef0123456789abcdef
previous=0123456789abcdef0123456789abcdef01234567
both="edited-migrations [--base] [$base]
release-order [--previous-release] [$previous]"

for pair in "0 0 0" "1 0 1" "0 1 1" "2 1 2"; do
  read -r edited release want <<< "$pair"
  echo "case: edited-migrations exits $edited and release-order $release"
  step "$edited" "$release" "$work/edited-migrations" "$base" "$work/release-order" "$previous"
  check "exits $want" "$status" "$want"
  check "runs both, in order, with their arguments" "$calls" "$both"
done

echo "case: an empty previous release reaches release-order as an empty argument"
step 0 2 "$work/edited-migrations" "$base" "$work/release-order" ""
check "exits release-order's 2" "$status" 2
check "runs both, release-order with an empty previous release" "$calls" "edited-migrations [--base] [$base]
release-order [--previous-release] []"

echo "case: three arguments are a usage error"
step 0 0 "$work/edited-migrations" "$base" "$work/release-order"
check "exits 2" "$status" 2
check "runs neither command" "$calls" ""
check "prints the usage" "$out" "usage: edited-migrations-step.sh <edited-migrations> <base> <release-order> <previous release>"

echo
echo "Results: $passed passed, $failed failed"
[ "$failed" -eq 0 ]

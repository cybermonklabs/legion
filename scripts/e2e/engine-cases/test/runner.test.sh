#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../../../.." && pwd)
runner=$root/scripts/e2e/engine-cases.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

cat >"$work/old-legion" <<'EOF'
#!/usr/bin/env bash
printf 'legion: unknown command "engine" for "legion"\n' >&2
exit 2
EOF
cat >"$work/new-legion" <<'EOF'
#!/usr/bin/env bash
[[ $* == 'engine view --issue RIG-1' ]] || exit 2
printf 'warning: fixture diagnostic on stderr\n' >&2
printf '{"issue_key":"RIG-1","mode":"%s"}\n' "$ENGINE_FIXTURE_MODE"
EOF
chmod 700 "$work/old-legion" "$work/new-legion"
check() {
  local want_code=$1 want_word=$2 status=0 output
  shift 2
  output=$(bash "$runner" "$@" 2>"$work/stderr") || status=$?
  if [[ $status != "$want_code" || $output != "$want_word"* ]]; then
    printf 'wanted %s (exit %s); got exit %s and output:\n%s\n' "$want_word" "$want_code" "$status" "$output" >&2
    return 1
  fi
  printf '%s\n' "$output"
}

check 3 'UNKNOWN: legion engine view' a2-mode-probe --source "$work/old-legion" --issue RIG-1
ENGINE_FIXTURE_MODE=a1 check 1 'FAIL: RIG-1' a2-mode-probe --source "$work/new-legion" --issue RIG-1
ENGINE_FIXTURE_MODE=a2 check 0 'PASS: RIG-1' a2-mode-probe --source "$work/new-legion" --issue RIG-1
listing=$(bash "$runner" --list)
for name in a2-mode-probe backlog-freeze backlog-return feed-burst v-engine-replay v-engine-request-answer v-engine-run-epoch; do
  if [[ $'\n'$listing$'\n' != *$'\n'"$name"$'\n'* ]]; then
    printf 'engine case %s is missing from the inventory:\n%s\n' "$name" "$listing" >&2
    exit 1
  fi
done

status=0
output=$(env -u LEGION_E2E_SUBREAPER -u LEGION_TEST_PG_DSN bash "$runner" \
  v-engine-replay --control skip-snapshot-after-gap 2>&1) || status=$?
if [[ $status != 2 || $output != *'LEGION_TEST_PG_DSN is required'* ]]; then
  printf 'wanted the missing database refusal (exit 2); got exit %s:\n%s\n' "$status" "$output" >&2
  exit 1
fi

# shellcheck source=scripts/e2e/lib/backlog-freeze.sh
. "$root/scripts/e2e/lib/backlog-freeze.sh"
run_dir=$work
freeze_stop_ms=1700000000000
printf '%s\n' 1699999998000 1699999999000 1700000000000 >"$work/detached-before.log"
cp "$work/detached-before.log" "$work/detached-after.log"
printf '%s\n' 1700000010000 >>"$work/detached-after.log"
[[ $(freeze_late detached) == 0 ]]
printf '%s\n' 1700000010001 >>"$work/detached-after.log"
[[ $(freeze_late detached) == 1 ]]
: >"$work/detached-after.log"
if freeze_late detached; then echo 'an empty witness was treated as stopped' >&2; exit 1; fi

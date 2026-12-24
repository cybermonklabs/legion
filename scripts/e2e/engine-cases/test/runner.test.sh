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
bash "$runner" --list | grep -qxF a2-mode-probe

cat >"$work/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == test && $* == *'^TestEngineWaitOrder'* ]]
printf '%s\n' '{"Action":"pass","Test":"TestEngineWaitOrderE5/close-basis-a1"}'
printf '%s\n' '{"Action":"pass","Test":"TestEngineWaitOrderE5/close-basis-a2"}'
printf '%s\n' '{"Action":"pass","Test":"TestEngineWaitOrderE5/merger-exact-entry"}'
case "$WAIT_ORDER_FIXTURE" in
  complete) printf '%s\n' '{"Action":"pass","Test":"TestEngineWaitOrderE5/merger-any-entry"}';;
  incomplete) ;;
  test-first)
    printf '%s\n' '{"Action":"fail","Test":"TestEngineWaitOrderE5/merger-any-entry"}'
    exit 1
    ;;
esac
EOF
chmod 700 "$work/go"
wait_order_case() {
  local fixture=$1 want_status=$2 marker=$3 status=0 output
  output=$(env PATH="$work:$PATH" TMPDIR="$work" LEGION_TEST_PG_DSN=unit-fixture WAIT_ORDER_FIXTURE="$fixture" \
    bash "$runner" v-engine-wait-order 2>&1) || status=$?
  if [[ $status != "$want_status" || $output != *"$marker v-engine-wait-order:"* ]]; then
    printf 'wait-order %s: want %s (exit %s); got exit %s and:\n%s\n' "$fixture" "$marker" "$want_status" "$status" "$output" >&2
    return 1
  fi
  printf '%s: %s (exit %s)\n' "$fixture" "$marker" "$status"
}
wait_order_case test-first 1 FAIL
wait_order_case incomplete 3 UNKNOWN
wait_order_case complete 0 PASS

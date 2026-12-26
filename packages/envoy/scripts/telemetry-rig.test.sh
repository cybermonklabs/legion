#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/telemetry-rig.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/events"

backend="$work/bazel"
cat >"$backend" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$2" in
  *:telemetry_containers_one_record_test) name=TestOneRecord ;;
  *:event_store_containers_test_part_*) name=TestOneRecordThroughTheListenerPart${2##*_} ;;
  *:telemetry_containers_3_test) name=TestGithubUseViewsGiveTheHandCount ;;
  *) exit 2 ;;
esac
prefix=$'\026'
[ "$RIG_OUTPUT_MODE" != plain ] || prefix=
if [ "$name" = TestOneRecord ]; then
  case "$RIG_OUTPUT_MODE" in
    failed)
      printf '%s--- FAIL: %s (0.01s)\n' "$prefix" "$name"
      exit 0
      ;;
    missing)
      printf '%s--- PASS: %s/child (0.01s)\n' "$prefix" "$name"
      exit 0
      ;;
  esac
fi
printf '%s--- PASS: %s (0.01s)\n' "$prefix" "$name"
[ "$RIG_OUTPUT_MODE" != backend-failed ] || exit 3
SH
chmod +x "$backend"

run() {
  status=0
  output=$(RIG_OUTPUT_MODE="$1" BAZEL="$backend" TELEMETRY_RIG_OUTPUT="$work/$1.log" \
    bash "$script_dir/telemetry-rig.sh" --events "$work/events" 2>&1) || status=$?
}

run plain
check "plain successful results pass" "$(is "$status" 0)"
check "plain results are counted" "$(contains "$output" '^passed=10 failed=0$')"

run framed
check "framed successful results pass" "$(is "$status" 0)"
check "framed results are counted" "$(contains "$output" '^passed=10 failed=0$')"

run failed
check "a framed failure fails even when the backend exits zero" "$(is "$status" 1)"
check "the framed failure is counted rather than missing" "$(contains "$output" '^passed=9 failed=1$')"

run missing
check "a child result cannot replace its missing parent" "$(is "$status" 1)"
check "the missing parent is reported" "$(contains "$output" '^UNKNOWN: .*TestOneRecord ')"

run backend-failed
check "successful result text cannot hide a backend failure" "$(is "$status" 1)"
check "the successful cases remain counted on backend failure" "$(contains "$output" '^passed=10 failed=0$')"

summary "telemetry rig result verdicts"

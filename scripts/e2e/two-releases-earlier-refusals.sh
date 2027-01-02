#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
if [ -z "${TEST_SRCDIR:-}" ]; then
  cd "$root"
  exec bazel test //scripts:two_releases_earlier_refusals_test
fi

fixtures=(control-no-role-block model-not-listed legion-signoff-dispatch-down)
sources=(plan_test.go plan_test.go acceptance_status_test.go)
subtests=(
  "TestRegisterPlanTakesAPlanAndRefusesWithReasons/the refused registrations/version 2"
  "TestRegisterPlanTakesARoleARepositorysFileDefines/a role the file defines on a model the deployment does not list"
  "TestAnAcceptanceWhoseAnswerWasLostIsSentAgainUnderItsKey"
)
asserts=(
  "Reason: \"step 2 of task a names the role prober, which neither Legion, the plan nor the repository's .legion/roles defines.\""
  "Reason: \"step 2 of task a names the role fuzzer, whose model other-model the deployment does not list; it lists fuzz-model.\""
  "refused(t, signOff(), http.StatusBadGateway, \"DISPATCH_FAILED\")"
)

fail() {
  printf 'two-releases earlier refusals: FAIL: %s\n' "$*" >&2
  exit 1
}

runfile() {
  case $1 in
    /*) printf '%s\n' "$1" ;;
    *) printf '%s\n' "$TEST_SRCDIR/$1" ;;
  esac
}

built=$(runfile "${TWO_RELEASES_EARLIER_API:?the target names the earlier API test build in TWO_RELEASES_EARLIER_API}")
[ -x "$built/api.test" ] || fail "$built holds no api.test"
read -r commit ref <"$built/release" || fail "$built/release names no commit and tag"
[ -n "${LEGION_TEST_PG_DSN:-}" ] || fail "LEGION_TEST_PG_DSN is unset: the target's postgres service gives the tests their database"

depth=0
for index in "${!subtests[@]}"; do
  subtest=${subtests[$index]}
  source=$built/${sources[$index]}
  [ -f "$source" ] || fail "$built holds no ${sources[$index]} (${fixtures[$index]})"
  IFS=/ read -r -a names <<<"$subtest"
  ((${#names[@]} > depth)) && depth=${#names[@]}
  block=$(awk -v path="$subtest" '
    BEGIN { n = split(path, want, "/"); level = 1 }
    capture { print; if ($0 == last) exit; next }
    level == 1 && index($0, "func " want[1] "(t *testing.T) {") == 1 {
      if (n == 1) { last = "}"; capture = 1; print; next }
      level = 2; next
    }
    level > 1 && index($0, "t.Run(\"" want[level] "\", func(t *testing.T) {") {
      if (level == n) { match($0, /^\t*/); last = substr($0, 1, RLENGTH) "})"; capture = 1; print; next }
      level++
    }
  ' "$source")
  [ -n "$block" ] || fail "the earlier ${sources[$index]} has no test $subtest (${fixtures[$index]})"
  [[ $block == *"${asserts[$index]}"* ]] ||
    fail "the earlier test $subtest in ${sources[$index]} does not assert ${asserts[$index]} (${fixtures[$index]})"
done

pattern=''
for ((level = 0; level < depth; level++)); do
  alternatives=''
  for subtest in "${subtests[@]}"; do
    IFS=/ read -r -a names <<<"${subtest// /_}"
    ((level < ${#names[@]})) || continue
    case "|$alternatives|" in
      *"|${names[$level]}|"*) ;;
      *) alternatives+=${alternatives:+|}${names[$level]} ;;
    esac
  done
  pattern+=${pattern:+/}"^($alternatives)\$"
done

evidence=${TEST_UNDECLARED_OUTPUTS_DIR:-$TEST_TMPDIR}
output=$evidence/earlier-refusals.txt
status=0
(cd "$TEST_TMPDIR" && TMPDIR=$TEST_TMPDIR "$built/api.test" -test.v -test.count=1 -test.timeout=45s -test.run "$pattern") >"$output" 2>&1 || status=$?
cat "$output"
((status == 0)) || fail "the earlier API tests exited $status (-test.run $pattern)"
skipped=$(awk '/^ *--- (SKIP|FAIL): /' "$output")
[ -z "$skipped" ] || fail "the earlier API tests skipped or failed: $skipped"

said=''
for index in "${!subtests[@]}"; do
  name=${subtests[$index]// /_}
  awk -v line="--- PASS: $name (" 'index($0, line) { found = 1 } END { exit !found }' "$output" ||
    fail "the earlier API tests printed no --- PASS for $name (${fixtures[$index]}) under -test.run $pattern"
  said+=${said:+; }"${fixtures[$index]}: ${asserts[$index]} ($name)"
done
printf 'two-releases earlier refusals: PASS: the earlier release (%s, %s) gave each of its %d refusals in process, with no daemon: %s\n' \
  "${commit:0:7}" "$ref" "${#subtests[@]}" "$said"

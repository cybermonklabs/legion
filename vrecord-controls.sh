#!/usr/bin/env bash

controls=packages/envoy/internal/fanout/controls
active_patch=
failed_controls=0
passed_controls=0
only=("$@")

reverse_active() {
  [[ -n $active_patch ]] || return 0
  printf '=== reversing %s\n' "$active_patch"
  if ! git apply -R --check "$active_patch" || ! git apply -R "$active_patch"; then
    printf 'ERROR: could not reverse %s; stopping before another control\n' "$active_patch" >&2
    return 1
  fi
  active_patch=
  git diff --stat
}

cleanup() {
  reverse_active || exit 1
}

validate_log() {
  local log=$1 status=$2 test=$3 evidence=$4 line
  local named_failure=0 expected_failure=0 invalid_failure=0
  local top="^--- FAIL: ${test} \\([0-9.]+s\\)$"
  local invalid='\[build failed\]|\[setup failed\]|remote-case\.sh:|panic:|fatal error:|no tests to run|testwait:.*(before the test binary.s deadline|this give-up is collateral|the test binary.s deadline leaves)|test timed out|signal: (killed|terminated)'
  while IFS= read -r line || [[ -n $line ]]; do
    [[ $line =~ $top ]] && named_failure=1
    [[ $line =~ $evidence ]] && expected_failure=1
    [[ $line =~ $invalid ]] && invalid_failure=1
  done < "$log"
  if [[ $status -eq 1 && $named_failure -eq 1 && $expected_failure -eq 1 && $invalid_failure -eq 0 ]]; then
    return 0
  fi
  printf 'REJECTED: exit=%s named_failure=%s expected_assertion=%s compile_setup_or_timeout=%s; log=%s\n' \
    "$status" "$named_failure" "$expected_failure" "$invalid_failure" "$log" >&2
  return 1
}

proof() {
  local name=$1 kind=$2 selector=$3 evidence=$4 test log
  if [[ $kind == case ]]; then
    test=TestMarksV$selector
  else
    test=$selector
  fi
  log=$logdir/$name.$kind.$selector.log
  printf '=== control %s: %s %s; complete log %s\n' "$name" "$kind" "$selector" "$log"
  if [[ $kind == case ]]; then
    packages/envoy/internal/fanout/markcheck/remote-case.sh "$selector" 2>&1 | tee "$log"
    local statuses=("${PIPESTATUS[@]}")
  elif [[ $kind == marks ]]; then
    go -C packages/envoy test -p 1 -parallel 1 -count=1 -v -timeout 2m -run "^${selector}$" ./internal/fanout/marks/ 2>&1 | tee "$log"
    local statuses=("${PIPESTATUS[@]}")
  else
    go -C packages/envoy test -tags natslive -p 1 -parallel 1 -count=1 -v -timeout 5m -run "^${selector}$" "./internal/fanout/$kind/" 2>&1 | tee "$log"
    local statuses=("${PIPESTATUS[@]}")
  fi
  printf '=== control %s: %s %s exited %s; tee exited %s\n' "$name" "$kind" "$selector" "${statuses[0]}" "${statuses[1]}"
  if [[ ${statuses[1]} -ne 0 ]]; then
    printf 'REJECTED: complete output was not retained\n' >&2
    return 1
  fi
  validate_log "$log" "${statuses[0]}" "$test" "$evidence"
}

selected() {
  [[ ${#only[@]} -gt 0 ]] || return 0
  local name
  for name in "${only[@]}"; do
    [[ $name == "$1" ]] && return 0
  done
  return 1
}

control() {
  local name=$1 failed=0
  shift
  selected "$name" || return 0
  printf '=== control %s: git apply --check %s/%s.patch\n' "$name" "$controls" "$name"
  if ! git apply --check "$controls/$name.patch"; then
    printf 'FAILED CONTROL: %s could not apply\n' "$name" >&2
    ((failed_controls += 1))
    return 0
  fi
  printf '=== control %s: git apply %s/%s.patch\n' "$name" "$controls" "$name"
  if ! git apply "$controls/$name.patch"; then
    printf 'FAILED CONTROL: %s could not apply\n' "$name" >&2
    ((failed_controls += 1))
    return 0
  fi
  active_patch=$controls/$name.patch
  git diff --stat
  while [[ $# -gt 0 ]]; do
    proof "$name" "$1" "$2" "$3" || failed=1
    shift 3
  done
  reverse_active || exit 1
  if [[ $failed -eq 0 ]]; then
    ((passed_controls += 1))
    printf 'PROVED CONTROL: %s\n' "$name"
  else
    ((failed_controls += 1))
    printf 'FAILED CONTROL: %s\n' "$name" >&2
  fi
}

main() {
  only=("$@")
  known=(clock rewrite union first-64 empty-unknown decode-by-revision apply-without-decode answers-unanswered end-waits-decode end-skips-undecoded void-not-refused raise-not-unknown dropped-replay-retires drop-early mark-waits release-dropped-binding older-binding-takes release-gone-entry beside-take-answers-while-held)
for requested in "${only[@]}"; do
  found=0
  [[ $requested == mm-apply-releases-without-end ]] && found=1
  for suffix in "${known[@]}"; do
    [[ $requested == mm-vrecord-$suffix ]] && found=1
  done
  if [[ $found -eq 0 ]]; then
    printf 'Unknown control: %s\n' "$requested" >&2
    exit 2
  fi
done

root=$(git rev-parse --show-toplevel) || exit 1
cd "$root" || exit 1
logdir=$(mktemp -d "${TMPDIR:-/tmp}/vrecord-controls.XXXXXX") || exit 1
printf 'Complete control logs: %s\n' "$logdir"
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

control mm-vrecord-clock scan TestMarkedAtIsTheSourceTimestamp 'at the application:.*marked at' case Record1 'marked_at.*want the JetStream timestamp'
control mm-vrecord-rewrite scan TestMarkedAtIsTheSourceTimestamp "after the retry's answer:.*marked at" case Record1 "after the owner's retry.*marked_at"
control mm-vrecord-union marks TestVisibilityTable 'differing lists:' case Record2 'two different lists:.*want unknown'
control mm-vrecord-first-64 marks TestVisibilityTable '65 keys:' case Record2 '65 project keys:'
control mm-vrecord-empty-unknown marks TestVisibilityTable 'an empty shared list:' case Record2 'a shared empty list:'
control mm-vrecord-decode-by-revision scan TestTheOwnerCheckReadsEachContextsAuthorityFromAnEarlierRevision 'while every part read is blocked:.*did not answer' case Record2 'to take the later head revision:.*did not hold|the earlier decode.*did not answer'
control mm-vrecord-apply-without-decode scan TestTheOwnerCheckReadsEachContextsAuthorityOnceAPartReadAnswers 'while the part read does not answer.*fan-out answered' case Record2Unanswered "while the first mark's part read is held:.*(record|copy)"
control mm-vrecord-answers-unanswered scan TestTheOwnerCheckReadsEachContextsAuthorityOnceAPartReadAnswers 'while the part read does not answer.*fan-out answered' case Record2Unanswered 'while its part read is held, fan-out answered the first mark'
control mm-vrecord-end-waits-decode scan TestTheOwnerCheckReadsEachContextsAuthorityExceptAtTheOwnersEndA 'while the head stays undecoded.*end.*answered|end \(a\).*end answers.*none of the one wanted|end \(a\).*did not answer' case Record2Unanswered 'end \(a\).*end answers.*none of the one wanted'
control mm-vrecord-end-skips-undecoded scan TestTheOwnerCheckReadsEachContextsAuthorityAfterTheOwnersEndBOnceItsReadAnswers 'requested no retirement.*read.s release' case Record2Unanswered 'undecoded context once its read names.*did not hold'
control mm-vrecord-void-not-refused scan TestTheOwnerCheckReadsEachContextsAuthorityOfAnUndecodableVoidHead 'beside a void head:.*did not answer' case Record2Undecodable 'first mark beside a void head:.*did not answer' case Record2FencedAbsent "retry once the fence is released:.*answered none"
control mm-vrecord-raise-not-unknown scan TestTheOwnerCheckReadsEachContextsAuthorityExceptForAHigherN 'higher N is answered.*want applied' case Record2Undecodable 'higher N beside a void head:.*did not hold|higher N beside a void head:.*want unknown'
control mm-vrecord-dropped-replay-retires marks TestANinthPriorEndDropsTheOldest "the dropped end's replay:" case Record4Core "the dropped end's replay.*want no write, no retirement"
control mm-vrecord-drop-early marks TestANinthPriorEndDropsTheOldest 'a ninth entry: prior_ends' case Record4Core 'the ninth entry: prior_ends'
control mm-vrecord-mark-waits marks TestANinthPriorEndDropsTheOldest 'mark over an ended record of 8 entries.*want a Retake' case Record4Core 'mark once more over the ended record'
control mm-vrecord-release-dropped-binding marks TestReleasedByTable 'a lower generation whose entry was dropped:' case Record4Core "dropped binding's context.*want it held"
control mm-vrecord-older-binding-takes marks TestApplyMarkTable 'ApplyMark:' case Record4Core "older binding's mark against an ended record"
control mm-apply-releases-without-end scan TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext 'owner requested.*want none|owner requested.*past three bounds'
control mm-vrecord-release-gone-entry scan TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContextWithItsEndKeyGone 'late context of the binding whose end key went:.*owner requested' case Record4 'late context beside the third binding.s standing mark:.*requested the retirement'
control mm-vrecord-beside-take-answers-while-held marks TestAnOlderBindingsEndBAppliesBesideATakeWaitingOnAnUnansweredHead "the end \(b\) while the head's read does not answer:" case Record2UnansweredFifthAndSixth "while the read is held, fan-out answered the older binding's end \(b\)"

  printf 'Control summary: %s proved, %s failed; complete logs: %s\n' "$passed_controls" "$failed_controls" "$logdir"
  [[ $failed_controls -eq 0 ]]
}

if [[ ${BASH_SOURCE[0]:-$0} == "$0" ]]; then
  main "$@"
fi

#!/usr/bin/env bash
# people-kindtime.sh tests | clock NAME... | faults NAME...: the time of a sign-in's question for the person's kind
set -uo pipefail
export GOMAXPROCS=8
quiet() { grep -vE ' INFO | WARN |"level":"(INFO|WARN)"|^=== |^\s*--- (SKIP|PASS)|_test.go:[0-9]+: > |^go: downloading' | cut -c1-500; }
T='TestASignInWhosePartsTakeAllTheirTimeIsAnsweredWithinItsBudget|TestAKeptFullMemberSignsInWhileTheQuestionToDispatchStillWaits|TestAYoungAnswerLetsAPersonInWhenNoTimeIsLeftToAsk|TestTheKeptKindIsReadInTheTimeOfItsCaller'
C=./internal/cipher
mode=$1; shift
case $mode in
tests)
  for tags in '' testhooks; do
    go -C packages/envoy vet -tags "$tags" $C/natscallout/ $C/projectaccess/... $C/hold/ $C/oauth/ ./cmd/cipherd/ 2>&1 | quiet; printf 'KIND_VET [%s] EXIT %d\n' "$tags" "${PIPESTATUS[0]}"
  done
  go -C packages/envoy test -tags testhooks -count=1 -timeout 20m $C/natscallout/ $C/projectaccess/... $C/hold/ $C/oauth/ 2>&1 | quiet; printf 'KIND_PACKAGES_EXIT %d\n' "${PIPESTATUS[0]}"
  go -C packages/envoy test -tags testhooks -count=1 -timeout 20m -v -run 'PersonsKind|LastAnswer|LimitedMember|RestrictedMember|ConfiguredS' ./cmd/cipherd/ 2>&1 | grep -E '^(---|ok|FAIL|panic)|_test.go:[0-9]+: [^>]' | grep -v 'the sign-in for\|the sign-in of' | cut -c1-300; printf 'KIND_CIPHERD_EXIT %d\n' "${PIPESTATUS[0]}"
  go -C packages/envoy test -tags testhooks -count=1 -timeout 20m $C/requests/ >/tmp/beside.log 2>&1 & beside=$!
  go -C packages/envoy test -tags testhooks -count=20 -timeout 20m -v -run "^($T)\$" $C/natscallout/ $C/projectaccess/ 2>&1 | grep -E '^(--- |ok|FAIL|panic)' | awk '{print $1, $2, $3}' | sort | uniq -c; printf 'KIND_TWENTY_EXIT %d\n' "${PIPESTATUS[0]}"
  go -C packages/envoy test -tags testhooks -count=5 -timeout 20m -run 'AtTheHub' $C/projectaccess/ 2>&1 | quiet; printf 'KIND_HUB_FIVE_EXIT %d\n' "${PIPESTATUS[0]}"
  go -C packages/envoy test -tags testhooks -count=5 -timeout 20m -run 'TestTheHubJudgesByDispatchsLastAnswerWhileDispatchIsAway' ./cmd/cipherd/ 2>&1 | quiet; printf 'KIND_LAST_ANSWER_FIVE_EXIT %d\n' "${PIPESTATUS[0]}"
  wait "$beside"; printf 'KIND_BESIDE_EXIT %d\n' $?; tail -n 2 /tmp/beside.log | cut -c1-300
  ;;
clock)
  go -C packages/envoy test -tags testhooks -count=20 -timeout 20m -v -run "^($T)\$" $C/natscallout/ $C/projectaccess/ 2>&1 | grep -E '^ *(--- |ok|FAIL|panic)' | awk '{print $1, $2, $3}' | sort | uniq -c; printf 'CLOCK_TWENTY_EXIT %d\n' "${PIPESTATUS[0]}"
  d=$(mktemp -d)
  bash scripts/e2e/login-dispatch-follower.sh --case dispatch-outage --short --evidence-dir "$d/outage" 2>&1 | grep -v 'consider keeping it under' | tail -n 40 | cut -c1-400; printf 'CLOCK_OUTAGE_EXIT %d\n' "${PIPESTATUS[0]}"
  printf 'CLOCK_OUTAGE_TRY_AGAIN %s of %s events\n' "$(grep -c path_try_again "$d/outage/events.jsonl")" "$(wc -l <"$d/outage/events.jsonl")"
  bash wipcheck/why.sh "$@"; printf 'CLOCK_FAULTS_EXIT %d\n' $?
  for tags in '' testhooks; do
    go -C packages/envoy vet -tags "$tags" $C/natscallout/ $C/projectaccess/... ./cmd/cipherd/ 2>&1 | quiet; printf 'CLOCK_VET [%s] EXIT %d\n' "$tags" "${PIPESTATUS[0]}"
  done
  go -C packages/envoy test -tags testhooks -count=1 -timeout 20m $C/natscallout/ $C/projectaccess/... 2>&1 | grep -v 'consider keeping it under' | quiet; printf 'CLOCK_PACKAGES_EXIT %d\n' "${PIPESTATUS[0]}"
  go -C packages/envoy test -tags testhooks -count=1 -timeout 20m -v -run 'PersonsKind|LastAnswer|ConfiguredS|Clock' ./cmd/cipherd/ 2>&1 | grep -E '^(---|ok|FAIL|panic)|_test.go:[0-9]+: [^>]' | grep -v 'the sign-in for\|the sign-in of' | cut -c1-300; printf 'CLOCK_CIPHERD_EXIT %d\n' "${PIPESTATUS[0]}"
  git checkout -q -- packages; git status --short | grep -v wipcheck | head; bash wipcheck/people-each-gazelle.sh 2>&1 | grep -E '^EACH|^ERROR|BUILD.bazel|^[+-]'
  ;;
faults)
  bash wipcheck/why.sh "$@"; printf 'KIND_FAULTS_EXIT %d\n' $?
  ;;
esac

#!/usr/bin/env bash
# people-kindtime.sh tests | faults NAME...: the time of a sign-in's question for the person's kind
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
faults)
  bash wipcheck/why.sh "$@"; printf 'KIND_FAULTS_EXIT %d\n' $?
  ;;
esac

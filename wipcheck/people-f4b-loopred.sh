#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestTheFollower.*|TestAQuestionWithoutAUsableAnswerWaitsAndMovesNoDeadline|TestAnAnswerThatContradictsIsToldAtOnceAndChangesNothing)$' ./internal/login/people
rc=$?
printf 'F4B_LOOP_RED_EXIT %d\n' "$rc"
exit "$rc"

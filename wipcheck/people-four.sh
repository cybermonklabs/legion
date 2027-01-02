#!/usr/bin/env bash
# people-four.sh: the four tests of cmd/cipherd that were red in a run of the whole package, three times, each alone
set -uo pipefail
for t in TestTheBinaryEndsARevokedGrantsWebSocketWithinTenSeconds TestTheEndCallAnswersOnlyWhenBothAreStored TestACommandEndsOnTheOldPathWithTheRealSignIn TestPresentOrRenewedFirstListBlocksAReplacement; do
  c=3; [ $t = TestPresentOrRenewedFirstListBlocksAReplacement ] && c=1
  go -C packages/envoy test -tags testhooks -count=$c -timeout 30m -v -run "^$t\$" ./cmd/cipherd 2>&1 | grep -E '^--- |^ *--- FAIL|^ok|^FAIL|^panic|_test\.go:[0-9]+:|no tests' | grep -v 'POST /v1' | cut -c1-400 | tail -40; printf 'FOUR_%s_EXIT %d\n' $t "${PIPESTATUS[0]}"; done

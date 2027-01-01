#!/usr/bin/env bash
# people-ln9-kept.sh: the test of the kept connections, twenty times with the race detector off and five with it on
for args in "-count=20" "-race -count=5"; do
  # shellcheck disable=SC2086
  go -C packages/envoy test -tags testhooks $args -timeout 15m -v -run 'TestABurstOfQuestionsReusesTheConnectionsOfTheOneBefore' ./internal/ciphertoken 2>&1 | grep -aE '^(--- |ok|FAIL|panic|#|WARNING)|_test\.go:[0-9]+:' | sort | uniq -c | cut -c1-300 | head -40; echo "KEPT_${args// /}_EXIT ${PIPESTATUS[0]}"
done

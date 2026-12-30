set -uo pipefail
bash wipcheck/people-revb-vet.sh
(cd packages/envoy; go test -tags testhooks -count=1 ./internal/login/people/ ./internal/cipher/ends/ ./internal/cipher/dispatchread/ 2>&1) | tail -5; echo "LAST_PACKAGES ${PIPESTATUS[0]}"
(cd packages/envoy; go test -tags testhooks -count=1 -v -timeout 600s -run 'TestOneLostProject|TestLimitedMemberLoss|TestASignInAtTheHubTakesOneTrip|TestARestoredListLetsNobodyIn' ./cmd/cipherd/ 2>&1) | grep -E '^ *--- |^(ok|FAIL|panic)|_test.go:[0-9]+: [^>]*(want|=|the hub|was cut)' | cut -c1-300 | tail -40; echo "LAST_CIPHERD ${PIPESTATUS[0]}"
sed 's/head -n 3/head -n 8/; s/1-520/1-1600/' wipcheck/why.sh > wipcheck/why-long.sh
bash wipcheck/why-long.sh nats-people-dropped-name-not-queued nats-people-restore-mark-undoes-an-answer nats-people-restore-marked-only-at-start 2>&1 | grep -E 'WHY|PASS|UNKNOWN|MISSED' | cut -c1-1800; echo "LAST_FAULT ${PIPESTATUS[0]}"

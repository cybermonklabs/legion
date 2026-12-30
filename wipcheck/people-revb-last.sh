set -uo pipefail
bash wipcheck/people-revb-vet.sh
(cd packages/envoy; go test -tags testhooks -count=1 -v -timeout 600s -run 'TestOneLostProject|TestLimitedMemberLoss|TestARestoredListLetsNobodyIn' ./cmd/cipherd/ 2>&1) | grep -E '^ *--- |^(ok|FAIL|panic)|_test.go:[0-9]+: [^>]*(want|=|the hub|was cut)' | cut -c1-300 | tail -40; echo "LAST_CIPHERD ${PIPESTATUS[0]}"
sed 's/head -n 3/head -n 8/; s/1-520/1-1600/' wipcheck/why.sh > wipcheck/why-long.sh
bash wipcheck/why-long.sh nats-people-dropped-name-not-queued 2>&1 | grep -E 'WHY|PASS|UNKNOWN|MISSED' | cut -c1-1800; echo "LAST_FAULT ${PIPESTATUS[0]}"

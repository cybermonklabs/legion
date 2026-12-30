set -uo pipefail
bash wipcheck/people-revb-vet.sh
(cd packages/envoy; go test -tags testhooks -count=1 -v -timeout 600s -run 'TestOneLostProject|TestLimitedMemberLoss|TestARestoredListLetsNobodyIn' ./cmd/cipherd/ 2>&1) | grep -E '^ *--- |^(ok|FAIL|panic)|_test.go:[0-9]+: [^>]*(want|=|the hub|was cut)' | cut -c1-300 | tail -40; echo "LAST_CIPHERD ${PIPESTATUS[0]}"

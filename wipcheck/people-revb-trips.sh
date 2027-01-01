set -uo pipefail
bash wipcheck/people-revb-vet.sh
(cd packages/envoy; go test -tags testhooks -count=1 -v -run 'TestAListTakesTheSameTrips' ./internal/login/people/ 2>&1) | cut -c1-400; echo "TRIPS_ONCE ${PIPESTATUS[0]}"
(cd packages/envoy; go test -tags testhooks -count=20 -run 'TestAListTakesTheSameTrips' ./internal/login/people/ 2>&1) | cut -c1-400; echo "TRIPS_TWENTY ${PIPESTATUS[0]}"
(cd packages/envoy; go test -tags testhooks -count=1 ./internal/login/people/... ./internal/cipher/ends/ ./internal/cipher/dispatchread/ ./internal/cipher/projectaccess/... ./internal/cipher/projectrepos/... ./internal/cipher/sessionpath/ ./internal/cipher/sessionlist/ ./internal/cipher/natscallout/ ./internal/cipher/logindb/ 2>&1) | grep -E '^(ok|FAIL|panic|---)|_test.go:[0-9]+: [^>]' | cut -c1-400; echo "TRIPS_PACKAGES ${PIPESTATUS[0]}"
bash wipcheck/why.sh nats-people-one-insert-a-loss 2>&1 | grep -E 'WHY|PASS|FAIL|UNKNOWN|MISSED' | cut -c1-700; echo "TRIPS_FAULT ${PIPESTATUS[0]}"
bash wipcheck/people-revb-gazelle.sh 2>&1 | grep -vE 'Loading|Analyzing|^\s*$|INFO|Extracting|Starting' | tail -25

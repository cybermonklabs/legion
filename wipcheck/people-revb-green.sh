set -uo pipefail
bash wipcheck/people-revb-vet.sh; cd packages/envoy
go test -tags testhooks -count=1 ./internal/login/people/... ./internal/cipher/ends/ ./internal/cipher/dispatchread/ ./internal/cipher/projectaccess/... ./internal/cipher/projectrepos/... 2>&1 | grep -vE '^\s*\{' | cut -c1-600 | tail -60; echo "GREEN_PACKAGES ${PIPESTATUS[0]}"
go test -tags testhooks -count=1 -v -timeout 600s -run 'TestARestoredListLetsNobodyIn|TestTheBinaryFollowsDispatch|TestTheFollowersQuestionSays|TestACutHasBegunOnce|TestApplyingDispatchLossStarts|TestTheConfiguredSource|TestOneLostProjectGetsNewAuthority|TestNobodyIsLetIn|TestACopyWithoutItsHub' ./cmd/cipherd/ 2>&1 | grep -E '^\s*--- |_test.go:[0-9]+|^(ok|FAIL|panic)|undefined|cannot' | cut -c1-600 | tail -60; echo "GREEN_CIPHERD ${PIPESTATUS[0]}"

set -uo pipefail; cd packages/envoy
go test -tags testhooks -count=1 -run 'TestAListThatTakesAwayManyThings|TestApplyQueuesSemanticLosses' ./internal/login/people/ 2>&1 | cut -c1-600; echo "RED_PEOPLE ${PIPESTATUS[0]}"
go test -tags testhooks -count=1 -run 'TestARedirectIsAnAnswer' ./internal/cipher/dispatchread/ 2>&1 | cut -c1-600; echo "RED_REDIRECT ${PIPESTATUS[0]}"
go test -tags testhooks -count=1 -timeout 300s -run 'TestARestoredListLetsNobodyIn' ./cmd/cipherd/ 2>&1 | grep -vE '^\s*\{' | cut -c1-600 | tail -40; echo "RED_LIVE ${PIPESTATUS[0]}"

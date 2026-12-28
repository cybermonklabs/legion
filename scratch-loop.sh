set -o pipefail
STAGE() { echo "STAGE $* $(date -u +%T)"; }
git add -A >/dev/null 2>&1
cd packages/envoy
STAGE vet; go vet ./natsgrant ./natslayout/... ./internal/cipher/... ./internal/roleservice/... ./internal/rolestore/... ./rolescenarios ./cmd/... ./listenerwire/... 2>&1 | tail -8; echo vet done
STAGE grants; go test ./natsgrant ./natslayout/... ./internal/cipher/natscallout ./internal/cipher/oauth ./cmd/role-service 2>&1 | grep -aE '^ *--- FAIL|^ok|^FAIL|_test.go:|Error' | cut -c1-240 | head -40
go test ./natsgrant -v -run 'TestOnlyDispatchsGrantReachesItsOutboxInbox' 2>&1 | grep -aE '^--- |^ok|^FAIL'
cd infra
STAGE goldens; go test ./core -run 'TestEachStepRendersItsGolden' -update-step-goldens 2>&1 | tail -3; git diff --stat -- . ; echo "golden diff above, empty is right"
STAGE infra vet; go vet ./... 2>&1 | tail -5; go vet -tags natslive ./core ./gcp 2>&1 | tail -5
STAGE infra; go test ./core ./gcp ./cmd/... ./census/... 2>&1 | grep -aE '^ *--- FAIL|^ok|^FAIL|_test.go:|Error' | cut -c1-240 | head -40
STAGE infra live; go test -tags natslive ./core -run 'Role|Dispatch' 2>&1 | grep -aE '^ *--- FAIL|^ok|^FAIL|_test.go:|Error' | cut -c1-240 | head -40

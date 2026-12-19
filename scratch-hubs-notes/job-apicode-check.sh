set -uo pipefail
cd packages/envoy
echo "== vet"; go vet ./internal/dispatch/api/apicode/ ./internal/dispatch/api/ ; echo "vet exit $?"
echo "== apicode tests"; go test -count=1 -v ./internal/dispatch/api/apicode/ 2>&1 | grep -E '^(--- |ok|FAIL|PASS)'; echo "apicode tests exit ${PIPESTATUS[0]}"
echo "== openapi --check"; go run ./cmd/dispatch openapi --check; echo "openapi exit $?"
cd ../..
git fetch -q --filter=blob:none --unshallow origin '+refs/heads/main:refs/remotes/origin/main' 2>/dev/null || git fetch -q --filter=blob:none origin '+refs/heads/main:refs/remotes/origin/main'
B=$(git merge-base HEAD origin/main); echo "merge base $B"
git diff --exit-code --stat "$B" HEAD -- packages/contracts/schemas/dispatch-openapi packages/contracts/schemas/dispatch-openapi-v2; echo "entry diff exit $?"

set -uo pipefail; cd packages/envoy
P="./internal/login/people/... ./internal/cipher/ends/ ./internal/cipher/dispatchread/ ./internal/cipher/projectaccess/... ./internal/cipher/projectrepos/... ./internal/cipher/sessionpath/ ./internal/cipher/sessionlist/ ./internal/cipher/natscallout/ ./internal/cipher/logindb/ ./internal/cipher/api/ ./internal/cipher/oauth/ ./internal/cipher/enroll/ ./internal/cipher/hold/ ./internal/cipher/requests/ ./internal/dispatch/api/ ./ciphertest/ ./cmd/cipherd/"
go vet $P 2>&1 | cut -c1-300 | head -60; echo "VET_PLAIN ${PIPESTATUS[0]}"
go vet -tags testhooks $P 2>&1 | cut -c1-300 | head -60; echo "VET_HOOKS ${PIPESTATUS[0]}"

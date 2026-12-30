set -uo pipefail; cd packages/envoy
P="./internal/login/people/... ./internal/cipher/ends/ ./internal/cipher/dispatchread/ ./internal/cipher/projectaccess/... ./internal/cipher/projectrepos/... ./internal/cipher/sessionpath/ ./internal/cipher/sessionlist/ ./internal/cipher/natscallout/ ./internal/cipher/logindb/ ./internal/cipher/api/ ./internal/cipher/oauth/ ./internal/cipher/enroll/ ./internal/cipher/hold/ ./internal/cipher/requests/ ./internal/dispatch/api/ ./ciphertest/ ./cmd/cipherd/"
go vet $P >/tmp/revb-vet.txt 2>&1; echo "VET_PLAIN $?"; grep -v "^go: downloading" /tmp/revb-vet.txt | cut -c1-300 | sed -n 1,60p
go vet -tags testhooks $P >/tmp/revb-vet.txt 2>&1; echo "VET_HOOKS $?"; grep -v "^go: downloading" /tmp/revb-vet.txt | cut -c1-300 | sed -n 1,60p

#!/usr/bin/env bash
# people-rejoin-early.sh: vet and the tests that the join of findings 2, 3, 5 and 6 reaches, before finding 1 and 4 are in
set -uo pipefail
bash wipcheck/people-revb-vet.sh
(cd packages/envoy; go test -tags testhooks -count=1 ./internal/login/people/... ./internal/cipher/ends/ ./internal/cipher/dispatchread/ ./internal/cipher/projectaccess/... ./internal/cipher/projectrepos/... ./internal/cipher/sessionpath/ ./internal/cipher/sessionlist/ ./internal/cipher/natscallout/ ./internal/cipher/logindb/ ./internal/cipher/config/ 2>&1) | grep -E '^(ok|FAIL|panic|---)|_test.go:[0-9]+: [^>]' | cut -c1-400 | tail -60; echo "EARLY_PACKAGES ${PIPESTATUS[0]}"
(cd packages/envoy; go test -tags testhooks -count=1 -timeout 2400s ./cmd/cipherd/ 2>&1) | grep -E '^ *--- FAIL|^(ok|FAIL|panic)|_test.go:[0-9]+: [^>]' | cut -c1-400 | tail -80; echo "EARLY_CIPHERD ${PIPESTATUS[0]}"

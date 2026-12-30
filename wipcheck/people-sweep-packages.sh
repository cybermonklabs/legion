#!/usr/bin/env bash
# people-sweep-packages.sh: every test of oauthstore and of the broker's packages that import it
cd packages/envoy || exit 1
go test -tags testhooks -count=1 -timeout 20m ./internal/cipher/oauthstore/ ./internal/cipher/oauth/ ./internal/cipher/api/ ./internal/cipher/approval/ ./internal/cipher/ciphertest/... ./internal/cipher/config/ ./internal/cipher/enroll/... ./internal/cipher/identity/boot/ ./internal/cipher/machine/ ./internal/cipher/proxy/ ./internal/cipher/requests/ ./internal/cipher/store/ ./cmd/cipherd/
rc=$?
echo "SWEEP_PACKAGES_EXIT $rc"
exit $rc

#!/usr/bin/env bash
# people-answer-packages.sh: every test of each package that the change reaches
cd packages/envoy || exit 1
go test -tags testhooks -count=1 -timeout 20m ./internal/cipher/projectaccess/... ./internal/cipher/hold/ ./internal/cipher/oauth/ ./internal/cipher/api/ ./internal/cipher/approval/ ./internal/cipher/enroll/ ./internal/cipher/requests/ ./internal/cipher/proxy/ ./internal/cipher/machine/ ./internal/cipher/natscallout/ ./internal/cipher/store/ ./cmd/cipherd/
rc=$?
echo "ANSWER_PACKAGES_EXIT $rc"
exit $rc

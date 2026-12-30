#!/usr/bin/env bash
# people-sweep-packages.sh: every test of the changed packages and of the broker's packages that import them
cd packages/envoy || exit 1
go test -tags testhooks -count=1 -timeout 20m ./internal/cipher/... ./cmd/cipherd/
rc=$?
echo "SWEEP_PACKAGES_EXIT $rc"
exit $rc

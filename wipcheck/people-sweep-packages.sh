#!/usr/bin/env bash
# people-sweep-packages.sh: every test of the changed packages and of the broker's packages that use the token store or login's tables
cd packages/envoy || exit 1
p=(); for x in oauthstore store/... logindb sessionlist sessionpath natscallout natshold oauth api requests projectaccess/... hold machine; do p+=("./internal/cipher/$x"); done
go test -tags testhooks -count=1 -timeout 20m "${p[@]}" ./cmd/cipherd/
rc=$?
echo "SWEEP_PACKAGES_EXIT $rc"
exit $rc

#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
. "$root/scripts/e2e/lib/loopback-dsn.sh"
require_loopback_env db_host LEGION_TEST_PG_DSN "this proof creates and drops databases there"
: "${DIRECT_REVIEW_ARTIFACTS:?point to the legacy, candidate, registrar-426 and registrar-435 installations and the four unpacked npm packages}"
[[ $DIRECT_REVIEW_ARTIFACTS == /* ]] || { echo 'DIRECT_REVIEW_ARTIFACTS must be absolute' >&2; exit 2; }
(
  cd "$DIRECT_REVIEW_ARTIFACTS"
  sha256sum --check --strict <<'HASHES'
a3cf02c81af38c4e4ae63ef2578219851828c36cc7752a49248b84867cfd10de  pi-legion-34.0.5/package/dist/legion.js
ab714eb5f5be5f3c5344140457f02002bed40f6af7a72bbc05400549ec8cf7b1  pi-legion-35.26.1/package/dist/legion.js
4ce5eca18be62a407f89a9f63c0f6979ed176fa5b3237197c3e2febb75b01a0e  claude-envoy-17.0.7/package/dist/envoy-channel.js
4f4c346ac46a4356a5091f17c3f5c8190e67f4a25b9339612de2746828b39947  claude-envoy-18.25.1/package/dist/envoy-channel.js
HASHES
)
run=${DIRECT_REVIEW_RUN:-'^TestInstalledDirectReviewQualification$'}
stamp=$(bash "$root/packages/envoy/scripts/nats-server-stamp.sh")
read -ra stamp_args <<<"$stamp"
log_dir=${TEST_UNDECLARED_OUTPUTS_DIR:-${TMPDIR:-/tmp}}
log=$(mktemp "$log_dir/direct-review-qualification.XXXXXXXX")
env LEGION_E2E_CHECKOUT_ROOT="$root" \
  DIRECT_REVIEW_CLIENT_DRIVERS="$root/scripts/e2e/lib" \
  go -C "$root/packages/daemon" test -tags=e2e -p 4 -count=1 -timeout 35m -v \
  -run "$run" "${stamp_args[@]}" ./internal/daemon 2>&1 | tee "$log"
grep -Eq '^=== RUN +TestInstalledDirectReviewQualification/[^/]+/[^/]+' "$log" ||
  { echo "No installed qualification case matched $run" >&2; exit 1; }

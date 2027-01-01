#!/usr/bin/env bash
# people-lostsix-refs.sh BASE: the two tests of dispatch/refs that were red with this change, on the change and on its base in one pod, in turn; then the whole package once on each side
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
own=$(git rev-parse HEAD); base=$1; git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q --no-tags --depth=1 origin "$base" || exit 9
side() { git checkout -q -f --detach "$2" || { echo "SIDE $1 no checkout"; exit 9; }; echo "SIDE $1 $(git rev-parse 'HEAD^{tree}') $(date -u +%T)"; }
tests() {
  go -C packages/envoy test -tags testhooks -count="$2" -timeout 25m -v ${3:+-run "$3"} ./internal/dispatch/refs >/tmp/r.log 2>&1; rc=$?
  grep -aE '^(--- |ok|FAIL|panic|#)|\.go:[0-9]+:[0-9]+: ' /tmp/r.log | grep -aE "FAIL|^ok|^panic|^#|TestIssueCountReads|TestAVersionStores|:[0-9]+:[0-9]+: " | cut -c1-200 | sort | uniq -c
  grep -aE 'this build names|backlink_comment_blocks_cost_test.go:[0-9]+: [^s]' /tmp/r.log | cut -c1-420; echo "SIDE $1 EXIT $rc $(date -u +%T)"
}
T='^(TestIssueCountReadsCommentBlocksAsASet|TestAVersionStoresWhatTheStatementOfEveryExcerptStores)$'
side change "$own"; tests change-two 5 "$T"; side base "$base"; tests base-two 5 "$T"; tests base-package 1 ""; side change "$own"; tests change-package 1 ""; tests change-two-again 5 "$T"; side base "$base"; tests base-two-again 5 "$T"

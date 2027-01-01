#!/usr/bin/env bash
# people-lostnext8-cipher.sh BASE: the whole package that asks the broker about a token, and each package whose tests make such a client, with only what fails; then the same package on BASE
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
echo "CIPHER_TREE $(git rev-parse 'HEAD^{tree}')"; bad=0
t() { go -C "$1/packages/envoy" test -tags testhooks -count=1 -p 2 -timeout 20m "${@:3}" >/tmp/$2.log 2>&1; rc=$?; grep -aE '^(ok|FAIL|panic|#)|^ *--- FAIL|_test\.go:[0-9]+:' /tmp/$2.log | grep -av 'cloned from' | cut -c1-420 | head -60; echo "CIPHER_$2_EXIT $rc"; [ "$rc" = 0 ] || bad=1; }
t . CHANGE ./internal/ciphertoken/... ./cmd/listener ./internal/lossdispatchtest/... ./internal/dispatch/store/dpopreplay ./internal/cipher/oauth ./internal/cipher/proxy
git fetch -q --no-tags --depth 1 origin "$1"; git worktree add -q --detach /tmp/base "$1" && t /tmp/base BASE ./internal/ciphertoken
echo "CIPHER_EXIT $bad"; exit $bad

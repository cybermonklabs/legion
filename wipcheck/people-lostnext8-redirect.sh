#!/usr/bin/env bash
# people-lostnext8-redirect.sh: the redirect of a token's question: its test, and the whole package
echo "REDIRECT_TREE $(git rev-parse 'HEAD^{tree}')"
go -C packages/envoy test -tags testhooks -count=1 -timeout 10m -v -run 'TestARedirectOfTheBrokersAddressIsNoAnswer' ./internal/ciphertoken 2>&1 | grep -aE '^(--- |ok|FAIL|panic|#)|^ +--- |\.go:[0-9]+:' | cut -c1-400; rc=${PIPESTATUS[0]}; echo "REDIRECT_TEST_EXIT $rc"
exit "$rc"

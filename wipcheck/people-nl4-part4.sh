#!/usr/bin/env bash
# people-nl4-part4.sh: the rows of part 4 without their code, and the auth service's list of rights that it signs
bash wipcheck/people-nl4-red.sh a-store-whose-account TestOperatorIsExactly a-session-hears one-login-writes-and-answers-a-service a-stores-operator; r=$?; git diff --stat -- packages | tail -1
cd packages/envoy && go vet -tags testhooks ./internal/cipher/natscallout && go test -tags testhooks -count=1 -v -timeout 15m -run 'Level|Grants|Operator' ./internal/cipher/natscallout 2>&1 | grep -aE '^(--- |FAIL|ok|panic)|Error|_test.go:' | cut -c1-500 | head -60; l=${PIPESTATUS[0]}
echo "RED_EXIT $r LEVEL_EXIT $l"; exit $((r+l))

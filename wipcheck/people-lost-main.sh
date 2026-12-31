#!/usr/bin/env bash
# people-lost-main.sh BASE PACKAGE PATTERN: the named tests on BASE's own packages
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
base=$1; git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q origin "$base" || exit 2
git diff --name-only --diff-filter=A "$base" HEAD -- packages | xargs -r rm -f
git checkout -q -f "$base" -- packages || exit 2
echo "=== differs from $base in $(git diff --name-only "$base" -- packages | wc -l) files of packages"; cd packages/envoy || exit 2
timeout 120 go mod download 2>&1 | tail -1
go test -tags testhooks -count=1 -timeout 25m -v -run "$3" "$2" 2>&1 | grep -E '^(---|ok|FAIL|panic|#)|_test\.go:[0-9]+:' | grep -v 'storetest: dispatch_test' | cut -c1-500; rc=${PIPESTATUS[0]}; echo "=== rc=$rc"; exit "$rc"

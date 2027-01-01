#!/usr/bin/env bash
# Fails, naming each file, when the tested tree holds a planted failure under tests/planted/:
#   FAIL                  fails on every run
#   fail-on-test-branch   fails on every try of a push to a test branch (CI_TEST_BRANCH=1), and
#                         passes on a pull request
#   fail-once             fails on the first try of a push to a test branch (CI_TEST_BRANCH=1 and
#                         CI_RUN_ATTEMPT=1), and passes on a rerun and on a pull request
# tests/ci.sh sets CI_TEST_BRANCH and CI_RUN_ATTEMPT through --test_env.
set -euo pipefail
planted() {
	find -L tests/planted -type f -name "$1" 2>/dev/null | sort || true
}
test_branch=${CI_TEST_BRANCH:-0}
attempt=${CI_RUN_ATTEMPT:-1}
echo "test branch=$test_branch run attempt=$attempt"
failed=0
report() {
	if [ -n "$2" ]; then
		echo "$1:"
		echo "$2"
		failed=1
	fi
}
report "planted failure in the tested tree" "$(planted FAIL)"
if [ "$test_branch" = 1 ]; then
	report "planted failure on a test branch, every try" "$(planted fail-on-test-branch)"
	if [ "$attempt" = 1 ]; then
		report "planted failure on a test branch, first try only (run attempt 1)" "$(planted fail-once)"
	fi
fi
if [ "$failed" = 1 ]; then
	exit 1
fi
echo "no planted failure"

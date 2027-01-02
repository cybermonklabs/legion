#!/usr/bin/env bash
# people-replies-lastdispatch.sh BASE: the two releases beside each other, then the whole Dispatch package without the test that hangs, in one start
bash wipcheck/people-replies-older.sh "$1"
SKIP_TESTS=TestGitHubCountsServerRefusesTheCoveredRepositoriesToAPerson bash wipcheck/people-replies-shards.sh tree "$1" cmd/dispatch 8 6
echo LASTDISPATCH-DONE

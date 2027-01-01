#!/usr/bin/env bash
# people-p4b.sh NAME...: the four new rows of part 4 without their code, then the named stored faults
bash wipcheck/people-nl4-red.sh a-store-whose-account a-session-hears one-login-writes-and-answers-a-service; r=$?; echo "RED_EXIT $r left $(git diff --name-only -- packages | wc -l)"
bash wipcheck/people-again.sh "$@"; f=$?; echo "FAULTS_EXIT $f"; exit $((r+f))

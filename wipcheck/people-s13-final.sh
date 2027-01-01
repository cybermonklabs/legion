#!/usr/bin/env bash
# s13-final.sh: both vets and the packages that the last state changes, then the new test with one transaction at a time (red), then the cost of an end
set -uo pipefail
D=./internal/cipher; P=packages/envoy/internal/cipher/enroll
bash wipcheck/people-ends-check.sh "$D/enroll $D/oauthstore $D/store/serviceends $D/requests $D/store ./cmd/cipherd" "$D/enroll $D/oauthstore $D/store/serviceends $D/store $D/oauth $D/api ./cmd/cipherd $D/requests"; rc=$?
printf 'FINAL_PACKAGES_EXIT %d\n' "$rc"
sed -i 's/^const endedAtATime = 4$/const endedAtATime = 1/' $P/service_end.go; grep -c '^const endedAtATime = 1$' $P/service_end.go
bash wipcheck/people-ends-named.sh 'TestWhatAnEndEnds/an_account_with_more_sessions' $D/enroll; printf 'FINAL_ONE_AT_A_TIME_EXIT %d (1 is right)\n' "$?"
git checkout -q -- $P
bash wipcheck/people-ends-cost.sh
exit "$rc"

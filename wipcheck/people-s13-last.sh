#!/usr/bin/env bash
# people-s13-last.sh: both vets and the packages that end a service, on the last head
set -uo pipefail
D=./internal/cipher
bash wipcheck/people-ends-check.sh "$D/enroll $D/store/serviceends $D/requests $D/api ./cmd/cipherd" "$D/store/serviceends $D/proxy $D/api ./cmd/cipherd"; rc=$?
printf 'LAST_PACKAGES_EXIT %d\n' "$rc"; exit "$rc"

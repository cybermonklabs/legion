#!/usr/bin/env bash
# people-ends-seventeen.sh: both vets and the packages that an ended pod's enrollments and the end call concern
D=./internal/cipher
exec bash wipcheck/people-ends-check.sh "$D/enroll $D/requests ./cmd/cipherd" "$D/enroll $D/api ./cmd/cipherd $D/requests"

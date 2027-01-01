#!/usr/bin/env bash
# people-opsign3.sh: the operator's two routes on today's main: the whole api package, and cipherd's cases of them
bash wipcheck/people-gotest.sh ./internal/cipher/api ./internal/cipher/enroll ./internal/cipher/oauth ./cmd/cipherd -count=1 -timeout 40m; echo "GREEN-PART exit $?"

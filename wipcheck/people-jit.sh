#!/usr/bin/env bash
# people-jit.sh: what the batch read of 21,700 tokens costs, main's text and ours, with and without JIT; then the whole function as it is and with jit off in its batch
set -uo pipefail
go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestScratchBatch$' ./internal/cipher/oauthstore | grep -E 'SCRATCH|FAIL|panic|_test.go|^ok'
sed -i "s/select set_config('enable_seqscan', 'off', true)\`/select set_config('enable_seqscan', 'off', true), set_config('jit', 'off', true)\`/" packages/envoy/internal/cipher/oauthstore/store.go; git diff --stat; echo SCRATCH_WITH_THE_REPAIR
go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestScratchBatch$' ./internal/cipher/oauthstore | grep -E 'SCRATCH GetAccess|FAIL|panic|_test.go|^ok'

#!/usr/bin/env bash
# people-ends-refs.sh: the generated refusal lists as this tree makes them, as a diff
set -uo pipefail
export GOMAXPROCS=12
go -C packages/envoy run ./cmd/cipher-refgen --refusals "$PWD" > /tmp/refusals.json; printf 'ENDS_REFGEN_EXIT %d\n' "$?"
cp /tmp/refusals.json packages/envoy/cmd/cipher-refgen/testdata/refusals.json
UPDATE_REFUSAL_CORPUS=1 go -C packages/envoy test -count=1 -run 'TestTheRefusalCorpusIsWhatTheBrokerWrites' ./internal/cipher/oauth; printf 'ENDS_CORPUS_EXIT %d\n' "$?"
echo ENDS_DIFF_BEGIN
git diff -- packages/envoy/cmd/cipher-refgen/testdata packages/envoy/internal/cipher/oauth/testdata
echo ENDS_DIFF_END

#!/usr/bin/env bash
# people-revoke.sh: the revocation check in its airlock mode on the candidate of this commit
set -uo pipefail
export TMPDIR=${TMPDIR:-/tmp}; c=$(git rev-parse HEAD); b=$TMPDIR/cipherd-revoke
go -C packages/envoy build -ldflags "-X main.buildCommit=$c" -o "$b" ./cmd/cipherd || exit 3
cd packages/envoy; CIPHER_BINARY=$b CIPHER_COMMIT=$c REVOCATION_CHECK_SUMMARY=$TMPDIR/revoke-summary.jsonl bash scripts/revocation-check.sh airlock 2>&1 | cut -c1-400 | tail -60; printf 'REVOKE_EXIT %d\n' "${PIPESTATUS[0]}"
cut -c1-260 "$TMPDIR/revoke-summary.jsonl" | tail -40

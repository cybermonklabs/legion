#!/usr/bin/env bash
# the row about a Dispatch that does not answer, as it is and with its fault
here=$(cd "$(dirname "$0")" && pwd); root=$(cd "$here/.." && pwd); cd "$root/packages/envoy" || exit 1
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"; unset NO_PROXY no_proxy
go vet ./cmd/cipherd ./internal/cipher/logindb; echo "=== vet rc=$?"
one() { go test -count="$2" -v -timeout 4m -run '^TestADispatchThatDoesNotAnswerIsNoFailedReadOfADatabase$' ./cmd/cipherd 2>&1 | grep -E '^ *--- |^(ok|FAIL|panic)|_test.go:[0-9]+: [^>]|cannot use|undefined' | cut -c1-500; echo "=== CASE $1 rc=${PIPESTATUS[0]}"; }
one none 3
patch -d "$root" -p1 --no-backup-if-mismatch <"$here/failed-judgement-as-no-answer.patch" || exit 1
one failed-judgement-as-no-answer 1

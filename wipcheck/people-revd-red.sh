#!/usr/bin/env bash
# people-revd-red.sh FAULT RUN: the named tests of cmd/cipherd with one fault of projectaccess applied
set -uo pipefail
export GOMAXPROCS=8
git apply "packages/envoy/internal/cipher/projectaccess/testdata/mutants/$1.patch" || exit 9
go -C packages/envoy test -tags testhooks -count=1 -timeout 10m -v -run "$2" ./cmd/cipherd/ 2>&1 | grep -vE ' INFO | WARN |"level":"(INFO|WARN)"|^=== |^\s*--- SKIP' | cut -c1-400
rc=${PIPESTATUS[0]}; printf 'REVD_RED_EXIT %d\n' "$rc"
git apply -R "packages/envoy/internal/cipher/projectaccess/testdata/mutants/$1.patch"

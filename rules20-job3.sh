#!/usr/bin/env bash
# rules20-job3.sh: MmRules20's third scratch job for INFRA-9512 (scratch commits only): vet
# markcheck, CR75 scaled, CR75 scaled under its control, CR75 record.
set -uo pipefail
cd "$(dirname "$0")"
e=packages/envoy
c=$e/internal/fanout/controls
lines() { grep -E '^(--- |    --- |ok |FAIL|panic)|_test\.go:[0-9]+'; }
echo "== vet"
(cd "$e" && go vet -tags natslive ./internal/fanout/markcheck/ && go vet -tags natslive,markcheck_scaled ./internal/fanout/markcheck/) && echo vet-ok
echo "== CR75 scaled"
$e/internal/fanout/markcheck/remote-case.sh Copy15CR75 scaled 2>&1 | lines
echo "== CR75 scaled under mm-vcopy-cr75-change-by-other-record-only"
git apply "$c/mm-vcopy-cr75-change-by-other-record-only.patch" && git diff --stat
$e/internal/fanout/markcheck/remote-case.sh Copy15CR75 scaled 2>&1 | lines
git apply -R "$c/mm-vcopy-cr75-change-by-other-record-only.patch" && git diff --stat
echo "== CR75 record"
$e/internal/fanout/markcheck/remote-case.sh Copy15CR75 2>&1 | lines

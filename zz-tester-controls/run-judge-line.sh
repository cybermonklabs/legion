#!/usr/bin/env bash
# Throwaway (INFRA-7548 tester): the request line of a stream broken after its first write, at the
# head and on the clean-close build, each counted by the access-log judge of c-limits.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
C=$root/zz-tester-controls
api=$root/packages/envoy/internal/dispatch/api
out=/work/judge
mkdir -p "$out"
cp -- "$C/zz_broken_stream_line_test.go" "$api/"
cp -- "$C/zz_judge_line_test.go" "$root/packages/envoy/loadtest/"
line() { # name
  (cd "$root/packages/envoy" && ZZ_LINE_OUT=$out/$1.line GOWORK=off go test -count=1 -v -run '^TestZZBrokenStreamLine$' ./internal/dispatch/api) >"$out/$1.log" 2>&1
  echo "LINE $1: go test exit $?"
  grep -E 'ZZ-LINE' "$out/$1.log" | cut -c1-700
}
line head
git -C "$root" apply "$C/stream-clean-close.patch" && echo "CONTROL stream-clean-close: $(git -C "$root" diff --stat -- packages/envoy | tail -1)"
line clean-close
git -C "$root" checkout -q -- packages/envoy/internal/dispatch/api/issue_list_stream.go
(cd "$root/packages/envoy" && ZZ_LINES="$out/head.line $out/clean-close.line" GOWORK=off go test -count=1 -v -run '^TestZZJudgeLine$' ./loadtest/) >"$out/judge.log" 2>&1
echo "JUDGE: go test exit $?"
grep -E 'ZZ-JUDGE|FAIL|panic' "$out/judge.log" | head -10 | cut -c1-400

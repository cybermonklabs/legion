#!/usr/bin/env bash
# people-judge.sh: the tests of the hub's switch for a judge of sign-ins, and its planted faults
set -uo pipefail; export GOMAXPROCS=10; OUT=$(mktemp); DIR=packages/envoy/infra
run() { go -C $DIR test -tags testhooks -count=1 -timeout "$1" -v -run "$2" "${@:3}" 2>&1 | grep -E '^ *--- (FAIL|SKIP)|^--- PASS|^ok|^FAIL|^panic|_test\.go:[0-9]+:|^#|\.go:[0-9]+:[0-9]+|Error:|expected|actual' | cut -c1-400 | sed -n 1,60p >"$OUT"; local e=${PIPESTATUS[0]}; cat "$OUT"; if grep -qE 'build failed|setup failed|no tests to run' "$OUT"; then return 99; fi; return "$e"; }
named() { echo "== $1 ($2 is right)"; run "${@:3}"; printf 'JUDGE_%s_EXIT %d (%s is right)\n' "$1" "$?" "$2"; }
back() { git checkout -q HEAD -- packages/envoy; }
if [ "${1:-}" != servers ]; then
named CORE 0 15m '.' ./core ./render ./aws/rendering $(cd packages/envoy/infra && ls -d ./barrierread ./stepread 2>/dev/null)
DIR=packages/envoy named LEVEL 0 5m '.' ./natslevel
for f in packages/envoy/infra/core/testdata/mutants/nats-login-judge-*.patch packages/envoy/infra/core/testdata/mutants/nats-file-entry-*level.patch; do n=$(basename $f .patch)
  patch -p1 --fuzz=0 <$f >/dev/null || { echo "JUDGE_MUT_${n}_EXIT does not apply"; back; continue; }
  k=./core; while read -r h v; do if [ "$h" = package: ]; then k=./${v#./infra/}; else IFS=/ read -r a b <<<"$v"; r="^$a\$"; [ -n "$b" ] && r="$r/^$b\$"; named "MUT_$n" 1 6m "$r" $k; fi; done < <(sed -nE 's/^# (package:) /\1 /p; s/^# must fail: /fail: /p' $f)
  back; done
else DIR=packages/envoy named SERVERS 0 20m '^TestLoginLevelHubAsksAJudgeToo$|^TestLoginLevelHubChangesALevel$/^judge' ./internal/cipher/natscallout; fi

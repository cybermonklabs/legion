#!/usr/bin/env bash
# usage: everyposition.sh <name>:<commit>:<every nth position>:<new|old>...
set -uo pipefail
root=$PWD here=$(cd "$(dirname "$0")" && pwd)
export GOWORK=off; O=/work/tmp/older H=packages/envoy/internal/dispatch/store; mkdir -p "$O/up"
for v in 20270101142001 20270101142003 20270101142004 20270101142006; do cp "$root/$H/migrations/${v}"_*.up.sql "$O/up/" || exit 70; done
sha256sum "$O"/up/*
env | grep -aoE '^[A-Z_]*(DATABASE_URL|PG_DSN)=' | sort
rc=0
for v in "$@"; do
  if [[ $v == overlay=* ]]; then base64 -d <<<"${v#overlay=}" | tar -xz -C "$here" && echo "OVERLAY $(sha256sum "$here"/*.go.txt | cut -c1-12 | tr '\n' ' ')" || exit 70; continue; fi
  IFS=: read -r n sha every kind <<<"$v"
  cd "$root" && { git cat-file -e "$sha" 2>/dev/null || git fetch --quiet --depth 1 --no-tags https://github.com/cybermonklabs/legion.git "$sha" || exit 70; }
  mkdir -p "$O/$n" && git archive "$sha" packages/contracts packages/envoy | tar -x -C "$O/$n" || exit 70
  cp "$here/everyposition.go.txt" "$O/$n/$H/zz_tester_everyposition_test.go"; cp "$here/$kind.go.txt" "$O/$n/$H/zz_tester_kind_test.go"
  cd "$O/$n/packages/envoy" && go test -tags testhooks -c -o "$O/$n.test" "./${H#packages/envoy/}" || { echo "NOT BUILT $n"; rc=71; continue; }
  echo "=== CASE $n $sha every $every"; began=$(date +%s)
  cd "$O/$n/$H" && ZZ_UP=$O/up ZZ_EVERY=$every "$O/$n.test" -test.v -test.count=1 -test.timeout 50m -test.parallel 6 -test.run '^TestZZTester' > "$O/out" 2>&1; got=$?
  grep -aE 'zz_tester_|^ *--- |^(PASS|FAIL|panic)|keysOwed' "$O/out" | cut -c1-900
  [ $got = 0 ] || { rc=1; echo "TAIL OF THE FAILED CASE"; tail -n 60 "$O/out" | cut -c1-600; }
  echo "=== END $n exit $got after $(($(date +%s) - began)) s"
done
exit $rc

#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
T=TestTheDaemonStopsItsTaskConfirmationBeforeClosingItsStore; W=$(mktemp -d); mkdir -p $W/out
one() { c=$1; D=$W/$c; mkdir -p $D; git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git $c && git archive $c | tar -x -C $D || { echo "BISECT $c no tree"; return; }
 (cd $D/packages/daemon && go test -c -o $W/$c.test ./internal/daemon) || { echo "BISECT $c no build"; return; }
 for n in 1 2 3; do (cd $D/packages/daemon/internal/daemon && timeout 400 $W/$c.test -test.run "^$T\$" -test.timeout 390s -test.v > $W/out/$c.$n 2>&1); r=$?
 echo "BISECT $c try $n exit $r pass $(grep -acE "^--- PASS: $T " $W/out/$c.$n) $(grep -aoE 'took [0-9]+ tasks to work alone' $W/out/$c.$n | head -1)"; done; }
for c in ba5f4cfa1bd2811522eae577e91876d353c5c60e 25b975d8ec61269670d156365837107fbc2c99ec 30d662ce0507061b4e1e66ac2b0907293d6195b9 d55e163e8f3736e6f4a9f30705dbfca655962784; do one $c; done
for r in $(ls $W/out); do grep -qE "^--- PASS: $T " $W/out/$r && P=$r; done
[ -n "${P:-}" ] && { echo "== daemon log of a pass: $P"; grep -aE '"msg"|msg=|level=' $W/out/$P | cut -c1-330 | head -120; }; echo "== end"

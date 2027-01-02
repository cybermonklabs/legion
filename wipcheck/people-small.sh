#!/usr/bin/env bash
# people-small.sh: the named tests of a session path's limit and of the operator's step to native, green and then red without each part; then the seven rewritten faults; then both packages whole
set -uo pipefail; export GOMAXPROCS=10; OUT=$(mktemp)
P=packages/envoy/internal/cipher A=$PWD/packages/envoy/internal/cipher/api
run() { go -C packages/envoy test -tags testhooks -count=1 -timeout "$1" -v -run "$2" "${@:3}" 2>&1 | grep -E '^ *--- (FAIL|SKIP)|^--- PASS|^ok|^FAIL|^panic|_test\.go:[0-9]+:|^#|\.go:[0-9]+:[0-9]+' | cut -c1-360 | sed -n 1,30p >"$OUT"; local e=${PIPESTATUS[0]}; cat "$OUT"; if grep -q 'build failed' "$OUT"; then return 99; fi; return "$e"; }
named() { echo "== $1 ($2 is right)"; run "${@:3}"; printf 'SMALL_%s_EXIT %d (%s is right)\n' "$1" "$?" "$2"; }
back() { git checkout -q HEAD -- packages/envoy; }
without() { # NAME TIMEOUT REGEX PACKAGE FILE OLD NEW
  python3 -I - "$5" "$6" "$7" <<'PY' || { echo "SMALL_$1_EXIT edit failed"; back; return; }
import sys
f,old,new=sys.argv[1:]
t=open(f).read(); assert t.count(old)==1,(f,t.count(old),old); open(f,'w').write(t.replace(old,new))
PY
  named "$1" 1 "$2" "$3" "$4"; back; }
LIM='^(TestTheRequestsForASessionsPathHaveALimitOfTheirOwn|TestTheRateLimitOfASessionsPathAnswersInTheGeneralForm|TestEveryAccountAndPageRouteHasABucketIsolationRow|TestTheIntrospectionBucketIs2800ASecondBurst22400)$'
STEP='^(TestTheOperatorsStepToNativeStoresOnlyWhereNothingIsKnown|TestASenselessChangeIsInvalid|TestARestoreStoresThePathWhateverWasStored|TestWhatRefusesARestoresRequest)$'
API='^(TestAnInvalidChangeIsRefusedWithoutTheDatabase|TestTheMoveToolMovesNoSessionFromAnyPath)$'
named LIMIT 0 10m "$LIM" ./internal/cipher/api
named STEP 0 10m "$STEP" ./internal/cipher/sessionpath
named API 0 10m "$API" ./internal/cipher/api
without SHARED_LIMIT 5m "$LIM" ./internal/cipher/api $P/api/server.go 'if s.refuseBearer(w, r, s.sessionPathLimiter) {' 'if s.refuseAccountAddress(w, r, route.Handler.power) {'
without NATIVE_OVER_A_CHANGE 5m "$STEP" ./internal/cipher/sessionpath $P/sessionpath/change.go '	if path == Legacy {
		free =' '	if path != "" {
		free ='
without MOVER_TO_NATIVE 5m "$STEP" ./internal/cipher/sessionpath $P/sessionpath/change.go 'return r.From == FromAny || r.From == FromNone && r.To == string(Native)' 'return r.From == FromAny'
without MEND_TO_LEGACY 5m "$STEP" ./internal/cipher/sessionpath $P/sessionpath/change.go 's.setPath(ctx, tx, r.Session, Path(r.To), logindb.NewID(), now)' 's.setPath(ctx, tx, r.Session, Legacy, logindb.NewID(), now)'
for m in api:empty-values-before-the-caller api:mover-from-any sessionpath:lapsed-row-kept-by-the-step sessionpath:refusal-read-before-the-lock sessionpath:restore-of-an-id-that-native-cannot-name sessionpath:step-over-a-change-to-native sessionpath:unknown-change-repeat-under-a-new-link; do
  p=${m%%:*} n=${m#*:}; f=$P/$p/testdata/mutants/nats-session-path-$n.patch
  patch -p1 --fuzz=0 <$f >/dev/null || { echo "SMALL_MUT_${n}_EXIT does not apply"; back; continue; }
  while read -r t; do IFS=/ read -r a b <<<"$t"; r="^$a\$"; [ -n "$b" ] && r="$r/^$b\$"; named "MUT_$n" 1 6m "$r" ./internal/cipher/$p; done < <(sed -n 's/^# must fail: //p' $f)
  back; done
go -C packages/envoy test -tags testhooks -count=1 -timeout 30m ./internal/cipher/sessionpath ./internal/cipher/api ./cmd/cipherd ./cmd/cipher-refgen 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$' | cut -c1-400 | tail -60; printf 'SMALL_PACKAGES_EXIT %d\n' "${PIPESTATUS[0]}"
git status --short -- packages/envoy | sed -n 1,5p

#!/usr/bin/env bash
# people-s13-first.sh [MODE]: the tests of an end that is stored before everything else, green and then red without each part of the change
set -uo pipefail; export GOMAXPROCS=10
E=packages/envoy/internal/cipher/enroll A=packages/envoy/internal/cipher/api S=packages/envoy/internal/cipher/store
ROW=TestAnEndedServiceGetsNothingWhileItsRowIsHeld FULL=TestAnEndIsStoredWhileItsPodKeepsEachConnectionWaiting
T="^(TestAnEndAndARightWaitForEachOther|TestAPodKeepsItsFirstEndAndAnAccountItsLast|TestABrokerConnectionRunsAtReadCommittedOnARepeatableReadDatabase|$ROW|$FULL|TestWhatAnEndEnds|TestAnEndedPodHandsNothingOn|TestNoRightEscapesAnEnd|TestTheOperatorEndsAPodOrAnAccount|TestWhatRefusesAnEnd|TestAnEndWhereNothingIsCutStandsAtTheRoutesAlone|TestNoOperatorRouteTakesTheTokenOfAnEndedPod|TestAnEndThatTheLoginCannotStoreLeavesNothingThere|TestADaemonsMintWaitsForAnEndBeforeItHoldsItsProject)$"
run() { go -C packages/envoy test -tags testhooks -count=1 -timeout "$1" -v -run "$2" "${@:3}" 2>&1 | grep -E '^ *--- (FAIL|SKIP)|^--- PASS|^ok|^FAIL|^panic|Error:|Messages:|expected|actual|_test\.go:[0-9]+:|^#|^[a-z/]+[a-z_0-9]*\.go:[0-9]+:[0-9]+|^ +(want|got)' | grep -v 'storetest: ' | cut -c1-500 | awk '!seen[$0]++' | sed -n 1,60p; return "${PIPESTATUS[0]}"; }
named() { echo "== $1 ($2 is right)"; run "${@:3}"; printf 'FIRST_%s_EXIT %d (%s is right)\n' "$1" "$?" "$2"; }
back() { git checkout -q HEAD -- packages/envoy; }
without() { # NAME TIMEOUT REGEX PACKAGE FILE OLD NEW [FILE OLD NEW]...
  local n=$1 limit=$2 tests=$3 package=$4; shift 4
  python3 -I - "$@" <<'PY' || { echo "FIRST_${n}_EXIT edit failed"; back; return; }
import sys
a=sys.argv[1:]
for f,old,new in zip(a[::3],a[1::3],a[2::3]):
    t=open(f).read(); assert t.count(old)==1,(f,t.count(old),old); open(f,'w').write(t.replace(old,new))
PY
  named "$n" 1 "$limit" "$tests" "$package"; back; }
named ALL 0 15m "$T" ./internal/cipher/store/serviceends ./internal/cipher/store ./internal/cipher/enroll ./internal/cipher/oauthstore ./internal/cipher/api
named MANY 0 15m '^(TestNoRightEscapesAnEnd|TestWhatAnEndEnds)$' -count=20 ./internal/cipher/enroll
[ "${1:-all}" = green ] && exit 0
OLD=$(git log --format=%H -1 --grep='gets nothing while somebody holds its row')
if [ -n "$OLD" ]; then
  git checkout -q "$OLD" -- $E/service_end.go $S/serviceends/serviceends.go $S/store.go $A/handlers_nats_ends.go $A/handlers_nats_hold.go $A/nats_hold_reader.go $A/handlers_session_path.go $A/server.go $A/routes_table.go
  named "BEFORE_$(git rev-parse --short=12 "$OLD")" 1 4m "^($ROW|$FULL)$" ./internal/cipher/api; back
else echo "FIRST_BEFORE_EXIT no commit"; fi
without STORE_OVER_THE_POOL 4m "^$FULL$" ./internal/cipher/api $E/service_end.go '	aside, err := s.Store.Aside()
	if err != nil {
		return time.Time{}, err
	}
' '	aside := s.Store.Pool
'
without CHECK_OVER_THE_POOL 3m "^$FULL$" ./internal/cipher/api $A/handlers_nats_hold.go 'if route.Pattern == natsEndsRoute {' 'if route.Pattern == natsEndsRoute+"/" {'
without HUB_OVER_THE_POOL 4m "^$FULL$" ./internal/cipher/api $A/handlers_nats_ends.go '	hub := s.hubEnds(aside)' '	hub := s.hubEnds(s.deps.Enroll.Store.Pool)
	_ = aside'
without LOCK_FIRST 4m "^$ROW$" ./internal/cipher/api $E/service_end.go '	at, err := serviceends.StoreEnd(ctx, aside, end)
' '	if err := s.inTx(ctx, func(tx pgx.Tx) error { return serviceends.LockEnd(ctx, tx, end.Kind, end.Record) }); err != nil {
		return time.Time{}, err
	}
	at, err := serviceends.StoreEnd(ctx, aside, end)
'
without ONCE 4m '^TestWhatAnEndEnds$' ./internal/cipher/enroll $E/service_end.go 'if err != nil || end.Kind != serviceends.KindAccount {' 'if err != nil || end.Kind != "" {'
without ONE_LIST 4m '^(TestWhatAnEndEnds|TestNoRightEscapesAnEnd)$' ./internal/cipher/enroll $E/service_end.go '	done.Enrollments += ended
' '	done.Enrollments += ended
' $E/service_end.go '	late, err := s.endedEnrollments(ctx, end, at)
' '	late, err := ids, error(nil)
'
without LOGINS_BEFORE 4m '^TestWhatAnEndEnds$' ./internal/cipher/enroll $E/service_end.go 'func(tx pgx.Tx) error { return serviceends.LockEnd(ctx, tx, end.Kind, end.Record) }' 'func(tx pgx.Tx) error { _, err := s.endLogins(ctx, tx, end, at); return err }'

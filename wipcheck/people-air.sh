#!/usr/bin/env bash
# people-air.sh: the airlock and a registration ask for the stored end, green three times and red without each part
set -uo pipefail; export GOMAXPROCS=10
E=packages/envoy/internal/cipher
run() { go -C packages/envoy test -tags testhooks -count="$1" -timeout "$2" -v -run "$3" "${@:4}" 2>&1 | grep -E '^ *--- (FAIL|SKIP)|^--- PASS|^ok|^FAIL|^panic|_test\.go:[0-9]+:|^#|\.go:[0-9]+:[0-9]+' | cut -c1-420 | sed -n 1,40p; return "${PIPESTATUS[0]}"; }
named() { echo "== $1 ($2 is right)"; run "${@:3}"; printf 'AIR_%s_EXIT %d (%s is right)\n' "$1" "$?" "$2"; }
back() { git checkout -q HEAD -- packages/envoy; }
without() { # NAME TIMEOUT REGEX PACKAGE FILE OLD NEW
  python3 -I - "$5" "$6" "$7" <<'PY' || { echo "AIR_$1_EXIT edit failed"; back; return; }
import sys
f,old,new=sys.argv[1:]
t=open(f).read(); assert t.count(old)==1,(f,t.count(old),old); open(f,'w').write(t.replace(old,new))
PY
  named "$1" 1 1 "$2" "$3" "$4"; back; }
AIR='^(TestAStoredEndAloneClosesTheAirlock|TestNoAirlockPasswordOutlivesTheEndOfItsAccount)$' REG='^(TestARegistrationThatAnEndOvertakesStoresNoKey|TestNoRightEscapesAnEnd)$'
named PROXY 0 3 10m "$AIR" ./internal/cipher/proxy
named STORE 0 3 10m "$REG" ./internal/cipher/oauthstore
without NO_ASK 4m '^TestAStoredEndAloneClosesTheAirlock$' ./internal/cipher/proxy $E/requests/airlock.go '	if ended {
		return AirlockConnection{}, &EndedGrantError{GrantID: conn.GrantID}
	}
' '	_ = ended
'
without NO_ACCOUNT 4m '^TestAStoredEndAloneClosesTheAirlock$' ./internal/cipher/proxy $E/requests/airlock.go '	if !ended {
		if ended, err' '	if false {
		if ended, err'
without NO_PANE 4m '^TestARegistrationThatAnEndOvertakesStoresNoKey$' ./internal/cipher/oauthstore $E/oauthstore/pane_sessions.go 'serviceends.RefuseEnded(ctx, tx, registrant.Origin)' 'serviceends.RefuseEnded(ctx, tx)'
without NO_POD 4m '^TestARegistrationThatAnEndOvertakesStoresNoKey$' ./internal/cipher/oauthstore $E/oauthstore/exchange.go 'serviceends.RefuseEnded(ctx, tx, from, serviceends.Origin{Pod: podUID})' 'serviceends.RefuseEnded(ctx, tx)'

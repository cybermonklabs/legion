#!/usr/bin/env bash
# people-s13-ask.sh: the tests of an ended service whose row somebody holds, green and then red without each part of the change
set -uo pipefail
E=packages/envoy/internal/cipher/enroll Q=packages/envoy/internal/cipher/requests
T='^(TestAnEndedServiceGetsNothingWhileItsRowIsHeld|TestWhatAnEndEnds|TestAnEndedPodHandsNothingOn|TestNoRightEscapesAnEnd|TestAReleaseThatWaitsGivesAnEndedServiceNothing|TestAnApprovalGrantsAnEndedPodNothing|TestAnEndedServiceIsRefusedOnEveryRoute)$'
P=(./internal/cipher/enroll ./internal/cipher/requests ./internal/cipher/api)
named() { echo "== $1 ($2 is right)"; bash wipcheck/people-ends-named.sh "$T" "${@:3}"; printf 'ASK_%s_EXIT %d (%s is right)\n' "$1" "$?" "$2"; }
without() { # NAME FILE OLD NEW [FILE OLD NEW]... -- PACKAGE...
  local n=$1; shift; local e=(); while [ "$1" != -- ]; do e+=("$1"); shift; done; shift
  python3 -I - "${e[@]}" <<'PY' || { echo "ASK_${n}_EXIT edit failed"; git checkout -q -- "$E" "$Q"; return; }
import sys
a=sys.argv[1:]
for f,old,new in zip(a[::3],a[1::3],a[2::3]):
    t=open(f).read(); assert t.count(old)==1,(f,t.count(old),old); open(f,'w').write(t.replace(old,new))
PY
  named "$n" 1 "$@"; git checkout -q -- "$E" "$Q"; }
named ALL 0 "${P[@]}"
taskset -c 0,1 true && { echo "== TWO CPUs"; taskset -c 0,1 bash wipcheck/people-ends-named.sh "$T" ./internal/cipher/requests; printf 'ASK_TWO_EXIT %d (0 is right)\n' "$?"; }
without LOOKUP_POD $E/enroll.go '	live = live && !ended
' '' -- ./internal/cipher/api
without LOOKUP_ACCOUNT $E/enroll.go '		live = !ended
' '' -- ./internal/cipher/api ./internal/cipher/enroll
without KIND $E/service_end.go "case when e.kind = 'session' then c.subject end" 'c.subject' $E/service_end.go "(e.kind = 'session' and " '(true and ' -- ./internal/cipher/api
without TIME $E/service_end.go 'serviceends.EndedSQL("null", account, "e.created_at")' "serviceends.EndedSQL(\"null\", account, \"(select login.expires_at - interval '61 minutes' from launcher_credentials login where login.id = e.launcher_credential_id)\")" -- ./internal/cipher/enroll
without CUT_POD $E/service_end.go "where g.id = p.grant_id and g.enrollment_id = any(\$1) and" "where g.id = p.grant_id and g.enrollment_id in (select id from enrollments where kind = 'session' and id = any(\$1)) and" -- ./internal/cipher/api ./internal/cipher/requests
without WAITING_CUT $E/service_end.go '	}); err != nil {
		return err
	}
	return s.inTx' '	}); err != nil || lock == waitForLocked {
		return err
	}
	return s.inTx' -- ./internal/cipher/requests
without LOCK_LIVE $Q/machine_state.go 'enroll.EndTakes(ctx, tx, m.Subjects, id); err != nil || ended {' 'enroll.EndTakes(ctx, tx, m.Subjects, id); err != nil || ended && false {' -- ./internal/cipher/requests
without LOCK_HELD $Q/release.go 'enrollmentID); err != nil || ended {' 'enrollmentID); err != nil || ended && false {' -- ./internal/cipher/requests
without DECISION $Q/machine_state.go '		mayGrant = !ended
' '		_ = ended
' -- ./internal/cipher/requests
without RECOVER $E/enroll.go "and not \`+ofEndedSession(\"\$4\")+\` from enrollments e" "and \$4::text is not null from enrollments e" -- ./internal/cipher/enroll
echo "== the whole package requests"; go -C packages/envoy test -tags testhooks -count=1 -timeout 30m ./internal/cipher/requests 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$' | cut -c1-600; printf 'ASK_REQUESTS_EXIT %d (0 is right)\n' "${PIPESTATUS[0]}"

#!/usr/bin/env bash
# people-s13-cut.sh: the tests of the cut that an end makes, then each of its parts taken out (red), then the whole package enroll
set -uo pipefail
C=packages/envoy/internal/cipher; E=$C/enroll/service_end.go; A=$C/requests/airlock.go
T='^(TestAReleaseThatWaitsGivesAnEndedServiceNothing|TestAirlockConnectionNamesTheEndOfAGrantThatIsNotLive)$'
named() { bash wipcheck/people-ends-named.sh "$T" ./internal/cipher/requests; printf 'CUT_%s_EXIT %d (%s is right)\n' "$1" "$?" "$2"; }
named WITH 0
without() { local name=$1 file=$2 from=$3 to=$4; python3 -I - "$file" "$from" "$to" <<'P' || return
import sys
f,a,b=sys.argv[1:]; t=open(f).read(); assert t.count(a)==1,(t.count(a),a); open(f,'w').write(t.replace(a,b))
P
named "$name" 1; git checkout -q -- "$file"; }
without NO_LEASE_CUT $E 'revoked_at is null and lease_expires_at > $2 order' 'false and lease_expires_at > $2 order'
without NO_CUT_OF_PASSED_OVER $E 's.cutLeases(ctx, batch, waitForLocked)' 's.cutLeases(ctx, nil, waitForLocked)'
without PASSWORDS_STAY $E 'where g.id = p.grant_id and g.enrollment_id' 'where false and g.id = p.grant_id and g.enrollment_id'
without DATE_OF_1970 $A ' && (ends.enrollmentRevokedAt == nil || !ends.leaseExpires.Equal(enroll.LeaseCut))' ' && !ends.leaseExpires.IsZero() && enroll.LeaseCut.Unix() == 0'
go -C packages/envoy test -tags testhooks -count=1 -timeout 15m ./internal/cipher/enroll ./internal/cipher/requests 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$' | cut -c1-600; printf 'CUT_PACKAGES_EXIT %d\n' "${PIPESTATUS[0]}"

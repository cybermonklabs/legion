#!/usr/bin/env bash
# people-enroll20.sh: an enrollment that an end overtakes, red without the question before its commit, and the packages that enroll
set -uo pipefail
D=./internal/cipher; F=packages/envoy/internal/cipher/enroll/enroll.go
run() { local n=$1; shift; "$@" 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$' | cut -c1-600; printf 'ENR_%s_EXIT %d\n' "$n" "${PIPESTATUS[0]}"; }
run THREE go -C packages/envoy test -tags testhooks -count=3 -timeout 20m -run '^TestNoRightEscapesAnEnd$' $D/enroll
cp $F /tmp/enroll.keep; python3 - <<'P'
p='packages/envoy/internal/cipher/enroll/enroll.go'; t=open(p).read()
a='''	if err := serviceends.RefuseEnded(ctx, tx, origins...); err != nil {
		return Enrollment{}, false, err
	}
'''
assert t.count(a)==1; open(p,'w').write(t.replace(a,'	_ = origins\n'))
P
run CONTROL_WANTS_1 go -C packages/envoy test -tags testhooks -count=1 -timeout 20m -run '^TestNoRightEscapesAnEnd$' $D/enroll
cp /tmp/enroll.keep $F
run PACKAGES go -C packages/envoy test -tags testhooks -count=1 -timeout 30m $D/enroll $D/requests $D/api $D/e2e $D/machine $D/approval

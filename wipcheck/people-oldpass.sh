#!/usr/bin/env bash
# people-oldpass.sh: after the end of an account an old airlock password does not come back with a session's grants; red without the question, and red where the grants' locks are taken after it
set -uo pipefail
F=packages/envoy/internal/cipher/enroll/enroll.go
run() { local n=$1; shift; "$@" 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$' | cut -c1-500 | tail -60; printf 'OP_%s_EXIT %d\n' "$n" "${PIPESTATUS[0]}"; }
t() { go -C packages/envoy test -tags testhooks -timeout 20m "$@"; }
NEW='^TestAnOldPasswordDoesNotComeBackWithTheGrants$'
run VET go -C packages/envoy vet -tags testhooks ./internal/cipher/enroll ./internal/cipher/ends ./internal/cipher/projectaccess
run NEW t -count=5 -run "$NEW" ./internal/cipher/enroll
run PACKAGES t -count=1 ./internal/cipher/enroll ./internal/cipher/ends ./internal/cipher/projectaccess ./internal/cipher/oauth
cp $F /tmp/f.keep
python3 - <<'P'
p='packages/envoy/internal/cipher/enroll/enroll.go'; s=open(p).read()
a='			if ended {\n				if err := deleteAirlockPasswords('
assert s.count(a)==1; open(p,'w').write(s.replace(a,'			if false && ended {\n				if err := deleteAirlockPasswords('))
P
run CONTROL_NO_DELETE_WANTS_1 t -count=1 -run "$NEW" ./internal/cipher/enroll
cp /tmp/f.keep $F

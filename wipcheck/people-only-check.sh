#!/usr/bin/env bash
# people-only-check.sh [FAULT...]: ONLY_RED=1 the new tests on the base's program; vet in three modes; the packages of ONLY_PACKAGES; the tests ONLY_NAMED of cmd/cipherd; the named faults
set -uo pipefail
export GOMAXPROCS=8
bad=0
base=d2ce0d72559458f9811fe6a75b0bbcba1c080fb1
printf 'QUIET_HEAD %s\n' "$(git rev-parse HEAD)"
report() { printf 'QUIET_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
drop=' INFO | WARN |^=== |: > (POST|GET|CONNECT|PUT) |^ *(< |nats |[0-9]+ )|^\s*$|^testdb: took'
new='TestTheOnlyPathIsNamedWhereThePathsCannotBeRead|TestTheOnlyPathIsNamedWhileThePathsDatabaseIsAway|TestASessionThatBeganInAnOutageStaysOnLegacy'
if [ -n "${ONLY_RED:-}" ]; then
  git cat-file -e $base 2>/dev/null || git fetch -q --depth=1 origin $base
  git checkout -q $base -- packages/envoy/internal/cipher/oauth/session_path.go packages/envoy/internal/cipher/oauthwire/oauthwire.go packages/envoy/internal/ciphertoken/brokertoken.go packages/envoy/internal/ciphertoken/introspect.go packages/envoy/internal/ciphertoken/hub.go
  git diff --cached --stat
  echo "RED on the base's program, expected 1:"
  go -C packages/envoy test -tags testhooks -count=1 -v -timeout 10m -run "$new" ./internal/cipher/api ./cmd/cipherd 2>&1 | grep -vE "$drop" | cut -c1-420
  printf 'ONLY_RED %d\n' "${PIPESTATUS[0]}"
  git checkout -q HEAD -- packages/envoy
fi
if [ -z "${ONLY_NO_VET:-}" ]; then
  go -C packages/envoy vet ./... 2>&1 | grep -v '^#'; report VET_none "${PIPESTATUS[0]}"
  go -C packages/envoy vet -tags testhooks ./... 2>&1 | grep -v '^#'; report VET_testhooks "${PIPESTATUS[0]}"
fi
[ -z "${ONLY_PACKAGES:-}" ] || { go -C packages/envoy test -tags testhooks -count=1 -p 4 -timeout 25m $ONLY_PACKAGES 2>&1 | grep -vE "$drop|^\s*--- PASS|^PASS$"; report TEST "${PIPESTATUS[0]}"; }
[ -z "${ONLY_NAMED:-}" ] || { [ "$ONLY_NAMED" = new ] && ONLY_NAMED=$new; go -C packages/envoy test -tags testhooks -count="${ONLY_COUNT:-1}" -v -timeout 25m -run "$ONLY_NAMED" ./internal/cipher/api ./cmd/cipherd 2>&1 | grep -vE "$drop"; report NAMED "${PIPESTATUS[0]}"; }
[ $# = 0 ] || { bash wipcheck/people-quiet-why.sh "$@"; report FAULTS $?; }
printf 'QUIET_RUN_EXIT %d\n' "$bad"; exit "$bad"

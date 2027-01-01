#!/usr/bin/env bash
# people-ends-fifteen.sh: the tests of the order of an end and of an ended pod that hands nothing on, red on the behaviour from before and green as they are, then the cost, both vets and the packages whose tests end something
set -uo pipefail
P=packages/envoy/internal/cipher/enroll
named() { local name=$1 run=$2; shift 2; timeout 900 bash wipcheck/people-ends-named.sh "$run" "$@"; printf 'ENDS_%s_EXIT %d\n' "$name" "$?"; }
python3 -I - "$P/service_end.go" <<'PY'
import sys
p = sys.argv[1]; t = open(p).read()
a = '`(e.kind = \'pod\' and ` + serviceends.EndedSQL("e.runtime_id", "null", "null::timestamptz") + `)`'
assert t.count(a) == 1
open(p, "w").write(t.replace(a, "`(e.kind = 'pod' and false)`"))
PY
named BEFORE_HANDS 'TestAnEndedPodHandsNothingOn' ./internal/cipher/enroll
git checkout -q -- "$P"
python3 -I - "$P/service_end.go" <<'PY'
import sys
p = sys.argv[1]; t = open(p).read()
i = t.index("	if err := inTx(ctx, func(tx pgx.Tx) (err error) {\n		done.Logins, err =")
e = "%w\", end.Kind, err)\n	}\n"
j = t.index(e, i) + len(e)
block = t[i:j]; t = t[:i] + t[j:]
k = t.index("	ids, err := s.endedEnrollments(ctx, end, at)\n")
open(p, "w").write(t[:k] + block + t[k:])
PY
named BEFORE_ORDER 'TestWhatAnEndEnds/an_account_with_many_logins' ./internal/cipher/enroll
git checkout -q -- "$P"
python3 -I - "$P/service_end.go" <<'PY'
import sys
p = sys.argv[1]; t = open(p).read()
a = "	return retireTx(ctx, tx, ids, end.By)\n"
b = """ and id in (
			select id from launcher_credentials where expires_at > now()
			union all select credential_id from oauth_refresh_tokens
			union all select credential_id from oauth_access_tokens where active)`)"""
assert t.count(a) == 1 and t.count(b) == 1
t = t.replace(a, """	ended := 0
	for _, id := range ids {
		n, err := retireTx(ctx, tx, []uuid.UUID{id}, end.By)
		if err != nil {
			return 0, err
		}
		ended += n
	}
	return ended, nil
""").replace(b, "`)")
open(p, "w").write(t)
PY
named BEFORE_LOOP 'TestWhatAnEndEnds/an_account_with_many_logins' ./internal/cipher/enroll
git checkout -q -- "$P"; git diff --quiet || exit 1
named AFTER_ENROLL 'TestAnEndedPodHandsNothingOn|TestWhatAnEndEnds|TestNoRightEscapesAnEnd' ./internal/cipher/enroll
bash wipcheck/people-ends-cost.sh
named AFTER 'TestTheEndCallAnswersOnlyWhenBothAreStored|TestTheHubRefusesAnEndedOrigin|TestARevokedRightIsCutWithinTenSeconds|TestAnEndWhereNothingIsCut|TestASessionOfAnEndedPod' ./cmd/cipherd
D=./internal/cipher
bash wipcheck/people-ends-check.sh "$D/enroll $D/oauth $D/oauthstore $D/api $D/machine $D/identity/boot $D/store/serviceends $D/proxy ./cmd/cipherd" \
  "$D/enroll $D/oauth $D/oauthstore $D/api $D/machine $D/identity/boot $D/store/serviceends $D/proxy"; rc=$?
printf 'ENDS_ALL_EXIT %d\n' "$rc"; exit "$rc"

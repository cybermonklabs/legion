#!/usr/bin/env bash
# people-ends-first.sh: the cost of an end, then its new tests: red on the behaviour from before and green as they are, then both vets and the packages whose tests end something
set -uo pipefail
P=packages/envoy/internal/cipher/enroll
bash wipcheck/people-ends-cost.sh
named() { local name=$1 run=$2; shift 2; timeout 900 bash wipcheck/people-ends-named.sh "$run" "$@"; printf 'ENDS_%s_EXIT %d\n' "$name" "$?"; }
loop() {
  python3 -I - "$P/service_end.go" <<'PY'
import sys
p = sys.argv[1]; t = open(p).read()
a = "	return retireTx(ctx, tx, ids, end.By)\n"
b = """ and id in (
			select id from launcher_credentials where expires_at > now()
			union all select credential_id from oauth_refresh_tokens
			union all select credential_id from oauth_access_tokens where active)`)"""
assert t.count(a) == 1 and t.count(b) == 1
t = t.replace(a, """	slices.SortFunc(ids, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	ended := 0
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
}
loop && named BEFORE_LOOP 'TestWhatAnEndEnds/an_account_with_many_logins|TestNoRightEscapesAnEnd/an_end_beside' ./internal/cipher/enroll
git checkout -q -- "$P"
python3 -I - "$P/enroll.go" <<'PY'
import sys
p = sys.argv[1]; t = open(p).read()
a = "	if err := serviceends.Admit(ctx, tx, s.loginOrigin(&login.Subject, login.PodUID, login.Expires)); err != nil {\n"
assert t.count(a) == 1
open(p, "w").write(t.replace(a, "	from := s.loginOrigin(&login.Subject, login.PodUID, login.Expires)\n	from.Issued = login.Expires.Add(-serviceends.GoogleTokenLife)\n	if err := serviceends.Admit(ctx, tx, from); err != nil {\n"))
PY
named BEFORE_LOGIN 'TestWhatAnEndEnds/an_account$' ./internal/cipher/enroll
git checkout -q -- "$P"
python3 -I - "$P/service_end.go" <<'PY'
import sys
p = sys.argv[1]; t = open(p).read()
a = """	if err := inTx(func(tx pgx.Tx) (err error) {
		at, err = serviceends.StoreEnd(ctx, tx, end)
		return err
	}); err != nil {
		return Ended{}, fmt.Errorf("enroll: store the end of a %s: %w", end.Kind, err)
	}
"""
b = "		done.Logins, err = s.endLogins(ctx, tx, end, at)\n"
assert t.count(a) == 1 and t.count(b) == 1
open(p, "w").write(t.replace(a, "").replace(b, "		if at, err = serviceends.StoreEnd(ctx, tx, end); err != nil {\n			return err\n		}\n" + b))
PY
named BEFORE_ONE_TRANSACTION 'TestTheEndCallAnswersOnlyWhenBothAreStored' ./cmd/cipherd
git checkout -q -- "$P"; git diff --quiet || exit 1
named AFTER 'TestTheEndCallAnswersOnlyWhenBothAreStored|TestTheHubRefusesAnEndedOrigin|TestARevokedRightIsCutWithinTenSeconds|TestAnEndWhereNothingIsCut|TestASessionOfAnEndedPod' ./cmd/cipherd
D=./internal/cipher
bash wipcheck/people-ends-check.sh "$D/enroll $D/oauth $D/oauthstore $D/api $D/machine $D/identity/boot $D/store/serviceends $D/proxy ./cmd/cipherd" \
  "$D/enroll $D/oauth $D/oauthstore $D/api $D/machine $D/identity/boot $D/store/serviceends $D/proxy"; rc=$?
bash wipcheck/people-ends-why.sh nats-cut-right-retired-login-without-its-row nats-loss-retired-login-deletes-its-tokens \
  proxy-carried-read-per-call proxy-carry-reads-connection-grant-only proxy-no-placeholder-watch-reads-values service-end-next-reading-by-the-join || rc=1
printf 'ENDS_ALL_EXIT %d\n' "$rc"; exit "$rc"

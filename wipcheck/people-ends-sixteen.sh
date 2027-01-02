#!/usr/bin/env bash
# people-ends-sixteen.sh: the cost of an end, then the red states of what an ended pod hands on, of the order of an end and of one transaction, and of an end that one database has
set -uo pipefail
P=packages/envoy/internal/cipher/enroll
rc=0
bash wipcheck/people-ends-cost.sh || rc=1
change() { python3 -I - "$@" <<'PY'
import sys
path, pairs = sys.argv[1], sys.argv[2:]
text = open(path).read()
for old, new in zip(pairs[::2], pairs[1::2]):
    if text.count(old) != 1:
        sys.exit("ENDS_CHANGE_ERROR %d times: %r" % (text.count(old), old[:80]))
    text = text.replace(old, new)
open(path, "w").write(text)
PY
}
named() {
  local name=$1 run=$2; shift 2
  timeout 900 bash wipcheck/people-ends-named.sh "$run" "$@"; printf 'ENDS_%s_EXIT %d\n' "$name" "$?"
  git checkout -q -- packages/envoy; git diff --quiet || exit 1
}
hands='TestAnEndedPodHandsNothingOn'
named AFTER_HANDS "$hands|TestWhatAnEndEnds|TestNoRightEscapesAnEnd" ./internal/cipher/enroll
change "$P/enroll.go" 'e.dormant_since is not null) and `+ofEndedPod, ids)' 'e.dormant_since is not null) and false and `+ofEndedPod, ids)' || exit 1
named BEFORE_ADOPT "$hands" ./internal/cipher/enroll
change "$P/enroll.go" '		if slices.Contains(ending, from.ID) {
			if from.Session {' '		if slices.Contains(ending, from.ID) {
			if false {' || exit 1
named BEFORE_WITHHELD "$hands" ./internal/cipher/enroll
change "$P/enroll.go" '`) and not `+ofEndedPod+`, e.owner' '`), e.owner' || exit 1
named BEFORE_LAPSE "$hands" ./internal/cipher/enroll
change "$P/enroll.go" 'and enrollment_lease_live(e.lease_expires_at) and not `+ofEndedPod+`' 'and enrollment_lease_live(e.lease_expires_at)' || exit 1
named BEFORE_HANDOVER "$hands" ./internal/cipher/enroll
python3 -I - "$P/service_end.go" <<'PY' || exit 1
import sys
p = sys.argv[1]; t = open(p).read()
i = t.index("	if err := inTx(ctx, func(tx pgx.Tx) (err error) {\n		done.Logins, err =")
e = "%w\", end.Kind, err)\n	}\n"
j = t.index(e, i) + len(e)
block = t[i:j]; t = t[:i] + t[j:]
k = t.index("	ids, err := s.endedEnrollments(ctx, end, at)\n")
open(p, "w").write(t[:k] + block + t[k:])
PY
named BEFORE_ORDER 'TestWhatAnEndEnds/an_account_with_a_login_that_somebody_holds' ./internal/cipher/enroll
change "$P/service_end.go" '	inTx := func(ctx context.Context, act func(tx pgx.Tx) error) error {
		return pgx.BeginTxFunc(ctx, s.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, act)
	}
' '	all, err := s.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return Ended{}, err
	}
	defer func() { _ = all.Rollback(context.WithoutCancel(ctx)) }()
	inTx := func(_ context.Context, act func(tx pgx.Tx) error) error { return act(all) }
' '	return done, nil
}

' '	return done, all.Commit(ctx)
}

' || exit 1
named BEFORE_ONE_TRANSACTION 'TestTheEndCallAnswersOnlyWhenBothAreStored' ./cmd/cipherd
change packages/envoy/internal/cipher/api/handlers_nats_ends.go 'if atBroker != nil || atLogin != nil {' 'if atBroker != nil && atLogin != nil {' || exit 1
named BEFORE_BOTH_STORED 'TestTheEndCallAnswersOnlyWhenBothAreStored' ./cmd/cipherd
printf 'ENDS_ALL_EXIT %d\n' "$rc"; exit "$rc"

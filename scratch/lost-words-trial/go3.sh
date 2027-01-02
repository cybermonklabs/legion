set -uo pipefail
export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
mkdir -p /work/proof /work/tmp/bin; D=packages/envoy/internal/dispatch/docs; F=$D/unseen_letters.go; cp $F /work/tmp/keep.go
RUN='^(TestAPageHearsAnEditsOwnUpdateBeforeTheRoomsRecord|TestAPageOnAnotherProcessHearsTheStoredRowsBeforeTheRoomsRecord|TestALetterThatArrivesWithItsDeletionIsNoLossOfThisRoom)$'
one() { echo "== $1"; go -C packages/envoy test -c -tags testhooks -vet=off -o /work/tmp/bin/docs.test ./internal/dispatch/docs > /work/proof/compile-$1.log 2>&1 || { echo "COMPILE FAILED"; head -20 /work/proof/compile-$1.log; return; }
  (cd $D && /work/tmp/bin/docs.test -test.v -test.timeout=6m -test.run "${2:-$RUN}" > /work/proof/$1.log 2>&1); echo "rc=$?"
  grep -aE '^ *--- |_test.go:[0-9]+|^panic|unseen' /work/proof/$1.log | grep -v 'cloned from' | cut -c1-420 | head -40; cp /work/tmp/keep.go $F; }
one clean
go -C packages/envoy vet -tags testhooks ./internal/dispatch/docs 2>&1 | tail -5
python3 - $F <<'PY'
import sys;p=sys.argv[1];s=open(p).read()
a='BroadcastUpdate(ctx, room, own)';b='BroadcastUpdate(ctx, room, recorded)'
s=s.replace(a,'@@').replace(b,a).replace('@@',b);open(p,'w').write(s)
PY
one order-reversed
sed -i 's/if !parks(live) {/if false {/' $F; one record-only
sed -i 's/text \&\& !item.Inserted/text/' $F; one inserted-counted
sed -i 's/absent = crdt.ExcludeIDSet(unseen, connected)/_ = connected/' $F; one awareness-ignored
sed -i 's/return crdt.ExcludeIDSet(letters.removed, letters.named)/return letters.removed/' $F; one named-ignored


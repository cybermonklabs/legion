#!/usr/bin/env bash
# Runs the old release (its own rows, stand-in agents), then the daemon and the Dispatch of this
# checkout on copies of the same databases. Arguments: the rows of TestLineTake to run, all without one.
PROOF=$(cd "$(dirname "$0")" && pwd); cd "$PROOF/.." || exit 9
set -u
began=$(date +%s); at() { echo "=== +$(( $(date +%s) - began ))s $*"; }
OUT=/work/tmp/line; D=packages/daemon/internal/daemon; mkdir -p $OUT /work/tmp/upg
at "TIP $(git rev-parse HEAD)"
OLD=ac7fa22f5f91a093b3e3db3c2ef527756c24d5a1
git cat-file -e $OLD 2>/dev/null || git fetch -q --depth 1 https://github.com/cybermonklabs/legion $OLD || git fetch -q --depth 1 origin $OLD || { echo "=== NO OLD COMMIT"; exit 3; }
git worktree add -q --detach /work/tmp/old $OLD || { echo "=== NO WORKTREE"; exit 9; }
for f in zz_upgrade_leave_test.go zz_line_leave_test.go; do cp "$PROOF/old/$f.txt" /work/tmp/old/$D/$f || exit 9; done
for f in zz_upgrade_take_test.go zz_retro_take_test.go zz_line_take_test.go; do [ -s $D/$f ] || { echo "=== $f is missing beside the code under test"; exit 9; }; done
export UPGRADE_OUT=/work/tmp/upg LEGION_TEST_PG_DSN="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}" UPGRADE_DISPATCH=/work/tmp/dispatch-new
python3 -I - /work/tmp/old/$D/outbox_scratch_dispatch_test.go <<'PY' || { echo "=== NO EDIT of the old rig"; exit 9; }
import sys
s=open(sys.argv[1]).read()
for o,n in (('fmt.Sprintf(`msg="dispatch: listening" addr=127.0.0.1:%d`, d.port)','fmt.Sprintf("127.0.0.1:%d", d.port)'),('bus = "NATS_URLS=" + d.natsURL\n','bus = "NATS_URLS=" + d.natsURL\n\t\tcommand.Env = append(command.Env, "ENVOY_MACHINE_ID=dispatch-local")\n')):
    assert s.count(o)==1,o
    s=s.replace(o,n)
open(sys.argv[1],'w').write(s)
PY
build() { ( cd $1/packages/daemon && go test -vet=off -c -o /work/tmp/$2.test ./internal/daemon ) > $OUT/$2.build 2>&1 || { echo "=== DOES NOT BUILD $2"; grep -aE '\.go:[0-9]+' $OUT/$2.build | head -40; tail -5 $OUT/$2.build; }; at "built $2"; }
( cd packages/envoy && go build -tags testhooks -o $UPGRADE_DISPATCH ./cmd/dispatch ) > $OUT/dispatch.build 2>&1 || { echo "=== DOES NOT BUILD dispatch"; tail -20 $OUT/dispatch.build; exit 9; }; at "built Dispatch"
build /work/tmp/old old & build "$PWD" new & wait
[ -x /work/tmp/old.test ] && [ -x /work/tmp/new.test ] || exit 6
ROWS=${*:-m1 m2 m3 m4 m5 m6 p1 v1 v2 h1 t1 c1 c2 c3 c4}
declare -A STORE=([m1]=mergeowner [m2]=mergedefault [m3]=mergeowner [m4]=mergeowner [v1]=verifyowner [v2]=verifydefault [c1]=atstep [c2]=returned [c3]=stopped [c4]=norecord [h1]=held [p1]=paused [m5]=mergerwaits [m6]=mergeowner [t1]=twotasks)
for s in $(for r in $ROWS; do echo ${STORE[$r]}; done | sort -u); do
  ( cd /work/tmp/old/$D && /work/tmp/old.test -test.v -test.count=1 -test.timeout 10m -test.run "^TestLineLeave\$/^$s\$" > $OUT/$s.old 2>&1; at "old $s exit $?" ) &
done; wait
for r in $ROWS; do [ -s $UPGRADE_OUT/${STORE[$r]}.json ] || { echo "=== $r NOT RUN: the old release left no store ${STORE[$r]}"; continue; }
  ( cd $D && /work/tmp/new.test -test.v -test.count=1 -test.timeout 20m -test.run "^TestLineTake\$/^$r\$" > $OUT/$r.new 2>&1; at "row $r exit $?" ) &
done; wait
for s in $(ls $OUT/*.old); do echo "=== OLD $(basename $s .old)"; grep -aE '^OLD |^ *--- (FAIL|PASS)|^panic|_test.go:[0-9]+: ' $s | cut -c1-1500 | head -70; done
for r in $ROWS; do [ -f $OUT/$r.new ] || continue; echo "=== ROW $r"; grep -aE '^NEW |^ *--- (FAIL|PASS)|^panic|_test.go:[0-9]+: ' $OUT/$r.new | cut -c1-900 | head -600; done
echo "=== SUMMARY"; for r in $ROWS; do [ -f $OUT/$r.new ] && grep -aE 'CHECK|VERDICT|^ *--- FAIL|^panic' $OUT/$r.new | cut -c1-420; done
at END; exit 0

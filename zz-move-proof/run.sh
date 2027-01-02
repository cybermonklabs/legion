#!/usr/bin/env bash
# Runs the old release (its own rows, stand-in agents) and then the daemon and Dispatch of this
# checkout on the same databases. Rows: r1 no restart, r2 a restart in the second retro's turn,
# r3 a restart before the merge.
PROOF=$(cd "$(dirname "$0")" && pwd); cd "$PROOF/.." || exit 9
set -u; TIP=$(git rev-parse HEAD); echo "=== TIP $TIP"; mkdir -p /work/tmp /work/tmp/mainwatch /work/tmp/upg
OLD=ac7fa22f5f91a093b3e3db3c2ef527756c24d5a1
git cat-file -e $OLD 2>/dev/null || git fetch -q --depth 1 https://github.com/cybermonklabs/legion $OLD || git fetch -q --depth 1 origin $OLD || { echo "=== NO OLD COMMIT"; exit 3; }
git worktree add -q --detach /work/tmp/old $OLD || { echo "=== NO WORKTREE"; exit 9; }; echo "=== OLD $(git -C /work/tmp/old rev-parse HEAD)"
cp "$PROOF/old/zz_upgrade_leave_test.go.txt" /work/tmp/old/packages/daemon/internal/daemon/zz_upgrade_leave_test.go
cp "$PROOF/old/zz_retro_leave_test.go.txt" /work/tmp/old/packages/daemon/internal/daemon/zz_retro_leave_test.go
[ -s packages/daemon/internal/daemon/zz_upgrade_take_test.go ] || { echo "=== zz_upgrade_take_test.go is missing beside the code under test"; exit 9; }
[ -s packages/daemon/internal/daemon/zz_retro_take_test.go ] || { echo "=== zz_retro_take_test.go is missing beside the code under test"; exit 9; }
export UPGRADE_OUT=/work/tmp/upg LEGION_TEST_PG_DSN="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"
echo "=== PG ${LEGION_TEST_PG_DSN:+set}"
build() { ( cd $1/packages/daemon && go test -vet=off -c -o /work/tmp/$2.test ./internal/daemon ) > /work/tmp/mainwatch/$2.build 2>&1 || { echo "=== DOES NOT BUILD $2"; tail -25 /work/tmp/mainwatch/$2.build; bad=1; }; }
half() { s=$(date +%s); ( cd $1/packages/daemon/internal/daemon; /work/tmp/$2.test -test.v -test.count=1 -test.timeout 50m -test.run "$3" > /work/tmp/mainwatch/$2.out 2>&1; echo "=== $2 exit $? in $(( $(date +%s) - s ))s" )
  grep -aE '^(OLD|NEW) |^ *--- (FAIL|PASS)|^panic|_test.go:[0-9]+: ' /work/tmp/mainwatch/$2.out | cut -c1-2000 | head -${4:-160}; }
RIG=/work/tmp/old/packages/daemon/internal/daemon/outbox_scratch_dispatch_test.go
python3 -I - $RIG <<'PY'
import sys
s=open(sys.argv[1]).read()
for o,n in (('fmt.Sprintf(`msg="dispatch: listening" addr=127.0.0.1:%d`, d.port)','fmt.Sprintf("127.0.0.1:%d", d.port)'),('bus = "NATS_URLS=" + d.natsURL\n','bus = "NATS_URLS=" + d.natsURL\n\t\tcommand.Env = append(command.Env, "ENVOY_MACHINE_ID=dispatch-local")\n')):
    assert s.count(o)==1,o
    s=s.replace(o,n)
open(sys.argv[1],'w').write(s)
PY
[ $? = 0 ] || { echo "=== NO EDIT of the old rig"; exit 9; }
export UPGRADE_DISPATCH=/work/tmp/dispatch-new
( cd packages/envoy && go build -tags testhooks -o $UPGRADE_DISPATCH ./cmd/dispatch ) > /work/tmp/mainwatch/dispatch.build 2>&1 || { echo "=== DOES NOT BUILD dispatch"; tail -20 /work/tmp/mainwatch/dispatch.build; exit 9; }; echo "=== DISPATCH built from $TIP"
bad=0; build /work/tmp/old old & build "$PWD" new & wait; [ -x /work/tmp/old.test ] && [ -x /work/tmp/new.test ] || { for h in old new; do [ -x /work/tmp/$h.test ] || { echo "=== DOES NOT BUILD $h"; grep -aE '\.go:[0-9]+' /work/tmp/mainwatch/$h.build | head -25; }; done; echo "=== END no result, a half does not build"; exit 5; }
half /work/tmp/old old '^TestRetroLeave$' 200
[ -s $UPGRADE_OUT/retrodone.json ] || { echo "=== NO STORE LEFT"; tail -60 /work/tmp/mainwatch/old.out | cut -c1-400; echo "=== END"; exit 6; }
for n in r1 r2 r3; do ( cd packages/daemon/internal/daemon; /work/tmp/new.test -test.v -test.count=1 -test.timeout 20m -test.run "^TestRetroTake\$/^$n\$" > /work/tmp/mainwatch/$n.out 2>&1; echo "=== $n exit $?" ) & done; wait
for n in r1 r2 r3; do echo "=== ROW $n"; grep -aE '^NEW |^ *--- (FAIL|PASS)|^panic|_test.go:[0-9]+: ' /work/tmp/mainwatch/$n.out | cut -c1-900 | head -420; done
echo "=== END"; exit 0

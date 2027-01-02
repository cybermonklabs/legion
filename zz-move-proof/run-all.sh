#!/usr/bin/env bash
# zz-move-proof/run.sh, extended to every row: the old release writes its stores (TestUpgradeLeave
# and TestRetroLeave), then this checkout's daemon and Dispatch take each over, one TestUpgradeTake
# row at a time, then the TestRetroTake rows together. Arguments: the rows to run (default: every
# row the take files name), and NAME=value words, exported before the halves run (such as
# UPGRADE_PROVES_ABSENCE=1). Prints one ROW line per row and the summary at the end.
PROOF=$(cd "$(dirname "$0")" && pwd); cd "$PROOF/.." || exit 9
rows=(); for a in "$@"; do case $a in *=*) export "$a"; echo "=== ENV $a";; *) rows+=("$a");; esac; done; set -- "${rows[@]}"
set -u; TIP=$(git rev-parse HEAD); W=${ZZ_ROOT:-/work/tmp}; OUT=$W/mainwatch; echo "=== TIP $TIP"; mkdir -p $W $OUT $W/upg
OLD=ac7fa22f5f91a093b3e3db3c2ef527756c24d5a1
git cat-file -e $OLD 2>/dev/null || git fetch -q --depth 1 https://github.com/cybermonklabs/legion $OLD || git fetch -q --depth 1 origin $OLD || { echo "=== NO OLD COMMIT"; exit 3; }
git worktree add -q --detach $W/old $OLD || { echo "=== NO WORKTREE"; exit 9; }; echo "=== OLD $(git -C $W/old rev-parse HEAD)"
for f in "$PROOF"/old/*_test.go.txt; do b=$(basename "$f" .txt); cp "$f" $W/old/packages/daemon/internal/daemon/$b; echo "=== OLD HALF FILE $b"; done
D=packages/daemon/internal/daemon
[ -s $D/zz_upgrade_take_test.go ] || { echo "=== zz_upgrade_take_test.go is missing beside the code under test"; exit 9; }
[ -s $D/zz_retro_take_test.go ] || { echo "=== zz_retro_take_test.go is missing beside the code under test"; exit 9; }
export UPGRADE_OUT=$W/upg LEGION_TEST_PG_DSN="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"
echo "=== PG ${LEGION_TEST_PG_DSN:+set}"
build() { ( cd $1/packages/daemon && go test -vet=off -c -o $W/$2.test ./internal/daemon ) > $OUT/$2.build 2>&1 || { echo "=== DOES NOT BUILD $2"; tail -25 $OUT/$2.build; }; }
RIG=$W/old/$D/outbox_scratch_dispatch_test.go
python3 -I - $RIG <<'PY'
import sys
s=open(sys.argv[1]).read()
for o,n in (('fmt.Sprintf(`msg="dispatch: listening" addr=127.0.0.1:%d`, d.port)','fmt.Sprintf("127.0.0.1:%d", d.port)'),('bus = "NATS_URLS=" + d.natsURL\n','bus = "NATS_URLS=" + d.natsURL\n\t\tcommand.Env = append(command.Env, "ENVOY_MACHINE_ID=dispatch-local")\n')):
    assert s.count(o)==1,o
    s=s.replace(o,n)
open(sys.argv[1],'w').write(s)
PY
[ $? = 0 ] || { echo "=== NO EDIT of the old rig"; exit 9; }
export UPGRADE_DISPATCH=$W/dispatch-new
( cd packages/envoy && go build -tags testhooks -o $UPGRADE_DISPATCH ./cmd/dispatch ) > $OUT/dispatch.build 2>&1 || { echo "=== DOES NOT BUILD dispatch"; tail -20 $OUT/dispatch.build; exit 9; }; echo "=== DISPATCH built from $TIP"
build $W/old old & build "$PWD" new & wait
[ -x $W/old.test ] && [ -x $W/new.test ] || { for h in old new; do [ -x $W/$h.test ] || { echo "=== DOES NOT BUILD $h"; grep -aE '\.go:[0-9]+' $OUT/$h.build | head -40; }; done; echo "=== END no result, a half does not build"; exit 5; }
leaves=$(grep -ohE '^func (Test[A-Za-z0-9]*Leave)\(' "$PROOF"/old/*_test.go.txt | sed -E 's/^func (Test[A-Za-z0-9]*)\(/\1/' | sort -u)
for l in $leaves; do ( s=$(date +%s); cd $W/old/$D; $W/old.test -test.v -test.count=1 -test.timeout 50m -test.run "^$l\$" > $OUT/old-$l.out 2>&1; echo "=== OLD $l exit $? in $(( $(date +%s) - s ))s" ) & done; wait
for l in $leaves; do echo "=== OLD HALF $l"; grep -aE '^OLD .*(after its first run|MESSAGE|LEFT |reached)|^ *--- (FAIL|PASS)|^panic|_test.go:[0-9]+: ' $OUT/old-$l.out | cut -c1-600 | head -80; done
upg=${*:-$(grep -oE '\{name: "[0-9]+[a-z]? ' $D/zz_upgrade_take_test.go | sed -E 's/\{name: "([^ ]+) /\1/')}
retro=$(grep -oE '\{id: "r[0-9]+[a-z]?"' $D/zz_retro_take_test.go | sed -E 's/\{id: "([^"]+)"/\1/')
[ $# -gt 0 ] && { retro=$(for r in "$@"; do case $r in r*) echo $r;; esac; done); upg=$(for r in "$@"; do case $r in r*) ;; *) echo $r;; esac; done); }
summary() { # summary <test> <row> <outfile> <exit>
  v=$(grep -aE "^ *--- (PASS|FAIL|SKIP): $1/$2 " $3 | head -1 | awk '{print $2}' | tr -d :); [ -n "$v" ] || v="NOVERDICT(exit $4)"
  fails=$(grep -aoE "^NEW \[$2\] [^ ]+ CHECK (FAIL|NOT PROVEN) [^:]+" $3 | sed -E 's/^NEW \[[^]]+\] [^ ]+ CHECK //' | tr '\n' ';')
  printf 'ROW\t%s/%s\t%s\t%s\n' "$1" "$2" "$v" "${fails:-none}" | tee -a $OUT/summary.tsv; }
: > $OUT/summary.tsv
for n in $upg; do s=$(date +%s); ( cd $D; $W/new.test -test.v -test.count=1 -test.timeout 20m -test.run "^TestUpgradeTake\$/^$n\$" > $OUT/u$n.out 2>&1 ); rc=$?
  echo "=== ROW $n exit $rc in $(( $(date +%s) - s ))s"; grep -aE '^NEW |^ *--- (FAIL|PASS)|^panic|_test.go:[0-9]+: ' $OUT/u$n.out | cut -c1-900 | head -200; summary TestUpgradeTake $n $OUT/u$n.out $rc; done
for n in $retro; do ( cd $D; $W/new.test -test.v -test.count=1 -test.timeout 20m -test.run "^TestRetroTake\$/^$n\$" > $OUT/$n.out 2>&1; echo $? > $OUT/$n.rc ) & done; wait
for n in $retro; do echo "=== ROW $n exit $(cat $OUT/$n.rc)"; grep -aE '^NEW |^ *--- (FAIL|PASS)|^panic|_test.go:[0-9]+: ' $OUT/$n.out | cut -c1-900 | head -420; summary TestRetroTake $n $OUT/$n.out $(cat $OUT/$n.rc); done
echo "=== SUMMARY $TIP"; cat $OUT/summary.tsv
echo "=== END"; exit 0

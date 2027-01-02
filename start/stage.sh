NAME=Rt SCALE=1 LIVE=84000 TRIALBRANCH=infra-7377-restore-trials-4
git fetch -q --no-tags https://github.com/cybermonklabs/legion.git refs/heads/infra-7377-tester-kit-diag-4 && KITPIN=$(git rev-parse FETCH_HEAD) || { echo 'PROVES NOTHING: no kit'; exit 71; }  # for the gate of the settings alone: afterwards this Job follows the branch
O=/work/out/times; mkdir -p "$O" /work/tmp/bins; A=packages/envoy/internal/dispatch/api
SH=af8d418221db93536f8ed7c9804bb2458d246f70; SHP=c291de1737b279c2d9dee8a654ade4b1a9441cdc; TX=c7d1438e43b7223a48113b9496ed814ba536524f
for c in $SH $TX; do git cat-file -e "$c^{commit}" 2>/dev/null || git fetch -q --no-tags https://github.com/cybermonklabs/legion.git $c || { echo "CANNOT FETCH $c"; exit 71; }; done
git worktree add -q /work/tmp/base $M || exit 71
(cd /work/tmp/base && fix_build)
overlay() { for f in zz_corpus_test.go zz_disk_test.go zz_parents_test.go zz_proof_test.go zz_slowask_test.go zz_search_corpus_test.go; do git show $SH:$A/$f > $1/$A/$f; done
  git show $TX:$A/zz_text_proof_test.go > $1/$A/zz_text_proof_test.go; cp $KIT/probe/z_tester_*_test.go $1/$A/
  git diff $SHP $SH -- $A/as_of_meaning_cost_test.go packages/envoy/internal/dispatch/textversions/fill.go > /work/tmp/overlay.patch; (cd $1 && git apply /work/tmp/overlay.patch)
  python3 - $1/$A/as_of_meaning_cost_test.go <<'P'
import sys
p=sys.argv[1]; s=open(p).read(); a="\t\tasOfSyntheticUnit(random, components)\n"; assert s.count(a)==1, s.count(a); open(p,'w').write(s.replace(a, a+"\t\tzLean(random, components)\n"))
P
}
overlay /work/tmp/base || { echo "PROVES NOTHING: overlay"; exit 71; }
echo "NAMED base $(git -C /work/tmp/base rev-parse HEAD)"
(cd /work/tmp/base/packages/envoy && go test -tags testhooks -c -o /work/tmp/bins/base.test $D/api/) || exit 71
rc=0; URL=https://github.com/cybermonklabs/legion.git; KITREF=infra-7377-tester-kit-diag-4; mkdir -p /work/tmp/state; ls /work/tmp/base/packages/envoy/internal/dispatch/store/migrations > /work/tmp/state/built-migrations
run() { local name=$1 bin=$2 test=$3; shift 3; (cd /work/tmp/base/$A && env "$@" timeout 14000 /work/tmp/bins/$bin.test -test.v -test.timeout 0 -test.run "^$test\$" > $O/$name.log 2>&1); local c=$?
  echo "NAMED $name exit $c"; tr -d '\026' < $O/$name.log | grep -aE '^ZZ|zz?_[a-z_]+_test\.go:[0-9]+: |^panic|^--- ' | grep -av 'cloned from' | sed 's/^/NAMED /' | cut -c1-520 | head -40; [ $c = 0 ] || rc=1; return $c; }
mkdir -p /work/tmp/live && git archive $KITPIN | tar x -C /work/tmp/live || exit 71
L=/work/tmp/live; . $L/apart.sh; apart || exit 1; . $L/restore.sh; restored ${SAVED:?no saved copy named} ${STANDS:?no commit named} || exit 1; find /work/tmp/state -maxdepth 1 | marks $L Rt || exit 1; [ ! -e /work/tmp/restored/VOID ] || echo 'NAMED VOID: the restored server differs from the saved one, so no time and no answer of this Job counts before it is judged'; rm -f /work/tmp/state/tree-*  # the programs of the Job that saved are not here, so each is built anew
mkdir -p /work/tmp/first && git show $KITPIN:settings.py > /work/tmp/first/settings.py && git show $KITPIN:production-settings.tsv > /work/tmp/first/production.tsv && psql "$DISPATCH_TEST_DATABASE_URL" -v ON_ERROR_STOP=1 -At -F $'\t' -c 'select name, setting, coalesce(unit, chr(32)) from pg_settings' > /work/tmp/first/here.tsv && python3 /work/tmp/first/settings.py /work/tmp/first/production.tsv /work/tmp/first/here.tsv || { echo "PROVES NOTHING: a setting of this server is not production's, so nothing is built"; exit 71; }
psql "$DISPATCH_TEST_DATABASE_URL" -XAtc "select 'NAMED SERVER ' || version()" -c "select 'NAMED SETTING ' || name || ' ' || current_setting(name) from pg_settings where name in ('shared_buffers', 'effective_cache_size', 'work_mem', 'max_connections', 'jit')"
echo "NAMED READY $NAME $(date -u +%T)"; held=
while [ $SECONDS -lt ${LIVE:-20000} ]; do
  k=$(git -c gc.auto=0 -c maintenance.auto=false fetch -q --no-tags --no-write-fetch-head $URL +refs/heads/$KITREF:refs/kit/now 2>/dev/null && git rev-parse -q --verify refs/kit/now); [ ${#k} = 40 ] || { sleep 30; continue; }
  if [ "$k" != "$held" ]; then git fetch -q --no-tags $URL refs/heads/$KITREF && rm -rf /work/tmp/live && mkdir -p /work/tmp/live && git archive FETCH_HEAD | tar x -C /work/tmp/live && held=$k && echo "NAMED KIT $k: $(cd /work/tmp/live && sha256sum *.sh *.py | awk '{print $2"="substr($1,1,12)}' | paste -sd' ')" || { sleep 30; continue; }; fi
  [ -e /work/tmp/live/STOP-$NAME ] && { echo "NAMED STOP by the kit"; break; }
  ( KITSHA=$k; . /work/tmp/live/cycle.sh ); c=$?; [ $c = 9 ] && { echo "NAMED ENDED by the kit"; break; }
  sleep 45
done
rm -f $O/replay-*.json; echo "STAGE_DONE"; exit 0

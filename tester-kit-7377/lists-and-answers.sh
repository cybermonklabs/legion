#!/usr/bin/env bash
# H=<head> M=<main>: random histories of issue lists and of agents' answers at past times, whole answers of both builds compared, with breaks that must be found.
set -uo pipefail
KITDIR=${KITDIR:-$PWD/tester-kit-7377}; KIT=/work/tmp/kit; mkdir -p $KIT/ztester $KIT/core
for f in "$KITDIR"/*; do t=$(basename "$f"); t=${t%.txt}; cp "$f" "$KIT/${t//--//}" || exit 71; done
mkdir -p /work/out /work/tmp/bins; cp $KIT/la-judge.py $KIT/judge.py; cp $KIT/la-breaks.py $KIT/breaks.py
for c in $H $M; do git cat-file -e "$c^{commit}" 2>/dev/null || git fetch -q --no-tags https://github.com/cybermonklabs/legion.git $c || { echo "PROVES NOTHING: no $c"; exit 71; }; done
R=packages/envoy/internal/dispatch; declare -A DIR=([lists]=$R/api/tests/routes [answers]=$R/sessionanswers) T=([lists]=ZLists [answers]=ZAnswers); O=/work/out; bad=0
S='?'; case "$DISPATCH_TEST_DATABASE_URL" in *\?*) S='&';; esac; export DISPATCH_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL${S}options=-c%20statement_timeout%3D0"
# build <tree> <lists|answers> <name>
build() { rm -f /work/tmp/bins/$2-$3.test; (cd /work/tmp/$1/packages/envoy && go test -tags testhooks -c -o /work/tmp/bins/$2-$3.test ./${DIR[$2]#packages/envoy/}/) > /work/tmp/build.log 2>&1; grep -v '^go: downloading' /work/tmp/build.log | head -20; [ -x /work/tmp/bins/$2-$3.test ] || { echo "PROVES NOTHING: $2 $3 does not build"; bad=1; return 1; }; }
for s in head:$H base:$M; do t=${s%%:*}; git worktree add -q --detach /work/tmp/$t ${s##*:} && cp $KIT/z_tester_docs_test.go $KIT/z_tester_lists_test.go /work/tmp/$t/${DIR[lists]}/ && cp $KIT/z_tester_answers_test.go /work/tmp/$t/${DIR[answers]}/ || exit 71; done
echo "INPUT head=$(git -C /work/tmp/head rev-parse HEAD) base=$(git -C /work/tmp/base rev-parse HEAD) $(date -u +%T)"
# run <log> <lists|answers> <build> <tests> <env>...
run() { local n=$1 k=$2 b=$3 t=$4; shift 4; (cd /work/tmp/head/${DIR[$k]} && env "$@" timeout 5400 /work/tmp/bins/$k-$b.test -test.v -test.timeout 0 -test.run "^($t)\$") > $O/$n.log 2>&1; local rc=$?; echo "RUN $n exit $rc $(date -u +%T)"; grep -aE '^ZZ|^--- |^panic|z_tester_[a-z]*_test.go:[0-9]+: ' $O/$n.log | cut -c1-900 | sed "s/^/$n | /" | head -60; return $rc; }
NAMED='TestTheAnswersAtACutListWhatHadReachedTheSessionByThen|TestCommandAnswersRespectTheCut|TestSessionAnswersAtACutRequiresPublicationByTheCut'
for k in ${KINDS:-lists answers}; do build head $k head && build base $k base || continue
  for s in ${SEEDS:-1 2 3 4}; do E="Z_DB=z_$k$s Z_READS=$O/$k-reads-$s.json"
    run $k-write-$s $k head Test${T[$k]}Write Z_SEED=$s Z_STEPS=${STEPS:-60} Z_POSTS=${POSTS:-900} $E || { bad=1; continue; }
    run $k-base-$s $k base Test${T[$k]}Read $E Z_OUT=$O/$k-base-$s.jsonl || bad=1; run $k-head-$s $k head Test${T[$k]}Read $E Z_OUT=$O/$k-head-$s.jsonl || bad=1
    python3 $KIT/judge.py $k $O/$k-reads-$s.json $O/$k-base-$s.jsonl $O/$k-head-$s.jsonl "$k seed $s" || bad=1; done
  [ $k = answers ] && { run named-head answers head "$NAMED" Z_X=1; run named-base answers base "$NAMED" Z_X=1;run every-head answers head 'Test[^Z].*' Z_X=1; }
  for b in $(cd /work/tmp/head && python3 $KIT/breaks.py list $k); do n=${b#*:}; (cd /work/tmp/head && git checkout -q -- packages && python3 $KIT/breaks.py $b) || { bad=1; continue; }; build head $k $n || continue
    [ $k = answers ] && { run every-$n answers $n 'Test[^Z].*' Z_X=1 | grep -E 'RUN|FAIL|panic'; }
    for s in 1 2; do run $n-$s $k $n Test${T[$k]}Read Z_DB=z_$k$s Z_READS=$O/$k-reads-$s.json Z_OUT=$O/$n-$s.jsonl; python3 $KIT/judge.py $k $O/$k-reads-$s.json $O/$k-base-$s.jsonl $O/$n-$s.jsonl "BREAK $b seed $s" | cut -c1-900; done; done
  (cd /work/tmp/head && git checkout -q -- packages); done
gzip -9 $O/*.jsonl $O/*-reads-*.json; echo "LA_DONE bad=$bad"; exit $bad

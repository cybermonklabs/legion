#!/usr/bin/env bash
# H=<head> M=<main>: random histories of documents' texts at past times, whole answers of both builds compared, with breaks that must be found.
set -uo pipefail
KITDIR=${KITDIR:-$PWD/tester-kit-7377}; KIT=/work/tmp/kit; mkdir -p $KIT/ztester $KIT/core
for f in "$KITDIR"/*; do t=$(basename "$f"); t=${t%.txt}; cp "$f" "$KIT/${t//--//}" || exit 71; done
mkdir -p /work/out /work/tmp/bins; cp $KIT/docs-judge.py $KIT/judge.py; cp $KIT/docs-breaks.py $KIT/breaks.py
for c in $H $M; do git cat-file -e "$c^{commit}" 2>/dev/null || git fetch -q --no-tags https://github.com/cybermonklabs/legion.git $c || { echo "PROVES NOTHING: no $c"; exit 71; }; done
P=packages/envoy/internal/dispatch/api/tests/routes; O=/work/out; bad=0
S='?'; case "$DISPATCH_TEST_DATABASE_URL" in *\?*) S='&';; esac; export DISPATCH_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL${S}options=-c%20statement_timeout%3D0"
build() { (cd /work/tmp/$1/packages/envoy && go test -tags testhooks -c -o /work/tmp/bins/$2.test ./internal/dispatch/api/tests/routes/) > /work/tmp/build.log 2>&1; grep -v '^go: downloading' /work/tmp/build.log | head -20; [ -x /work/tmp/bins/$2.test ] || { echo "PROVES NOTHING: $2 does not build"; bad=1; return 1; }; }
for s in head:$H base:$M; do git worktree add -q --detach /work/tmp/${s%%:*} ${s##*:} && cp $KIT/z_tester_docs_test.go /work/tmp/${s%%:*}/$P/ && build ${s%%:*} ${s%%:*} || exit 71; done
echo "INPUT head=$(git -C /work/tmp/head rev-parse HEAD) base=$(git -C /work/tmp/base rev-parse HEAD) $(date -u +%T)"
run() { local n=$1 bin=$2 t=$3; shift 3; (cd /work/tmp/head/$P && env "$@" timeout 5400 /work/tmp/bins/$bin.test -test.v -test.timeout 0 -test.run "^($t)\$") > $O/$n.log 2>&1; local rc=$?; echo "RUN $n exit $rc $(date -u +%T)"; grep -aE '^ZZ|^--- |^panic|z_tester_docs_test.go:[0-9]+: ' $O/$n.log | cut -c1-420 | sed "s/^/$n | /" | head -60; return $rc; }
for s in ${SEEDS:-1 2 3}; do E="Z_DB=z_kept_$s Z_READS=$O/reads-$s.json"
  run write-$s head TestZDocsWrite Z_SEED=$s Z_STEPS=${STEPS:-70} $E || { bad=1; continue; }
  run base-$s base TestZDocsRead $E Z_OUT=$O/base-$s.jsonl || bad=1; run head-$s head TestZDocsRead $E Z_OUT=$O/head-$s.jsonl || bad=1
  python3 $KIT/judge.py $O/reads-$s.json $O/base-$s.jsonl $O/head-$s.jsonl "seed $s" || bad=1; done
CHANGE="update artifact_versions v set markdown = v.markdown || E'\n\nChanged between two reads.\n' from (select o.artifact_id, o.number from artifact_versions o join artifact_versions n on n.artifact_id = o.artifact_id and n.number = o.number + 1 where o.markdown is not null order by n.created_at - o.created_at desc, o.artifact_id limit 1) c where (v.artifact_id, v.number) = (c.artifact_id, c.number) returning v.artifact_id::text || ' ' || v.number"
run changed-1 head TestZDocsRead Z_DB=z_kept_1 Z_READS=$O/reads-1.json Z_OUT=$O/changed-1.jsonl Z_CHANGE="$CHANGE" && python3 $KIT/judge.py $O/reads-1.json $O/head-1.jsonl $O/changed-1.jsonl "CONTROL one stored version changed"
python3 - $O/reads-1.json $O/head-1.jsonl $O/changed-1.jsonl "$(sed -n 's/^ZZCHANGED //p' $O/changed-1.log)" <<'PY' || bad=1
import json, sys
reads, was, now = json.load(open(sys.argv[1])), [json.loads(l) for l in open(sys.argv[2])], [json.loads(l) for l in open(sys.argv[3])]
doc, number = sys.argv[4].split()
shows = {i for i, a in enumerate(was) if a['id'] == doc and a['answer'].startswith('200 ') and json.loads(a['answer'][4:]).get('version') == int(number)}
differ = {i for i, (a, b) in enumerate(zip(was, now)) if a['answer'] != b['answer']}
print(f"JUDGED CONTROL reads that show the changed version {len(shows)}, of them differ {len(shows & differ)}, other reads that differ {len(differ - shows)}")
sys.exit(not (shows and shows == differ))
PY
NAMED='TestACopiedAskAtACutNamesItsSource|TestAMovedAskBlockStandsAtACutWhereItStoodThen|TestADocumentsTextAtACutBuildsNoAskOfAnotherIssue|TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen'
run named-head head "$NAMED" Z_X=1; run named-base base "$NAMED" Z_X=1
s=$(set -- ${SEEDS:-1 2 3}; echo ${2:-$1}); for b in ${BREAKS-$(python3 $KIT/breaks.py list)}; do (cd /work/tmp/head && git checkout -q -- packages && python3 $KIT/breaks.py $b) || { bad=1; continue; }; build head $b || continue
  run named-$b $b "$NAMED" Z_X=1; run $b-$s $b TestZDocsRead Z_DB=z_kept_$s Z_READS=$O/reads-$s.json Z_OUT=$O/$b.jsonl; python3 $KIT/judge.py $O/reads-$s.json $O/base-$s.jsonl $O/$b.jsonl "BREAK $b" | cut -c1-700; done
gzip -9 $O/*.jsonl $O/reads-*.json; echo "DOCS_DONE bad=$bad"; exit $bad

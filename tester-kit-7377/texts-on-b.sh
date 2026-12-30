#!/usr/bin/env bash
# H1=<head> M1=<main> H2=<head> M2=<main>: 352 pairs of whole texts on one large database, for two pairs of builds.
set -uo pipefail
KITDIR=${KITDIR:-$PWD/tester-kit-7377}; KIT=/work/tmp/kit; mkdir -p $KIT/ztester $KIT/core
for f in "$KITDIR"/*; do t=$(basename "$f"); t=${t%.txt}; cp "$f" "$KIT/${t//--//}" || exit 71; done
mkdir -p /work/out /work/tmp/bins /work/tmp/stop.d
export O=/work/out Z_STOP=/work/tmp/stop.d/stop; mkdir -p $O; rc=0; U=https://github.com/cybermonklabs/legion.git; D=packages/envoy/internal/dispatch; A=$D/api
GEN=bfc3937fdaf181df4c176f023e8ae88ede547c62 SH=af8d418221db93536f8ed7c9804bb2458d246f70 SHP=c291de1737b279c2d9dee8a654ade4b1a9441cdc TX=c7d1438e43b7223a48113b9496ed814ba536524f
for c in $GEN $SH $SHP $TX $H1 $M1 $H2 $M2; do git cat-file -e "$c^{commit}" 2>/dev/null || git fetch -q --no-tags $U $c || { echo "PROVES NOTHING: no $c"; exit 71; }; done
q() { local db=$1; shift; psql "$(at $db)" -v ON_ERROR_STOP=1 -At "$@"; }
at() { python3 -c 'import os,sys,urllib.parse as u; p=u.urlsplit(os.environ["DISPATCH_TEST_DATABASE_URL"]); print(u.urlunsplit(p._replace(path="/"+sys.argv[1])))' $1; }
git worktree add -q --detach /work/tmp/gen $GEN || exit 71; G=/work/tmp/gen
for f in zz_corpus_test.go zz_disk_test.go zz_parents_test.go zz_proof_test.go zz_slowask_test.go zz_search_corpus_test.go; do git show $SH:$A/$f > $G/$A/$f || exit 71; done
git show $TX:$A/zz_text_proof_test.go > $G/$A/zz_text_proof_test.go && git diff $SHP $SH -- $A/as_of_meaning_cost_test.go $D/textversions/fill.go > /work/tmp/overlay.patch && (cd $G && git apply /work/tmp/overlay.patch) || { echo "PROVES NOTHING: the generator's overlay"; exit 71; }
(cd $G/packages/envoy && go test -tags testhooks -c -o /work/tmp/bins/gen.test ./internal/dispatch/api/) || { echo "PROVES NOTHING: the generator does not build"; exit 71; }
gen() { local n=$1 s=$2; (cd $G/$A && env ZZ_WORLD=B ZZ_SCALE=$s ZZ_DB=z_kept_$n ZZ_PLACE=$O/place-$n.json timeout 7000 /work/tmp/bins/gen.test -test.v -test.timeout 0 -test.run '^TestZZTextBuild$' > $O/build-$n.log 2>&1); echo "NAMED build of $n at scale $s exit $? $(date -u +%T), $(q z_kept_$n -c "select (select count(*) from public.artifacts) || ' documents, ' || (select count(*) from public.asks) || ' asks, ' || (select count(*) from public.events) || ' events, ' || pg_size_pretty(pg_database_size(current_database()))")"
  python3 - $O/place-$n.json $O/places-$n.json <<'P' || { echo "PROVES NOTHING: no places of $n"; tail -c 1500 $O/build-$n.log; exit 71; }
import json,sys
p=json.load(open(sys.argv[1])); names={'8 min':'8 minutes','hour':'recent'}; texts=[(t['Name'],t['Target']) for t in p['Finish']+p['Others']]
json.dump(dict(times={names.get(t['Name'],t['Name']):t['At'] for t in p['Times']},texts=texts,timed=[]),open(sys.argv[2],'w')); print('NAMED texts', len(texts))
P
}
tree() { local side=$1 sha=$2 t=/work/tmp/$1; git worktree add -q --detach $t $sha && mkdir -p $t/$A/tests/ztester && cp $KIT/ztester/*_test.go $t/$A/tests/ztester/ && cp $KIT/core/*.go $t/$A/core/ && (cd $t/packages/envoy && go test -tags testhooks -c -o /work/tmp/bins/$side.test ./internal/dispatch/api/tests/ztester/) || { echo "PROVES NOTHING: $side $sha does not build"; rc=1; return 1; }; echo "INPUT $side is $sha"; }
forward() { local side=$1 db=$2 d=/work/tmp/$1/packages/envoy; [ -x /work/tmp/bins/boot-$side ] || { mkdir -p $d/cmd/z-tester-boot && cp $KIT/boot.go $d/cmd/z-tester-boot/main.go && (cd $d && go build -o /work/tmp/bins/boot-$side ./cmd/z-tester-boot) || { echo "PROVES NOTHING: $side's commands do not build"; rc=1; return 1; }; }
  export DSN_MADE="$(at $db)"; /work/tmp/bins/boot-$side > $O/forward-$db.log 2>&1 || { echo "PROVES NOTHING: $db does not come forward with $side"; tail -5 $O/forward-$db.log; rc=1; return 1; }; q $db -c analyze > /dev/null; echo "NAMED $db came forward with the commands of $side, $(q $db -c 'select count(*) from public.schema_migrations') rows of migrations $(date -u +%T)"; }
serve() { local side=$1 port=$2 db=$3; (cd /work/tmp/$side/$A/tests/ztester && env Z_DB=$db Z_PORT=$port Z_NO_QUERIES=1 timeout 10000 /work/tmp/bins/$side.test -test.v -test.timeout 0 -test.run '^TestTesterServe$' > $O/serve-$side-$db.log 2>&1) &
  for i in $(seq 900); do python3 -c "import urllib.request as r; r.urlopen('http://127.0.0.1:$port/_count', timeout=2)" 2>/dev/null && return 0; sleep 0.5; done; echo "PROVES NOTHING: server $side on $db"; tail -c 1500 $O/serve-$side-$db.log; rc=1; return 1; }
down() { touch $Z_STOP; wait; rm -f $Z_STOP; }
# texts <pair> <db> <places of> <base side> <head side> <out>
texts() { serve $4 18201 $2 && serve $5 18202 $2 && { python3 $KIT/turns3.py text $O/places-$3.json $O/$6.jsonl base=18201 head=18202 > $O/$6.txt 2>&1 || { echo "PROVES NOTHING: $6"; rc=1; }; }; down; grep -aE 'done:|PROVES|DIFFER' $O/$6.txt | sed "s/^/JUDGED $1 $6 /" | cut -c1-600
  python3 - $O/$6.jsonl $6 <<'P'
import json,sys,collections
c=collections.Counter(); R=[json.loads(l) for l in open(sys.argv[1])]
for r in R: k=r['name'] if 'without' not in r['name'] else 'a text without asks'; c[k,'pairs']+=1; c[k,'asks']+=r['asks']; c[k,'copies']+=r['copies']; c[k,'differ']+=len(set(r['sha'].values()))>1
print('HELD',sys.argv[2],len(R),'pairs',sum(len(set(r['sha'].values()))>1 for r in R),'differ |',{k:{w:c[k,w] for w in ('pairs','asks','copies','differ')} for k in sorted({k for k,_ in c})})
P
}
tree head1 $H1 && tree base1 $M1; tree head2 $H2 && tree base2 $M2
# the small database first: whatever does not work stops the run there
for n in Bs B; do [ $rc = 0 ] || { echo "PROVES NOTHING: the small database did not pass, so the large one is not made"; break; }
  [ $n = Bs ] && gen Bs 0.02 || gen B 1
  for p in ${PAIRS:-2 1}; do q postgres -c "create database \"z_run_$n$p\" template \"z_kept_$n\"" > /dev/null || { echo "PROVES NOTHING: no copy of $n"; rc=1; continue; }; forward head$p z_run_$n$p || continue; texts "pair $p" z_run_$n$p $n base$p head$p $n-pair$p
    
    echo "CONTROL pair $p: one stored version changed: $(q z_run_$n$p -c "update public.artifact_versions set markdown = markdown || 'Changed between the reads.' where markdown is not null and artifact_id = (select id from corpus.texts where name = 'copies of its project') returning artifact_id || ' ' || number" 2>&1 | head -3 | tr '\n' ' ' | cut -c1-200)"
    serve head$p 18202 z_run_$n$p && python3 $KIT/turns3.py text $O/places-$n.json $O/$n-changed$p.jsonl head=18202 > $O/$n-changed$p.txt 2>&1; down
    python3 - $O/$n-pair$p.jsonl $O/$n-changed$p.jsonl $p <<'P'
import json,sys
a,b=([json.loads(l) for l in open(f)] for f in sys.argv[1:3]); assert len(a)==len(b)>0
bad=[(x['at'],x['name']) for x,y in zip(a,b) if x['sha']['base']!=y['sha']['head']]; print(f"JUDGED CONTROL pair {sys.argv[3]}: {len(a)} pairs, {len(bad)} differ after one stored version changed: {bad[:8]}"); sys.exit(not bad)
P
    [ $? = 0 ] || { echo "PROVES NOTHING: the control of $n, pair $p"; rc=1; }; q postgres -c "drop database \"z_run_$n$p\"" > /dev/null
  done; done
echo "TEXTSB_DONE rc=$rc $(date -u +%T)"; exit $rc

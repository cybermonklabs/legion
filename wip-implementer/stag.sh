#!/bin/bash
# usage: stag.sh <pushed commit> <tag> <item...>: starts each run once the one before it has its Job. Items: vet gaz link closes docs d1..d9 g1..g18
cd "$(dirname "$0")"; C=$1 tag=$2; shift 2
L=//packages/daemon/internal/daemon:daemon_test D=//packages/daemon/internal E=//packages/envoy/internal/dispatch
seqlabels() { for i in $(seq $2 $3 $4); do echo ${1}_shard_$i; done; }
closes=$(grep -oE "'\^\(TestAClosesStatements[^']*'" checks.sh | tr -d "'")
docs=$(grep -oE "'\^\(TestTheSourceOfACopy[^']*'" checks.sh | tr -d "'")
start() {
  local i=$1
  case $i in
    vet) f=rt-$tag-vet; "$LEGION_REMOTE_TEST" --ref $C --mem 24Gi --sh 'go -C packages/envoy vet -tags testhooks ./internal/dispatch/... ./cmd/dispatch/... && echo ENVOY-OK && go -C packages/daemon vet -tags e2e ./internal/daemon/ ./internal/intake/ && echo DAEMON-OK' --out $f.log > $f.log.client 2>&1; echo "exit $?" > $f.sum ;;
    gaz) f=rt-$tag-gazelle; ./rtplain.sh $C $f.log - //:gazelle_test //packages/envoy/checks/subject-order:subject_order_test_files_test > $f.sum 2>&1 ;;
    link) f=rt-$tag-link; ./rt.sh $C $f.log '^TestScratchDispatchLinkedRootAfterReopenAndUnlink$' ${L}_shard_1 > $f.sum 2>&1 ;;
    closes) f=rt-$tag-closes; ./rt.sh $C $f.log "$closes" $E/api/tests/closes:closes_test_shard_1 > $f.sum 2>&1 ;;
    docs) f=rt-$tag-docs; ./rt.sh $C $f.log "$docs" $E/docs:docs_test_shard_7 > $f.sum 2>&1 ;;
    d[1-7]) f=rt-dall-$tag-${i#d}; LINES_MAX=60 ./rt.sh $C $f.log - $(seqlabels $L ${i#d} 7 112) > $f.sum 2>&1 ;;
    d8) f=rt-dall-$tag-8; LINES_MAX=60 ./rt.sh $C $f.log - $D/daemon:daemon_next_change_doors_test $D/daemon:daemon_session_park_stop_test $(seqlabels $D/admit:admit_test 1 1 8) $D/intake:intake_test $D/intake:intake_parent_change_hint_test $(seqlabels $D/workflow:workflow_test 1 1 10) > $f.sum 2>&1 ;;
    d9) f=rt-dall-$tag-9; LINES_MAX=60 ./rtplain.sh $C $f.log - //scripts:delivery_rank_admission_test //scripts:delivery_rank_cross_project_test > $f.sum 2>&1 ;;
    g*) f=rt-later-$tag-${i#g}; ./later2.sh $C $tag ${i#g} > $f.out 2>&1 ;;
  esac
  echo "$(date -u +%H:%M:%S) $i ended: $(grep -hoE '^exit [0-9]+' $f.sum | head -1)" >> stag-$tag.log
}
client() { case $1 in d*[0-9]) echo rt-dall-$tag-${1#d}.log.client;; g[0-9]*) echo rt-later-$tag-${1#g}.log.client;; gaz) echo rt-$tag-gazelle.log.client;; *) echo rt-$tag-$1.log.client;; esac; }
for i in "$@"; do
  start $i &
  f=$(client $i); for n in $(seq 1 120); do sleep 3; grep -aqE 'job builds/|exit|refus' $f 2>/dev/null && break; done
  echo "$(date -u +%H:%M:%S) $i started: $(grep -aoE 'job builds/[a-z0-9-]+' $f | head -1)" >> stag-$tag.log
done
wait
echo "all ended $(date -u +%H:%M:%S)"; cat stag-$tag.log

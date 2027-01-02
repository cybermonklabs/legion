# runset4.sh <suffix> <commit> <set...>: start each set at a pushed commit, in turn (g v a b s r p c n)
export LEGION_REMOTE_TEST_SRC_BUNDLE=off; S=/legion/scratch/tmp/sc; cd $S; x=$1; N=$2; shift 2; D=//packages/envoy/internal/dispatch; C=//packages/envoy/cmd/dispatch; T=$D/api/tests
next() { for i in $(seq 240); do grep -q 'placed the Job\|runs the test\|exit ' $1.log 2>/dev/null && return; sleep 5; done; }
go() { n=$1$x; shift; rm -f $n.log $n.txt $n.sum; bash bz5.sh $n $N "$@" > $n.sum 2>&1 & sleep 5; next $n; }
for k in "$@"; do case $k in
g) rm -f gen$x-run.log gen$x-run.txt; "$LEGION_REMOTE_TEST" --ref $N --artifacts /work/out --out gen$x-run.txt --tail 400 --title "INFRA-10507 gen$x" --sh "$(cat gen$x.sh)" > gen$x-run.log 2>&1 & sleep 5; next gen$x-run;;
v) go v //packages/envoy:go_vet_linux //:gazelle_test;;
a) go a $C:dispatch_twobuild_previous_test $C:dispatch_twobuild_same_test $C:dispatch_previous_schema_test //packages/envoy/internal/githubtest:githubtest_test --two-builds-previous legion-envoy-v102.3.0;;
b) go b $D/refs:refs_test $D/architecture:architecture_test $D/architecture:architecture_alone_test $D/model:model_test $D/events:events_test $D/routes:routes_test $D/api/apicode:apicode_test $C:dispatch_multiprocess_test $C:dispatch_openapi_document_test;;
s) go s $(seq -f "$D/store:store_test_shard_%.0f" 1 30) $(seq -f "$D/store:store_down_files_%.0f_test" 1 20);;
m) go m $(for q in reads_rest_on table_classes one_source calibration migration_files generated_sql; do echo $D/store:store_${q}_test; done);;
r) go r $T/routes:routes_test;;
p) go p $(for q in access sight rest writes; do echo $T/$q:${q}_test; done);;
q) go q $(for q in checks graph projects issues conversations; do echo $T/$q:${q}_test; done);;
c) go c $(grep '^//' labels-cmd.txt);;
esac; done
wait; for k in "$@"; do echo "== $k$x"; [ $k = g ] && grep -aE '^[a-z0-9,_-]+ exit|differ' gen$x-run.txt || grep -v 'gs://\|go cache\|npm' $k$x.sum; done

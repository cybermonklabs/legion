# the kept numbers of the Bazel run, each with its test, from the run's own artifacts
s=$1; cd /legion/scratch/tmp/t8535b; u=$(grep -ahoE 'gs://[^ ,]+artifacts.tar.gz' runs/twosets-$s.submit | tail -1); D=$(mktemp -d); gcloud storage cp -q "$u" $D/a.tgz 2>/dev/null; mkdir $D/x; tar xzf $D/a.tgz -C $D/x
for t in native log; do python3 -I two-read.py $D/x/ordinary/testlogs/packages/envoy/rolescenarios/rolescenarios_two_sets_${t}_test/test.log; done; rm -r "$D"

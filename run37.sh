H=$(cat $TMPDIR/ow/head37); case $1 in
go) bash $TMPDIR/ow/old/rt.sh 37go $H --work-disk 96Gi --deadline 3600 --bazel //packages/envoy/internal/dispatch/api/tests/graph:graph_test;;
vis) bash $TMPDIR/ow/old/rt.sh 37vis $H --work-disk 96Gi --deadline 5400 --bazel //packages/dispatch:e2e_visual;;
esac

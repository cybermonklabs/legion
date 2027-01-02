H=$(cat $TMPDIR/ow/head28); case $1 in
e2e) bash $TMPDIR/ow/old/rt.sh 28e2e $H --work-disk 96Gi --deadline 5400 $(sed 's/^/--bazel /' $TMPDIR/ow/h28.shards | tr '\n' ' ');;
comp) bash $TMPDIR/ow/old/rt.sh 28comp $H --work-disk 96Gi --deadline 3600 --bazel //scripts:composed_workflows_test;;
go) bash $TMPDIR/ow/old/rt.sh 28go $H --work-disk 96Gi --deadline 3600 --bazel //packages/envoy/cmd/dispatch:dispatch_openapi_document_test --bazel //packages/envoy/cmd/dispatch:openapi_check --bazel //packages/envoy/cmd/merge-bot-check:merge-bot-check_test --bazel //packages/envoy/cmd/dispatch:dispatch_issue_rls_previous_test;;
esac

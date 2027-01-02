# schema.sh <commit>: the release before on the schema of the commit, its documents, and the rollback after a failed role
cd /legion/scratch/tmp/talks; C=//packages/envoy/cmd/dispatch:dispatch_
for i in 1 2 3; do bash remote.sh schema $1 --bazel ${C}previous_schema_test --bazel ${C}twobuild_previous_documents_test --bazel ${C}role_failure_rollback_test --test-arg -test.v --deadline 5400 --tail 400 > schema.out 2>&1; grep -q 'exit 70' schema.out || break; done
head -1 schema.out; grep -aE '^[0-9]*://|Executed' schema.out | cut -c1-200; bash reasons.sh remote-schema.log | cut -c1-240 | head -20; grep -aE '_test.go:[0-9]+:' remote-schema.log | grep -v 'cloned from' | cut -c1-400 | head -20

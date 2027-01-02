#!/usr/bin/env bash
D=$TMPDIR/ds; K=$(cat $D/candidate.commit); P=//packages/daemon
for i in 1 2 3; do $D/save.sh > $D/save.out 2>&1; rc=$?; echo "save try $i exit $rc"; tail -2 $D/save.out; [ $rc = 0 ] && break; sleep 15; done
[ $rc = 0 ] || exit 1
echo "candidate $K"
"$LEGION_REMOTE_TEST" --ref $K --out $D/final.log --keep-job $(for l in internal/store:store_test internal/record:record_test internal/record:record_fence_reads_test internal/workflow:workflow_test internal/platform/pg:pg_test internal/store/migrations:migrations_test cmd/legion-store-check:legion-store-check_test cmd/migration-rollback-check:migration-rollback-check_test internal/api:api_test internal/daemon:daemon_test; do echo --bazel $P/$l; done) --bazel //:gazelle_test --bazel //:changelog_fragments_test > $D/final.out 2>&1
echo "exit $?"; tail -8 $D/final.out | cut -c1-300

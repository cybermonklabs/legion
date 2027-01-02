#!/usr/bin/env bash
D=$TMPDIR/ds; K=$(cat $D/candidate.commit); P=//packages/daemon
for i in 1 2 3; do $D/save.sh > $D/save.out 2>&1; rc=$?; echo "save try $i exit $rc $(tail -1 $D/save.out | cut -c1-110)"; [ $rc = 0 ] && break; sleep 15; done; [ $rc = 0 ] || exit 1
L=(); for l in internal/store:store_test internal/record:record_test internal/record:record_fence_reads_test internal/workflow:workflow_test internal/platform/pg:pg_test internal/store/migrations:migrations_test cmd/legion-store-check:legion-store-check_test cmd/migration-rollback-check:migration-rollback-check_test internal/api:api_test internal/daemon:daemon_test; do L+=(--bazel $P/$l); done
for i in 1 2 3 4 5; do
  echo "try $i starts $(date -u +%T)"
  "$LEGION_REMOTE_TEST" --ref $K --out $D/final.log --keep-job "${L[@]}" --bazel //:gazelle_test --bazel //:changelog_fragments_test > $D/final.out 2>&1; rc=$?
  echo "try $i exit $rc $(date -u +%T)"; grep -iE 'killed|cannot|refus' $D/final.out | tail -3 | cut -c1-240
  grep -qE 'job(\.batch)?/legion-rt-|legion-rt-[a-z0-9]{5}' $D/final.out && break
  [ $rc = 70 ] || [ $rc = 137 ] || break
  sleep 20
done
tail -8 $D/final.out | cut -c1-300

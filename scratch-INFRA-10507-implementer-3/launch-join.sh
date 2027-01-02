#!/usr/bin/env bash
D=$TMPDIR/ds; K=$(cat $D/join.commit); P=//packages/daemon; V=//packages/envoy/internal/dispatch
L=()
for l in internal/store:store_test internal/record:record_test internal/record:record_fence_reads_test internal/workflow:workflow_test internal/platform/pg:pg_test internal/store/migrations:migrations_test cmd/legion-store-check:legion-store-check_test cmd/migration-rollback-check:migration-rollback-check_test internal/api:api_test internal/daemon:daemon_test; do L+=(--bazel $P/$l); done
for l in reviewer:reviewer_test api/core:core_test api/issues:issues_test api/issues:issues_untagged_test api/tests/projects:projects_test api/tests/issuestate:issuestate_test api/tests/documents:documents_test api/tests/plain:plain_test api/tests/routes:routes_test; do L+=(--bazel $V/$l); done
for l in contracts:bun_test contracts:typecheck envoy-client:typecheck dispatch:typecheck_app dispatch:typecheck_test; do L+=(--bazel //packages/$l); done
for i in 1 2 3 4 5; do
  echo "try $i starts $(date -u +%T)"
  "$LEGION_REMOTE_TEST" --ref $K --out $D/join.log --keep-job --deadline 10800 "${L[@]}" --bazel //:gazelle_test --bazel //:changelog_fragments_test > $D/join.out 2>&1; rc=$?
  echo "try $i exit $rc $(date -u +%T)"; grep -iE 'killed|cannot|refus|no such|usage' $D/join.out | tail -4 | cut -c1-260
  grep -qE 'legion-rt-[a-z0-9]{5}' $D/join.out && break
  [ $rc = 70 ] || [ $rc = 137 ] || break
  sleep 20
done
tail -12 $D/join.out | cut -c1-300

#!/usr/bin/env bash
# people-lostcarry-pair.sh: the targets that were red with this change and green on its base, on both in one pod, two at once: the change, the base, the change
A=//packages/envoy/internal/dispatch/api/tests; K=$(mktemp -d); cp -r wipcheck "$K/"; own=$(git rev-parse HEAD); base=1f01c97115fc69a29451173409152db6b101b2da
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q --no-tags --depth=1 origin "$base"
side() {
  git checkout -q -f --detach "$2" && rm -rf wipcheck && cp -r "$K/wipcheck" . || { echo "PAIR $1 no checkout"; return; }
  echo "PAIR $1 $(git rev-parse 'HEAD^{tree}') $(date -u +%T)"
  FULL=1 JOBS=2 bash wipcheck/people-lostwhy.sh --cache_test_results=no $A/issues:issues_test_shard_2 $A/issues:issues_test_shard_3 $A/issues:issues_test_shard_6 $A/issues:norace_test $A/routes:routes_test_shard_2 $A/issues:issue_list_stream_test $A/issues:issues_test
  echo "PAIR $1 EXIT $? $(date -u +%T)"
}
side change1 "$own"; side base "$base"; side change2 "$own"

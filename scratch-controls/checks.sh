#!/usr/bin/env bash
# The historical approval read alone and among the older tests, with the followers and on the bare join.
root=$(cd "$(dirname "$0")/.." && pwd); w=$(mktemp -d); git -C "$root" worktree add -q --detach "$w/bare" HEAD~2 && git -C "$w/bare" log -1 --format='BARE %h %s'
one='^TestTheHistoricalApprovalReadReadsOnlyMatchingAsks$'
go_test() { local n=$1 at=$2; shift 2; echo "=== BEGIN $n $(date -u +%T)"; (cd "$at/packages/envoy" && go test -v -timeout 60m "$@" ./internal/dispatch/api/); echo "=== END $n exit $? $(date -u +%T)"; }
go_test alone-followers "$root" -count=3 -run "$one"
go_test alone-bare "$w/bare" -count=3 -run "$one"
go_test crowd-bare "$w/bare" -count=1 -run 'Follow|Approval|Thread|References|Edges|Inbox|HiddenSession|NamesNoHidden|EventsProject|EventReader'
go_test crowd-followers "$root" -count=1 -run 'Follow|Approval|Thread|References|Edges|Inbox|HiddenSession|NamesNoHidden|EventsProject|EventReader'
exit 0

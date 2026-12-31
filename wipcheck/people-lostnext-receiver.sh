#!/usr/bin/env bash
# people-lostnext-receiver.sh: the live proof of issue-create, once with each control patch and once without one (scope), then the whole receiver proof
bad=0; export TMPDIR=$(mktemp -d /tmp/receiver.XXXXXX)
for t in go bun git tar patch python3 psql; do command -v $t >/dev/null && echo "tool $t yes" || echo "tool $t NO"; done
case "$LEGION_TEST_PG_DSN" in *@127.0.0.1*|*@localhost*|*@\[::1\]*) echo "PostgreSQL loopback yes";; *) echo "PostgreSQL loopback NO";; esac
export GOCACHE=$TMPDIR/go-build GOMODCACHE=$(go env GOMODCACHE)
go -C packages/envoy build -buildvcs=false -tags testhooks -o $TMPDIR/warm-dispatch ./cmd/dispatch; echo "WARM_EXIT $?"
shown() { grep -aE '^(SCOPE CONTROL|ok control|FAIL |issue-create receiver:|Control \(a\))|--- (PASS|FAIL): TestIssueCreateReceiverLive|ASSERT (scope-create-5-v[12]|on-controller-other-project-v1-root) ' "$1" | sort | uniq -c | cut -c1-420; }
bash scripts/e2e/issue-create-receiver.sh --scope >/tmp/scope.log 2>&1; rc=$?; echo "== scope"; shown /tmp/scope.log; tail -12 /tmp/scope.log | cut -c1-300; echo "RECEIVER_SCOPE_EXIT $rc"; [ $rc = 0 ] || bad=1
bash scripts/e2e/issue-create-receiver.sh >/tmp/whole.log 2>&1; rc=$?; echo "== whole"; shown /tmp/whole.log; tail -12 /tmp/whole.log | cut -c1-300; echo "RECEIVER_WHOLE_EXIT $rc"; [ $rc = 0 ] || bad=1
echo "RECEIVER_EXIT $bad"; exit $bad

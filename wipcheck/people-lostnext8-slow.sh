#!/usr/bin/env bash
# people-lostnext8-slow.sh BASE [RUNS]: how long the test of the agents that a full member sees takes with our lines and with BASE's file, in turn, alone on the machine
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
base=$1 runs=${2:-2}; p=internal/dispatch/api/tests/conversations; f=packages/envoy/$p/full_member_agents_test.go; k=TestAFullMemberSeesTheAgentsThatNeverUsedAPrivateProject
echo "SLOW_TREE $(git rev-parse 'HEAD^{tree}') cpus $(nproc)"
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q --no-tags --depth 1 origin "$base"
cp "$f" /tmp/ours.go && git show "$base:$f" > /tmp/main.go || exit 1
for v in ours main; do cp /tmp/$v.go "$f"; go -C packages/envoy test -tags testhooks -c -o /tmp/$v.test "./$p" || exit 1; done; cp /tmp/ours.go "$f"
bad=0; cd "packages/envoy/$p" || exit 1
for i in $(seq "$runs"); do for v in ours main; do for c in "" 2; do
  GOMAXPROCS=${c:-$(nproc)} /tmp/$v.test -test.count=1 -test.timeout 15m -test.v -test.run "^$k\$" >/tmp/$v.log 2>&1; rc=$?; [ $rc = 0 ] || bad=1
  echo "SLOW $v run $i cpus ${c:-all} rc $rc $(grep -a "^--- .*$k" /tmp/$v.log)"
done; done; done
grep -aE '^ +--- ' /tmp/ours.log | cut -c1-220; echo "SLOW_EXIT $bad"; exit $bad

set -u
rm -f zz-loop.sh
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1 | cut -c1-80
cd packages/envoy; T=./internal/dispatch/api/tests
run() { n=$1; shift; s=$SECONDS; go test -count=1 -tags testhooks -timeout 40m "$@" > /tmp/go-$n.log 2>&1; echo "== go $n exit $? in $((SECONDS-s)) s"; grep -aE '^ *--- FAIL|^(ok|FAIL|panic)' /tmp/go-$n.log | sort -u | head -60 | cut -c1-220; grep -aE '[a-z_0-9]+_test\.go:[0-9]+: ' /tmp/go-$n.log | grep -avE 'level=|storetest: ' | head -30 | cut -c1-500; }
run routes $T/routes
run convo $T/conversations
run rest $T/rest
run graph $T/graph
run five $T/asks $T/checks $T/legion $T/projects $T/access
echo ENDC5GO

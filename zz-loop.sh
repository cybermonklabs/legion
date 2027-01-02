set -u
rm -f zz-loop.sh
/work/bin/rt-npm-cache bun install --frozen-lockfile 2>&1 | tail -1 | cut -c1-80
(cd packages/contracts && bun run gen:api > /tmp/ga 2>&1; echo "gen:api $?")
(cd packages/envoy; s=$SECONDS; go test -count=1 -tags testhooks -timeout 40m ./internal/dispatch/api/tests/routes > /tmp/r.log 2>&1; echo "== go routes exit $? in $((SECONDS-s)) s"; grep -aE '^ *--- FAIL|^(ok|FAIL|panic)' /tmp/r.log | sort -u | head -60 | cut -c1-220; grep -aE '[a-z_0-9]+_test\.go:[0-9]+: ' /tmp/r.log | grep -avE 'level=|storetest: ' | head -30 | cut -c1-500)
sum() { grep -aE '^\(fail\)|^ *[0-9]+ (pass|fail|skip|error)|^error:|^Ran ' "$1" | sort | uniq -c | sort -rn | head -40 | cut -c1-260; }
(cd packages/envoy-client; bun test --timeout=60000 > /tmp/ec 2>&1; echo "== suite envoy-client exit $?"; sum /tmp/ec)
(cd packages/contracts; bun test --timeout=60000 > /tmp/ct 2>&1; echo "== suite contracts exit $?"; sum /tmp/ct)
echo ENDC4B

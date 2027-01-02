rm -f zz-loop.sh; git config user.email x@x; git config user.name x; cd packages/envoy
run() { n=$1; shift; echo "== $n"; go test -count=1 -tags testhooks -timeout 40m -parallel 5 "$@" > /tmp/o.log 2>&1; echo "exit $?"; grep -E "^ *--- FAIL|^(ok|FAIL|panic)" /tmp/o.log | sort -u | head -60; grep -E "[a-z_0-9]+_?[a-z]*\.go:[0-9]+:" /tmp/o.log | grep -vE "storetest: |level=(INFO|WARN|DEBUG)|PROBE|stored texts|control:|KEY FILL ROOT" | cut -c1-700 | sort -u | head -45; }
run closure ./internal/dispatch/store -run 'TestAFilledPostPassesLate|TestRequiredPostStamps|PostClosure'
run embedqueue ./internal/dispatch/embedqueue
run apitest ./internal/dispatch/api/apitest/... ./cmd/listener
run access ./internal/dispatch/api/tests/access -run 'DirectPost|SessionUse|NamedTokenGives|AccessLog|MessageKeepsNoProject|AgentKeeps'
run search ./internal/dispatch/api/tests/search
run conversations ./internal/dispatch/api/tests/conversations

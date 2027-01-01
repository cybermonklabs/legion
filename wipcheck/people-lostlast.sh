#!/usr/bin/env bash
# people-lostlast.sh: the tests of the two last points of #19859, green with the change and red without it.
cd packages/envoy || exit 90
r=0
own() { go test -tags testhooks ./cmd/listener -run 'TestAnEdgeRepository|TestAnEdgeRepositories|TestAnEdgeRefresh' -count=1; go test -tags testhooks ./internal/dispatch/api/tests/access -run 'TestAnAdministratorRevokesAnyPersonsToken|TestATokenThatListsProjects' -count=1; }
echo GREEN; own 2>&1 | grep -E '^(ok|FAIL|panic)|^ *--- FAIL|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:' | cut -c1-500 | head -40
go vet -tags testhooks ./cmd/listener ./internal/dispatch/api/access ./internal/dispatch/api/tests/access ./internal/dispatch/api/tests/going || r=1
go test -tags testhooks ./cmd/listener -run 'TestAnEdge' -count=1 || r=1
go test -tags testhooks ./internal/dispatch/api/tests/access ./internal/dispatch/api/tests/going ./internal/dispatch/access -count=1 -timeout 20m > /tmp/w.log 2>&1 || r=1
grep -E '^(ok|FAIL|panic)|^ *--- FAIL|_test\.go:[0-9]+:' /tmp/w.log | cut -c1-500 | head -40
sed -i 's/redirects\.Refused(&http\.Client{Timeout: sendRequestBound(edgeRepositoryReadTimeout)})/\&http.Client{Timeout: sendRequestBound(edgeRepositoryReadTimeout)}/; /internal\/redirects"/d' cmd/listener/edge_repositories.go
sed -i 's/len(caller\.Credential\.Projects)+len(caller\.Credential\.LostProjects) > 0/len(caller.Credential.Projects) > 0/' internal/dispatch/api/access/agent_tokens.go
echo RED; own 2>&1 | grep -E '^(ok|FAIL|panic)|^ *--- FAIL|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:' | cut -c1-500 | head -40
echo "lostlast $r"; exit $r

#!/usr/bin/env bash
# people-lost8.sh: #19859's last head: the whole packages that its last commit touches, then the redirect test without the repair (must be red)
echo "TREE-SEEN $(git log -1 --format='%H %T')"
bash wipcheck/people-gotest.sh ./internal/dispatch/api/tests/going ./internal/dispatch/api/tests/access ./cmd/listener -count=1 -timeout 30m; g=$?
echo "GREEN-PART exit $g"
cd packages/envoy || exit 90
sed -i 's/redirects\.Refused(&http\.Client{Timeout: sendRequestBound(edgeRepositoryReadTimeout)})/\&http.Client{Timeout: sendRequestBound(edgeRepositoryReadTimeout)}/; /internal\/redirects"/d' cmd/listener/edge_repositories.go
git diff --stat | cat
go test -v -tags testhooks ./cmd/listener -run 'TestAnEdgeRepositoryReadFollowsNoRedirect' -count=1 2>&1 | grep -aE '^(---|===|ok|FAIL|#)|_test.go|edge_repositories' | tail -12 | cut -c1-400; r=${PIPESTATUS[0]}
echo "RED-PART exit $r (want 1)"
[ $g = 0 ] && [ $r = 1 ]

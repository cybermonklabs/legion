rm -f zz-loop.sh; git config user.email x@x; git config user.name x
echo "== gofmt"; gofmt -l packages/envoy | head
cd packages/envoy
echo "== build"; go build ./cmd/... ./internal/... 2>&1 | grep -v "^go: down\|^#" | cut -c1-240 | head -30
echo "== generate"; (cd internal/dispatch/store && go generate . 2>&1 | grep -v "^go: down" | cut -c1-300 | tail -8)
echo "== openapi"; go run ./cmd/dispatch openapi 2>&1 | grep -v "^go: down" | cut -c1-300 | tail -3
echo "== vet"; for t in testhooks testhooks,multiprocess; do go vet -tags $t ./internal/dispatch/... ./cmd/... 2>&1 | grep -v "^#\|^go: down" | cut -c1-240 | sort -u | head -60; done
cd ../..; git add -A; git status --short | cut -c1-150 | head -30
echo "== GAZELLE"; go install github.com/bazelbuild/bazelisk@v1.26.0 2>&1 | grep -v "^go: down" | tail -2
B=$(go env GOPATH)/bin/bazelisk; timeout 1500 $B run //:gazelle > /tmp/gz.txt 2>&1; echo "gazelle exit $?"; tail -3 /tmp/gz.txt | cut -c1-300
echo "== QUERY"; timeout 1500 $B query --keep_going 'deps(//packages/envoy/... + //packages/envoy-client/... + //packages/contracts/... + //scripts/... + //bazel/..., 1)' --output=label > /tmp/q.txt 2> /tmp/qe.txt; echo "query exit $? labels $(wc -l < /tmp/q.txt)"; grep -v "nonexistent" | grep -E "ERROR|WARNING|no such|not declared" /tmp/qe.txt | sort -u | cut -c1-300 | head -30
git add -A; git diff --cached --stat HEAD | tail -30
echo MARKDIFF; git diff --cached --binary HEAD | gzip -9 | base64 -w 1000; echo MARKDIFFEND; $B shutdown >/dev/null 2>&1

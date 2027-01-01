rm -f zz-loop.sh
echo "== vet"; (cd packages/envoy; for t in testhooks testhooks,multiprocess; do go vet -tags $t ./... 2>&1 | grep -v "^#" | head -30; done)
[ -d node_modules ] || /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1
for p in envoy-client pi-envoy pi-legion claude-envoy dispatch; do echo "== tsc $p"; (cd packages/$p; bun run typecheck 2>&1 | grep -E "error" | cut -c1-240 | head -20); done
git config user.email x@x; git config user.name x; git add -A; git commit -qm x
echo "== GAZELLE"
go install github.com/bazelbuild/bazelisk@v1.26.0 2>&1 | tail -2
B=$(go env GOPATH)/bin/bazelisk
timeout 1500 $B run //:gazelle > /tmp/gz.txt 2>&1; echo "gazelle exit $?"; tail -3 /tmp/gz.txt | cut -c1-300
git diff --stat | cat
echo MARKDIFF; git diff --binary | gzip -9 | base64 -w 1000; echo MARKDIFFEND
$B shutdown >/dev/null 2>&1

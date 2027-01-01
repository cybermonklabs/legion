rm -f zz-loop.sh; (cd packages/envoy; go install github.com/bazelbuild/bazelisk@v1.26.0 2>&1 | grep -v "^go: down" | tail -2)
B=$(cd packages/envoy; go env GOPATH)/bin/bazelisk; timeout 1500 $B query --noshow_progress --keep_going 'tests(//...) intersect rdeps(//..., //packages/envoy/internal/dispatch/store:store)' > /tmp/rd.txt 2> /tmp/rd.err; echo "query exit $?"; tail -2 /tmp/rd.err | cut -c1-300
wc -l < /tmp/rd.txt; echo MARKRD; sort -u /tmp/rd.txt | gzip -9 | base64 -w 1000; echo MARKRDEND; $B shutdown >/dev/null 2>&1

rm -f zz-loop.sh; git config user.email x@x; git config user.name x; cd packages/envoy
M=./internal/dispatch/store/messagedrop; S=internal/dispatch/store/messagedrop/compare.sql
show() { echo "passed $(grep -ac '^ *--- PASS' /tmp/o.log) failed $(grep -ac '^ *--- FAIL' /tmp/o.log)"; grep -aE "^ *--- FAIL|^ *--- PASS.*(StillToPublish|NeedsNoRecord)|^(ok|FAIL|panic)|_test\.go:[0-9]+: " /tmp/o.log | grep -av "storetest: " | cut -c1-300 | head -20; }
echo "== RED: the count reads public.events"; sed -i 's/^from public.event_delivery where published_at/from public.events where published_at/' $S; grep -c "^from public.events where published_at" $S
go test -count=1 -timeout 10m -v -tags testhooks $M -run TestTheReadCountsTheMessageEventsStillToPublish > /tmp/o.log 2>&1; echo "exit $?"; show; git checkout -q -- $S
P="./internal/dispatch/docs ./internal/dispatch/upkeep ./internal/dispatch/startup ./internal/dispatch/store/messagedrop ./cmd/dispatch"
echo "== gofmt"; gofmt -l $(echo $P)
echo "== vet"; go vet $P; echo "exit $?"
echo "== vet testhooks"; go vet -tags testhooks $P; echo "exit $?"
echo "== messagedrop testhooks"; go test -count=1 -timeout 20m -v -tags testhooks $M > /tmp/o.log 2>&1; echo "exit $?"; show
echo "== messagedrop without testhooks"; go test -count=1 -timeout 20m -v $M > /tmp/o.log 2>&1; echo "exit $?"; show
echo "== store: moved_post_compare_test.go"; go test -count=1 -timeout 20m -v -tags testhooks ./internal/dispatch/store -run "$(grep -oE '^func Test[A-Za-z0-9_]+' internal/dispatch/store/moved_post_compare_test.go | sed 's/^func //' | paste -sd'|')" > /tmp/o.log 2>&1; echo "exit $?"; show
cd ../..; git add -A; echo "== GAZELLE"; go install github.com/bazelbuild/bazelisk@v1.26.0 2>&1 | grep -v "^go: down" | tail -2
B=$(go env GOPATH)/bin/bazelisk; timeout 1500 $B run //:gazelle > /tmp/gz.txt 2>&1; echo "gazelle exit $?"; tail -3 /tmp/gz.txt | cut -c1-300
echo "== files that Gazelle changed"; git diff --stat | tail -5; git diff | head -40; echo "== end"; $B shutdown >/dev/null 2>&1

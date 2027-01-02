set -u
R=$PWD; O=/work/out; mkdir -p $O
run() { n=$1; shift; echo "##### $n"; ( "$@" ) >$O/$n.log 2>&1; rc=$?; echo "$n exit $rc"; [ $rc = 0 ] || tail -60 $O/$n.log; }
in_dir() { cd "$R/$1" || exit 97; shift; "$@"; }
env | grep -E 'DATABASE_URL|PGHOST|PG_DSN|NATS' | sed 's#://[^@]*@#://…@#'
run sqlfunctions in_dir packages/envoy go generate ./internal/dispatch/store
git diff --stat | tail -5
run vet-plain in_dir packages/envoy go vet ./internal/dispatch/... ./cmd/dispatch/
run vet-hooks in_dir packages/envoy go vet -tags testhooks ./internal/dispatch/... ./cmd/dispatch/
run vet-twobuild in_dir packages/envoy go vet -tags twobuild ./cmd/dispatch/
run vet-multi in_dir packages/envoy go vet -tags multiprocess,testhooks ./cmd/dispatch/
run test-drops in_dir packages/envoy go test -tags testhooks ./internal/dispatch/store -count=1 -v -run '^(TestTheArchitectureDropsRefuseAValueThatWouldBeLost|TestEveryTableStatesWhatItHolds)$'
grep -E '^(---|===|ok|FAIL|PASS)' $O/test-drops.log | grep -v '=== ' | tail -8
run test-sources in_dir packages/envoy go test -tags testhooks ./internal/dispatch/api/tests/checks ./internal/dispatch/architecture -count=1 -run 'ArchitectureSource|OldPushMark|OldReplica'
echo "##### done"

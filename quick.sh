set -u
W=/legion/workspaces/cybermonklabs/legion/infra-10519.record-code; cd $W/packages/envoy
export GOFLAGS=-p=3 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
exec 9>$TMPDIR/rec/build.lock; flock 9
go build ./... ; echo "build exit $?"; date -u +%T
go vet -tags testhooks ./internal/dispatch/delivery ./internal/dispatch/store ./internal/dispatch/store/advisorystore ./internal/dispatch/api/usecases; echo "vet exit $?"; date -u +%T
(cd infra && GOWORK=off go mod tidy -diff >/dev/null); echo "tidy exit $?"
go test -tags testhooks ./internal/dispatch/store/advisorystore -count=1 2>&1 | tail -15; date -u +%T

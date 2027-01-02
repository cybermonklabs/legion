# quick.sh <commit>: build, vet and test a join in a worktree of its own, so that the workspace can move on
set -u
S=$1; T=$TMPDIR/join/legion
export GOFLAGS=-p=3 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
exec 9>$TMPDIR/rec/build.lock; flock 9
git -C $T checkout -q --detach $S || exit 9
cd $T/packages/envoy; echo "tree $(git rev-parse HEAD)"; date -u +%T
go build ./... ; echo "build exit $?"; date -u +%T
go vet -tags testhooks ./internal/dispatch/delivery ./internal/dispatch/store ./internal/dispatch/store/advisorystore ./internal/dispatch/api/usecases ${VET:-}; echo "vet exit $?"; date -u +%T
(cd infra && GOWORK=off go mod tidy -diff >/dev/null); echo "tidy exit $?"
go test -tags testhooks ./internal/dispatch/store/advisorystore -count=1 2>&1 | tail -15; date -u +%T

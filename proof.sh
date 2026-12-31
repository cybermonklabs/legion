export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" GOFLAGS=-mod=readonly
echo "== the changelog fragments"
mkdir -p /tmp/ci-bin && curl -fsSL https://github.com/miniscruff/changie/releases/download/v1.26.0/changie_1.26.0_linux_amd64.tar.gz | tar -xz -C /tmp/ci-bin changie
PATH="/tmp/ci-bin:$PATH" bash .github/scripts/changelog-fragments.test.sh; echo "exit $?"
cd packages/daemon || exit 1
echo "== all tests of the smaller packages"
go test -vet=off -count=1 -timeout 2400s ./internal/notify ./internal/record ./internal/store ./internal/fault ./internal/intake ./internal/workflow >/tmp/small.log 2>&1; code=$?
grep -E '^ *--- FAIL|^ok|^FAIL|^panic|build failed|_test.go:[0-9]+:' /tmp/small.log | cut -c1-400 | sed -n '1,40p'
echo "exit $code"
echo "== done"

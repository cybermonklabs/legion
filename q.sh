export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$BROKER_TEST_DATABASE_URL}"
P=./internal/dispatch; F=packages/envoy/internal/dispatch/pmdoc/find.go
t() { echo "QT $*"; go -C packages/envoy test -tags testhooks -count=1 -timeout 50m "$@" 2>&1 | grep -E '^\s*--- FAIL|^(ok|FAIL|panic)|_test.go:[0-9]+: ' | grep -vE 'level=|storetest:' | grep -E 'FAIL|ok|panic|want|_test.go' | cut -c1-300 | head -40; }
N='TestFindQuote|TestApplyOperationFindsAQuote|TestAQuoteThatHolds'
echo "QT at $(git rev-parse HEAD)"
echo "QT red: the condition is taken out"
cp $F /tmp/find.go; sed -i 's/ \&\& !holdsEscape(quote) {/ {/' $F; git diff --stat | cat
t $P/pmdoc $P/docs $P/api/tests/documents -run "$N"
cp /tmp/find.go $F; echo "QT green: $(git status --porcelain | wc -l) files differ"
t $P/pmdoc $P/docs $P/api/tests/documents -run "$N"
go -C packages/envoy vet -tags testhooks $P/pmdoc $P/docs $P/api/tests/documents && echo "QT vet ok"
t $P/pmdoc/...
t $P/docs/...
t $P/api/tests/documents $P/api/tests/conversations $P/api/tests/asks $P/api/tests/artifacts
echo "QT end"
true

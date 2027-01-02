set -u
cd "$(git rev-parse --show-toplevel)"; D=$1
env | grep -o '^[A-Z_]*\(DATABASE\|POSTGRES\|PG\)[A-Z_]*' | sort -u | tr '\n' ' '; echo
cd packages/envoy
size() { echo "=== $1"; go test -count=1 -timeout 25m -tags versionmeasure,testhooks -run 'TestASaveAfterEdits(1To10|91To100)OfALargeDocumentStoresNoSecondBody$' -v ./cmd/dispatch 2>&1 | grep -E '^(---|ok|FAIL|PASS)|--- |hold markdown|versions holding|the deltas of|markdown [0-9]+ bytes|second body|Fatal|panic|error' | cut -c1-260; echo "=== end $1"; }
size "1 head as it is"
( cd ../.. && git apply "$D/whole.patch" ) || exit 9
size "2 changed texts stay whole, the pull request's test"
echo "=== 3 the plan's own tests with that fault"; go test -count=1 -timeout 15m -tags testhooks ./internal/dispatch/versions 2>&1 | grep -E '^(---|ok|FAIL|PASS)|--- FAIL' | cut -c1-200 | head -30
( cd ../.. && git apply "$D/remedy.patch" ) || exit 9
size "4 the same fault, the whole texts counted too"
( cd ../.. && git apply -R "$D/whole.patch" ) || exit 9
size "5 no fault, the whole texts counted too"
exit 0

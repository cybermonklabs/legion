set -u
cd "$(git rev-parse --show-toplevel)"; D=$1
env | grep -o '^[A-Z_]*\(DATABASE\|POSTGRES\|PG\)[A-Z_]*' | sort -u | tr '\n' ' '; echo
cd packages/envoy
size() { echo "=== $1"; go test -count=1 -timeout 25m -tags versionmeasure,testhooks -run 'TestASaveAfter100EditsOfASmallDocumentStoresNoSecondBody$' -v ./cmd/dispatch 2>&1 | grep -E '^(---|ok|FAIL|PASS)|--- |hold markdown|versions holding|the deltas of|markdown [0-9]+ bytes|second body|Fatal|panic|error' | cut -c1-260; echo "=== end $1"; }
( cd ../.. && git apply "$D/remedy.patch" ) || exit 9
size "1 no fault, the whole texts counted too"
( cd ../.. && git apply "$D/whole.patch" ) || exit 9
size "2 changed texts stay whole, the whole texts counted too"
( cd ../.. && git apply -R "$D/whole.patch" && sed -i 's/\treturn marshalDelta(\[\]any{\[2\]int{0, len(base)}})/&/; s/^\tbaseLines := slices.Collect/\tif len(text) > 0 {\n\t\treturn marshalDelta([]any{text})\n\t}\n&/' packages/envoy/internal/dispatch/versions/delta.go && git diff --stat ) || exit 9
size "3 each difference holds the whole text, the whole texts counted too"
exit 0

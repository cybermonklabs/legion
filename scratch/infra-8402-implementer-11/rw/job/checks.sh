set -u
mkdir -p /work/rows
cd packages/envoy
D=./internal/dispatch
echo "== vet"
go vet -tags testhooks $D/... ./cmd/dispatch/... > /work/rows/vet.log 2>&1; echo "vet exit $?"; grep -v '^go: downloading' /work/rows/vet.log | head -120
go vet $D/docs $D/reviewer $D/pmdoc $D/checkapply $D/refs $D/api/core/... $D/api/delivery $D/api/graph/... > /work/rows/plainvet.log 2>&1; echo "plain vet exit $?"; grep -v '^go: downloading' /work/rows/plainvet.log | head -30
gofmt -l $D; echo "gofmt listed"
run() { local n=$1; shift; go test -tags testhooks -count=1 -timeout 60m "$@" > /work/rows/$n.log 2>&1; echo "== $n exit $?"
  grep -aE '^(ok|FAIL|panic)|build failed' /work/rows/$n.log | cut -c1-160
  grep -a -A25 -- '--- FAIL' /work/rows/$n.log | grep -av 'INFO dispatch\|WARN dispatch\|cloned from\|^ok ' | cut -c1-500 | head -${LINES_OF:-160}; }
run small $D/doctext/... $D/checkapply $D/displaymodel $D/refs $D/decisionread $D/api/core/...
run api $D/api/tests/checks $D/api/tests/delivery $D/api/tests/artifacts $D/api/tests/documents $D/api/tests/issues $D/api/tests/graph $D/api/tests/plain $D/api/tests/asks $D/api/tests/conversations $D/api/tests/writes
run legion $D/api/tests/legion
run docs $D/docs
echo "== end"

cd packages/envoy; T="$TMPDIR"; export GOWORK=off GOFLAGS=-p=8
D=./internal/dispatch
go mod download > /dev/null 2>&1
go vet $D/docs/roomtext; echo "=== STEP VET $?"
go test -race -v $D/docs/roomtext > $T/o 2>&1; echo "=== STEP ROOMTEXT $?"
grep -c '^ *--- PASS' $T/o; echo "=== NAMES"; grep '^ *--- FAIL' $T/o | cut -c1-200 | head -60
echo "=== DETAIL"; grep -v "^=== \|--- PASS" $T/o | cut -c1-600 | uniq | head -300
go test -json $D/docs/roomtext 2>/dev/null | grep '"Action":"output"' | grep '_test.go:' | cut -c1-420 | sort -u | head -60

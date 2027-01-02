cd packages/envoy
run() { echo "== $1"; go test -count=1 -timeout 50m -parallel 5 -tags testhooks $1 > /tmp/w.txt 2>&1; echo "exit $?"; tr -d '\026' < /tmp/w.txt | grep -v "^go: down" | grep -E "^ *--- FAIL|^(ok|FAIL|panic)|_test.go:[0-9]+:|^#|\.go:[0-9]+:[0-9]+:" | cut -c1-420 | head -${2:-70}; }
run ./internal/dispatch/api/tests/search
run ./internal/dispatch/api/tests/issues
run ./cmd/dispatch-seed
run ./internal/dispatch/docs
run ./internal/dispatch/store/advisorystore
run ./internal/dispatch/statements/...

top=$PWD
cd packages/envoy
go build -tags testhooks ./cmd/dispatch ./internal/dispatch/...; echo "RESULT build exit $?"
go run -tags testhooks ./cmd/dispatch openapi; echo "RESULT generator exit $?"
cd "$top"; git status --short -- packages/contracts packages/envoy
git add -A packages/contracts/schemas; git diff --cached --no-color --no-renames -- packages/contracts/schemas > /tmp/schemas.diff; wc /tmp/schemas.diff
echo BEGIN-DIFF; gzip -9 -c /tmp/schemas.diff | base64 -w 200; echo END-DIFF
cd packages/envoy
go run -tags testhooks ./cmd/dispatch openapi --check; echo "RESULT openapi check exit $?"
go vet -tags testhooks ./... > /tmp/v 2>&1; echo "RESULT first vet exit $?"; grep -vE '^#|^go: downloading|build constraints exclude all' /tmp/v | head -60

set -uo pipefail
mkdir -p "$TMPDIR/bin"
curl -fsSL -o "$TMPDIR/bin/bazel" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 || exit 1
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $TMPDIR/bin/bazel" | sha256sum -c - || exit 1
chmod +x "$TMPDIR/bin/bazel"; export PATH="$TMPDIR/bin:$PATH"
echo "== gazelle"; bazel run //:gazelle -- packages/envoy/internal/lint packages/envoy/internal/dispatch/model; echo "gazelle exit $?"
echo "== gazelle diff"; git status --porcelain; git diff; echo "== end gazelle diff"
echo "== modules"; (cd packages/envoy && go run ./cmd/dispatch-modules check --exact); echo "modules exit $?"
echo "== bun"; bun install --frozen-lockfile >/dev/null 2>&1; echo "bun install exit $?"; (cd packages/contracts && bun test src/approval-readers.test.ts 2>&1 | tail -8); echo "bun test exit ${PIPESTATUS[0]}"
echo "== go"; (cd packages/envoy && go test -count=1 -v -run '^(TestTheApprovalReadersAnalyzersAnchorsAreTheInventorys|TestEveryAnchorNamesAFileOfTheModule)$' ./internal/dispatch/api/ 2>&1 | grep -E '^(--- |ok|FAIL|PASS)'); echo "go test exit ${PIPESTATUS[0]}"
echo "== vet with the code rules"; (cd packages/envoy && go build -o /tmp/code-rules ./cmd/code-rules 2>&1 | tail -3; ls /tmp/code-rules && go vet -vettool=/tmp/code-rules ./internal/dispatch/model/ ./internal/dispatch/outbox/... ./internal/dispatch/api/ 2>&1 | tail -10); echo "vet exit $?"
echo "== bazel"; bazel test --test_output=errors //:gazelle_test //packages/envoy/internal/lint/copyrule:all //packages/envoy/internal/lint/approvalreaders:all; echo "bazel test exit $?"

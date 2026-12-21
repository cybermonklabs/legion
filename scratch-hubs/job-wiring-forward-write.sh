set -uo pipefail
O=/work/out
mkdir -p "$O" "$TMPDIR/bin"
echo "head $(git rev-parse HEAD)"
. .github/scripts/ci-tools.sh
ci_tools_fetch bazelisk "$TMPDIR/bin/bazel" || exit 1
chmod +x "$TMPDIR/bin/bazel"
export PATH="$TMPDIR/bin:$PATH"
trap 'bazel shutdown >/dev/null 2>&1' EXIT
echo "== modules write"; (cd packages/envoy && go run ./cmd/dispatch-modules write); echo "modules write exit $?"
echo "== gazelle"; bazel run //:gazelle -- packages/envoy/internal/dispatch/api packages/envoy/cmd/dispatch packages/envoy/internal/dispatch/routes packages/envoy/internal/dispatch/telemetry packages/envoy/cmd/dispatch-modules; echo "gazelle exit $?"
echo "== aggregates write"; bash bazel/tree-aggregates.sh; echo "aggregates write exit $?"
echo "== written"; git status --porcelain; git diff --stat; git add -A; git diff --cached --binary > "$O/write.patch"; echo "patch bytes $(wc -c < "$O/write.patch")"; echo "tree $(git write-tree)"
echo "== vet"; (cd packages/envoy && go vet ./internal/dispatch/routes/ ./internal/dispatch/api/ ./cmd/dispatch/); echo "vet exit $?"
echo "== modules check"; (cd packages/envoy && go run ./cmd/dispatch-modules check --exact); echo "modules check exit $?"
echo "== aggregates check"; bash bazel/tree-aggregates.sh --check; echo "aggregates check exit $?"
echo "== bazel tests"; bazel test --test_output=errors //:gazelle_test //packages/envoy/cmd/dispatch-modules:all //packages/envoy/internal/dispatch/tables:all //packages/envoy:code_rules_vet; echo "bazel test exit $?"
echo WIRING_FORWARD_WRITE_COMPLETE

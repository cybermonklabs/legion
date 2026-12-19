set -uo pipefail
mkdir -p "$TMPDIR/bin"
curl -fsSL -o "$TMPDIR/bin/bazel" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 || exit 1
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $TMPDIR/bin/bazel" | sha256sum -c - || exit 1
chmod +x "$TMPDIR/bin/bazel"; export PATH="$TMPDIR/bin:$PATH"
echo "== gazelle"; bazel run //:gazelle -- packages/envoy/internal/dispatch/api packages/envoy/cmd/dispatch packages/envoy/internal/dispatch/routes packages/envoy/cmd/listener packages/envoy/cmd/dispatch-modules; echo "gazelle exit $?"
echo "== gazelle diff"; git status --porcelain; git diff; echo "== end gazelle diff"
echo "== aggregates"; bash bazel/tree-aggregates.sh --check; echo "aggregates exit $?"
echo "== modules"; (cd packages/envoy && go run ./cmd/dispatch-modules check --exact); echo "modules exit $?"
echo "== tests"; bazel test --test_output=errors //:gazelle_test //packages/envoy/cmd/dispatch-modules:all //packages/envoy/internal/dispatch/tables:all; echo "bazel test exit $?"

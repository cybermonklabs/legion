#!/usr/bin/env bash
# ci's quick steps on #15027 merged with main, in a checkout with the files of both: inventory, types, format, unused code
set -u; H=$(git rev-parse HEAD); C=$(git rev-parse HEAD^1); D=$(mktemp -d); bad=0
step() { local name=$1; shift; echo "=== $name starts"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
git init -q "$D/t"; cd "$D/t"; git remote add origin https://github.com/cybermonklabs/legion
step fetch git fetch -q --depth=3 origin "$H"; step checkout git checkout -q --detach "$C"
export LEGION_BASE_SHA=$(git rev-parse HEAD^2); echo "head $(git rev-parse HEAD^1) base $LEGION_BASE_SHA"
export BAZEL=$(command -v bazel || command -v bazelisk || true)
if [ -z "$BAZEL" ]; then curl -fsSL -o "$D/bazelisk" https://github.com/bazelbuild/bazelisk/releases/download/v1.27.0/bazelisk-linux-amd64 && chmod +x "$D/bazelisk"; BAZEL=$D/bazelisk; fi
step inventory bash bazel/check-inventory.sh
step install bun install --frozen-lockfile
step biome bunx biome check --diagnostic-level=warn --max-diagnostics=none $(git diff --name-only --diff-filter=d "$LEGION_BASE_SHA" HEAD -- '*.ts' '*.json' '*.jsonc')
for d in cipher-client envoy-client claude-envoy pi-envoy test-fixtures; do step "types-$d" bash -c "cd packages/$d && bun run typecheck"; done
step knip bunx knip
exit $bad

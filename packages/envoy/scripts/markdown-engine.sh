#!/usr/bin/env bash
# Makes a tree ready for a go build or go test that links Dispatch's Markdown engine
# (packages/envoy/internal/dispatch/mdengine): ./cmd/dispatch, ./cmd/dispatch-seed, the load tests,
# and the tests of every package that imports pmdoc. Such a build embeds engine.js, a build output
# no commit holds, and runs it in V8 through cgo. A caller runs this right before its go command:
#
#   packages/envoy/scripts/markdown-engine.sh [<tree>]
#
# <tree> is the root of a checkout, or of a `git archive` of a commit; by default the checkout
# this script is in. A caller that builds an older commit names that commit's tree and runs this
# checkout's copy of the script, since that commit may hold none.
#
# A tree with no packages/proof-editor/scripts/build-engine-bundle.ts is a commit from before the
# engine: it needs neither step, and the script exits 0 having done nothing.
#
# 1. The toolchain. It refuses, with exit 1, when `go env CGO_ENABLED` in the tree's
#    packages/envoy is not 1. Without cgo the build succeeds on mdengine's stub, and every Markdown
#    call of the binary then fails (mdengine.ErrUnavailable), which a caller would meet only at
#    run time. README.md, "Development", gives the five variables; .github/actions/install-llvm
#    exports them in CI. The compiler is not checked here: a wrong one fails the build at v8go's
#    first file, naming -stdlib=libc++.
# 2. The bundle. It builds the tree's bundle from the tree's own editor sources with the bun on
#    PATH, unless the bundle is there and no input is newer: CI's install-llvm action, or an
#    earlier caller in the same job, has then built it, and it is built once. The inputs are the
#    editor's and the contracts' sources, the build script, the editor's manifest and bun.lock.
#    A tree with no node_modules, as an archive is, is installed first as the action installs it:
#    the root, proof-editor and contracts workspaces at the frozen lockfile, no lifecycle script.
#    Callers that start at once (run-server.sh's two servers) wait on a lock on the bundle's
#    directory, and the second finds the first's bundle.
set -euo pipefail

me=markdown-engine.sh
tree=${1:-$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd)}
[ "$#" -le 1 ] || { echo "$me: usage: $me [<tree>]" >&2; exit 2; }
[ -f "$tree/packages/envoy/go.mod" ] || { echo "$me: $tree holds no packages/envoy/go.mod, so it is no tree of this repository" >&2; exit 2; }
tree=$(cd -- "$tree" && pwd)

editor=$tree/packages/proof-editor
[ -f "$editor/scripts/build-engine-bundle.ts" ] || exit 0

cgo=$(go -C "$tree/packages/envoy" env CGO_ENABLED) ||
  { echo "$me: go env CGO_ENABLED failed in $tree/packages/envoy" >&2; exit 1; }
if [ "$cgo" != 1 ]; then
  echo "$me: CGO_ENABLED is '$cgo' for $tree/packages/envoy: a build that links the Markdown engine needs cgo and the pinned clang, or its Markdown calls fail at run time. Set CGO_ENABLED=1, CC, CXX, CGO_CXXFLAGS and CGO_LDFLAGS as README.md's Development section gives them." >&2
  exit 1
fi

engine=$tree/packages/envoy/internal/dispatch/mdengine
bundle=$engine/engine.js
[ -d "$engine" ] || { echo "$me: $tree holds the bundle's build script and no $engine to write the bundle into" >&2; exit 1; }
exec 9<"$engine"
flock 9

inputs=()
for input in packages/proof-editor/src packages/proof-editor/scripts/build-engine-bundle.ts \
  packages/proof-editor/package.json packages/contracts/src bun.lock; do
  [ ! -e "$tree/$input" ] || inputs+=("$tree/$input")
done
if [ -f "$bundle" ] && [ -z "$(find "${inputs[@]}" -newer "$bundle" -print -quit)" ]; then
  exit 0
fi

command -v bun >/dev/null || { echo "$me: no bun on PATH to build $bundle with" >&2; exit 1; }
if [ ! -d "$tree/node_modules" ]; then
  (cd -- "$tree" && bun install --frozen-lockfile --ignore-scripts \
    --filter './' --filter './packages/proof-editor' --filter './packages/contracts') >&2 ||
    { echo "$me: bun install failed in $tree, so its engine bundle was not built" >&2; exit 1; }
fi
(cd -- "$editor" && bun scripts/build-engine-bundle.ts) >&2 ||
  { echo "$me: bun scripts/build-engine-bundle.ts failed in $editor" >&2; exit 1; }
[ -s "$bundle" ] || { echo "$me: the build wrote no $bundle" >&2; exit 1; }

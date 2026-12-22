#!/usr/bin/env bash
# contracts-generated.sh <command> [<argument>...]: writes the contracts' generated documents in the
# tree this file is in (packages/contracts/scripts/gen-api.ts, which the root package.json's
# postinstall runs: schemas/dispatch-openapi.json among them), then runs the command in the
# directory it was started in, as the command's own process.
#
# A red list's line runs a test that reads those documents through it, as
#   cmd packages/envoy-client <name> <files> scripts/e2e/lib/contracts-generated.sh -- \
#     bash ../../scripts/e2e/lib/contracts-generated.sh bun test --no-install ./src/... -t <regex>
# since scripts/red-at-base.sh's worktree of a commit holds no file an install writes, and a bun
# line there fails to load such a test at the base and at the head alike. The documents written
# are the commit's own, made from its own schemas/dispatch-openapi*/ sources.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
(cd "$root" && bun packages/contracts/scripts/gen-api.ts) >&2
exec "$@"

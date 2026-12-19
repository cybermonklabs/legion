#!/usr/bin/env bash
# contracts-generated.sh <command> [<argument>...]: writes the registered generated outputs of the
# tree this file is in (`bun run contracts` at its root: packages/contracts/generated/ among them),
# then runs the command in the directory it was started in, as the command's own process.
#
# A red list's line runs a test that reads those documents through it, as
#   cmd packages/envoy-client <name> <files> scripts/e2e/lib/contracts-generated.sh -- \
#     bash ../../scripts/e2e/lib/contracts-generated.sh bun test --no-install ./src/... -t <regex>
# since scripts/red-at-base.sh's worktree of a commit holds no file an install writes, and a bun
# line there fails to load such a test at the base and at the head alike. The documents written
# are the commit's own, made from its own register and sources.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
(cd "$root" && bun run contracts) >&2
exec "$@"

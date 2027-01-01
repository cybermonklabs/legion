#!/usr/bin/env bash
set -euo pipefail
if [ $# -lt 3 ]; then
  cat >&2 <<'END'
usage: same-files.sh <commit before> <commit after> <folder>...
Puts the folders back to the commit before, lets routecalls write them, and compares them with the
commit after. Ends with 0 and prints no difference where the tool gives the same files.
A folder is a path under packages/envoy/internal/dispatch/api, such as tests/inbox.
END
  exit 2
fi
here=$(cd "$(dirname "$0")/../.." && pwd) before=$1 after=$2
shift 2
api=packages/envoy/internal/dispatch/api tree=$(mktemp -d)
trap 'git -C "$here" worktree remove --force "$tree"' EXIT
git -C "$here" worktree add -q --detach "$tree" "$after"
git -C "$tree" checkout -q "$before" -- "${@/#/$api/}"
cp "$here/packages/envoy/routecalls.json" "$tree/packages/envoy/"
go -C "$here/tools" run ./routecalls -write -input "$tree/packages/envoy/routecalls.json" "${@/#/./internal/dispatch/api/}"
git -C "$tree" diff --exit-code "$after" -- "${@/#/$api/}"

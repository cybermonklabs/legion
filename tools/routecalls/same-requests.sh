#!/usr/bin/env bash
set -euo pipefail
if [ $# -lt 3 ]; then
  cat >&2 <<'END'
usage: same-requests.sh <commit before> <commit after> <folder>...
Runs each folder's tests at both commits, records each request that reaches a route of the server and
each refusal, and compares the two lists with compare.py. Ends with 0 where each test sent the same
requests and was refused in the same way, or only repeated a GET another number of times.
DISPATCH_TEST_DATABASE_URL names the PostgreSQL server of the tests.
A folder is a path under packages/envoy/internal/dispatch/api, such as tests/inbox.
END
  exit 2
fi
here=$(cd "$(dirname "$0")/../.." && pwd) before=$1 after=$2
shift 2
api=packages/envoy/internal/dispatch/api work=$(mktemp -d)
trap 'for side in before after; do git -C "$here" worktree remove --force "$work/$side"; done; rm -r "$work"' EXIT
for side in before after; do
  git -C "$here" worktree add -q --detach "$work/$side" "${!side}"
  cp "$here/tools/routecalls/recorder.go.txt" "$work/$side/$api/api_version_testhooks.go"
done
same=0
for folder in "$@"; do
  for side in before after; do
    mkdir -p "$work/$side.out/$folder"
    (cd "$work/$side/packages/envoy" && TEST_UNDECLARED_OUTPUTS_DIR="$work/$side.out/$folder" go test -count=1 -tags testhooks -timeout 180m "./internal/dispatch/api/$folder") || echo "$folder: a test fails $side the move"
  done
  echo "== $folder"
  python3 -I "$here/tools/routecalls/compare.py" "$work/before.out/$folder/requests.jsonl" "$work/after.out/$folder/requests.jsonl" || same=1
done
exit $same

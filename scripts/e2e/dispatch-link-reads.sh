#!/usr/bin/env bash

set -euo pipefail

usage() {
  echo "usage: DISPATCH_TEST_DATABASE_URL=<server of the tests> $0 --base-commit <rev> --out <new directory>" >&2
  exit 2
}
root=$(cd "$(dirname "$0")/../.." && pwd)
base=''
out=''
while [ $# -gt 0 ]; do
  [ $# -ge 2 ] || usage
  case "$1" in
    --base-commit) base=$2 ;;
    --out) out=$2 ;;
    *) usage ;;
  esac
  shift 2
done
[ -n "$base" ] && [ -n "$out" ] && [ -n "${DISPATCH_TEST_DATABASE_URL:-}" ] || usage
mkdir "$out"
out=$(cd "$out" && pwd)

work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-link-reads.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
tests=internal/dispatch/api/tests/graph
git -C "$root" archive "$base" | tar -x -C "$work"
cp "$root/packages/envoy/$tests/link_reads_test.go" "$work/packages/envoy/$tests/"

record() {
  LINK_READS_OUT="$out/$2.json" go -C "$1/packages/envoy" test -tags testhooks -count 1 \
    -run '^TestTheReadsOfLinksSendTheirStatements$' "./$tests"
}
record "$work" before
record "$root" after
echo "the statements of both builds are in $out"

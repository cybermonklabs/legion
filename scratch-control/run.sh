#!/usr/bin/env bash
# run.sh <base commit> <split commit>
#
# Prove that count and drives refuse a wrong split. The unbroken pair must pass first; then each of
# five broken copies must be refused with the name of its row. It ends with 0 only then.
# It stands anywhere in a checkout that has both commits, and needs git, Python 3 and Go (1.27, or an
# older one that may fetch 1.27). It uses no other module and writes only to a temporary folder.
set -u
here=$(cd "$(dirname "$0")" && pwd)
[ $# = 2 ] || { echo "want <base commit> <split commit>" >&2; exit 2; }
top=$(git -C "$here" rev-parse --show-toplevel) || exit 2
work=$(mktemp -d) || exit 2
trap 'rm -rf -- "$work"' EXIT
export GOWORK=off
dispatch=packages/envoy/internal/dispatch
paths="$dispatch/api $dispatch/accesslog $dispatch/versions $dispatch/inbox/inboxsql"
git -C "$top" archive --format=zip -1 -o "$work/before.zip" "$1" -- $paths || exit 2
git -C "$top" archive --format=zip -1 -o "$work/after.zip" "$2" -- $paths || exit 2
mkdir "$work/bin" "$work/rows"
for tool in count drives; do
  (cd "$here/$tool" && go build -o "$work/bin/$tool" .) || { echo "cannot build $tool"; exit 2; }
done

failed=0
said() { echo "$1: exit $2"; [ "$2" = 0 ] || failed=1; }
echo "== the unbroken pair"
for folder in apitest apitest/testserver tests/access tests/delivery tests/documents tests/issues tests/legion tests/rest tests/routes; do
  "$work/bin/count" $folder "$work/before.zip" "$work/after.zip" "$here/lifted.tsv" "$here/owners.tsv" "$work/order.tsv" >"$work/said" 2>&1
  code=$?
  grep -v $'^lifted: \\|^\t' "$work/said"
  said "count $folder" $code
done
"$work/bin/drives" "$work/before.zip" "$work/after.zip" "$work/rows"
said drives $?
[ $failed = 0 ] || { echo "FAILED: the unbroken pair does not pass"; exit 1; }

echo "== five broken copies"
python3 "$here/control.py" "$work"
said control $?
[ $failed = 0 ] && echo "PASSED: the pair passes, and each broken copy is refused" || echo "FAILED: a broken copy was not refused"
exit $failed

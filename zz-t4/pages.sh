#!/usr/bin/env bash
# pages.sh: row (6) in the document size of row (5), by words and by paragraphs, with one more comment that ends where rewritten text begins:
# at the head, at the base, and at the head with control 8a. Then row (7)'s "a history that is past it already" at both.
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd) here=$root/zz-t4/pages second=${RT_SECOND_ROOT:?}
echo "HEAD $(git -C "$root" rev-parse HEAD) of $(git -C "$root" rev-parse HEAD^), BASE $(git -C "$second" rev-parse HEAD)"
run() { # <label> <want> <root> <test>
  local out rc
  out=$(cd "$3/packages/envoy" && go test $([[ ! -x scripts/nats-server-stamp.sh ]] || scripts/nats-server-stamp.sh) -tags testhooks -count=1 -v -timeout 25m -run "^$4\$" ./internal/dispatch/docs 2>&1 </dev/null); rc=$?
  echo "RESULT $1 | $4 | want $2, exit $rc, ran $(grep -cE '^--- (PASS|FAIL): ' <<<"$out")"
  grep -vE 'storetest: |^=== ' <<<"$out" | grep -E '^\s*--- |_test\.go:[0-9]+|^panic|build failed|\.go:[0-9]+:[0-9]+' | cut -c1-460 | awk 'NR<=14'
}
pages() { # <label> <want> <root> <paragraphs> <words> <shape>
  export T4_PARAGRAPHS=$4 T4_WORDS=$5 T4_SHAPE=$6
  run "$1 $4x$5 by $6" "$2" "$3" TestPagesBesideRewrittenText
}
cp -r "$here/head/packages" "$root/"
cp -r "$root/zz-t4/base-growth/packages" "$second/"; cp -r "$here/base/packages" "$second/"
for shape in words paragraphs; do pages head pass "$root" 24 30 $shape; pages head pass "$root" 330 72 $shape; done
run head pass "$root" TestAColdEditOfAHistoryAlreadyPastTheDecodeCapIsRefused
for shape in words paragraphs; do pages base pass "$second" 24 30 $shape; pages base pass "$second" 330 72 $shape; done
run base either "$second" TestAColdEditOfAHistoryAlreadyPastTheDecodeCapIsRefused
git -C "$root" apply "$here/8a.patch" || { echo 'BAD: 8a does not apply'; exit 5; }
for shape in words paragraphs; do pages 'control 8a' fail "$root" 24 30 $shape; done
echo 'PAGES done'

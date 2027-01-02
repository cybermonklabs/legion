#!/bin/bash
# usage: zz_heads.sh <run regexp> <package> <sha...>   one test at several heads
re=$1 pkg=$2; shift 2
for s in "$@"; do
  git fetch -q --depth 1 https://github.com/cybermonklabs/legion $s
  rm -rf /tmp/w; git worktree prune; git worktree add -q -f /tmp/w $s || continue
  go -C /tmp/w/packages/envoy test -tags testhooks -timeout 400s $pkg -run "$re" > /tmp/h.out 2>&1
  echo "== $s: exit $?"; grep -E '^(ok|FAIL)|^\s*--- FAIL|_test\.go:[0-9]+: ' /tmp/h.out | grep -v storetest | cut -c1-330 | head -14
done

#!/usr/bin/env bash
# people-inboxes-frozen.sh REV: the test of the hub's frozen default render on this tree and on REV without this change, with the words of the first line that differs
set -uo pipefail
one() {
  printf 'FROZEN_AT %s\n' "$1"
  go -C packages/envoy/infra test -tags testhooks -count=1 -v -run '^TestTheDefaultRenderIsMainsButTheBarrierDenyAndDispatchsControlReads$' ./core > /tmp/frozen.log 2>&1; printf 'FROZEN_EXIT %d\n' $?
  grep -E '^\s*--- |^ok|^FAIL|_test\.go' /tmp/frozen.log | cut -c1-300
  python3 - <<'P'
import ast, difflib, re
s = open('/tmp/frozen.log').read()
w, g = re.search(r'  golden:   (".*")\n', s), re.search(r'  rendered: (".*")\n', s)
if w and g:
    words = lambda t: re.findall(r'"[^"]*"|[^"]+', ast.literal_eval(t))
    for l in difflib.unified_diff(words(w[1]), words(g[1]), 'golden', 'rendered', n=2, lineterm=''): print('FROZEN_DIFF', l)
P
}
one tree
git fetch -q --depth 1 origin "$1" 2>/dev/null; git checkout -q -f "$1" && one "$1"

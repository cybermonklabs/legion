#!/usr/bin/env bash
# heap.sh <dir of this pack>: each open document's heap against its charge, for production's largest with their histories and for main's own shapes, and then the same with half the charge, which must fail.
set -uo pipefail
here=$1 D=packages/envoy/internal/dispatch/docs; mkdir -p /work/out
echo "HEAD $(git rev-parse HEAD)"
export T4_STATES=$(mktemp -d); tar -xzf "$RT_INPUTS/states" -C "$T4_STATES" || exit 5
cp "$here/zz_t4_real_heap_test.go" $D/
run() { # <label>
  local rc=0 began=$SECONDS
  (cd packages/envoy && go test $(scripts/nats-server-stamp.sh) -tags testhooks -count=1 -v -timeout 50m -run '^(TestT4TheChargeOfProductionsLargestCoversItsHeap|TestTheCharge[A-Za-z]*|TestDocumentsThatOpenTogetherStayWithinTheLimit|TestTheLimitClosesNoDocumentInUse|TestAFullLimitRefusesOnlyAPageThatOpensAnotherDocument|TestADocumentClosedForTheLimitHasItsEditsAtTheNextOpen)$' ./internal/dispatch/docs) >"/work/out/$1.log" 2>&1 || rc=1
  echo "RESULT $1 | exit $rc | passed $(grep -cE '^--- PASS' "/work/out/$1.log"), failed $(grep -cE '^--- FAIL' "/work/out/$1.log"), skipped $(grep -cE '^\s*--- SKIP' "/work/out/$1.log") | $((SECONDS - began)) s"
  grep -hoE 'CHARGE\|TestT4.*' "/work/out/$1.log"
  grep -hE '^\s*--- (FAIL|PASS)|^panic|build failed|^#|want at least' "/work/out/$1.log" | cut -c1-260
  return $rc
}
run whole; whole=$?
python3 -I - $D/roomlimit.go <<'P' || exit 7
import sys
p = sys.argv[1]; s = open(p).read()
for old, new in (("return roomCharge(stored.bytes) + stored.clients*roomHeapPerClient", "return (roomCharge(stored.bytes) + stored.clients*roomHeapPerClient) / 2"),
                 ("return roomHeapFixed + doc.HeldBytes() + doc.CutBytes() + stored*roomHeapPerShownByte + clients*roomHeapPerClient", "return (roomHeapFixed + doc.HeldBytes() + doc.CutBytes() + stored*roomHeapPerShownByte + clients*roomHeapPerClient) / 2")):
    assert s.count(old) == 1, old
    s = s.replace(old, new)
open(p, "w").write(s)
P
git diff -- $D/roomlimit.go | grep '^[-+]'
run half; half=$?
echo "PARTS whole=$whole half=$half (half the charge is the control and must fail)"
[[ $whole == 0 && $half != 0 ]]

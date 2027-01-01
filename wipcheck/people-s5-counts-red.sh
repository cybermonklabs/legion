#!/usr/bin/env bash
# people-s5-counts-red.sh: the test of a cut call that is returning, with its repair and with the count lowered as the call leaves the watch, as before; the source is put back after
set -uo pipefail; cd packages/envoy/internal/cipher/proxy || exit 1
run() { go test -tags testhooks -count=1 -timeout 2m -run 'TestACutCallThatIsReturningHoldsNoConnectionOpen|TestACommandThatReadsNothingHoldsNoCutConnectionOpen|TestASharedConnectionOutlivesTheGrantItDoesNotBelongTo' -v . 2>&1 | grep -E '^\s*--- |_test.go:[0-9]+:|^(ok|FAIL|panic)|carried.go|bound.go' | cut -c1-300 | head -30; }
echo S5_WITH; run; cp carried.go /tmp/carried.keep
python3 -I - <<'X'
p = "carried.go"; s = open(p).read()
a = "\tif call != nil && call.why != nil {\n\t\tconn.ended--\n\t}\n"; assert s.count(a) == 1; s = s.replace(a, "")
b = "\tcall.left = true\n\tcall.lost.Stop()\n"; assert s.count(b) == 1
open(p, "w").write(s.replace(b, b + "\tif call.info.cut != nil && call.why != nil {\n\t\tcall.info.cut.ended--\n\t}\n"))
X
echo S5_WITHOUT; run; cp /tmp/carried.keep carried.go

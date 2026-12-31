#!/usr/bin/env bash
# people-replies-five.sh: the five tests whose refused address moved under the reply prefix, without a fault and with one fault for each kind of thing they guard
set -uo pipefail
cd packages/envoy
run() { # NAME TEST...
  name=$1; shift
  go test -tags testhooks -count=1 -v -timeout 100s -run "^($(printf '%s\n' "$@" | paste -sd'|'))\$" ./cmd/listener > /tmp/five.log 2>&1; a=$?
  echo "FIVE $name exit $a"
  grep -E '^(--- |FAIL|panic|#)|^    --- |\.go:[0-9]+:[0-9]+:' /tmp/five.log | cut -c1-200
  [ $a = 0 ] || grep -E '^ +[a-z_]+_test\.go:[0-9]+: ' /tmp/five.log | grep -v ' log:$' | cut -c1-420 | sed 's/^ */WHY: /' | head -8
}
fault() { # NAME FILE OLD NEW
  python3 -I - "$2" "$3" "$4" <<'X' || exit 1
import sys
p,a,b=sys.argv[1:]
a,b=a.encode().decode('unicode_escape'),b.encode().decode('unicode_escape')
s=open(p).read(); assert s.count(a)==1,(p,s.count(a)); open(p,'w').write(s.replace(a,b))
X
  cp "$2" "/tmp/fault.go"
}
one=TestOneDurableTakeoverFailureAlarmsOnceAtEachBound two=TestAnUnboundReceivableReadMakesARetryWaitForANewOldBuildBinding
three=TestARefusedDurableSubscriptionIsNotActive four=TestARefusedResubscriptionKeepsTheLeaseUntilTheGrantReturns five=TestARefusedDurableReadAfterReplacementKeepsTheLeaseUntilTheGrantReturns
run none $one $two $three $four $five
cp cmd/listener/receive_alarm.go /tmp/a.go; cp cmd/listener/receive.go /tmp/r.go
fault x cmd/listener/receive_alarm.go '\trefused := grantRefused(err)\n' '\trefused := grantRefused(err) && false\n'; run refusal-taken-for-any-failure $three $four $five; cp /tmp/a.go cmd/listener/receive_alarm.go
fault x cmd/listener/receive_alarm.go '\tr.mu.Unlock()\n\tif alarm {\n\t\tr.alarm(err.Error(), waited)\n' '\tr.mu.Unlock()\n\tif alarm || true {\n\t\tr.alarm(err.Error(), waited)\n'; run alarm-at-each-try $one; cp /tmp/a.go cmd/listener/receive_alarm.go
fault x cmd/listener/receive.go '\t\t\t\t}\n\t\t\t}\n\t\t}\n\t\tif !info.PushBound {\n\t\t\tbeside = false\n\t\t\tif l != nil {\n\t\t\t\tl.SetStaleBinding(status.Term, false)\n\t\t\t}\n\t\t}\n\t\tif info.PushBound && !beside {\n\t\t\tcontinue\n' '\t\t\t\t}\n\t\t\t}\n\t\t}\n\t\tif info.PushBound && !beside {\n\t\t\tcontinue\n'; run unbound-second-read-keeps-the-permission $two; cp /tmp/r.go cmd/listener/receive.go
echo FIVE-DONE

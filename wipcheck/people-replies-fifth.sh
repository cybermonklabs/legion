#!/usr/bin/env bash
# people-replies-fifth.sh: the test of a refused durable read, without a fault and with a refusal counted as a lost receive connection
cd packages/envoy; t=TestARefusedDurableReadAfterReplacementKeepsTheLeaseUntilTheGrantReturns
run() { go test -tags testhooks -count=1 -v -timeout 100s -run "^$t\$" ./cmd/listener > /tmp/f.log 2>&1; echo "FIFTH $1 exit $?"; grep -E '^(--- |panic|#)|^ +[a-z_]+_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+:' /tmp/f.log | grep -v ' log:$' | cut -c1-300 | head -6; }
run none
python3 -I - <<'X'
p='cmd/listener/receive.go'; s=open(p).read()
a='''		r.mu.Lock()
		if r.term == t {
			r.subscribed.Store(&termSubscription{conn: conn})
		}
		r.mu.Unlock()
		wait := refused.take()
'''
assert s.count(a)==1; open(p,'w').write(s.replace(a,'		wait := refused.take()\n'))
X
run refusal-counted-as-a-lost-connection
echo FIFTH-DONE

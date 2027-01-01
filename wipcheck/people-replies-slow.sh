#!/usr/bin/env bash
# people-replies-slow.sh: what the address test of the listener waits for, by time
python3 - <<'X'
p='packages/envoy/internal/testnats/consumer_creates.go'
s=open(p).read()
a='		return strings.Join(unheard, "; "), len(unheard) == 0\n'; assert s.count(a)==1
s=s.replace(a,'		if now := strings.Join(unheard, "; "); now != slowLast[c.stream+t.Name()] {\n			slowLast[c.stream+t.Name()] = now\n			t.Logf("SLOW %s %s unheard: %q", time.Now().Format("15:04:05.000"), c.stream, now)\n		}\n'+a)
b='unheard = append(unheard, fmt.Sprintf("%s sends to %s: bound %t, %d messages to send", info.Name, info.Config.DeliverSubject, info.PushBound, info.NumPending))'
assert s.count(b)==1
s=s.replace(b,'unheard = append(unheard, fmt.Sprintf("%s sends to %s: bound %t, %d messages to send, delivered %d, inactive after %s, headers %t, filter %s %v", info.Name, info.Config.DeliverSubject, info.PushBound, info.NumPending, info.Delivered.Consumer, info.Config.InactiveThreshold, info.Config.HeadersOnly, info.Config.FilterSubject, info.Config.FilterSubjects))')
s+='\nvar slowLast = map[string]string{}\n'
if '\t"time"\n' not in s: s=s.replace('import (\n','import (\n	"time"\n',1)
open(p,'w').write(s)
p='packages/envoy/cmd/listener/store_replies_test.go'
s=open(p).read()
a='					return "waiting for " + strings.Join(waiting, ", "), len(waiting) == 0\n'; assert s.count(a)==1
s=s.replace(a,'					if now := strings.Join(waiting, ", "); now != slowMade {\n						slowMade = now\n						t.Logf("SLOW %s not made: %s", time.Now().Format("15:04:05.000"), now)\n					}\n'+a)
a='				readers := pushReaders()\n'; assert s.count(a)==1
s=s.replace(a,'				slowMade := "start"\n'+a)
a='				subject := contracts.LegacyAgentSubject("ses_replies_told")\n'; assert s.count(a)==1
s=s.replace(a,'				t.Logf("SLOW %s all made", time.Now().Format("15:04:05.000"))\n'+a)
open(p,'w').write(s)
X
cd packages/envoy && go test -v -tags testhooks -count=1 -timeout 6m -run '^TestEveryDeliveryAddressOfAListenerNamesTheAccountOfItsStore$/^with-githubs-webhook$/^on-a-hub-without-accounts$' ./cmd/listener > /tmp/slow.log 2>&1; a=$?
grep -E 'SLOW|^ *--- |^(ok|FAIL|panic)|^#|\.go:[0-9]+:[0-9]+:' /tmp/slow.log | cut -c1-1200
exit $a

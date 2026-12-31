#!/usr/bin/env bash
# people-replies-merge.sh: what Dispatch says of its merge-state watch in the address test
python3 - <<'X'
p='packages/envoy/cmd/dispatch/store_replies_test.go'
s=open(p).read()
a='			startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{'; assert s.count(a)==1
s=s.replace(a,'			process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{')
b='			}).waitHealthy(t)\n'; assert s.count(b)==1
s=s.replace(b,'''			})
			process.waitHealthy(t)
			t.Cleanup(func() {
				for _, line := range strings.Split(process.Output.String(), "\\n") {
					if strings.Contains(line, "erge") || strings.Contains(line, "watch") || strings.Contains(line, "ERROR") || strings.Contains(line, "WARN") {
						t.Logf("SAID %s", line)
					}
				}
			})
''')
open(p,'w').write(s)
X
cd packages/envoy && go test -v -tags testhooks -count=1 -timeout 100s -run '^TestEveryDeliveryAddressOfADispatchProcessNamesTheAccountOfItsStore$/^on-a-hub-without-accounts$' ./cmd/dispatch > /tmp/merge.log 2>&1; a=$?
grep -E 'SAID|gave up|^ *--- |^(ok|FAIL|panic)|^#|\.go:[0-9]+:[0-9]+:' /tmp/merge.log | cut -c1-500 | head -80
exit $a

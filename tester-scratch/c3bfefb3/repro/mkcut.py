"""mkcut.py <dir>: from the head's mid-scan withdrawal test, a case that also makes the refused connection connect again; and the pause drive with a holder that has no ENVOY_MACHINE_ID."""
import re,sys
n=sys.argv[1]
s=open(n+'/clone2/packages/envoy/cmd/dispatch/outbox_connection_live_test.go').read()
name='TestAGrantWithdrawnMidScanStopsTheScanUntilTheReplyPathConnectsAgain'
f=re.search(rf'^func {name}\(.*?^}}\n',s,re.M|re.S)[0]
def r(a,b):
    global f
    assert f.count(a)==1,(f.count(a),a[:70]); f=f.replace(a,b)
r(name,'TestTesterAGrantWithdrawnMidScanThenAReconnectSendsNothingMore')
r('"outbox-withdrawn-mid-scan", "withdrawn-host"','"outbox-withdrawn-then-cut", "withdrawn-cut-host"')
r('"withdrawn-holder"\n','"withdrawn-cut-holder"\n'); r('"withdrawn-mid-scan-marker"','"withdrawn-then-cut-marker"')
i=f.index('	for _, held := range firstAnswers {\n		held.Release()'); j=f.index('	if sent := later.Count(); sent != 0 {')
f=f[:i]+'''	proxy.Cut()
	awaitReplyPath(t, path, "the refused connection lost", func(status bus.ReplyPathStatus, _ bool) bool { return !status.Up })
	proxy.Restore()
	awaitReplyPath(t, path, "the inbox refused again on the next connection", func(status bus.ReplyPathStatus, fence bool) bool {
		return status.Up && status.State == bus.ReplyRefused && !fence
	})
	if again := newestOutboxConnection(t, server); again == refusedLife {
		t.Fatalf("setup: the outbox's connection %d did not connect again", again)
	}
	for _, held := range firstAnswers {
		held.Release()
	}
	for range 40 {
		code, health := healthOf(t, database, path)
		if code != http.StatusOK || health["ok"] != true || health["outbox_inbox_refused"] == nil {
			t.Fatalf("/healthz after the reconnect = %d %v, want 200, ok and the refusal named", code, health)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if left := unsentEvents(t, database); left != len(written) {
		t.Fatalf("%d events unsent while the inbox is refused, want all %d", left, len(written))
	}
'''+f[j:]
r('now == refusedLife','now <= refusedLife')
imp=re.search(r'^import \(.*?^\)\n',s,re.M|re.S)[0]; out=[]
for l in imp.splitlines()[1:-1]:
    m=re.match(r'\s*(?:(\w+) )?"([^"]+)"',l)
    if m and re.search(rf'\b{m[1] or m[2].split("/")[-1]}\.',f): out.append(l)
for x in ('"net/http"','"time"'):
    if not any(x in l for l in out): out.append('\t'+x)
open(n+'/repro/zz_tester_withdrawn_cut_test.go','w').write('package main\n\nimport (\n'+'\n'.join(out)+'\n)\n\n'+f)
s=open(n+'/drive-rule.sh').read(); a='ENVOY_MACHINE_ID="tester-$1"'; assert s.count(a)==1
open(n+'/drive-rule-novar.sh','w').write(s.replace(a,'ENVOY_MACHINE_ID="$(case $1 in two) ;; *) echo "tester-$1";; esac)"'))

#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
T=TestTheDaemonStopsItsTaskConfirmationBeforeClosingItsStore; W=$(mktemp -d); cd packages/daemon/internal/daemon
python3 - <<'P'
p='step_records_rig_test.go'; s=open(p).read(); a='\tc.alone = append(c.alone, prompt.DeliveryID)\n'; assert s.count(a)==1
open(p,'w').write(s.replace(a,a+'\tc.r.t.Logf("KPROMPT %s %s %.700q", time.Now().UTC().Format("15:04:05.000"), prompt.DeliveryID, prompt.Message)\n'))
p='tasks_attestation_test.go'; s=open(p).read(); i=s.index('func TestTheDaemonStopsItsTaskConfirmationBeforeClosingItsStore'); a='\tarchitect := r.token(claim.RoleArchitect)\n'; j=s.index(a,i)
open(p,'w').write(s[:j]+a+'\tdefer func() { t.Logf("KLOG\\n%s\\nKLOGEND", r.logs.String()) }()\n'+s[j+len(a):])
P
go test -c -o $W/t . || exit 9; echo "== built"
P=0; F=0
for n in 1 2 3 4 5 6 7 8; do timeout 300 $W/t -test.run "^$T\$" -test.timeout 290s -test.v > $W/o.$n 2>&1; r=$?; echo "KTRY $n exit $r $(grep -aoE 'took [0-9]+ tasks to work alone' $W/o.$n | head -1)"
 if [ $r = 0 ]; then P=$((P+1)); k=$P; else F=$((F+1)); k=$F; fi
 [ $k -le 2 ] && { echo "== klog $n exit $r"; grep -aE 'KPROMPT' $W/o.$n | cut -c1-900; sed -n '/KLOG$/,/KLOGEND/p' $W/o.$n | grep -a '"msg"' | cut -c1-520 | head -170; echo "== klog end"; }
 [ $P -ge 2 ] && [ $F -ge 1 ] && break; done
echo "== end"

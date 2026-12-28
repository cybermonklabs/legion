#!/usr/bin/env bash
# standby.sh [fixed]: the standby test at the clone's head; with "fixed", on a copy of lease.go in which the standby itself
# takes the change channel before it reads Connected, and the watcher wakes the holder alone.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); F=$N/clone/packages/envoy; O=$F/internal/dispatch/outbox; cd $F; git rev-parse --short=8 HEAD
export GOWORK=off GOFLAGS=-p=2 GOMEMLIMIT=2GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
python3 - "$1" $N $O <<'PY'
import sys,json
mode,n,o=sys.argv[1:4]; rep={o+'/zz_tester_standby_test.go':n+'/repro/zz_tester_standby_test.go'}
if mode=='fixed':
    s=open(o+'/lease.go').read()
    def r(a,b,where=0):
        global s
        i=s.index(a,where); s=s[:i]+b+s[i+len(a):]
    i=s.index('func (o *Outbox) wakeOnConnectionChange'); r('\t\t\to.signalStandby()\n','',i)
    i=s.index('func (o *Outbox) standby(')
    r('\t\tvar lapse clock.Timer\n','\t\tvar changed <-chan struct{}\n\t\tif o.deps.Publisher != nil {\n\t\t\tchanged = o.deps.Publisher.ConnectionChanged()\n\t\t}\n\t\tvar lapse clock.Timer\n',i)
    r('\t\tcase <-o.standbyWake:\n','\t\tcase <-o.standbyWake:\n\t\tcase <-changed:\n',i)
    open(n+'/repro/lease_fixed.go','w').write(s); rep[o+'/lease.go']=n+'/repro/lease_fixed.go'
json.dump({'Replace':rep},open(n+'/repro/standby.json','w'))
PY
go test -count=${COUNT:-1} -v -timeout 200s -overlay=$N/repro/standby.json -run '^TestAStandbyWhoseConnectionConfirmsBetweenTheWatchersReadsTakesTheHold$' ./internal/dispatch/outbox/ 2>&1 | grep -E 'zz_tester|^(ok|FAIL|---)|\.go:[0-9]+:[0-9]+' | grep -v 'cloned from' | cut -c1-330

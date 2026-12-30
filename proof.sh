#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
T=TestTheDaemonStopsItsTaskConfirmationBeforeClosingItsStore; W=$(mktemp -d); cd packages/daemon/internal/daemon
cp owner_steps_rig_test.go $W/new.go; cp boot_relaunch.go $W/keep.go; cp workflow_supervision.go $W/keepw.go
python3 - <<'P'
p='owner_steps_rig_test.go'; s=open(p).read(); b="\t\tState: supervise.StateQueued,\n"; assert s.count(b)==1
open('/tmp/old_rig.go','w').write(s.replace(b,'\t\tGeneration: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),\n'))
P
force() { python3 - <<'P'
import re
p='boot_relaunch.go'; s=open(p).read()
m=re.search(r'func \(s \*supervision\) releaseUnfinishedClaim\([^\n]*\{\n',s); assert m
s=s[:m.end()]+'\ttime.Sleep(700 * time.Millisecond)\n'+s[m.end():]
if '\t"time"\n' not in s: s=s.replace('import (\n','import (\n\t"time"\n',1)
open(p,'w').write(s)
P
}
go vet . ; echo "vet $?"
go test -c -o $W/fix . || exit 9
python3 - <<'P'
p='workflow_supervision.go'; s=open(p).read(); a='context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), readyReleaseTimeout)\n\tdefer cancel()\n\tfact := intake.TaskConfirmed{'
assert s.count(a)==1; open(p,'w').write(s.replace(a,a.replace('pg.Worker(ctx,','pg.Worker(context.WithoutCancel(ctx),')))
P
go test -c -o $W/fix-planted . || exit 9; cp $W/keepw.go workflow_supervision.go
force; go test -c -o $W/fix-forced . || exit 9; cp /tmp/old_rig.go owner_steps_rig_test.go; go test -c -o $W/base-forced . || exit 9; cp $W/keep.go boot_relaunch.go; go test -c -o $W/base . || exit 9; cp $W/new.go owner_steps_rig_test.go; echo "== built"
one() { timeout 420 $W/$1 -test.run "^$2\$" -test.timeout 400s -test.v > $W/o.$1.$2.$3 2>&1; r=$?; echo "RF $1 $2 try $3 exit $r $(grep -aoE 'took [0-9]+ tasks to work alone' $W/o.$1.$2.$3 | head -1)"; [ $r = 0 ] || grep -aE '^\s+[a-z_]+_test\.go:[0-9]+: ' $W/o.$1.$2.$3 | grep -avE 'answered|the prompts|daemon.s log|rig saw' | head -3 | cut -c1-330 | sed "s/^/   WHY $1 /"; }
export -f one; export W T
echo "== forced"; for b in base-forced fix-forced; do for n in 1 2 3; do echo "$b $T $n"; done; done | xargs -P 3 -L1 bash -c 'one $0 $1 $2'
echo "== planted: the daemon does not cancel the held confirmation"; for n in 1 2 3; do echo "fix-planted $T $n"; done | xargs -P 3 -L1 bash -c 'one $0 $1 $2'
echo "== free, repaired"; for n in $(seq 12); do echo "fix $T $n"; done | xargs -P 4 -L1 bash -c 'one $0 $1 $2'
echo "== the rig's other tests"; L=$(grep -lE 'seededOwnerStepsRig\(|newOwnerStepsRig[A-Za-z]*\(|newTypedPlanRig\(|newTasksRig[A-Za-z]*\(' *_test.go | xargs grep -hoE '^func (Test[A-Za-z0-9_]+)' | sed 's/func //' | grep -v "^$T$" | sort -u); echo "$L" | wc -l
for t in $L; do for b in base fix; do echo "$b $t 1"; done; done | xargs -P 3 -L1 bash -c 'one $0 $1 $2'
echo "== end"

# Writes the run scripts for one head: python3 -I make-scripts.py <newest release's commit> <output dir>
import tarfile,io,base64,sys,os
t4='/legion/scratch/tmp/t4/'; k=t4+'kit/'; newest,out=sys.argv[1],sys.argv[2]; os.makedirs(out,exist_ok=True)
floor=sys.argv[3] if len(sys.argv)>3 else '9e0815693078eba7e6fe1b0866ff832db26866f0'
buf=io.BytesIO()
with tarfile.open(fileobj=buf,mode='w:gz',compresslevel=9) as t:
    for a,b in (('f0.go','driver/main.go'),('setup_approval.go','setup_approval'),('setup_rules.go','setup_rules'),*((n,n) for n in ('two_builds_proof_test.go','attacks_test.go','more_attacks_test.go','copy_test.go','frozen_test.go','held_test.go','gaps_test.go'))): t.add(k+a,b)
packed=base64.b64encode(buf.getvalue()).decode()
head=r'''set -uo pipefail
root=$PWD
export GOWORK=off
O=/work/tmp/older; mkdir -p $O/kit
OLDERS='newest:@NEWEST@ floor:@FLOOR@'
echo @PACKED@ | base64 -d | tar -xz -C $O/kit || exit 70
pkg=packages/envoy/internal/dispatch/mergewindow
cp $O/kit/*_test.go $pkg/
echo "HEAD $(git rev-parse HEAD)"
build() { # name tree
  d=$2/$pkg/journaldriver; mkdir -p $d && cp $O/kit/driver/main.go $d/main.go
  if grep -rqE 'func \(a \*Attributor\) WithApprovalCheck\(' $2/packages/envoy/internal/dispatch/delivery; then s=setup_approval; else s=setup_rules; fi
  cp $O/kit/$s $d/setup.go
  (cd $2/packages/envoy && go build -tags testhooks -o $O/driver-$1 ./internal/dispatch/mergewindow/journaldriver) && echo "BUILT $1 $s" || { echo "NOT BUILT $1 $s"; exit 71; }
}
for v in $OLDERS; do
  n=${v%%:*} sha=${v#*:}
  git fetch --quiet --depth 1 --no-tags https://github.com/cybermonklabs/legion.git $sha || git cat-file -e $sha || exit 70
  mkdir -p $O/$n && git archive $sha packages/contracts packages/envoy | tar -x -C $O/$n || exit 70
  echo "older $n $sha"; build $n $O/$n
done
build head $root
late=$(ls packages/envoy/internal/dispatch/store/migrations | sed -n 's/^\([0-9]\{14\}\)_.*/\1/p' | awk '$1>20270101063133' | sort -u | wc -l)
echo "MIGRATIONS ABOVE THE CHANGE'S $late"
if [ "$late" -gt 0 ]; then export PROOF_ARRIVES_LATE=1; fi
cd packages/envoy
go vet -tags testhooks ./internal/dispatch/mergewindow/ 2>&1 | head -20
go test -tags testhooks -c -o $O/proof.test ./internal/dispatch/mergewindow/ || exit 72
cd internal/dispatch/mergewindow
export PROOF_HEAD=$O/driver-head
run() { # older variant tests
  echo "=== CASE older=$1 beside=[${PROOF_BESIDE:-}] variant=[$2] $3"
  PROOF_OLDER=$O/driver-$1 PROOF_VARIANT="$2" $O/proof.test -test.v -test.timeout 15m -test.run "$3" 2>&1 | grep -v -E '^=== |level=(INFO|WARN)|(INFO|WARN) dispatch|storetest: |testdb: '
}
rc=0
must() { run "$@" || { rc=1; echo "FAILED $*"; }; }
control() { if run "$@"; then rc=1; echo "CONTROL PASSED $*"; else echo "CONTROL FAILED AS IT MUST $*"; fi; }
N=$O/driver-newest
'''.replace('@NEWEST@',newest).replace('@FLOOR@',floor).replace('@PACKED@',packed)
oldhead=r'''
# A head whose merge bot frees its reservation in the old table.
W=packages/envoy/internal/dispatch/mergebot/mergebotgithub/land_writes.go
mkdir -p $O/olddelete && (cd $root && tar -c packages/contracts packages/envoy --exclude='*_test.go') | tar -x -C $O/olddelete
sed -i 's/delete from check_run_post_attempts where id=\$1/delete from merge_window_post_attempts where id=$1/' $O/olddelete/$W
grep -n 'delete from' $O/olddelete/$W
cmp -s $root/$W $O/olddelete/$W && { echo "THE OLD DELETE WAS NOT PUT BACK"; exit 73; }
build olddelete $O/olddelete
PROOF_HEAD=$O/driver-olddelete control newest "" '^TestCancelledWritesSpendNoBudget$/^the_head_cancels$'
'''
parts={
'proof-newest':'''
must newest "" '^TestProof'
must newest "" '^TestMore'
must newest "" '^TestAttackFaults'
control newest "the mirrored row has the plain installation" '^TestMoreTheOlderBuildCounts'
control newest "the older build's observation and hold times are not mirrored" '^TestAttackFaults'
control newest "the old rows are deleted in place of moved" '^TestProofTwoBuildsKeepOneRun$'
control newest "the moved rows are numbered again" '^TestProofTwoBuildsKeepOneRun$'
control newest "no trigger keeps the journals equal" '^TestProof(TwoBuildsKeepOneRun|BothBuildsShareOneMinute|EachBuildCountsEachWriteOnce)$'
control newest "the copy has the plain installation" '^TestProofEachBuildCountsEachWriteOnce$'
''',
'proof-floor':'''
export PROOF_BESIDE=$N
must floor "" '^TestProof'
must floor "" '^TestMore(Conclusions|EachBuild|TheOlder)'
must floor "" '^TestAttackFaults'
must floor "" '^TestCopy'
export PROOF_BLIND=1
control floor "" '^TestMoreTheOlderBuildStartsAlone$'
unset PROOF_BLIND
must floor "" '^TestCancelled'
must floor "" '^TestAttack(BothBuildsShareOneHour|TheMigrationAtProductionsSize)$'
must floor "" '^TestRace'
''',
'copy-cancel':'''
must newest "" '^TestCopy'
control newest "the copy takes no lock and compares nothing" '^TestCopyMeetsAWrite'
control newest "no trigger keeps the journals equal" '^TestCopyTheQueue'
must newest "" '^TestCancelled'
must floor "" '^TestCancelled'
control newest "a cancellation is not mirrored" '^TestCancelledWritesSpendNoBudget$/^the_older_build_cancels$'
'''+oldhead,
'frozen':'''
must newest "" '^TestFrozen'
must newest "" '^TestDown'
control newest "the lock does not end an idle transaction" '^TestFrozenProcessHoldsUpNoOtherWrite$/^the_(older_build|head)_freezes_while_it_reserves_a_write$'
export PROOF_BESIDE=$N
must floor "" '^TestFrozen'
must floor "" '^TestDown'
''',
'frozen-red':'''
must newest "" '^TestFrozen'
must newest "" '^TestDown'
must newest "" '^TestCopyAtEveryMomentOfAPass$'
''',
'held-red':'''
control newest "" '^TestHeldStallPostsOnce$'
must newest "the lock does not end an idle transaction" '^TestHeldStallPostsOnce$'
control newest "" '^TestHeldAppIDIsKept$'
run newest "" '^TestHeldLateReceipt$'; echo "RECEIPT EXIT $?"
''',
'held':'''
must newest "" '^TestHeld'
must floor "" '^TestHeld'
control newest "the lock ends every idle transaction after a second" '^TestHeldStallPostsOnce$'
control newest "no write takes the lock" '^TestHeldRecoveryMeetsTheReceipt$'
''',
'app':'''
must newest "" '^TestHeldAppIDIsKept$'
must floor "" '^TestHeldAppIDIsKept$'
PROOF_HEAD=$O/driver-red control newest "" '^TestHeldAppIDIsKept$'
''',
'gaps':'''
must newest "" '^TestGap'
must floor "" '^TestGap'
control newest "check_run_verdicts refuses action_required" '^TestGapNotJudged$'
control newest "no trigger keeps the journals equal" '^TestGapNotJudged$'
control newest "no trigger keeps the journals equal" '^TestMoreTheOlderBuildStartsAlone$'
control floor "no trigger keeps the journals equal" '^TestMoreTheOlderBuildStartsAlone$'
must newest "" '^TestRace'
must newest "" '^TestAttackTwoProcesses'
export PROOF_BESIDE=$N
must floor "" '^TestAttackTwoProcesses'
''',
'production':'''
for v in newest floor; do
  must $v "" '^TestHeld'
  must $v "" '^TestProof'
  must $v "" '^TestAttackFaults'
  must $v "" '^TestMore(Conclusions|EachBuild|TheOlder)'
  must $v "" '^TestCopyMeetsAWrite'
  must $v "" '^TestCancelled'
  must $v "" '^TestGap'
  control $v "no trigger keeps the journals equal" '^TestMoreTheOlderBuildStartsAlone$'
done
''',
'lock':'''
must newest "" '^TestMoreTheLockPreventsDeadlocks$'
''',
'size-floor':'''
export PROOF_BESIDE=$N
must floor "" '^TestAttack(BothBuildsShareOneHour|TheMigrationAtProductionsSize)$'
''',
'size':'''
must newest "" '^TestAttack(BothBuildsShareOneHour|TheMigrationAtProductionsSize)$'
export PROOF_BESIDE=$N
must floor "" '^TestAttack(BothBuildsShareOneHour|TheMigrationAtProductionsSize)$'
''',
'trial':'''
must newest "" '^TestCopy'
must newest "" '^TestCancelled'
must floor "" '^TestCancelled'
control newest "a cancellation is not mirrored" '^TestCancelledWritesSpendNoBudget$/^the_older_build_cancels$'
''',
'early':'''
unset PROOF_ARRIVES_LATE
must newest "" '^TestCancelled'
must floor "" '^TestCancelled'
control newest "a cancellation is not mirrored" '^TestCancelledWritesSpendNoBudget$/^the_older_build_cancels$'
must newest "" '^TestCopyMeetsAWriteOfTheOlderBuild$/^cancels'
''',
}
sep="\nunset PROOF_BESIDE PROOF_BLIND\necho '=== PART %s'\n"
for name,names in (('set-a',('held','frozen','copy-cancel','size')),('set-b',('proof-newest','proof-floor')),('set-all',('held','frozen','copy-cancel','size','proof-newest','proof-floor'))):
    parts[name]=''.join(sep%n+parts[n] for n in names)
for n,b in parts.items():
    s=(head.replace("floor:"+floor+"'","floor:"+floor+" red:ed48b3d291cd446442bca16518c937e836cdbf44'") if n=='app' else head)+b+'exit $rc\n'; open(f'{out}/{n}.sh','w').write(s); print(n,len(s))

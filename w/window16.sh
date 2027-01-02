set -uo pipefail
root=$PWD; export GOWORK=off; O=/work/tmp/older; mkdir -p $O
pkg=packages/envoy/internal/dispatch/mergewindow
for v in newest:1fa43df4aac76f2b7f6b3053e8e7335e5fea6238 production:750766b914174612a2bb9614979a54d2dca9f76d floor:328134a6d8647e883f0ed6560cbe0c73fed35528; do
  n=${v%%:*} sha=${v#*:}
  git fetch --quiet --depth 1 --no-tags https://github.com/cybermonklabs/legion.git $sha || git cat-file -e $sha || exit 70
  mkdir -p $O/$n && git archive $sha packages/contracts packages/envoy | tar -x -C $O/$n || exit 70
  mkdir -p $O/$n/$pkg/journaldriver && cp $root/$pkg/journaldriver/main.go $O/$n/$pkg/journaldriver/main.go
  grep -rqs 'func (.*) WithApprovalCheck(' $O/$n/packages/envoy/internal/dispatch/delivery || sed -i 's/\.WithApprovalCheck(mergewindow\.ApprovalCheck{})//' $O/$n/$pkg/journaldriver/main.go
  (cd $O/$n/packages/envoy && go build -tags testhooks -o $O/driver-$n ./internal/dispatch/mergewindow/journaldriver) && echo "BUILT $n $sha" || { echo "NOT BUILT $n"; exit 71; }
done
cd $root/packages/envoy
go test -tags testhooks -c -o $O/proof.test ./internal/dispatch/mergewindow/ || exit 72
cd internal/dispatch/mergewindow
rc=0
run() { echo "=== CASE older=$1 beside=[${PROOF_BESIDE:-}] variant=[$2] want=$3"; PROOF_OLDER=$O/driver-$1 PROOF_VARIANT="$2" $O/proof.test -test.v -test.count=1 -test.timeout 15m -test.run '^TestZZTester' > $O/out 2>&1; got=$?; grep -vE '^=== |level=(INFO|WARN)|(INFO|WARN) dispatch|storetest: |testdb: ' $O/out; if [ "$3" = pass ]; then [ $got = 0 ] || { rc=1; echo "WARNINGS OF THE FAILED CASE"; grep -aE 'level=(WARN|ERROR)|(WARN|ERROR) ' $O/out | sed -E 's/time=[^ ]+ //; s/[0-9a-f]{40}/SHA/g; s/^[0-9/]+ [0-9:.]+ //' | cut -c1-500 | sort | uniq -c | sort -rn | head -25; }; else [ $got != 0 ] || { echo "CONTROL PASSED"; rc=1; }; fi; echo "=== END exit $got"; }
run newest "" pass
PROOF_BESIDE=$O/driver-newest run production "" pass
PROOF_BESIDE=$O/driver-newest run floor "" pass
PROOF_BESIDE=$O/driver-newest run production "the old rows are deleted in place of moved" fail
exit $rc

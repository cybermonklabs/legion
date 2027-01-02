#!/bin/bash
# drop.sh <name>: compile the deletion test in the slim checkout, then run it beside a server of #22250
R=/legion/scratch/tmp/tester/runs; W=/legion/scratch/tmp/tester/wt; C=$(cat $R/refdrop); T=/legion/scratch/tmp/tester
[ -n "$NOVET" ] || { cd $W/packages/envoy && GOFLAGS=-p=2 GOMAXPROCS=2 timeout 1200 go vet -tags twobuild ./cmd/dispatch > $R/vetdrop.out 2>&1; }; v=$?
echo "vet at the scratch commit ended $v $(date -u +%T)"; tail -12 $R/vetdrop.out | cut -c1-250; [ $v = 0 ] || exit 1
/opt/legion-remote-test/legion-remote-test.sh --ref $C --bazel //packages/envoy/cmd/dispatch:tester_fill_drop_test --two-builds-previous ec4ef1a3907c6eef423ca3d8f0ab50606622fbce --cpus 12 --mem 24Gi --test-disk 32Gi --deadline 5400 --out $R/$1.log > $R/$1.out 2>&1; s=$?
echo "$1 ended $(date -u +%T), status $s, commit $C"; U=$(grep -hoE 'gs://[^" ,]*artifacts.tar.gz' $R/$1.out | head -1); echo "$U"; L=$R/$1.log
if [ $s = 0 ]; then D=$(mktemp -d $T/artdrop.XXXX); timeout 200 gcloud storage cp $U $D/a.tgz 2>&1 | grep -i error; mkdir $D/x; tar -xzf $D/a.tgz -C $D/x --no-same-owner; L=$(find $D/x -name test.log | head -1); cp "$L" $R/$1.test.log; fi
grep -aE 'FAULT|RESULT|as it must|migrate says|old places|stopped with|holds the|bulk agreements|shows|error line|lines of the key fill|--- (PASS|FAIL)|panic:|undefined:|cannot use|^ERROR|cap [0-9]+ s' "$L" | sed -E 's/^ *twobuild_tester_fill_test.go:[0-9]+: //' | cut -c1-420 | head -60
tail -4 $R/$1.out | cut -c1-260

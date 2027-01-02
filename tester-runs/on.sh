#!/bin/bash
# on.sh <name> <target> <ref>
R=/legion/scratch/tmp/tester/runs
rm -f $R/$1.log* $R/$1.out
"/opt/legion-remote-test/legion-remote-test.sh" --ref $3 --bazel //packages/envoy/cmd/dispatch:tester_fill_$2_test --cpus 12 --mem 24Gi --test-disk 32Gi --deadline 5400 --out $R/$1.log > $R/$1.out 2>&1
s=$?
echo "$1 ended $(date -u +%T), status $s, commit $3"
grep -aE 'RUN [0-9ab]+|FAULT|refused,|filled, stale|--- (PASS|FAIL)|panic:|undefined:|cannot use|without keys|the fill at|the fill went|batches|control row|error lines|are as before|agreements holds|equals the newest|ended before' $R/$1.log | sed -E 's/^ *twobuild_tester_fill_test.go:[0-9]+: //' | cut -c1-330 | head -100

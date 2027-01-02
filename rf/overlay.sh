#!/usr/bin/env bash
# usage: overlay.sh   prints the argument that gives everyposition.sh the files as they stand here
D=/legion/scratch/tmp/fd-tester7/rf; w=$(mktemp -d "$D/../w/ov.XXXX"); cp $D/zz_tester_everyposition_test.go $w/everyposition.go.txt; cp $D/zz_tester_new.go.txt $w/new.go.txt; cp $D/zz_tester_old.go.txt $w/old.go.txt
echo "overlay=$(tar -C $w -cz everyposition.go.txt new.go.txt old.go.txt | base64 -w0)"; rm -r -- "$w"

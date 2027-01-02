#!/bin/bash
# run-fanout.sh <name> <commit>: an agent goes back while fan-out is stopped, filtered
cd /legion/scratch/tmp/t3/batch/runs; export LEGION_REMOTE_TEST_MIRROR=/legion/scratch/tmp/t3/mirror/legion.git
"$LEGION_REMOTE_TEST" --ref $2 --go packages/envoy ./nativeclient --tags natslive --run '^TestStopped(Fanout|Nothing)' --count 1 --timeout 2400s -v --out $1.log > $1.out 2>&1; echo "exit $?" >> $1.out
tail -n 3 $1.out | cut -c1-300; grep -nE "RESULT|RECORD|zz_[a-z_]*_test.go|^--- |^ok|^FAIL|panic" -A14 $1.log | grep -v "eyJ" | cut -c1-600 | head -260

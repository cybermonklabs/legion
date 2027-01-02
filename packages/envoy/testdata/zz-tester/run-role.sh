#!/bin/bash
# run-role.sh <name> <commit>: the role test on the cluster, filtered
cd /legion/scratch/tmp/t3/batch/runs; export LEGION_REMOTE_TEST_MIRROR=/legion/scratch/tmp/t3/mirror/legion.git
"$LEGION_REMOTE_TEST" --ref $2 --go packages/envoy ./internal/roleservice/server --run '^TestZARoleInAMove$' --count 1 --timeout 2400s -v --out $1.log > $1.out 2>&1; echo "exit $?" >> $1.out
tail -n 3 $1.out | cut -c1-300; grep -nE "RESULT|MOVE |zz_move_role_test.go|FATAL|ERROR|^--- |^ok|^FAIL|panic" $1.log | cut -c1-700 | head -170

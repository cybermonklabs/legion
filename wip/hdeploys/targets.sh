#!/bin/bash
# targets.sh <sha> <name> : the test targets of the API's test packages at a commit, as Bazel names them
export LEGION_REMOTE_TEST_MIRROR=/tmp/lrt-infra-10462/legion.git
D=/legion/scratch/tmp/i10462/f/hdeploys; cd /legion/scratch/tmp/i10462/gh || exit 1
"$LEGION_REMOTE_TEST" --ref $1 --class build-nosandbox-spot --cpus 4 --mem 12Gi --out $D/$2.log --artifacts /work/out/a \
  --sh "$(sed '/gazelle/d;/git /d;/cat \/work/d' ../tools/gazelle2.sh); bazel query 'tests(//packages/envoy/internal/dispatch/... + //packages/envoy/cmd/dispatch/... + //packages/envoy/dispatchops/... + //packages/envoy/checks/...)' > /work/out/a/targets.txt; echo \"query \$?\"; sed 's/^/TARGET /' /work/out/a/targets.txt" > $D/$2.sum 2>&1
echo "exit $?"; tr '\r' '\n' < $D/$2.log | grep -a '^TARGET ' | cut -c8- | sort -u > $D/$2.targets; wc -l $D/$2.targets

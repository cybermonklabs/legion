#!/bin/bash
# gen.sh <sha> <branch> <name> : Gazelle, then the vets and the documents of the commit, on the cluster
export LEGION_REMOTE_TEST_MIRROR=/tmp/lrt-infra-10462/legion.git
D=/legion/scratch/tmp/i10462/f/hdeploys
cd /legion/scratch/tmp/i10462/gh || exit 1
for i in $(seq 1 60); do [ "$(git ls-remote https://github.com/cybermonklabs/legion refs/heads/$2 | cut -c1-40)" = "$1" ] && break; sleep 15; done
"$LEGION_REMOTE_TEST" --ref $1 --class build-nosandbox-spot --cpus 8 --mem 24Gi --out $D/$3.log --artifacts /work/out/a \
  --sh "$(cat ../tools/gazelle2.sh; echo 'cd "$GITHUB_WORKSPACE"'; cat ../tools/compile.sh)" > $D/$3.sum 2>&1
echo "exit $?"; L=$D/$3.log
tr '\r' '\n' < $L | grep -aE '^(gazelle|openapi|openapi check|vet hooks|vet) [0-9]+$' | sort -u | tr '\n' ';'; echo
grep -aoE 'gs://[^ ]+artifacts.tar.gz[^ ]*' $L $D/$3.sum | sort -u | head -3
tr '\r' '\n' < $L | grep -aE '\.go:[0-9]+:[0-9]+:' | sort -u | cut -c1-220 | head -30

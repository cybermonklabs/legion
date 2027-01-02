#!/bin/bash
# regen.sh <subject> : writes the OpenAPI entries of the subject's head on the cluster, and prints the difference as a patch
export LEGION_REMOTE_TEST_MIRROR=/tmp/lrt-infra-10462/legion.git
D=/legion/scratch/tmp/i10462/x/hreads; cd /legion/scratch/tmp/i10462/gh || exit 1
"$LEGION_REMOTE_TEST" --ref $(cat $D/$1.head) --class build-nosandbox-spot --cpus 8 --mem 24Gi --out $D/regen-$1.log --sh 'cd packages/envoy; go run -tags testhooks ./cmd/dispatch openapi > /tmp/oa 2>&1; echo "EV openapi exit=$?"; sed -n 1,20p /tmp/oa | cut -c1-600 | sed "s/^/EV o /"; cd "$(git rev-parse --show-toplevel)"; git add -A -N .; git diff | sed "s/^/PATCH /"; echo "EV done"' > $D/regen-$1.sum 2>&1
echo "exit $?"; tr '\r' '\n' < $D/regen-$1.log | grep -a '^EV\|^PATCH' | cut -c1-300 | head -60

#!/bin/bash
# regenrun.sh <full sha> <name>: vet, write the OpenAPI files, and bring them back as <name>.patch
cd /legion/scratch/tmp/i10462/gh
export LEGION_REMOTE_TEST_MIRROR=/tmp/lrt-infra-10462/legion.git
O=../f/events/$2
"$LEGION_REMOTE_TEST" --ref $1 --out /legion/scratch/tmp/i10462/f/events/$2.log --class build-nosandbox-spot --cpus 16 --cpu-request 8 --mem 32Gi --sh "$(cat ../f/events/regen.sh)" > $O.sum 2>&1
echo "exit $?"
grep -ahoE 'EV (head [0-9a-f]|vet \[|\||openapi|o |f |done).*' $O.log | cut -c1-900 | awk '!s[$0]++' | sed -n 1,150p
grep -ahoE '^PATCH [A-Za-z0-9+/=]+$' $O.log | sed 's/^PATCH //' | base64 -d 2>/dev/null | gunzip > $O.patch 2>/dev/null; ls -la $O.patch

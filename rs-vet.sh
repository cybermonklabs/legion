#!/bin/bash
LOCK=/legion/scratch/tmp/impl8633s.xL862g/build.lock
cd /legion/scratch/tmp/ws-rs || exit 2
for p in "$@"; do
  echo "### vet $p"
  flock -o -w 3600 "$LOCK" go -C packages/envoy vet -tags natslive "./$p/" 2>&1 | tail -30
  echo "exit ${PIPESTATUS[0]}"
done
echo "### done"

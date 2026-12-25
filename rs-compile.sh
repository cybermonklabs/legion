#!/bin/bash
LOCK=/legion/scratch/tmp/impl8633s.xL862g/build.lock
cd /legion/scratch/tmp/ws-rs/packages/contracts || exit 2
echo "### gen:go"
flock -o -w 3600 "$LOCK" bun run gen:go 2>&1 | tail -5
echo "exit ${PIPESTATUS[0]}"
cd /legion/scratch/tmp/ws-rs || exit 2
for p in listenerwire internal/fanout/protocol internal/fanout/store internal/fanout/scan internal/fanout/fanouttest; do
  echo "### vet $p"
  flock -o -w 3600 "$LOCK" go -C packages/envoy vet -tags natslive "./$p/" 2>&1 | tail -40
  echo "exit ${PIPESTATUS[0]}"
done
echo "### done"

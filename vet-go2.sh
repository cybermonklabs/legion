#!/bin/bash
K=$(cat $1); N=$2; cd /legion/scratch/tmp/old-ways
"$LEGION_REMOTE_TEST" --ref $K --cpus 16 --cpu-request 8 --mem 48Gi --work-disk 96Gi --out /legion/scratch/tmp/$N.full --sh '

cd packages/envoy
for t in testhooks "" "testhooks multiprocess" "testhooks twobuild" "testhooks natslive"; do
  echo "== VET tags [$t]"; go vet -tags "$t" ./cmd/... ./internal/... ./listenerwire/... ./envoybus/... 2>&1 | grep -vE "^(#|go: downloading)" | head -150; echo "VET exit [$t] ${PIPESTATUS[0]}"
done' > /legion/scratch/tmp/$N.log 2>&1
echo "done $?" >> /legion/scratch/tmp/$N.log

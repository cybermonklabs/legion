#!/bin/bash
# vet-all.sh <commit file> <name>: go vet in every tag set, and every compile error of a package that fails
K=$(cat "$1"); N=$2; export LEGION_REMOTE_TEST_OWN_ACCOUNT=1; cd /legion/scratch/tmp/old-ways
"$LEGION_REMOTE_TEST" --ref "$K" --cpus 16 --cpu-request 8 --mem 48Gi --work-disk 96Gi --out "/legion/scratch/tmp/$N.full" --sh '
cd packages/envoy; PKGS="./cmd/outbox-oldest-sampler/... ./internal/dispatch/outbox/... ./internal/dispatch/envoy/... ./cmd/listener/... ./listenerwire/... ./loadtest/..."; go mod download >/dev/null 2>&1
for t in testhooks "testhooks multiprocess" "testhooks twobuild"; do
  echo "== VET tags [$t]"; go vet -tags "$t" $PKGS >/tmp/v.txt 2>&1; r=$?
  grep -E "^vet: |\.go:[0-9]+" /tmp/v.txt | head -60
  for p in $(sed -nE "s/^# \[?([^] ]+).*/\1/p" /tmp/v.txt | sed "s/_test$//; s/\.test$//" | sort -u); do go test -tags "$t" -gcflags=-e -run "^$" "$p" 2>&1 | grep -E "\.go:[0-9]+:[0-9]+:" | head -80; done
  echo "VET exit [$t] $r"
done; cd infra; go vet ./... 2>&1 | grep -E "^vet: |\.go:[0-9]+" | head -40; go test ./gcp/... 2>&1 | tail -60; echo "INFRA exit ${PIPESTATUS[0]}"' > "/legion/scratch/tmp/$N.log" 2>&1
echo "done $?" >> "/legion/scratch/tmp/$N.log"

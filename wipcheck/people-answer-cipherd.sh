#!/usr/bin/env bash
# people-answer-cipherd.sh: vet of cmd/cipherd in each build mode, then every test of it with testhooks
cd packages/envoy || exit 1
bad=0
for tags in none testhooks multiprocess; do
  if [ "$tags" = none ]; then go vet ./cmd/cipherd/; else go vet -tags "$tags" ./cmd/cipherd/; fi
  rc=$?; echo "ANSWER_VET_CIPHERD_${tags}_EXIT $rc"; [ "$rc" = 0 ] || bad=1
done
go test -tags testhooks -count=1 -timeout 20m ./cmd/cipherd/
rc=$?; echo "ANSWER_CIPHERD_EXIT $rc"; [ "$rc" = 0 ] || bad=1
exit $bad

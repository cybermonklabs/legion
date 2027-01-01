#!/usr/bin/env bash
# people-losshub-first.sh: the losses at the hub, then the same without the end of the tokens, and both vets
b=$(dirname "$0")
( cd packages/envoy && for tags in "" testhooks; do go vet -tags "$tags" ./cmd/cipherd ./internal/lossdispatchtest 2>&1 | head -40; echo "vet [$tags] ${PIPESTATUS[0]}"; done )
bash "$b/people-gotest.sh" -count=1 -parallel 8 -run '^(TestALossIsCutWithinTenSeconds)$' ./cmd/cipherd; echo "green $?"
f=packages/envoy/internal/cipher/oauthstore/losses.go
for change in 's/range endLost {/range endLost[:0] {/' 's/and t.active)$/and false)/'; do
  cp "$f" /tmp/losses.go; sed -i "$change" "$f"; echo "== $change"; git diff --stat -- "$f"
  bash "$b/people-gotest.sh" -count=1 -parallel 8 -run '^(TestALossIsCutWithinTenSeconds)$' ./cmd/cipherd | sed '/^FULL-BEGIN/,/^FULL-END/d'; echo "red ${PIPESTATUS[0]}"
  cp /tmp/losses.go "$f"
done

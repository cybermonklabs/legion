#!/usr/bin/env bash
# people-losslong.sh: the clients' Bazel targets on the small way, then Biome over its TypeScript files
set -uo pipefail
bash wipcheck/people-inboxes-bazel.sh //packages/envoy-client/... //packages/cipher-client/...; a=$?
bash wipcheck/people-losscipher-biome.sh packages/cipher-client/src/__tests__/person-route.test.ts packages/cipher-client/src/__tests__/wire.test.ts packages/cipher-client/src/refusal-text.ts packages/cipher-client/src/token-client.ts packages/cipher-client/src/token-errors.ts packages/cipher-client/src/wire.ts packages/dispatch/e2e/reset.ts packages/envoy-client/scripts/test-inputs.ts packages/envoy-client/src/__tests__/broker-credential-signins.test.ts packages/envoy/accesswire/testdata/signed-example.json packages/envoy/cmd/cipher-refgen/testdata/refusals.json packages/envoy/internal/cipher/oauth/testdata/refusal-descriptions.json packages/envoy/internal/cipherclient/testdata/wire.json ; b=$?
echo "LOSSLONG_EXIT $a $b"; [ $a = 0 ] && [ $b = 0 ]

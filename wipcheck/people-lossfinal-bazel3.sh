#!/usr/bin/env bash
# people-lossfinal-bazel3.sh BASE: the broker half again after the condition on held_for, with what else that change reaches
base=$1; L=(); for p in wire accesscount oauthstore oauth oauthwire requests store api ends closer projectaccess hold natscallout proxy; do L+=("//packages/envoy/internal/cipher/$p/..."); done
exec bash wipcheck/people-losscipher-bazel.sh "$base" "${L[@]}" //packages/envoy/cmd/cipherd/... //packages/envoy/internal/lossdispatchtest/... //packages/envoy/cipherwire/... //packages/envoy/internal/cipherclient/... //packages/envoy/internal/redact/... \
  //packages/envoy/scripts:airlock_mutants_apply_test //packages/envoy/cmd/architecture-check/... //:changelog_fragments_test //:gazelle_test

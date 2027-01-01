#!/usr/bin/env bash
# people-lossfinal-bazel.sh BASE: every Bazel target that the whole small way reaches, with Gazelle, the architecture notes and the release notes
L=(); for p in wire accesscount oauthstore oauth oauthwire requests store api ends closer projectaccess hold natscallout proxy; do L+=("//packages/envoy/internal/cipher/$p/..."); done
exec bash wipcheck/people-losscipher-bazel.sh "$1" "${L[@]}" \
  //packages/envoy/cipherwire/... //packages/envoy/cmd/cipherd/... //packages/envoy/cmd/cipher-refgen/... //packages/envoy/internal/redact/... //packages/envoy/internal/cipherclient/... \
  //packages/envoy/internal/dispatch/access/... //packages/envoy/internal/dispatch/cipher/... //packages/envoy/internal/dispatch/store/... //packages/envoy/internal/lossdispatchtest/... \
  //packages/envoy/cmd/dispatch/... //packages/envoy/cmd/listener:listener_test //packages/envoy/cmd/listener:listener_loss_test \
  //packages/envoy/cmd/architecture-check/... //packages/envoy/internal/dispatch/architecture/... //packages/envoy/scripts:airlock_mutants_apply_test \
  //packages/envoy:edited_migrations //packages/envoy:squawk_migrations //docs/site:broker_reference_test //docs/site:broker_refusals_test \
  //packages/cipher-client:bun_test //packages/cipher-client:typecheck //packages/envoy-client:bun_test_long //packages/envoy-client:typecheck \
  //packages/dispatch:hookless_reset_test //:changelog_fragments_test //:gazelle_test

#!/usr/bin/env bash
# people-lossfinal-bazel2.sh BASE broker|rest: every Bazel target that the whole small way reaches, in two halves; the first also runs Gazelle
base=$1; if [ "$2" = broker ]; then
  L=(); for p in wire accesscount oauthstore oauth oauthwire requests store api ends closer projectaccess hold natscallout proxy; do L+=("//packages/envoy/internal/cipher/$p/..."); done
  exec bash wipcheck/people-losscipher-bazel.sh "$base" "${L[@]}" //packages/envoy/cipherwire/... //packages/envoy/internal/cipherclient/... //packages/envoy/internal/redact/... //:gazelle_test
fi
exec bash wipcheck/people-losscipher-bazel.sh "$base" //packages/envoy/cmd/cipherd/... //packages/envoy/cmd/cipher-refgen/... \
  //packages/envoy/internal/dispatch/access/... //packages/envoy/internal/dispatch/cipher/... //packages/envoy/internal/dispatch/store/... //packages/envoy/internal/lossdispatchtest/... \
  //packages/envoy/cmd/dispatch/... //packages/envoy/cmd/listener:listener_test //packages/envoy/cmd/listener:listener_loss_test \
  //packages/envoy/cmd/architecture-check/... //packages/envoy/internal/dispatch/architecture/... //packages/envoy/scripts:airlock_mutants_apply_test \
  //packages/envoy:edited_migrations //packages/envoy:squawk_migrations //docs/site:broker_reference_test //docs/site:broker_refusals_test \
  //packages/dispatch:hookless_reset_test //:changelog_fragments_test

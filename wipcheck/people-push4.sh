#!/usr/bin/env bash
# people-push4.sh BASE: what main changed around #18540 between its full run and its push: the listener, the token route, access
base=$1; E=//packages/envoy
exec bash wipcheck/people-losscipher-bazel.sh "$base" $E/internal/cipher/oauth/... $E/internal/cipher/api/... $E/internal/cipher/store/... $E/internal/cipherclient/... $E/internal/lossdispatchtest/... $E/cmd/cipherd/... \
  $E/cmd/listener:listener_test $E/cmd/listener:listener_loss_test $E/internal/dispatch/access/... $E/internal/dispatch/api/tests/access/... $E/internal/dispatch/cipher/... $E/scripts:airlock_mutants_apply_test $E/cmd/architecture-check/... \
  //docs/site:broker_reference_test //docs/site:broker_refusals_test //packages/cipher-client:bun_test //packages/cipher-client:typecheck //:changelog_fragments_test //:gazelle_test

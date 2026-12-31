#!/usr/bin/env bash
# people-push18.sh BASE: people-push4.sh's targets, and what #18448 changed beside #18540
base=$1; E=//packages/envoy
exec bash wipcheck/people-losscipher-bazel.sh "$base" $E/internal/cipher/oauth/... $E/internal/cipher/api/... $E/internal/cipher/store/... $E/internal/cipherclient/... $E/internal/lossdispatchtest/... $E/cmd/cipherd/... \
  $E/internal/cipher/natscallout/... $E/internal/cipher/projectaccess/... $E/internal/cipher/oauthwire/... $E/internal/cipher/oauthstore/... $E/internal/cipher/sessionpath/... $E/internal/cipher/enroll/... $E/internal/cipher/dispatchread/... $E/listenerwire/native/... $E/internal/redact/... \
  $E/cmd/listener:listener_test $E/cmd/listener:listener_loss_test $E/internal/dispatch/access/... $E/internal/dispatch/api/tests/access/... $E/internal/dispatch/cipher/... $E/scripts:airlock_mutants_apply_test $E/cmd/architecture-check/... \
  //docs/site:broker_reference_test //docs/site:broker_refusals_test //packages/cipher-client:bun_test //packages/cipher-client:typecheck //:changelog_fragments_test //:gazelle_test

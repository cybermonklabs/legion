#!/usr/bin/env bash
# people-pushrest.sh BASE: people-lossfinal-rest.sh BASE store with the client's tests and the API's tests of access
base=$1; E=//packages/envoy
exec bash wipcheck/people-losscipher-bazel.sh "$base" $E/cmd/cipher-refgen/... $E/internal/dispatch/access/... $E/internal/dispatch/api/tests/access/... $E/internal/dispatch/cipher/... $E/internal/dispatch/store/... \
  $E/cmd/listener:listener_test $E/cmd/listener:listener_loss_test $E/internal/dispatch/architecture/... $E:edited_migrations $E:squawk_migrations //docs/site:broker_reference_test //docs/site:broker_refusals_test //packages/dispatch:hookless_reset_test \
  //packages/cipher-client:bun_test //packages/cipher-client:typecheck

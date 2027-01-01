#!/usr/bin/env bash
# people-lossfinal-rest.sh BASE store|command: the half of Dispatch, the listener and the docs in two runs, since one fills the disk
base=$1; E=//packages/envoy
if [ "$2" = command ]; then exec bash wipcheck/people-losscipher-bazel.sh "$base" $E/cmd/dispatch/...; fi
exec bash wipcheck/people-losscipher-bazel.sh "$base" $E/cmd/cipher-refgen/... $E/internal/dispatch/access/... $E/internal/dispatch/cipher/... $E/internal/dispatch/store/... \
  $E/cmd/listener:listener_test $E/cmd/listener:listener_loss_test $E/internal/dispatch/architecture/... $E:edited_migrations $E:squawk_migrations //docs/site:broker_reference_test //docs/site:broker_refusals_test //packages/dispatch:hookless_reset_test

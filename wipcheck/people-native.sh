#!/usr/bin/env bash
# people-native.sh BASE: the targets that a session on native reaches at the hub
base=$1; E=//packages/envoy
exec bash wipcheck/people-losscipher-bazel.sh "$base" $E/internal/cipher/natscallout/... $E/internal/cipher/config/... $E/internal/cipher/sessionpath/... $E/internal/cipher/sessionlist/... $E/internal/cipher/ends/... $E/natsgrant/... $E/natslayout/... \
  $E/cmd/cipherd/... $E/cmd/envoy-probe/... $E/listenerwire/... $E/internal/testnats/... $E/scripts:airlock_mutants_apply_test $E/cmd/architecture-check/... \
  //docs/site:broker_reference_test //docs/site:broker_refusals_test //:changelog_fragments_test //:gazelle_test

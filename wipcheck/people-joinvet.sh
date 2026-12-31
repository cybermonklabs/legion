#!/usr/bin/env bash
# people-joinvet.sh BASE [LABEL...]: the vet of a join for a landing by hand: the module's type checks with each tag set for Linux and macOS, dead code, Gazelle, the changelog, the migrations
base=$1; shift; E=//packages/envoy
exec bash wipcheck/people-losscipher-bazel.sh "$base" $E:go_vet_linux $E:go_vet_darwin $E:go_vet_moto_cipher $E:go_vet_cipher_no_kubernetes $E:go_vet_cipher_no_google $E:go_vet_cipher_no_github $E/checks/dead-code/... \
  $E:edited_migrations $E:squawk_migrations $E/cmd/architecture-check/... //:changelog_fragments_test //:gazelle_test "$@"

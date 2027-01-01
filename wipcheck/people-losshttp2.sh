#!/usr/bin/env bash
# people-losshttp2.sh: step 7, part 1 at its last state: people-losshttp1.sh, then Gazelle and the parts in Bazel.
here=$(cd "$(dirname "$0")" && pwd)
bash "$here/people-losshttp1.sh"
git status --short --untracked-files=no | head
bash "$here/people-bazelparts.sh" //packages/envoy/cmd/listener:listener_loss_test //packages/envoy/internal/lossdispatchtest/... //packages/envoy/scripts:revocation_check_test

#!/usr/bin/env bash
# edited-migrations-step.sh <edited-migrations> <base state> <release-order> <previous release
# state>: the step of //packages/envoy:edited_migrations, run in the tree of its declared files. It
# runs `<edited-migrations> --base-state <base state>`, then `<release-order>
# --previous-release-state <previous release state>` whatever the first returned, so one run reports
# the refusals of both checks, and exits with the first non-zero status of the two, else 0. Each
# state file is a change-base repository's (bazel/change_base.bzl), and each command refuses one it
# cannot read itself.
set -uo pipefail

if [ "$#" -ne 4 ]; then
  echo "usage: edited-migrations-step.sh <edited-migrations> <base state> <release-order> <previous release state>" >&2
  exit 2
fi
status=0
"$1" --base-state "$2" || status=$?
release=0
"$3" --previous-release-state "$4" || release=$?
[ "$status" -ne 0 ] || status=$release
exit "$status"

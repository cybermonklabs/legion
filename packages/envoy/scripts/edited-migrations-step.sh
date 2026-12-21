#!/usr/bin/env bash
# edited-migrations-step.sh <edited-migrations> <base> <release-order> <previous release>: the step
# of //packages/envoy:edited_migrations, run from the repository root. It runs
# `<edited-migrations> --base <base>`, then `<release-order> --previous-release <previous release>`
# whatever the first returned, so one run reports the refusals of both checks, and exits with the
# first non-zero status of the two, else 0. Each command refuses an empty value itself, naming its
# variable.
#
# A file, not a `bash -c` line in the target: bazel/sh/checkout.sh replaces each ${NAME} in every
# argument with that variable's value and exits 2 where it is unset, so a script text passed as an
# argument could hold no variable of its own.
set -uo pipefail

if [ "$#" -ne 4 ]; then
  echo "usage: edited-migrations-step.sh <edited-migrations> <base> <release-order> <previous release>" >&2
  exit 2
fi
status=0
"$1" --base "$2" || status=$?
release=0
"$3" --previous-release "$4" || release=$?
[ "$status" -ne 0 ] || status=$release
exit "$status"
